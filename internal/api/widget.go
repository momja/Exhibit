package api

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// An artifact's widget (av-fafu) is a second self-contained HTML document: the
// glanceable tile its gallery card renders, reading the same server-persisted
// state as the artifact and rendering under the same per-artifact CSP. These
// three routes are its whole write surface, and like every other mutation they
// are the single write path (architecture §4.1) — nothing writes the widget
// blob without passing through here.
//
// Gallery glances use the artifact’s network policy. The editor and the
// generation agent use this list to report which sites the browser will block.
// Allowing any site keeps the saved allowlist but stops enforcing it.
func blockedWidgetOrigins(a *store.Artifact, footprint []string) []string {
	if a.NetworkUnrestricted {
		return []string{}
	}
	return diffOrigins(footprint, a.NetworkAllowlist)
}

type widgetResponse struct {
	Body           string `json:"body,omitempty"`
	WidgetRevision string `json:"widget_revision"`
	// Report every referenced site, even when none are blocked.
	NetworkFootprint []string `json:"network_footprint"`
	Unapproved       []string `json:"unapproved_origins"`
	WidgetURL        string   `json:"widget_url"`
}

type putWidgetRequest struct {
	Edits                  json.RawMessage `json:"edits"`
	Body                   *string         `json:"body"`
	ExpectedWidgetRevision json.RawMessage `json:"expected_widget_revision"`
}

// getWidget returns the widget's source. A widget-less artifact is a 404: it
// has no widget document, and callers (the edit page, the agent's get_widget)
// need to tell "no widget" apart from "an empty one".
func (ro *Router) getWidget(w http.ResponseWriter, r *http.Request) {
	id := urlParamID(r, "artifactID")
	a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerIDFromCtx(r.Context()), id)
	if err != nil {
		serverError(w, r, "get widget artifact lookup", err)
		return
	}
	if a == nil {
		http.Error(w, messages.Text(requestLocale(r), "server.api.status.notFound"), http.StatusNotFound)
		return
	}
	if a.WidgetBlobID == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": messages.Text(requestLocale(r), "server.api.widget.artifactHasNoWidget"), "body": "", "widget_revision": a.WidgetRevision})
		return
	}
	rc, err := ro.cfg.Blob.Get(r.Context(), a.WidgetBlobID)
	if err != nil {
		http.Error(w, messages.Text(requestLocale(r), "server.api.widget.widgetBodyNotFound"), http.StatusNotFound)
		return
	}
	defer rc.Close()
	body, err := io.ReadAll(rc)
	if err != nil {
		serverError(w, r, "read widget body", err)
		return
	}
	footprint := networkFootprint(string(body), ro.cfg.RenderOrigin)
	writeJSON(w, http.StatusOK, widgetResponse{
		Body:             string(body),
		WidgetRevision:   a.WidgetRevision,
		NetworkFootprint: footprint,
		Unapproved:       blockedWidgetOrigins(a, footprint),
		WidgetURL:        ro.cfg.RenderOrigin + "/w/" + id,
	})
}

// putWidget stores (or replaces) an artifact's widget document.
//
// A save is a new version of the artifact, with a blob of its own: the widget a
// version had is never overwritten, so restoring that version brings its tile
// back with it. Saving a widget byte-identical to the current one records
// nothing — there is nothing to return to.
func (ro *Router) putWidget(w http.ResponseWriter, r *http.Request) {
	id := urlParamID(r, "artifactID")

	var req putWidgetRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	body := ""
	if req.Body != nil {
		body = *req.Body
	}
	if body == "" && len(req.Edits) == 0 {
		http.Error(w, messages.Text(requestLocale(r), "server.api.widget.bodyRequired"), http.StatusBadRequest)
		return
	}

	ownerID := ownerIDFromCtx(r.Context())
	a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerID, id)
	if err != nil {
		serverError(w, r, "put widget artifact lookup", err)
		return
	}
	if a == nil {
		http.Error(w, messages.Text(requestLocale(r), "server.api.status.notFound"), http.StatusNotFound)
		return
	}

	fields := map[string]any{}
	if len(req.ExpectedWidgetRevision) > 0 {
		var value any
		if err := json.Unmarshal(req.ExpectedWidgetRevision, &value); err != nil {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.widget.invalidExpectedWidgetRevision"))
			return
		}
		fields["expected_widget_revision"] = value
	}
	patching := len(req.Edits) > 0
	if patching {
		if req.Body != nil {
			fields["body"] = body
		}
		var edits any
		if err := json.Unmarshal(req.Edits, &edits); err != nil {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.widget.invalidEdits"))
			return
		}
		fields["edits"] = edits
		if !ro.expandSourceEdits(w, r, a, fields, true) {
			return
		}
		body = fields["body"].(string)
	}
	expected, ok := contentPrecondition(w, r, fields, "expected_widget_revision", a.WidgetRevision, true)
	if !ok {
		return
	}
	current := ""
	if a.WidgetBlobID != "" {
		// A missing widget can be repaired; other storage failures abort the save.
		var err error
		current, err = ro.readBlobString(r.Context(), a.WidgetBlobID)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			serverError(w, r, "read previous widget body", err)
			return
		}
	}
	version, err := ro.storeVersionContent(r.Context(), ownerID, id, body, true, store.VersionChange{
		Provenance: versionProvenance(r, store.VersionEdit), ExpectedWidgetRevision: expected,
		CheckOnly: a.WidgetBlobID != "" && current == body,
	})
	if err != nil {
		writeArtifactError(w, r, "save widget version", err)
		return
	}

	ro.widgetImages.Observe(version.WidgetBlobID, []byte(body))
	footprint := networkFootprint(body, ro.cfg.RenderOrigin)
	unapproved := blockedWidgetOrigins(a, footprint)
	slog.InfoContext(r.Context(), "widget saved",
		slog.String("artifact_id", id),
		slog.Int("body_bytes", len(body)),
		slog.Any("footprint", footprint),
		slog.Any("unapproved", unapproved),
	)

	responseBody := body
	if patching {
		responseBody = ""
	}
	writeJSON(w, http.StatusOK, widgetResponse{
		Body:             responseBody,
		WidgetRevision:   store.ContentRevision(version.WidgetBlobID),
		NetworkFootprint: footprint,
		Unapproved:       unapproved,
		WidgetURL:        ro.cfg.RenderOrigin + "/w/" + id,
	})
}

// deleteWidget removes the artifact's widget; the card falls back to the
// default tile. Like a save it is a new version, so restoring an earlier one
// brings the tile back. The bytes stay: the version that had the widget still
// names them.
func (ro *Router) deleteWidget(w http.ResponseWriter, r *http.Request) {
	id := urlParamID(r, "artifactID")
	ownerID := ownerIDFromCtx(r.Context())
	a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerID, id)
	if err != nil {
		serverError(w, r, "delete widget artifact lookup", err)
		return
	}
	if a == nil {
		http.Error(w, messages.Text(requestLocale(r), "server.api.status.notFound"), http.StatusNotFound)
		return
	}
	fields := map[string]any{}
	if token := r.Header.Get("If-Match"); token != "" {
		fields["expected_widget_revision"] = token
	}
	expected, ok := contentPrecondition(w, r, fields, "expected_widget_revision", a.WidgetRevision, true)
	if !ok {
		return
	}
	none := ""
	if _, err := ro.cfg.Store.CommitVersion(r.Context(), ownerID, id, store.VersionChange{
		Provenance: versionProvenance(r, store.VersionEdit), WidgetBlobID: &none,
		ExpectedWidgetRevision: expected, CheckOnly: a.WidgetBlobID == "",
	}); err != nil {
		writeArtifactError(w, r, "remove widget", err)
		return
	}
	w.Header().Set("X-Widget-Revision", store.ContentRevision(""))
	w.WriteHeader(http.StatusNoContent)
}
