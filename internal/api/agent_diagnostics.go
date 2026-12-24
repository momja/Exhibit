package api

import (
	"net/http"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/messages"
)

// Only the live process's scoped credential can ask. The middleware has
// already checked its artifact and privacy before we contact the browser.
func (ro *Router) agentDiagnostics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s := ro.cfg.Agent.ModifySession(agentGrantFromCtx(r.Context()))
	if s == nil {
		writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.middleware.agentCredentialCannotAccessRoute"))
		return
	}
	snapshot, requestedRevision := s.RequestDiagnostics(r.Context())
	if r.Context().Err() != nil {
		return
	}
	// A tab can take seconds to answer. Check ownership and privacy again,
	// and discard a reply that crossed a change in either direction.
	head, err := ro.cfg.Store.HeadVersionSeq(r.Context(), s.OwnerID, s.ArtifactID())
	if err != nil {
		serverError(w, r, "read preview version", err)
		return
	}
	if head == 0 {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.artifactNotFound"))
		return
	}
	private, revision, err := ro.sessionPrivacy(r.Context(), s)
	if err != nil {
		serverError(w, r, "read agent saved-data privacy", err)
		return
	}
	if private {
		writeAgentStatePrivate(w, r)
		return
	}
	if snapshot == nil || revision != requestedRevision {
		writeJSON(w, http.StatusOK, map[string]bool{"available": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"available": true, "current": head == snapshot.Version, "preview": snapshot,
	})
}

// Only the owner's app can answer a pending read. Neither the session ID nor
// the request ID alone identifies the current page and process.
func (ro *Router) answerAgentDiagnostics(w http.ResponseWriter, r *http.Request) {
	s := ro.agentSession(w, r)
	if s == nil {
		return
	}
	if r.URL.Query().Get("stream_id") != s.StreamID || !ro.fromAppPage(r) ||
		!ro.artifactChannelMatches(r, s.ArtifactID(), r.Header.Get("X-Jigsmith-State-Channel")) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	private, _, err := ro.sessionPrivacy(r.Context(), s)
	if err != nil {
		serverError(w, r, "read agent saved-data privacy", err)
		return
	}
	if private {
		writeAgentStatePrivate(w, r)
		return
	}
	var reply struct {
		RequestID string                    `json:"request_id"`
		Preview   *agent.PreviewDiagnostics `json:"preview"`
	}
	if !decodeStrictJSON(w, r, &reply) {
		return
	}
	if reply.Preview != nil && !reply.Preview.Valid() {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if !s.AnswerDiagnostics(reply.RequestID, reply.Preview) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
