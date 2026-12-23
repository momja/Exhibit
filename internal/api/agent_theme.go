package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// agentThemeAction applies the person's theme choice to their library default.
// The browser supplies only the chosen look and the reviewed revision; the
// settings theme list itself stays server-rendered.
func (ro *Router) agentThemeAction(w http.ResponseWriter, r *http.Request, s *agent.Session, interaction agent.Interaction) {
	if !ro.libraryLookChangeAllowed(w, r) {
		return
	}
	var req struct {
		Revision uint64 `json:"revision"`
		Action   string `json:"action"`
		Look     string `json:"look"`
	}
	if !decodeStrictJSON(w, r, &req) {
		return
	}
	invalid := func() {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.agentquestions.interactionInvalid"))
	}
	switch req.Action {
	case "choose":
		if !store.ValidLook(req.Look) || req.Look == "" {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.artifacts.lookUnsupported"))
			return
		}
		err := s.ResolveInteraction(r.Context(), interaction.ID, req.Revision, agent.InteractionTheme,
			func(context.Context, agent.Interaction) (agent.InteractionCompletion, error) {
				// The session commits the library look and history record in one
				// store transaction before marking the decision committed.
				return agent.ThemeCompletion(req.Look, ro.saveThemeChoice)
			})
		if writeInteractionResult(w, r, err) {
			return
		}
		if errors.Is(err, store.ErrInvalidLook) {
			writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.artifacts.lookUnsupported"))
			return
		}
		serverError(w, r, "choose theme", err)
	case "cancel":
		if req.Look != "" {
			invalid()
			return
		}
		err := s.ResolveInteraction(r.Context(), interaction.ID, req.Revision, agent.InteractionTheme,
			func(context.Context, agent.Interaction) (agent.InteractionCompletion, error) {
				return agent.ThemeCancelledCompletion(), nil
			})
		if !writeInteractionResult(w, r, err) {
			serverError(w, r, "cancel theme", err)
		}
	case "reconcile":
		if req.Look != "" {
			invalid()
			return
		}
		// Let RedeliverInteraction distinguish a duplicate from a stale or
		// closed waiter, so another tab's completion answers 409 rather than
		// leaving this tab's obsolete Continue control enabled.
		err := s.RedeliverInteraction(r.Context(), interaction.ID, req.Revision, agent.InteractionTheme,
			func(_ context.Context, current agent.Interaction) (agent.InteractionCompletion, error) {
				if current.Theme == nil {
					return agent.InteractionCompletion{}, agent.ErrInvalidInteractionAction
				}
				return agent.ThemeCompletion(current.Theme.Look, ro.saveThemeChoice)
			})
		if !writeInteractionResult(w, r, err) {
			serverError(w, r, "redeliver theme", err)
		}
	default:
		invalid()
	}
}
