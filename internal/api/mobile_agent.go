package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

func (ro *Router) mobileAgentRoutes(app chi.Router) {
	app.Get("/agent", ro.mobileAgentStatus)
	app.Get("/library/{artifactID}/transcripts", ro.mobileTranscripts)
	app.Get("/library/{artifactID}/transcripts/{sessionID}", ro.getTranscript)
	app.Post("/sessions", ro.createAgentSession)
	app.Get("/sessions/{sessionID}/events", ro.mobileEvents)
	app.Post("/sessions/{sessionID}/prompt", ro.mobilePrompt)
	app.Post("/sessions/{sessionID}/answer", ro.mobileAnswer)
	app.Post("/sessions/{sessionID}/abort", ro.mobileAbort)
	app.Delete("/sessions/{sessionID}", ro.mobileCloseChat)
}

// Checking setup and reading history never spawn a process or submit a turn.
func (ro *Router) mobileAgentStatus(w http.ResponseWriter, r *http.Request) {
	owner := ownerIDFromCtx(r.Context())
	status := "ready"
	switch {
	case ro.cfg.Agent == nil:
		status = "unavailable"
	case ro.platformMode():
		if ro.cfg.Agent.ProbeCaps(r.Context(), owner) != nil {
			status = "allowance"
		}
	default:
		key, err := ro.cfg.Store.GetAgentKey(r.Context(), owner)
		if err != nil {
			mobileError(w, r, err)
			return
		}
		if key == nil || ro.cfg.Secrets == nil {
			status = "configuration"
		} else if _, err = ro.cfg.Secrets.Decrypt(key.KeyCiphertext); err != nil {
			status = "configuration"
		}
	}
	writeJSON(w, 200, map[string]string{"status": status})
}

func (ro *Router) mobileTranscripts(w http.ResponseWriter, r *http.Request) {
	rows, head, err := ro.transcriptList(r, ownerIDFromCtx(r.Context()), urlParamID(r, "artifactID"))
	if err != nil {
		mobileError(w, r, err)
		return
	}
	if head == 0 {
		mobileError(w, r, store.ErrNotFound)
		return
	}
	writeJSON(w, 200, transcriptListResponse{HeadSeq: head, Transcripts: rows})
}

func (ro *Router) mobileSession(w http.ResponseWriter, r *http.Request) *agent.Session {
	s := ro.agentSession(w, r)
	if s == nil {
		return nil
	}
	if !s.OnDevice(principalFromCtx(r.Context()).Mobile.DeviceID) || r.URL.Query().Get("stream_id") != s.StreamID {
		writeError(w, 404, messages.Text(requestLocale(r), "server.api.mobileagent.notActive"))
		return nil
	}
	return s
}

// This endpoint returns one bounded JSON snapshot over an authenticated
// request. It is independent of the cookie-based EventSource and its ticket
// exchange. No bearer token or question answer is placed in a URL.
func (ro *Router) mobileEvents(w http.ResponseWriter, r *http.Request) {
	s := ro.mobileSession(w, r)
	if s == nil {
		return
	}
	since, ok := agentStreamCursor(w, r, s)
	if ok {
		ro.sendMobileChat(w, r, s, 200, since)
	}
}

func (ro *Router) sendMobileChat(w http.ResponseWriter, r *http.Request, s *agent.Session, status int, since uint64) bool {
	chat, err := s.MobileUpdates(r.Context(), since)
	if err != nil {
		if r.Context().Err() == nil {
			writeError(w, 404, messages.Text(requestLocale(r), "server.api.mobileagent.ended"))
		}
		return false
	}
	// A device may be revoked while the request is waiting. Check the token
	// again at delivery and the owner of the actual, grant-bound artifact.
	id, err := ro.cfg.Store.AuthenticateMobile(r.Context(), ro.cfg.AppOrigin, bearerToken(r), !ro.loginEnabled())
	if err != nil {
		mobileError(w, r, err)
		return false
	}
	if !s.OnDevice(id.DeviceID) || id.OwnerID != s.OwnerID || id.Audience != store.MobileApp {
		mobileError(w, r, store.ErrMobileDenied)
		return false
	}
	if chat.ArtifactID != "" {
		tool, err := ro.cfg.Store.GetArtifact(r.Context(), s.OwnerID, chat.ArtifactID)
		if err != nil {
			mobileError(w, r, err)
			return false
		}
		if tool == nil {
			mobileError(w, r, store.ErrNotFound)
			return false
		}
	}
	writeJSON(w, status, chat)
	return true
}

func (ro *Router) mobilePrompt(w http.ResponseWriter, r *http.Request) {
	s := ro.mobileSession(w, r)
	if s == nil {
		return
	}
	narrowBody(w, r, 64<<10)
	var in struct {
		RequestID string `json:"request_id"`
		Message   string `json:"message"`
		Zone      string `json:"time_zone"`
	}
	if !decodeStrictJSON(w, r, &in) {
		return
	}
	if id, err := uuid.Parse(in.RequestID); err != nil || id.String() != in.RequestID {
		writeError(w, 400, messages.Text(requestLocale(r), "server.api.mobileagent.uniqueRequest"))
		return
	}
	if _, err := (agentPromptRequest{Message: in.Message, TimeZone: in.Zone}).validate(requestLocale(r)); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	err := s.MobilePrompt(r.Context(), in.RequestID, in.Message, in.Zone)
	var limit *agent.CapRefusal
	switch {
	case err == nil:
		writeJSON(w, 202, map[string]bool{"accepted": true})
	case errors.As(err, &limit):
		writeError(w, 429, limit.Message())
	case errors.Is(err, agent.ErrMobilePrompt), errors.Is(err, agent.ErrQuestionPending), errors.Is(err, agent.ErrThemePending), errors.Is(err, agent.ErrPromptWhileRunning), errors.Is(err, agent.ErrInteractionStopping):
		writeError(w, 409, messages.Text(requestLocale(r), "server.api.mobileagent.checkChat"))
	default:
		writeError(w, 502, messages.Text(requestLocale(r), "server.api.mobileagent.unconfirmed"))
	}
}

func (ro *Router) mobileAnswer(w http.ResponseWriter, r *http.Request) {
	s := ro.mobileSession(w, r)
	if s == nil {
		return
	}
	narrowBody(w, r, 64<<10)
	var in struct {
		ID       string                 `json:"id"`
		Revision uint64                 `json:"revision"`
		Action   string                 `json:"action"`
		Answers  []agent.QuestionAnswer `json:"answers"`
		Message  string                 `json:"message"`
	}
	if !decodeStrictJSON(w, r, &in) {
		return
	}
	action := agent.QuestionAction{Revision: in.Revision, Action: in.Action, Response: agent.QuestionResponse{Answers: in.Answers, Message: in.Message}}
	err := s.RespondQuestions(r.Context(), in.ID, action)
	if !writeInteractionResult(w, r, err) {
		writeError(w, 502, messages.Text(requestLocale(r), "server.api.mobileagent.checkQuestion"))
	}
}

func (ro *Router) mobileAbort(w http.ResponseWriter, r *http.Request) {
	s := ro.mobileSession(w, r)
	if s == nil {
		return
	}
	if err := s.Abort(r.Context()); err != nil {
		writeError(w, 502, messages.Text(requestLocale(r), "server.api.mobileagent.checkStop"))
		return
	}
	w.WriteHeader(204)
}

func (ro *Router) mobileCloseChat(w http.ResponseWriter, r *http.Request) {
	s := ro.mobileSession(w, r)
	if s == nil {
		return
	}
	ro.cfg.Agent.CloseProcess(s)
	ro.sseTickets.Forget(s.ID)
	w.WriteHeader(204)
}
