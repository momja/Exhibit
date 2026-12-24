package api

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"time"
	_ "time/tzdata"

	"github.com/google/uuid"
	"github.com/momja/Jigsmith/internal/exhibitcompat"
	"github.com/momja/Jigsmith/internal/homewidget"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// Use a JSON string for the document, like the existing HTML editor. This
// preserves whitespace and duplicate keys until the schema validator runs.
type homeDraft struct {
	Body           string  `json:"body"`
	ExpectedHome   *string `json:"expected_home_widget_revision"`
	ExpectedSource *string `json:"expected_source_revision"`
	ConfirmSource  bool    `json:"confirm_source,omitempty"`
}

type homeDocument struct {
	Body           string `json:"body"`
	HomeRevision   string `json:"home_widget_revision"`
	SourceRevision string `json:"source_revision"`
	HeadSeq        int    `json:"head_seq"`
	Compatible     bool   `json:"compatible"`
}

func documentFor(v *store.Version, body string) homeDocument {
	return homeDocument{Body: body, HomeRevision: v.HomeRevision, HeadSeq: v.Seq, SourceRevision: store.ContentRevision(v.BodyBlobID),
		Compatible: v.Home.BlobID == "" || v.Home.Compatible(v.BodyBlobID)}
}

func (ro *Router) readHomeBlob(ctx context.Context, blob string) (string, error) {
	if blob == "" {
		return "", nil
	}
	rc, err := ro.cfg.Blob.Get(ctx, blob)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, homewidget.MaxDefinition+1))
	if err != nil {
		return "", err
	}
	if len(b) > homewidget.MaxDefinition {
		return "", homewidget.ErrLimit
	}
	return string(b), nil
}

func (ro *Router) homeDocument(ctx context.Context, owner int64, id string, seq int) (homeDocument, error) {
	var v *store.Version
	var err error
	if seq > 0 {
		v, err = ro.cfg.Store.GetVersion(ctx, owner, id, seq)
	} else {
		v, err = ro.cfg.Store.CommitVersion(ctx, owner, id, store.VersionChange{CheckOnly: true})
	}
	if err != nil {
		return homeDocument{}, err
	}
	if v == nil {
		return homeDocument{}, store.ErrNotFound
	}
	raw, err := ro.readHomeBlob(ctx, v.Home.BlobID)
	if err != nil {
		return homeDocument{}, err
	}
	return documentFor(v, raw), nil
}

func (ro *Router) getHomeWidget(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	seq := 0
	if raw := r.URL.Query().Get("version"); raw != "" {
		if agentGrantFromCtx(r.Context()) != nil {
			writeError(w, 403, messages.Text(requestLocale(r), "server.api.homewidget.historyOwnerOnly"))
			return
		}
		seq, _ = strconv.Atoi(raw)
		if seq <= 0 {
			writeError(w, 400, messages.Text(requestLocale(r), "server.api.homewidget.positiveVersion"))
			return
		}
	}
	doc, err := ro.homeDocument(r.Context(), ownerIDFromCtx(r.Context()), urlParamID(r, "artifactID"), seq)
	if err != nil {
		homeError(w, r, err)
		return
	}
	writeJSON(w, 200, doc)
}

// errHomePrecondition is a save that names no expected revisions; homeError
// answers it from the catalog.
var errHomePrecondition = errors.New("home widget save without expected revisions")

type invalidHome struct{ error }

func (ro *Router) changeHomeWidget(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	narrowBody(w, r, 6*homewidget.MaxDefinition+2048)
	var draft homeDraft
	if !decodeStrictJSON(w, r, &draft) {
		return
	}
	if draft.ConfirmSource && agentGrantFromCtx(r.Context()) != nil {
		writeError(w, 403, messages.Text(requestLocale(r), "server.api.homewidget.ownerConfirms"))
		return
	}
	deleting := r.Method == http.MethodDelete
	doc, err := ro.saveHome(r.Context(), ownerIDFromCtx(r.Context()), urlParamID(r, "artifactID"), draft, deleting, versionProvenance(r, store.VersionEdit))
	if err != nil {
		homeError(w, r, err)
		return
	}
	writeJSON(w, 200, doc)
}

func (ro *Router) saveHome(ctx context.Context, owner int64, id string, draft homeDraft, deleting bool, p store.Provenance) (homeDocument, error) {
	var result homeDocument
	change := store.VersionChange{ExpectedHomeRevision: draft.ExpectedHome, ExpectedSourceRevision: draft.ExpectedSource, CheckOnly: true, Provenance: p}
	current, err := ro.cfg.Store.CommitVersion(ctx, owner, id, change)
	if err != nil {
		return result, err
	}
	if draft.ExpectedHome == nil || !deleting && draft.ExpectedSource == nil {
		return result, errHomePrecondition
	}
	if deleting {
		if current.Home.BlobID == "" {
			return documentFor(current, ""), nil
		}
		change.CheckOnly = false
		change.Home = &store.HomeContent{}
		version, err := ro.cfg.Store.CommitVersion(ctx, owner, id, change)
		if err != nil {
			return result, err
		}
		return documentFor(version, ""), nil
	}
	d, err := homewidget.Parse([]byte(draft.Body))
	if err != nil {
		return result, invalidHome{err}
	}
	old, err := ro.readHomeBlob(ctx, current.Home.BlobID)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return result, err
	}
	if old == draft.Body {
		change.ConfirmHomeSource = draft.ConfirmSource
		version, err := ro.cfg.Store.CommitVersion(ctx, owner, id, change)
		if err != nil {
			return result, err
		}
		return documentFor(version, draft.Body), nil
	}
	blob := uuid.NewString()
	change.CheckOnly = false
	change.Home = &store.HomeContent{BlobID: blob, SourceID: current.BodyBlobID, Scope: d.Scope(), Title: d.Title}
	unlock, err := ro.beginVersionStorageWrite(ctx, owner, id, map[string]int64{blob: int64(len(draft.Body))}, change)
	if err != nil {
		return result, err
	}
	defer unlock()
	err = ro.storeBlobContent(ctx, blob, draft.Body, func() error {
		v, err := ro.cfg.Store.CommitVersion(ctx, owner, id, change)
		if err == nil {
			result = documentFor(v, draft.Body)
		}
		return err
	})
	return result, err
}

func homeZone(r *http.Request) (*time.Location, error) {
	zone := r.URL.Query().Get("zone")
	if zone == "" {
		zone = "UTC"
	}
	if len(zone) > 80 || zone == "Local" {
		return nil, errors.New("use an IANA time zone")
	}
	return time.LoadLocation(zone)
}

func homeSimulation(r *http.Request) *homewidget.Simulation {
	query := r.URL.Query()
	if !query.Has("simulate") {
		return nil
	}
	n, _ := strconv.Atoi(query.Get("simulate"))
	return &homewidget.Simulation{Control: n, Freshness: query.Get("freshness")}
}

func (ro *Router) previewHomeWidget(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	narrowBody(w, r, 6*homewidget.MaxDefinition+2048)
	var draft homeDraft
	if !decodeStrictJSON(w, r, &draft) {
		return
	}
	zone, err := homeZone(r)
	if err != nil {
		writeError(w, 400, messages.Text(requestLocale(r), "server.api.homewidget.timeZone"))
		return
	}
	id := urlParamID(r, "artifactID")
	owner := ownerIDFromCtx(r.Context())
	v, err := ro.cfg.Store.CommitVersion(r.Context(), owner, id, store.VersionChange{CheckOnly: true, ExpectedSourceRevision: draft.ExpectedSource})
	if err != nil {
		homeError(w, r, err)
		return
	}
	d, err := homewidget.Parse([]byte(draft.Body))
	if err != nil {
		homeError(w, r, invalidHome{err})
		return
	}
	p, err := ro.cfg.Store.PreviewHome(r.Context(), owner, id, d, zone, homeSimulation(r))
	if err != nil {
		homeError(w, r, err)
		return
	}
	if p.HeadSeq != v.Seq {
		homeError(w, r, store.ErrHomeChanged)
		return
	}
	writeJSON(w, 200, map[string]any{"projection": p, "access": d.Access()})
}

func homeError(w http.ResponseWriter, r *http.Request, err error) {
	var invalid invalidHome
	switch {
	case errors.As(err, &invalid), errors.Is(err, homewidget.ErrData), errors.Is(err, homewidget.ErrLimit):
		writeError(w, 422, err.Error())
	case errors.Is(err, errHomePrecondition):
		writeError(w, 428, messages.Text(requestLocale(r), "server.api.homewidget.revisionsRequired"))
	case errors.Is(err, store.ErrHomeReview):
		exhibitcompat.SetHeader(w.Header(), "Jigsmith-Widget-Status", "review")
		writeJSON(w, 409, map[string]string{"error": err.Error(), "code": "review_required"})
	case errors.Is(err, store.ErrHomeChanged), errors.Is(err, store.ErrHomeOperation), errors.Is(err, homewidget.ErrStale), errors.Is(err, store.ErrHomeCapacity):
		writeError(w, 409, err.Error())
	case errors.Is(err, store.ErrHomeWritesPaused):
		exhibitcompat.SetHeader(w.Header(), "Jigsmith-Widget-Status", "paused")
		writeError(w, 403, err.Error())
	case errors.Is(err, fs.ErrNotExist):
		writeError(w, 409, messages.Text(requestLocale(r), "server.api.homewidget.definitionMissing"))
	case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrMobileDenied):
		mobileError(w, r, err)
	default:
		writeArtifactError(w, r, "Home Screen", err)
	}
}
