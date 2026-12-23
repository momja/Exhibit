package api

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// Artifact version history (store/versions.go). Two routes and nothing else:
// the history is written as a side effect of every change to an artifact's body
// or widget, so there is no route that creates a version, and the only one that
// changes anything is the restore.
//
// Both are owner-only. An agent session's credential cannot reach either
// (agentSubResources is deny-by-default and has no entry for `versions`):
// returning an artifact to an earlier state is a decision for a person, and a
// session steered by text Jigsmith did not author must not be able to make it.

// versionProvenance says what produced the version this request is about to
// write. An agent's writes are labelled with the session its credential was
// minted for and the message it is answering — both read off the grant, which
// the server holds, never off anything the model sent. Anything else is a
// person, and origin says what they were doing.
func versionProvenance(r *http.Request, origin string) store.Provenance {
	if g := agentGrantFromCtx(r.Context()); g != nil {
		message := g.Prompt()
		if !g.Scope().Library {
			message = versionLabel(message)
		}
		return store.Provenance{
			Origin:    store.VersionAgent,
			Message:   message,
			SessionID: g.SessionID(),
		}
	}
	return store.Provenance{Origin: origin}
}

// versionLabelMax bounds a label: it is shown in a list, and a pasted prompt
// can be arbitrarily long.
const versionLabelMax = 200

// versionLabel reduces a message to one line short enough to list.
func versionLabel(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > versionLabelMax {
		s = string(r[:versionLabelMax-1]) + "…"
	}
	return s
}

type versionsResponse struct {
	Versions []store.Version `json:"versions"`
}

// listVersions returns an artifact's history, newest first. Another owner's
// artifact answers 404, like an id that does not exist.
func (ro *Router) listVersions(w http.ResponseWriter, r *http.Request) {
	id := urlParamID(r, "artifactID")
	ownerID := ownerIDFromCtx(r.Context())
	a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerID, id)
	if err != nil {
		serverError(w, r, "list versions artifact lookup", err)
		return
	}
	if a == nil {
		http.Error(w, messages.Text(requestLocale(r), "server.api.status.notFound"), http.StatusNotFound)
		return
	}
	versions, err := ro.cfg.Store.ListVersions(r.Context(), ownerID, id)
	if err != nil {
		serverError(w, r, "list versions", err)
		return
	}
	writeJSON(w, http.StatusOK, versionsResponse{Versions: versions})
}

// restoreVersion returns an artifact to an earlier version: its body and widget
// become the head again and the state that version left behind replaces the
// live state. It is recorded as a new version, so nothing is lost and the
// restore can itself be undone — the state it replaced is snapshotted first.
//
// The caller is expected to have asked a person first: this changes the
// artifact's code and its saved data at once. The pages do.
func (ro *Router) restoreVersion(w http.ResponseWriter, r *http.Request) {
	id := urlParamID(r, "artifactID")
	seq, err := strconv.Atoi(chi.URLParam(r, "seq"))
	if err != nil || seq < 1 {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.versions.invalidVersionNumber"))
		return
	}
	ownerID := ownerIDFromCtx(r.Context())

	target, err := ro.cfg.Store.GetVersion(r.Context(), ownerID, id, seq)
	if err != nil {
		serverError(w, r, "restore version lookup", err)
		return
	}
	if target == nil {
		http.Error(w, messages.Text(requestLocale(r), "server.api.status.notFound"), http.StatusNotFound)
		return
	}
	// The search shadow of the body being restored. The blob store is not
	// reachable from SQL, so it is read here, which also means a version whose
	// bytes are gone is refused before anything changes.
	body, err := ro.readVersionBody(r.Context(), ownerID, id, target)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.api.versions.versionSSourceAssetsNoLonger"))
		} else {
			serverError(w, r, "read restore version content", err)
		}
		return
	}

	// A history comparison is tied to the displayed head. Older web clients
	// predate this condition and can still use their existing restore flow.
	expected := 0
	if r.URL.Query().Has("expected_head") || principalFromCtx(r.Context()).Mobile != nil {
		expected, err = strconv.Atoi(r.URL.Query().Get("expected_head"))
		if err != nil || expected <= 0 {
			writeError(w, 428, messages.Text(requestLocale(r), "server.api.versions.checkCurrent"))
			return
		}
	}
	v, err := ro.cfg.Store.RestoreVersion(r.Context(), ownerID, id, seq, expected, store.Provenance{
		Origin:  store.VersionRestore,
		Message: messages.Text(requestLocale(r), "server.api.versions.restoredVersion", "version", seq),
	}, store.ExtractSearchText(body))
	switch {
	case errors.Is(err, store.ErrVersionChanged):
		writeError(w, 409, messages.Text(requestLocale(r), "server.api.versions.changed"))
		return
	case errors.Is(err, store.ErrAlreadyCurrent):
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": messages.Text(requestLocale(r), "server.api.versions.alreadyCurrent"), "code": "already_current",
		})
		return
	case err != nil:
		writeArtifactError(w, r, "restore version", err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// storeVersionContent records cleanup intent before publishing fresh bytes.
// A failed commit or a process interruption therefore cannot orphan a save.
func (ro *Router) storeVersionContent(ctx context.Context, ownerID int64, id, content string, widget bool, change store.VersionChange) (*store.Version, error) {
	if change.CheckOnly {
		return ro.cfg.Store.CommitVersion(ctx, ownerID, id, change)
	}
	blobID := uuid.New().String()
	unlockStorage, err := ro.beginVersionStorageWrite(ctx, ownerID, id, map[string]int64{blobID: int64(len(content))}, change)
	if err != nil {
		return nil, err
	}
	defer unlockStorage()
	var version *store.Version
	err = ro.storeBlobContent(ctx, blobID, content, func() error {
		if widget {
			change.WidgetBlobID = &blobID
		} else {
			text := store.ExtractSearchText(content)
			change.BodyBlobID, change.SourceText = &blobID, &text
		}
		var err error
		version, err = ro.cfg.Store.CommitVersion(ctx, ownerID, id, change)
		return err
	})
	return version, err
}

// Reject stale content before quota accounting. This read-only preflight
// carries no bundled metadata; the eventual mutation still rechecks the
// revisions atomically, including when quota enforcement is disabled.
func (ro *Router) beginVersionStorageWrite(ctx context.Context, ownerID int64, id string, blobs map[string]int64, change store.VersionChange) (func(), error) {
	return ro.beginStorageWriteChecked(ctx, ownerID, blobs, func() error {
		_, err := ro.cfg.Store.CommitVersion(ctx, ownerID, id, store.VersionChange{
			ExpectedSourceRevision: change.ExpectedSourceRevision,
			ExpectedSetupRevision:  change.ExpectedSetupRevision,
			ExpectedWidgetRevision: change.ExpectedWidgetRevision,
			ExpectedHomeRevision:   change.ExpectedHomeRevision,
			CheckOnly:              true,
		})
		return err
	})
}

// storeBlobContent keeps staged bytes out of the library until their length
// is recorded and the referencing commit succeeds. Failed saves are reclaimed.
func (ro *Router) storeBlobContent(ctx context.Context, blobID, content string, commit func() error) error {
	return ro.storeBlobSet(ctx, map[string]string{blobID: content}, commit)
}

func (ro *Router) storeBlobSet(ctx context.Context, content map[string]string, commit func() error) error {
	ids := slices.Sorted(maps.Keys(content))
	err := func() error {
		unlock := ro.cfg.Store.LockBlobs(ids...)
		defer unlock()
		if _, err := ro.cfg.Store.QueueUnreferencedBlobs(ctx, ids); err != nil {
			return err
		}
		for _, id := range ids {
			if err := ro.putBlob(ctx, id, bytes.NewBufferString(content[id])); err != nil {
				return err
			}
		}
		return commit()
	}()
	// Referenced bytes are kept and dequeued; failed saves are reclaimed.
	if cleanupErr := ro.reclaimBlobs(context.WithoutCancel(ctx), ids); cleanupErr != nil {
		slog.WarnContext(ctx, "reclaim staged version blob", slog.String("err", cleanupErr.Error()))
	}
	return err
}

// readVersionBody also checks the other bytes a restore would publish. Refuse
// an incomplete version before changing either its content or its saved data.
func (ro *Router) readVersionBody(ctx context.Context, ownerID int64, id string, target *store.Version) (string, error) {
	body, err := ro.readBlobString(ctx, target.BodyBlobID)
	if err != nil {
		return "", err
	}
	assets, err := ro.cfg.Store.VersionAssets(ctx, ownerID, id, target.Seq)
	if err != nil {
		return "", err
	}
	ids := []string{target.WidgetBlobID, target.Home.BlobID}
	for _, asset := range assets {
		ids = append(ids, asset.BlobID)
	}
	for _, blobID := range ids {
		if blobID == "" {
			continue
		}
		rc, err := ro.cfg.Blob.Get(ctx, blobID)
		if err != nil {
			return "", err
		}
		_ = rc.Close()
	}
	return body, nil
}
