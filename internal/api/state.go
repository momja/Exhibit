package api

import (
	"log/slog"
	"net/http"
	"net/url"
	"strconv"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// stateViewer is the one principal every state route needs: whoever is looking
// (av-v991).
//
// It used to be two — an owner authorizing the reach and a viewer selecting the
// rows (av-q0ub) — and on this path that was always the same id twice, because
// only an owner could reach an artifact at all. A grant ended that, and the
// answer is not to resolve a second principal here but to stop having one: the
// store's ...AsViewer methods take the viewer alone and resolve whose rows that
// means from the artifact's share_state_mode. A caller writing on somebody
// else's behalf is then not something these handlers can express.
func stateViewer(r *http.Request) store.ViewerID {
	return store.ViewerID(ownerIDFromCtx(r.Context()))
}

func (ro *Router) getState(w http.ResponseWriter, r *http.Request) {
	artifactID := urlParamID(r, "artifactID")
	w.Header().Set("Cache-Control", "no-store")
	if channel := r.Header.Get("X-Jigsmith-State-Channel"); channel != "" && !ro.artifactChannelMatches(r, artifactID, channel) {
		writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.state.reloadArtifactSyncSavedDataSigned"))
		return
	}

	if !ro.artifactExists(w, r, artifactID, "get state") {
		return
	}
	if !ro.stateFramePolicy(w, r, artifactID) {
		return
	}

	state, err := ro.stateStore.GetStateAsViewer(r.Context(), stateViewer(r), artifactID)
	if err != nil {
		serverError(w, r, "get state", err)
		return
	}
	if !ro.stateFramePolicy(w, r, artifactID) {
		return
	}
	slog.DebugContext(r.Context(), "state read",
		slog.String("artifact_id", artifactID), slog.Int("keys", len(state)))
	writeJSON(w, http.StatusOK, state)
}

// App-owned frame resyncs carry their policy token. A source or grant change
// must stop new state flowing into a document whose CSP is now out of date.
// Ordinary API/editor state reads are not a frame bridge and need no token.
func (ro *Router) stateFramePolicy(w http.ResponseWriter, r *http.Request, artifactID string) bool {
	if len(r.Header.Values("X-Jigsmith-Relay-Policy")) == 0 {
		return true
	}
	a, err := ro.cfg.Store.GetArtifactReadableBy(r.Context(), stateViewer(r), artifactID)
	if err != nil {
		serverError(w, r, "state frame policy", err)
		return false
	}
	if a == nil {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.artifactNotFound"))
		return false
	}
	return ro.requireRelayPolicy(w, r, a)
}

func (ro *Router) lockStateFramePolicy(w http.ResponseWriter, r *http.Request, artifactID string) (func(), bool) {
	if len(r.Header.Values("X-Jigsmith-Relay-Policy")) == 0 {
		return func() {}, true
	}
	ro.connectionDataMu.Lock()
	if !ro.stateFramePolicy(w, r, artifactID) {
		ro.connectionDataMu.Unlock()
		return nil, false
	}
	return ro.connectionDataMu.Unlock, true
}

// Key is a pointer so an omitted key (nil — a malformed request) stays
// distinct from an empty one (""), which is a legitimate Web Storage key:
// localStorage.setItem("", v) is valid and must round-trip like any other.
// Testing the string for "" would conflate the two, which is the same mistake
// the delete route avoids by keying on query-parameter presence (av-hh1o).
//
// Write is the name the browser gives one edit, the same each time it sends
// it, so a resend after a lost response is not taken for a conflict
// (Exh-3qkq).
type setStateRequest struct {
	Key      *string           `json:"key"`
	Value    string            `json:"value"`
	Expected *store.StateMatch `json:"expected"`
	Write    string            `json:"write"`
}

// maxStateWriteName bounds the name of an edit, which the page draws at random.
const maxStateWriteName = 64

func (ro *Router) setState(w http.ResponseWriter, r *http.Request) {
	if ro.cfg.Actions != nil && agentGrantFromCtx(r.Context()) != nil {
		writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.state.useActions"))
		return
	}
	artifactID := urlParamID(r, "artifactID")

	var req setStateRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Key == nil {
		http.Error(w, messages.Text(requestLocale(r), "server.api.state.keyRequired"), http.StatusBadRequest)
		return
	}
	key := *req.Key
	version, ok := stateWriteVersion(w, r)
	if !ok {
		return
	}

	if !ro.artifactExists(w, r, artifactID, "set state") {
		return
	}
	unlock, allowed := ro.lockStateFramePolicy(w, r, artifactID)
	if !allowed {
		return
	}
	defer unlock()

	if req.Expected == nil && r.Header.Get("X-Jigsmith-State-Match") == "1" {
		writeError(w, 400, messages.Text(requestLocale(r), "server.api.state.expectedRequired"))
		return
	}
	if req.Expected != nil {
		ro.compareState(w, r, artifactID, req, version)
		return
	}
	if err := ro.stateStore.SetStateAsViewer(r.Context(), stateViewer(r), artifactID, key, req.Value, version...); err != nil {
		writeArtifactError(w, r, "set state", err)
		return
	}

	slog.DebugContext(r.Context(), "state written",
		slog.String("artifact_id", artifactID),
		slog.String("key", key),
		slog.Int("value_bytes", len(req.Value)),
	)

	w.WriteHeader(http.StatusNoContent)
}

// deleteState removes one state row, or every row for the artifact.
//
// The key travels as the `key` QUERY parameter, deliberately not as a path
// segment (av-hh1o). State keys are arbitrary artifact-chosen text, and a key
// of ".." in a path is resolved by the browser's URL parser *before the
// request is sent* — turning DELETE /api/artifacts/:id/state/.. into
// DELETE /api/artifacts/:id/, which deletes the artifact. That made untrusted
// artifact code able to destroy the artifact through the host frame's token
// by calling localStorage.removeItem(".."). A query value has no segment
// structure, so there is nothing to normalize.
//
// Two more things fall out of the same choice: the empty-string key becomes
// representable (there is no empty path segment, but there is an empty query
// value), and the key stops being bounded by the request line, which a long
// key could otherwise overflow on delete despite being settable via the PUT
// body.
//
// Query().Has("key") is what separates the two operations — present-but-empty
// deletes the empty-string key, absent erases everything. Testing the value
// for "" would conflate them.
func (ro *Router) deleteState(w http.ResponseWriter, r *http.Request) {
	if ro.cfg.Actions != nil && agentGrantFromCtx(r.Context()) != nil {
		writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.state.useActions"))
		return
	}
	artifactID := urlParamID(r, "artifactID")

	if !ro.artifactExists(w, r, artifactID, "delete state") {
		return
	}
	unlock, allowed := ro.lockStateFramePolicy(w, r, artifactID)
	if !allowed {
		return
	}
	defer unlock()

	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		http.Error(w, messages.Text(requestLocale(r), "server.api.state.invalidQueryEncoding"), http.StatusBadRequest)
		return
	}

	viewer := stateViewer(r)
	version, ok := stateWriteVersion(w, r)
	if !ok {
		return
	}

	if r.Header.Get("X-Jigsmith-State-Match") == "1" {
		var req setStateRequest
		if !decodeStrictJSON(w, r, &req) {
			return
		}
		if req.Expected == nil {
			writeError(w, 400, messages.Text(requestLocale(r), "server.api.state.expectedRequired"))
			return
		}
		req.Key = nil
		if query.Has("key") {
			key := query.Get("key")
			req.Key = &key
		}
		ro.compareState(w, r, artifactID, req, version)
		return
	}

	// Absent key: erase everything *this viewer* holds on the artifact.
	// Destructive and irreversible — there is no version history for state —
	// but bounded twice over: it touches nothing else the artifact owns (body,
	// origin decisions, capability approvals all survive), and no other
	// viewer's rows.
	if !query.Has("key") {
		if err := ro.stateStore.ClearStateAsViewer(r.Context(), viewer, artifactID, version...); err != nil {
			writeArtifactError(w, r, "clear state", err)
			return
		}
		slog.InfoContext(r.Context(), "state cleared", slog.String("artifact_id", artifactID))
		w.WriteHeader(http.StatusNoContent)
		return
	}

	key := query.Get("key")
	if err := ro.stateStore.DeleteStateAsViewer(r.Context(), viewer, artifactID, key, version...); err != nil {
		writeArtifactError(w, r, "delete state", err)
		return
	}

	slog.InfoContext(r.Context(), "state key deleted",
		slog.String("artifact_id", artifactID), slog.String("key", key))
	w.WriteHeader(http.StatusNoContent)
}

// artifactExists authorizes access and writes a 404/500 when it fails. Human
// viewers may reach shared artifacts, just as the store's AsViewer methods
// allow. Agent principals must own the artifact: this check is the additional
// security boundary preventing a library grant from spending incoming shares.
// Artifact ownership is immutable, so the subsequent AsViewer call cannot
// switch to a different owner between this check and the state operation.
func (ro *Router) artifactExists(w http.ResponseWriter, r *http.Request, artifactID, op string) bool {
	var a *store.Artifact
	var err error
	if agentGrantFromCtx(r.Context()) != nil {
		// Sharing with a person does not delegate that artifact to their agent.
		a, err = ro.cfg.Store.GetArtifact(r.Context(), ownerIDFromCtx(r.Context()), artifactID)
	} else {
		a, err = ro.cfg.Store.GetArtifactReadableBy(r.Context(), stateViewer(r), artifactID)
	}
	if err != nil {
		serverError(w, r, op+" artifact lookup", err)
		return false
	}
	if a == nil {
		http.Error(w, messages.Text(requestLocale(r), "server.api.status.notFound"), http.StatusNotFound)
		return false
	}
	return true
}

func (ro *Router) compareState(w http.ResponseWriter, r *http.Request, id string, req setStateRequest, version []int) {
	if len(req.Write) > maxStateWriteName {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.state.invalidWrite"))
		return
	}
	change := store.StateEdit{Key: req.Key, Expected: req.Expected, Write: req.Write}
	if len(version) > 0 {
		change.Version = version[0]
	}
	if r.Method == http.MethodPut {
		change.Value = &req.Value
	}
	if err := ro.stateStore.CompareStateAsViewer(r.Context(), stateViewer(r), id, change); err != nil {
		writeArtifactError(w, r, "conditional state edit", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Unversioned API edits are deliberate owner/agent actions. Frame writes carry
// the version embedded with their code and are conditional on it still being current.
func stateWriteVersion(w http.ResponseWriter, r *http.Request) ([]int, bool) {
	if r.Header.Get("X-Jigsmith-Version") == "" {
		return nil, true
	}
	version, err := strconv.Atoi(r.Header.Get("X-Jigsmith-Version"))
	if err != nil || version < 1 {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.state.invalidStateVersion"))
		return nil, false
	}
	return []int{version}, true
}
