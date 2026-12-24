package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/portableui"
)

func (ro *Router) generateWidget(w http.ResponseWriter, r *http.Request) {
	ro.startArtifactAgent(w, r, generateWidgetAction)
}

func (ro *Router) generateHomeWidget(w http.ResponseWriter, r *http.Request) {
	ro.startArtifactAgent(w, r, generateHomeWidgetAction)
}

func (ro *Router) updateArtifactThemes(w http.ResponseWriter, r *http.Request) {
	ro.startArtifactAgent(w, r, updateThemesAction)
}

type artifactAgentAction int

const (
	generateWidgetAction artifactAgentAction = iota
	generateHomeWidgetAction
	updateThemesAction
)

func (ro *Router) startArtifactAgent(w http.ResponseWriter, r *http.Request, action artifactAgentAction) {
	id := urlParamID(r, "artifactID")
	a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerIDFromCtx(r.Context()), id)
	if err != nil {
		serverError(w, r, "artifact agent lookup", err)
		return
	}
	if a == nil {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.artifactNotFound"))
		return
	}

	if action == updateThemesAction {
		body, err := ro.readBlobString(r.Context(), a.SourceBlobID)
		if err != nil {
			serverError(w, r, "read source for theme update", err)
			return
		}
		if portableui.SupportsThemes(body) {
			writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.api.artifactAgent.alreadyThemed"))
			return
		}
	}
	opts, ok := ro.agentSessionOpts(w, r)
	if !ok {
		return // agentSessionOpts wrote the reason (no pi binary, no key, …)
	}
	opts.ArtifactID = id
	var prompt string
	switch action {
	case generateWidgetAction:
		opts.WidgetOnly = true
		prompt = agent.GenerateWidgetPrompt
	case generateHomeWidgetAction:
		opts.HomeOnly = true
		prompt = agent.GenerateHomePrompt
	case updateThemesAction:
		opts.ThemeUpdate = true
		prompt = agent.UpdateThemesPrompt
	}

	s, err := ro.cfg.Agent.Create(r.Context(), opts)
	if errors.Is(err, agent.ErrThemeUpdateRunning) {
		writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.api.artifactAgent.themeUpdateRunning"))
		return
	}
	if err != nil {
		writeAgentCreateError(w, r, "create artifact agent session", err)
		return
	}
	promptCtx := r.Context()
	if action == updateThemesAction {
		// Other pages can already see this job and say that leaving is safe, so
		// the page that started it must not cancel it by leaving. Prompt has
		// its own time limit.
		promptCtx = context.WithoutCancel(promptCtx)
	}
	if err := s.Prompt(promptCtx, prompt, nil, nil, ""); err != nil {
		// The session is useless without its prompt; don't leave the
		// subprocess running until the idle reaper notices.
		ro.cfg.Agent.Close(s.OwnerID, s.ID)
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}

	// The caller watches this session's SSE stream, which authenticates with
	// a ticket rather than the service token (av-rgp1), so mint the first
	// one here — the button is one action, not two round trips.
	ticket, err := ro.sseTickets.Issue(s.ID, opts.OwnerID)
	if err != nil {
		// The caller never learns this session's id, so leaving it running
		// would strand a subprocess only the idle reaper could ever reclaim.
		ro.cfg.Agent.Close(s.OwnerID, s.ID)
		serverError(w, r, "issue sse ticket", err)
		return
	}

	slog.InfoContext(r.Context(), "artifact settings agent started",
		slog.String("artifact_id", id), slog.String("session_id", s.ID))
	writeJSON(w, http.StatusAccepted, map[string]any{"session_id": s.ID, "stream_id": s.StreamID, "sse_ticket": ticket})
}

// themeUpdateJob names the running theme update a settings page can follow.
type themeUpdateJob struct {
	SessionID, StreamID string
	ElapsedMS           int64
}

func (ro *Router) runningThemeUpdate(ownerID int64, artifactID string) *themeUpdateJob {
	if ro.cfg.Agent == nil {
		return nil
	}
	s := ro.cfg.Agent.RunningThemeUpdate(ownerID, artifactID)
	if s == nil {
		return nil
	}
	return &themeUpdateJob{SessionID: s.ID, StreamID: s.StreamID, ElapsedMS: time.Since(s.StartedAt).Milliseconds()}
}

// All background actions use the same agent configuration and availability hint.
func (ro *Router) artifactAgentAvailability(r *http.Request) (bool, string) {
	if ro.cfg.Agent == nil {
		return false, messages.Text(requestLocale(r), "server.api.artifactAgent.agentUnavailable")
	}
	// Platform mode supplies the credential, so there is no key to be missing
	// — and, more to the point, no way to add one: the reason below would
	// point at a screen this instance does not render (av-siqf).
	if ro.platformMode() {
		return true, ""
	}
	k, err := ro.cfg.Store.GetAgentKey(r.Context(), ownerIDFromCtx(r.Context()))
	if err != nil || k == nil {
		return false, messages.Text(requestLocale(r), "server.api.artifactAgent.addAgentKey")
	}
	return true, ""
}
