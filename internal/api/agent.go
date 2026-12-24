package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/exhibitcompat"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// --- BYO API key (Exh-ky6e) ---------------------------------------------
// The key crosses the wire exactly once, on PUT. It is sealed with the
// server secret before it touches the datastore, and reads return only a
// short hint — page JS never sees the key again after entry.

type putAgentKeyRequest struct {
	Provider      string  `json:"provider"`
	Model         string  `json:"model"`
	APIKey        string  `json:"api_key"`
	ThinkingLevel *string `json:"thinking_level"` // omitted preserves the saved preference
}

func (ro *Router) putAgentKey(w http.ResponseWriter, r *http.Request) {
	var req putAgentKeyRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Provider = exhibitcompat.ModelID(strings.TrimSpace(req.Provider))
	req.Model = exhibitcompat.ModelID(req.Model)
	req.APIKey = strings.TrimSpace(req.APIKey)
	if !agent.KnownProvider(req.Provider) {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.agent.unsupportedProvider"))
		return
	}
	if req.ThinkingLevel != nil {
		*req.ThinkingLevel = strings.TrimSpace(*req.ThinkingLevel)
		if !agent.ValidThinkingLevel(*req.ThinkingLevel) {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.agent.unsupportedThinkingLevelUseOffMinimal"))
			return
		}
	}
	ownerID := ownerIDFromCtx(r.Context())
	existing, err := ro.cfg.Store.GetAgentKey(r.Context(), ownerID)
	if err != nil {
		serverError(w, r, "get agent key", err)
		return
	}
	thinkingLevel := ""
	if existing != nil {
		thinkingLevel = existing.ThinkingLevel
	}
	if req.ThinkingLevel != nil {
		thinkingLevel = *req.ThinkingLevel
	}

	// An empty api_key means "keep the currently stored key" — lets the UI
	// change model or thinking without re-entering the secret (Exh-454g).
	// Switching providers still needs a fresh key.
	plain, sealed := req.APIKey, ""
	if req.APIKey == "" {
		if existing == nil {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.agent.apiKeyRequired"))
			return
		}
		if existing.Provider != req.Provider {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.agent.apiKeyRequiredWhenChangingProvider"))
			return
		}
		plain, err = ro.cfg.Secrets.Decrypt(existing.KeyCiphertext)
		if err != nil {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.agent.apiKeyRequired"))
			return
		}
		sealed = existing.KeyCiphertext
	} else {
		sealed, err = ro.cfg.Secrets.Encrypt(plain)
		if err != nil {
			serverError(w, r, "seal agent key", err)
			return
		}
	}
	row := &store.AgentKey{
		OwnerID: ownerID, Provider: req.Provider, Model: req.Model,
		ThinkingLevel: thinkingLevel, KeyCiphertext: sealed,
	}
	if err := ro.cfg.Store.SetAgentKey(r.Context(), row); err != nil {
		serverError(w, r, "store agent key", err)
		return
	}
	slog.InfoContext(r.Context(), "agent settings saved",
		slog.String("provider", req.Provider), slog.String("model", req.Model),
		slog.String("thinking_level", thinkingLevel))
	writeJSON(w, http.StatusOK, agentKeyStatus(row, plain))
}

func (ro *Router) getAgentKey(w http.ResponseWriter, r *http.Request) {
	k, err := ro.cfg.Store.GetAgentKey(r.Context(), ownerIDFromCtx(r.Context()))
	if err != nil {
		serverError(w, r, "get agent key", err)
		return
	}
	if k == nil {
		writeJSON(w, http.StatusOK, map[string]any{"configured": false})
		return
	}
	plain, err := ro.cfg.Secrets.Decrypt(k.KeyCiphertext)
	if err != nil {
		// Server secret changed since the key was stored: report unconfigured
		// so the user re-enters it, rather than 500ing the settings UI.
		slog.WarnContext(r.Context(), "agent key undecryptable, treating as unset", slog.String("err", err.Error()))
		writeJSON(w, http.StatusOK, map[string]any{"configured": false})
		return
	}
	writeJSON(w, http.StatusOK, agentKeyStatus(k, plain))
}

func (ro *Router) deleteAgentKey(w http.ResponseWriter, r *http.Request) {
	if err := ro.cfg.Store.DeleteAgentKey(r.Context(), ownerIDFromCtx(r.Context())); err != nil {
		serverError(w, r, "delete agent key", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// agentKeyStatus is the masked shape both GET and PUT return.
func agentKeyStatus(key *store.AgentKey, plainKey string) map[string]any {
	return map[string]any{
		"configured":     true,
		"provider":       key.Provider,
		"model":          key.Model,
		"thinking_level": key.ThinkingLevel,
		"key_hint":       maskKey(plainKey),
	}
}

func maskKey(k string) string {
	if len(k) <= 7 {
		return "•••"
	}
	return k[:3] + "…" + k[len(k)-4:]
}

// --- Sessions (Exh-m4ym / Exh-jlbt) --------------------------------------

type createAgentSessionRequest struct {
	ArtifactID string `json:"artifact_id"`
	// ResumeSessionID continues a conversation kept with ArtifactID instead of
	// starting one (av-b4yh). It needs the artifact because a conversation is
	// kept per artifact, which is also what makes "another owner's" and "not
	// there" the same 404.
	ResumeSessionID string `json:"resume_session_id"`
}

// agentSessionOpts builds the CreateOpts for a new session from whichever
// credential this instance runs on — the platform key when it has one
// (av-siqf), the owner's stored key otherwise — writing the error response
// itself when the agent is unavailable or no usable key is configured. Both
// session creators — the chat surface and the widget generator (av-fafu) — go
// through it, so a key is resolved in exactly one place.
//
// Availability stays a separate signal from the credential: a missing pi
// binary is a 503 in either mode, decided before either key is looked at.
func (ro *Router) agentSessionOpts(w http.ResponseWriter, r *http.Request) (agent.CreateOpts, bool) {
	if ro.cfg.Agent == nil {
		writeError(w, http.StatusServiceUnavailable, messages.Text(requestLocale(r), "server.api.agent.agentSupportNotEnabledPiBinary"))
		return agent.CreateOpts{}, false
	}
	ownerID := ownerIDFromCtx(r.Context())
	// Platform mode (av-siqf): the instance's own credential, resolved here
	// so both session creators inherit it and the two cannot drift apart on
	// which key they run. The store is not consulted at all — an owner who
	// once entered a key keeps that row untouched, and turning the variable
	// off restores their BYOK session with it.
	if pk := ro.cfg.PlatformAgentKey; pk != nil {
		// The pre-spawn spend check (av-99f4), at the one home both session
		// creators share — a refused spawn never reaches the subprocess and
		// the message names the limit and its reset.
		if refusal := ro.cfg.Agent.ProbeCaps(r.Context(), ownerID); refusal != nil {
			writeError(w, http.StatusTooManyRequests, refusal.Message())
			return agent.CreateOpts{}, false
		}
		return agent.CreateOpts{OwnerID: ownerID, Provider: pk.Provider, Model: pk.Model, APIKey: pk.APIKey, PlatformPaid: true,
			HostedActions: ro.cfg.Actions != nil, NetworkRelayEnabled: ro.cfg.Relay.Enabled, ConnectionsEnabled: ro.cfg.Connections != nil && ro.cfg.Relay.Enabled}, true
	}
	k, err := ro.cfg.Store.GetAgentKey(r.Context(), ownerID)
	if err != nil {
		serverError(w, r, "get agent key", err)
		return agent.CreateOpts{}, false
	}
	if k == nil {
		writeError(w, http.StatusPreconditionFailed, messages.Text(requestLocale(r), "server.api.agent.noAPIKeyConfiguredAddOne"))
		return agent.CreateOpts{}, false
	}
	apiKey, err := ro.cfg.Secrets.Decrypt(k.KeyCiphertext)
	if err != nil {
		writeError(w, http.StatusPreconditionFailed, messages.Text(requestLocale(r), "server.api.agent.storedAPIKeyUnreadableReEnter"))
		return agent.CreateOpts{}, false
	}
	return agent.CreateOpts{
		OwnerID: ownerID, Provider: k.Provider, Model: k.Model, APIKey: apiKey,
		ThinkingLevel: k.ThinkingLevel,
		HostedActions: ro.cfg.Actions != nil, NetworkRelayEnabled: ro.cfg.Relay.Enabled, ConnectionsEnabled: ro.cfg.Connections != nil && ro.cfg.Relay.Enabled,
	}, true
}

// writeAgentCreateError answers a refused Create. The session limit
// (av-99f4) is a refusal with a message, not a fault: it answers 429 so the
// chat treats it as a limit. Everything else is the 500 it has always been.
// One mapping for both creators — the chat surface and the widget button —
// so they cannot disagree about what a limit looks like.
func writeAgentCreateError(w http.ResponseWriter, r *http.Request, op string, err error) {
	if errors.Is(err, agent.ErrSessionLimit) || errors.Is(err, agent.ErrInstanceSessionLimit) {
		writeError(w, http.StatusTooManyRequests, err.Error())
		return
	}
	serverError(w, r, op, err)
}

func (ro *Router) createAgentSession(w http.ResponseWriter, r *http.Request) {
	var req createAgentSessionRequest
	mobile := principalFromCtx(r.Context()).Mobile
	if mobile != nil {
		narrowBody(w, r, 2048)
		if !decodeStrictJSON(w, r, &req) {
			return
		}
	} else if !decodeJSON(w, r, &req) {
		return
	}
	opts, ok := ro.agentSessionOpts(w, r)
	if !ok {
		return
	}
	opts.ArtifactID = req.ArtifactID
	if mobile != nil {
		opts.MobileDeviceID = mobile.DeviceID
		opts.ConnectionsEnabled = false
	}
	if req.ArtifactID != "" {
		a, err := ro.cfg.Store.GetArtifact(r.Context(), opts.OwnerID, req.ArtifactID)
		if err != nil {
			serverError(w, r, "get artifact for agent session", err)
			return
		}
		if a == nil {
			writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.artifactNotFound"))
			return
		}
	}

	if req.ResumeSessionID != "" {
		if req.ArtifactID == "" {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.agent.resumeSessionIdNeedsArtifactId"))
			return
		}
		t, err := ro.cfg.Store.GetTranscript(r.Context(), opts.OwnerID, req.ArtifactID, req.ResumeSessionID)
		if err != nil {
			serverError(w, r, "get conversation to resume", err)
			return
		}
		if t == nil {
			writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.conversationNotFound"))
			return
		}
		if !t.Resumable {
			writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.api.agent.conversationWasKeptBeforeConversationsCould"))
			return
		}
		// A conversation that is still running is continued by attaching to it:
		// a second process on the same conversation would be two writers of one
		// record. The next tab to ask gets the one that exists.
		if live := ro.cfg.Agent.Get(opts.OwnerID, t.SessionID); live != nil {
			ro.writeSessionResponse(w, r, http.StatusOK, live, opts, true)
			return
		}
		opts.ResumeSessionID = t.SessionID
	}

	s, err := ro.cfg.Agent.Create(r.Context(), opts)
	if errors.Is(err, agent.ErrSessionLive) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeAgentCreateError(w, r, "create agent session", err)
		return
	}
	ro.writeSessionResponse(w, r, http.StatusCreated, s, opts, false)
}

// The ticket and transcript prefix ride along with the id, so the page can
// install the baseline before replay without a separate request.
func (ro *Router) writeSessionResponse(w http.ResponseWriter, r *http.Request, status int, s *agent.Session, opts agent.CreateOpts, attached bool) {
	if opts.MobileDeviceID != "" {
		if !s.OnDevice(opts.MobileDeviceID) {
			writeError(w, 409, messages.Text(requestLocale(r), "server.api.agent.activeElsewhere"))
			return
		}
		if !ro.sendMobileChat(w, r, s, status, 0) && !attached {
			ro.cfg.Agent.Close(s.OwnerID, s.ID)
		}
		return
	}
	// The native app's process follows the artifact's setting and has no
	// toggle, so Modify does not take it over (Exh-uf6a), as the app does not
	// take over Modify's.
	if s.OnAnyDevice() {
		writeError(w, 409, messages.Text(requestLocale(r), "server.api.agent.activeElsewhere"))
		return
	}
	resp, err := ro.streamResponse(r.Context(), s, opts.ResumeSessionID != "" || attached)
	if err != nil {
		if !attached {
			// The caller never learned the ID of the process we created.
			ro.cfg.Agent.Close(opts.OwnerID, s.ID)
		}
		serverError(w, r, "prepare agent stream", err)
		return
	}
	resp["id"] = s.ID
	resp["artifact_id"] = s.ArtifactID()
	resp["attached_live"] = attached
	if opts.ArtifactID != "" {
		resp["preview_period"] = ro.cfg.Agent.PreviewPeriod(opts.ArtifactID)
	}
	// Which model answered is the caller's own business on a BYOK instance —
	// they configured it — and none of it in platform mode, where the
	// credential is the instance's (av-siqf). Page JS reads neither field.
	if !ro.platformMode() {
		resp["provider"] = opts.Provider
		resp["model"] = opts.Model
	}
	writeJSON(w, status, resp)
}

func (ro *Router) streamResponse(ctx context.Context, s *agent.Session, includeBaseline bool) (map[string]any, error) {
	return ro.streamResponseWithSubmission(ctx, s, includeBaseline, "")
}

func (ro *Router) streamResponseWithSubmission(ctx context.Context, s *agent.Session, includeBaseline bool, submissionID string) (map[string]any, error) {
	state, submission := s.TicketState(submissionID)
	private, revision, err := ro.sessionPrivacy(ctx, s)
	if err != nil {
		return nil, err
	}
	summaries := state.Attachments
	if summaries == nil {
		summaries = []store.AttachmentSummary{}
	}
	resp := map[string]any{
		"stream_id": s.StreamID, "running": state.Running,
		"stream_sequence": state.Sequence, "prepared": state.Prepared,
		"private_state": private, "privacy_revision": revision,
		"attachments": summaries, "attachment_revision": state.AttachmentRevision,
	}
	if submissionID != "" {
		resp["submission"] = submission
	}
	if includeBaseline {
		snapshot := state.Transcript
		rows, err := ro.overlayTranscriptAttachments(ctx, s.OwnerID, s.ArtifactID(), s.ID, snapshot.Messages)
		if err != nil {
			return nil, err
		}
		transcript, err := renderPage(messages.EnglishUS, "agentTranscriptRows", rows)
		if err != nil {
			return nil, err
		}
		resp["transcript_html"] = transcript
		resp["transcript_since"] = snapshot.Since
	}
	ticket, err := ro.sseTickets.Issue(s.ID, s.OwnerID)
	if err != nil {
		return nil, err
	}
	resp["sse_ticket"] = ticket
	return resp, nil
}

// sessionPrivacy is what the session's agent is held to about its artifact's
// saved data now, and the revision of that answer (Exh-uf6a).
func (ro *Router) sessionPrivacy(ctx context.Context, s *agent.Session) (bool, uint64, error) {
	return s.StatePrivate(ro.artifactPrivacyDefault(ctx, s))
}

// artifactPrivacyDefault reads the default a session without its own choice
// follows: its artifact's setting.
func (ro *Router) artifactPrivacyDefault(ctx context.Context, s *agent.Session) func() (bool, error) {
	return func() (bool, error) {
		return ro.cfg.Store.AgentStatePrivate(ctx, s.OwnerID, s.ArtifactID())
	}
}

// agentSessionTicket mints a fresh SSE ticket for an existing session. A ticket
// is single-use, so every (re)connect needs one; this is the route a client
// calls when EventSource's automatic retry would otherwise replay a spent one.
func (ro *Router) agentSessionTicket(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	submissionID := query.Get("submission_id")
	if submissionID != "" {
		if query.Get("stream_id") == "" {
			writeError(w, http.StatusBadRequest, "submission id requires stream_id")
			return
		}
		if !agent.ValidSubmissionID(submissionID) {
			writeError(w, http.StatusBadRequest, agent.ErrInvalidSubmissionID.Error())
			return
		}
	}
	// A submission reconnect naming a process that is gone (or was replaced by
	// a new stream on the same conversation) cannot mint a stream ticket. Tell
	// the browser whether History kept the accepted entry so it can recover or
	// hold the draft and require review instead of guessing from silence.
	if submissionID != "" {
		if ro.cfg.Agent == nil {
			writeError(w, http.StatusServiceUnavailable, messages.Text(requestLocale(r), "server.api.agent.agentSupportNotEnabled"))
			return
		}
		ownerID := ownerIDFromCtx(r.Context())
		sessionID := chi.URLParam(r, "sessionID")
		live := ro.cfg.Agent.Get(ownerID, sessionID)
		if live == nil || query.Get("stream_id") != live.StreamID {
			// The reconnect names its artifact explicitly. A replacement
			// process must agree with it; otherwise this lookup would cross
			// conversations and fails closed.
			artifactID := query.Get("artifact_id")
			if live != nil && artifactID != live.ArtifactID() {
				artifactID = ""
			}
			durable, err := ro.durableSubmissionAccepted(r.Context(), ownerID, artifactID, sessionID, submissionID)
			if err != nil {
				serverError(w, r, "look up durable submission", err)
				return
			}
			writeJSON(w, http.StatusConflict, map[string]any{"process_lost": true, "durable": durable})
			return
		}
	}
	s := ro.agentSession(w, r)
	if s == nil {
		return
	}
	if _, ok := agentStreamCursor(w, r, s); !ok {
		return
	}
	resp, err := ro.streamResponseWithSubmission(r.Context(), s, !query.Has("since"), submissionID)
	if err != nil {
		serverError(w, r, "prepare agent stream", err)
		return
	}
	resp["expires_in_sec"] = int(sseTicketTTL / time.Second)
	writeJSON(w, http.StatusCreated, resp)
}

// A cursor belongs to one process, even if History reuses its conversation ID.
// The ticket request and the stream both check this so replacement between
// mint and redemption cannot replay another process into the same transcript.
func agentStreamCursor(w http.ResponseWriter, r *http.Request, s *agent.Session) (uint64, bool) {
	query := r.URL.Query()
	if streamID := query.Get("stream_id"); streamID != "" && streamID != s.StreamID {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.agent.agentStreamHasEnded"))
		return 0, false
	}
	if !query.Has("since") {
		return 0, true
	}
	since, err := strconv.ParseUint(query.Get("since"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.agent.invalidAgentStreamCursor"))
		return 0, false
	}
	return since, true
}

// agentPromptRequest keeps the user's words and the untrusted material apart
// on the wire. Message is what the person typed and is the only part that
// reaches the model as an instruction; every Snippets entry is an element
// descriptor captured from inside the artifact (selector, text, outerHTML), which
// the session hands to the model as a tool result (get_selection) rather than as
// prompt text. Page JS therefore composes no envelope at all (av-e0yj).
type agentPromptRequest struct {
	Message      string             `json:"message"`
	Images       []agentPromptImage `json:"images"`
	Snippets     []string           `json:"snippets"`
	ConnectionID string             `json:"connection_id"`
	// TimeZone is the browser's IANA zone at send time, which
	// get_current_time answers in (Exh-yv8y). Optional.
	TimeZone string `json:"time_zone"`
	// ExpectPrivateState is what the page's Private toggle showed, or was changing to,
	// when the person sent this (Exh-uf6a). It changes nothing: a prompt sent
	// under one privacy is refused if the conversation is held to the other,
	// so a change that failed, or one the page had not heard of, never
	// lets a turn start with access the person did not see. Optional.
	ExpectPrivateState *bool `json:"expect_private_state"`
}

type agentPromptImage struct {
	Data     string `json:"data"`
	MimeType string `json:"mime_type"`
}

func (ro *Router) agentPrompt(w http.ResponseWriter, r *http.Request) {
	s := ro.agentSession(w, r)
	if s == nil {
		return
	}
	idleOnly := r.URL.Query().Get("idle_only") == "1"
	if idleOnly {
		if _, ok := agentStreamCursor(w, r, s); !ok {
			return
		}
	}
	if agentPromptIsMultipart(r) {
		ro.agentPromptMultipart(w, r, s, idleOnly)
		return
	}
	submissionID := r.Header.Get(agentSubmissionIDHeader)
	if submissionID != "" {
		if !idleOnly {
			writeError(w, http.StatusBadRequest, "submission id requires idle_only=1")
			return
		}
		if r.URL.Query().Get("stream_id") == "" {
			writeError(w, http.StatusBadRequest, "submission id requires stream_id")
			return
		}
		if !agent.ValidSubmissionID(submissionID) {
			writeError(w, http.StatusBadRequest, agent.ErrInvalidSubmissionID.Error())
			return
		}
	}
	var req agentPromptRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	var fingerprint [32]byte
	if submissionID != "" {
		fingerprint = agentPromptFingerprint(idleOnly, req)
	}
	images, err := req.validate(requestLocale(r))
	if err != nil {
		if submissionID != "" {
			ro.writeSubmissionRefusal(w, r, s, submissionID, fingerprint, agent.SubmissionRefusal{Status: http.StatusBadRequest, Message: err.Error()})
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.ConnectionID != "" {
		// Access may have changed while the draft was open. Resolve the
		// attachment against the session's own artifact at send time.
		app, err := ro.promptConnection(r.Context(), ownerIDFromCtx(r.Context()), s.ArtifactID(), req.ConnectionID)
		if err != nil {
			serverError(w, r, "check message connection", err)
			return
		}
		if app == "" {
			message := messages.Text(requestLocale(r), "server.api.agentprompt.connectionUnavailable")
			if submissionID != "" {
				ro.writeSubmissionRefusal(w, r, s, submissionID, fingerprint, agent.SubmissionRefusal{Status: http.StatusBadRequest, Message: message})
				return
			}
			writeError(w, http.StatusBadRequest, message)
			return
		}
		req.Message = agent.WithConnectionNotice(req.Message, app)
	}
	descriptors := make([]string, 0, len(req.Snippets))
	for _, descriptor := range req.Snippets {
		if strings.TrimSpace(descriptor) == "" {
			continue
		}
		descriptors = append(descriptors, descriptor)
	}
	if submissionID != "" {
		heldTo := ro.modifyPromptHeldTo(r, s, req.ExpectPrivateState)
		result, err := s.PromptSubmission(r.Context(), submissionID, fingerprint, idleOnly, heldTo,
			req.Message, images, descriptors, req.TimeZone, ro.submissionPromptRefusal(r, s))
		ro.writePromptSubmissionOutcome(w, r, s, result, err)
		return
	}
	send := func() error {
		if idleOnly {
			return s.PromptIdle(r.Context(), req.Message, images, descriptors, req.TimeZone)
		}
		return s.Prompt(r.Context(), req.Message, images, descriptors, req.TimeZone)
	}
	// A prompt sent under one privacy is not started under the other. The
	// session checks as the prompt reaches the agent, so a change that lands
	// while it waits refuses it too.
	if req.ExpectPrivateState != nil {
		expected := *req.ExpectPrivateState
		send = func() error {
			return s.PromptHeldTo(r.Context(), expected, ro.artifactPrivacyDefault(r.Context(), s),
				idleOnly, req.Message, images, descriptors, req.TimeZone)
		}
	}
	if err := send(); err != nil {
		switch {
		case errors.Is(err, agent.ErrPrivacyUnknown):
			serverError(w, r, "read agent saved-data privacy", err)
			return
		case errors.Is(err, agent.ErrPrivacyChanged):
			private, revision, err := ro.sessionPrivacy(r.Context(), s)
			if err != nil {
				serverError(w, r, "read agent saved-data privacy", err)
				return
			}
			writePrivacyChanged(w, r, private, revision)
			return
		case errors.Is(err, agent.ErrQuestionPending):
			writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.agent.answerQuestions"))
			return
		case errors.Is(err, agent.ErrPermissionPending):
			writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.agent.reviewPermission"))
			return
		case errors.Is(err, agent.ErrThemePending):
			writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.agent.chooseTheme"))
			return
		case errors.Is(err, agent.ErrConnectorPending):
			writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.agent.reviewConnection"))
			return
		case errors.Is(err, agent.ErrAttachmentsChanged):
			writeModifyAttachmentChanged(w, r, s.AttachmentState())
			return
		case errors.Is(err, agent.ErrInteractionStopping), errors.Is(err, agent.ErrPromptWhileRunning):
			writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.agent.changeRunning"))
			return
		}
		// A spend cap saying no is a refusal with a message about a limit and
		// its reset (av-99f4), not a gateway failure: it answers 429 so the
		// chat treats it as a limit, and the message is the canned wording the
		// stopped-run notice uses.
		var refusal *agent.CapRefusal
		if errors.As(err, &refusal) {
			writeError(w, http.StatusTooManyRequests, refusal.Message())
			return
		}
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"accepted": true})
}

// writePrivacyChanged refuses a prompt sent under privacy the conversation is
// no longer held to, and says what it is held to (Exh-uf6a).
func writePrivacyChanged(w http.ResponseWriter, r *http.Request, private bool, revision uint64) {
	writeJSON(w, http.StatusConflict, map[string]any{
		"error": messages.Text(requestLocale(r), "server.api.agent.privacyChanged"),
		"code":  "privacy_changed", "private_state": private, "privacy_revision": revision,
	})
}

type agentPrivacyRequest struct {
	PrivateState *bool `json:"private_state"`
}

// agentPrivacy is the one way a conversation's private-data choice changes
// (Exh-uf6a). It applies at once, so turning it on mid-turn refuses the
// agent's very next read of saved data, and it answers with what the
// conversation is now held to, which every watching page also hears. A page
// names the process it is watching (stream_id): a continued conversation
// keeps its id, and a change meant for the process that ended must not land
// on the one that replaced it.
func (ro *Router) agentPrivacy(w http.ResponseWriter, r *http.Request) {
	s := ro.agentSession(w, r)
	if s == nil {
		return
	}
	if !privacyStreamNamed(w, r, s) {
		return
	}
	var req agentPrivacyRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.PrivateState == nil {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.agent.privateStateRequired"))
		return
	}
	revision, err := s.SetStatePrivate(r.Context(), *req.PrivateState)
	if errors.Is(err, agent.ErrSessionEnded) || errors.Is(err, agent.ErrNoPrivacyChoice) {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.agent.sessionNotFoundMayHaveBeen"))
		return
	}
	if err != nil {
		serverError(w, r, "change agent saved-data privacy", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"private_state": *req.PrivateState, "privacy_revision": revision})
}

// agentPrivacyReport answers what the conversation is held to now (Exh-uf6a),
// so a page whose change got no answer can learn whether it landed.
func (ro *Router) agentPrivacyReport(w http.ResponseWriter, r *http.Request) {
	s := ro.agentSession(w, r)
	if s == nil || !privacyStreamNamed(w, r, s) {
		return
	}
	private, revision, err := ro.sessionPrivacy(r.Context(), s)
	if err != nil {
		serverError(w, r, "read agent saved-data privacy", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"private_state": private, "privacy_revision": revision})
}

// privacyStreamNamed requires the privacy routes to name the live process as
// well as the conversation: a continued conversation keeps its id, and a
// change or report meant for the process that ended must not cross to the
// one that replaced it. It writes the refusal when they do not.
func privacyStreamNamed(w http.ResponseWriter, r *http.Request, s *agent.Session) bool {
	if r.URL.Query().Get("stream_id") == "" {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.agent.privacyStreamRequired"))
		return false
	}
	_, ok := agentStreamCursor(w, r, s)
	return ok
}

func (ro *Router) agentAbort(w http.ResponseWriter, r *http.Request) {
	s := ro.agentSession(w, r)
	if s == nil {
		return
	}
	if submissionID := r.URL.Query().Get("submission_id"); submissionID != "" {
		if r.URL.Query().Get("stream_id") == "" {
			writeError(w, http.StatusBadRequest, "submission id requires stream_id")
			return
		}
		if !agent.ValidSubmissionID(submissionID) {
			writeError(w, http.StatusBadRequest, agent.ErrInvalidSubmissionID.Error())
			return
		}
		if _, ok := agentStreamCursor(w, r, s); !ok {
			return
		}
		if err := s.AbortSubmission(r.Context(), submissionID); err != nil {
			if errors.Is(err, agent.ErrSubmissionCapacity) {
				writeError(w, http.StatusServiceUnavailable, err.Error())
				return
			}
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := s.Abort(r.Context()); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// closeAgentSession ends a session early, for example when changing the
// chat's API key or discarding an unused preparation.
//
// It resolves through agentSession like every other session route rather than
// calling Close on the raw route param, which is what it used to do: a DELETE
// is the one verb where an unscoped id costs a subprocess rather than a read.
// The alternative shape — answer 204 unconditionally and close only what the
// caller owns — is equally silent about whose session exists, but it would give
// this route a refusal rule of its own; one rule for all four is worth more than
// an idempotent DELETE to a caller (the Modify session's release on page exit) that discards
// the status either way.
func (ro *Router) closeAgentSession(w http.ResponseWriter, r *http.Request) {
	s := ro.agentSession(w, r)
	if s == nil {
		return
	}
	if _, ok := agentStreamCursor(w, r, s); !ok {
		return
	}
	ro.cfg.Agent.CloseProcess(s)
	// Tickets must not outlive the stream they name.
	ro.sseTickets.Forget(s.ID)
	w.WriteHeader(http.StatusNoContent)
}

// agentSession resolves the {sessionID} route param to a live session *of this
// request's owner*, writing the error response itself when it can't. Every
// route that reaches a session by id goes through here, which is the whole
// design: the registry is in memory, so nothing below this line filters by
// owner on the caller's behalf the way the Store's SQL does (av-ep8k).
//
// A session belonging to somebody else answers exactly as an id that was never
// issued — 404, never 403 — the same refusal the store contract (architecture
// §3.3) and adminOnly (admin.go) make, and for the same reason: a permission
// error would confirm the id is live, turning this route into a membership
// oracle over session ids.
//
// The owner comes from ownerIDFromCtx, so the credential asymmetry is already
// resolved upstream and identical to every other API route: a session cookie
// names its user, the static token and a login-free instance fall through
// ownerMiddleware to owner 1 — which is the owner a single-user instance's
// sessions are created under, so nothing changes there — and an unattributed
// request resolves to noOwner, which matches no session at all.
func (ro *Router) agentSession(w http.ResponseWriter, r *http.Request) *agent.Session {
	if ro.cfg.Agent == nil {
		writeError(w, http.StatusServiceUnavailable, messages.Text(requestLocale(r), "server.api.agent.agentSupportNotEnabled"))
		return nil
	}
	s := ro.cfg.Agent.Get(ownerIDFromCtx(r.Context()), chi.URLParam(r, "sessionID"))
	if s == nil {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.agent.sessionNotFoundMayHaveBeen"))
		return nil
	}
	// The native app's process follows the artifact's setting and has no toggle
	// (Exh-uf6a), so a browser does not drive it, as the app does not drive a
	// browser's (mobileSession).
	if s.OnAnyDevice() && principalFromCtx(r.Context()).Mobile == nil {
		writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.api.agent.activeElsewhere"))
		return nil
	}
	return s
}

// authorizeEventStream authenticates the SSE route and resolves the same
// Principal authMiddleware would, because this route cannot run it:
// EventSource sets no headers, so it is registered outside the group that runs
// authMiddleware and ownerMiddleware and has to resolve their answer itself.
// agentEvents stores the result on the context the same way ownerMiddleware
// would, so agentSession's owner check is one implementation for all four
// session routes rather than two that must be kept in step.
//
// Two credentials, and which one a browser holds depends on the instance
// (av-5imk):
//
//   - A **session cookie**, which the browser attaches to a same-origin
//     EventSource on its own. This is what a page on an instance with an
//     identity provider authenticates with — such a page is handed no bearer
//     token at all, precisely so logout can revoke its access. It names its
//     user, exactly as it does in authMiddleware.
//   - An **SSE ticket**, on a single-user instance whose page has no other
//     credential (av-rgp1). Such a page holds the static token, and the token
//     used to travel here as `?token=` because a query string was the only
//     place EventSource left for it — which put the instance's single,
//     never-rotated master credential into this service's own debug request
//     log, the operator's proxy access log, and browser history, three places
//     an Authorization header never reaches. The ticket is what goes in the
//     URL instead: minted by an ordinary header-authenticated request, bound
//     to one session, single-use, and dead in seconds, so a copy recovered
//     from a log line buys at most a brief replay of one session's event
//     stream rather than the library. See ssetickets.go.
//
// With no token configured app auth is off entirely, matching authMiddleware —
// and such an instance still resolves defaultOwnerID rather than "anyone",
// because auth being off is not the same statement as ownership being off. It
// is also why the ticket check sits below that branch rather than above it: an
// unauthenticated instance mints no tickets, and requiring one there would
// break the deployment shape authMiddleware deliberately waves through.
func (ro *Router) authorizeEventStream(r *http.Request) (Principal, bool) {
	if ownerID, ok := ro.sessionUser(r); ok {
		return Principal{OwnerID: ownerID, Kind: PrincipalSession}, true
	}
	if ro.cfg.AuthToken == "" && !ro.loginEnabled() {
		return Principal{OwnerID: defaultOwnerID, Kind: PrincipalNone}, true
	}
	// The ticket names the owner it was minted for, so redeeming it resolves
	// the same Principal the minting request carried. Kind is the service
	// token's: this branch is reached only on an instance with no login,
	// whose page authenticates with that token and whose ticket therefore
	// stands in for it.
	ownerID, ok := ro.sseTickets.Redeem(chi.URLParam(r, "sessionID"), r.URL.Query().Get("ticket"))
	if !ok {
		return Principal{}, false
	}
	return Principal{OwnerID: ownerID, Kind: PrincipalServiceToken}, true
}

// agentEvents streams a session's Pi events to the browser as SSE. It sits
// outside the auth-header middleware because EventSource cannot set headers.
func (ro *Router) agentEvents(w http.ResponseWriter, r *http.Request) {
	p, ok := ro.authorizeEventStream(r)
	if !ok {
		http.Error(w, messages.Text(requestLocale(r), "server.api.status.unauthorized"), http.StatusUnauthorized)
		return
	}
	// Stand in for ownerMiddleware, which this route does not run. Everything
	// downstream — agentSession here, and any later handler that reads the
	// owner — then sees the same Principal an API-group request would carry.
	r = r.WithContext(withPrincipal(r.Context(), p))
	s := ro.agentSession(w, r)
	if s == nil {
		return
	}
	since, ok := agentStreamCursor(w, r, s)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, messages.Text(requestLocale(r), "server.api.agent.streamingUnsupported"))
		return
	}

	query := r.URL.Query()
	// attach=1 marks a page that installed the prefix its ticket carried and
	// has not seen an event yet; only such a page may have those rows replaced.
	// The process must be the one the prefix belongs to.
	attached := query.Get("attach") == "1" && query.Get("stream_id") == s.StreamID
	events, unsubscribe, oldest, prefix := s.SubscribeFrom(since, attached)
	defer unsubscribe()
	// The prefix a ticket carried can go stale between the two requests: a turn
	// may settle, and retention pass the ticket's cursor, before this stream
	// opens. Render the authoritative rows now, while they are still paired with
	// the replay, and resume after the settlement rather than the ticket.
	var attachment []byte
	if prefix.Since != 0 {
		messagesForPrefix, err := ro.overlayTranscriptAttachments(r.Context(), s.OwnerID, s.ArtifactID(), s.ID, prefix.Messages)
		if err != nil {
			serverError(w, r, "overlay agent attachment history", err)
			return
		}
		rows, err := renderPage(requestLocale(r), "agentTranscriptRows", messagesForPrefix)
		if err != nil {
			serverError(w, r, "render agent attachment", err)
			return
		}
		if attachment, err = json.Marshal(rows); err != nil {
			serverError(w, r, "encode agent attachment", err)
			return
		}
		since = prefix.Since
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	if oldest == 0 {
		return
	}
	if attachment != nil {
		fmt.Fprintf(w, "event: jigsmith_attachment\nid: %d\ndata: %s\n\n", since, attachment)
		flusher.Flush()
	}
	// Every stream opens with what the conversation is held to (Exh-uf6a):
	// whatever this page missed — a gap, a replaced prefix, a change made
	// before it subscribed — the toggle starts from the truth. Read after
	// subscribing, so a later change arrives as an event with a higher
	// revision. It carries no id: it is ordered by its revision, not the cursor.
	if private, revision, err := ro.sessionPrivacy(r.Context(), s); err == nil {
		fmt.Fprintf(w, "data: %s\n\n", agent.PrivacyEvent(private, revision))
		flusher.Flush()
	} else {
		slog.Warn("read agent saved-data privacy for a stream", slog.String("session_id", s.ID), slog.String("err", err.Error()))
	}
	streamAgentEvents(w, r, flusher, events, oldest, since)
}

func streamAgentEvents(w http.ResponseWriter, r *http.Request, flusher http.Flusher, events <-chan agent.StreamEvent, oldest, since uint64) {
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	// Replay up to the cursor only into the Markdown accumulator. A reconnect
	// may have acknowledged deltas that were waiting for a coalesced snapshot.
	markdown := agentMarkdownStream{incomplete: oldest > 1}
	next := oldest
	if since < oldest-1 {
		fmt.Fprintf(w, "id: %d\ndata: %s\n\n", oldest-1, `{"type":"jigsmith_stream_gap"}`)
		flusher.Flush()
	}
	markdownTicker := time.NewTicker(agentMarkdownInterval)
	defer markdownTicker.Stop()

	for {
		select {
		case ev, open := <-events:
			if !open || ev.Sequence != next {
				// The subscriber fell behind. Retry from the browser's cursor;
				// the current backlog may still cover the skipped records.
				return
			}
			next++
			if ev.Sequence <= since {
				markdown.processEvent(ev.Data, false)
				if ev.Sequence == since {
					if snapshot := markdown.flush(); snapshot != nil {
						fmt.Fprintf(w, "data: %s\n\n", snapshot)
						flusher.Flush()
					}
				}
				continue
			}
			fmt.Fprintf(w, "id: %d\ndata: %s\n\n", ev.Sequence, markdown.renderEvent(ev.Data))
			flusher.Flush()
		case <-markdownTicker.C:
			if next <= since {
				continue
			}
			if ev := markdown.flush(); ev != nil {
				fmt.Fprintf(w, "data: %s\n\n", ev)
				flusher.Flush()
			}
		case <-heartbeat.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}
