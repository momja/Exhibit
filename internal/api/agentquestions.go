package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

type agentInteractionData struct {
	agent.Interaction
	SessionID    string
	Proposal     *connectors.APIProposal
	Card         *permissionCard
	CurrentTheme string
	// Set with Proposal, for the card that asks the person to connect it.
	Artifact                          *store.Artifact
	SavedAccount, SavedAuth, Conflict string
	Blocked                           bool
}

// Both routes use the owner-scoped session lookup. In particular, the
// extension's artifact credential cannot answer on the person's behalf.
func (ro *Router) agentInteraction(w http.ResponseWriter, r *http.Request) {
	s := ro.agentSession(w, r)
	if s == nil {
		return
	}
	interaction, ok := s.Interaction(chi.URLParam(r, "requestID"))
	if !ok {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.agentquestions.interactionNotFound"))
		return
	}
	data := agentInteractionData{Interaction: interaction, SessionID: s.ID}
	if interaction.Kind == agent.InteractionPermission {
		if !ro.permissionOwner(w, r) {
			return
		}
		card, err := ro.permissionCard(r.Context(), s, interaction)
		if err != nil {
			writeArtifactError(w, r, "read permission request", err)
			return
		}
		data.Card = card
	}
	if interaction.Kind == agent.InteractionAPIConnector {
		if ro.connectionRequestStore(w, r) == nil {
			return
		}
		proposal, err := ro.cfg.Connections.GetAPIProposal(r.Context(), s.OwnerID, s.ArtifactID(), interaction.ProposalID)
		if err != nil {
			connectionError(w, err)
			return
		}
		settleProposal(interaction, proposal)
		data.Proposal = proposal
		if err := ro.proposalCard(r.Context(), s.OwnerID, &data); err != nil {
			connectionError(w, err)
			return
		}
	}
	if interaction.Kind == agent.InteractionTheme {
		look, err := ro.cfg.Store.GetLibraryLook(r.Context(), store.OwnerID(s.OwnerID))
		if err != nil {
			fragmentServerError(w, r, "get library look", err)
			return
		}
		data.CurrentTheme = store.ResolveLook("", look)
	}
	fragment, err := renderPage(requestLocale(r), "agentInteraction", data)
	if err != nil {
		fragmentServerError(w, r, "agent interaction render", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, fragment)
}

func (ro *Router) agentAnswerQuestions(w http.ResponseWriter, r *http.Request) {
	s := ro.agentSession(w, r)
	if s == nil {
		return
	}
	var req struct {
		agent.QuestionResponse
		Images []agentPromptImage `json:"images"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	images, err := promptImages(requestLocale(r), req.Images)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.QuestionResponse.Images = images
	if err := s.AnswerQuestions(chi.URLParam(r, "requestID"), req.QuestionResponse); err != nil {
		switch {
		case errors.Is(err, agent.ErrQuestionExpired):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, agent.ErrInvalidAnswer):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeError(w, http.StatusBadGateway, messages.Text(requestLocale(r), "server.api.agentquestions.couldNotSendAnswersPleaseTry"))
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Generic routes share authentication, transport and error behavior. Each kind
// still validates its own actions; a generic endpoint grants no new authority.
func (ro *Router) agentQuestions(w http.ResponseWriter, r *http.Request) {
	ro.agentInteraction(w, r)
}

func (ro *Router) agentInteractionAction(w http.ResponseWriter, r *http.Request) {
	s := ro.agentSession(w, r)
	if s == nil {
		return
	}
	interaction, ok := s.Interaction(chi.URLParam(r, "requestID"))
	if !ok {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.agentquestions.interactionNotFound"))
		return
	}
	switch interaction.Kind {
	case agent.InteractionQuestions:
		ro.agentQuestionInteractionAction(w, r, s, interaction)
	case agent.InteractionAPIConnector:
		ro.agentAPIConnectorAction(w, r, s, interaction)
	case agent.InteractionPermission:
		ro.agentPermissionAction(w, r, s, interaction)
	case agent.InteractionTheme:
		ro.agentThemeAction(w, r, s, interaction)
	default:
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.agentquestions.unsupportedInteractionAction"))
	}
}

func (ro *Router) agentQuestionInteractionAction(w http.ResponseWriter, r *http.Request, s *agent.Session, interaction agent.Interaction) {
	var req struct {
		Revision uint64 `json:"revision"`
		Action   string `json:"action"`
		agent.QuestionResponse
		Images []agentPromptImage `json:"images"`
	}
	if !decodeStrictJSON(w, r, &req) {
		return
	}
	images, err := promptImages(requestLocale(r), req.Images)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.QuestionResponse.Images = images
	err = s.RespondQuestions(r.Context(), interaction.ID, agent.QuestionAction{Revision: req.Revision, Action: req.Action, Response: req.QuestionResponse})
	if writeInteractionResult(w, r, err) {
		return
	}
	writeError(w, http.StatusBadGateway, messages.Text(requestLocale(r), "server.api.agentquestions.couldNotSendResponsePleaseTry"))
}

// Only lifecycle errors retire a browser form. Domain conflicts remain
// correctable, even when their HTTP status is also 409.
func writeInteractionResult(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	status, code, message := http.StatusConflict, "", ""
	switch {
	case errors.Is(err, agent.ErrInteractionBusy):
		code, message = "interaction_busy", messages.Text(requestLocale(r), "server.api.agentquestions.interactionBusy")
	case errors.Is(err, agent.ErrInteractionStale):
		code, message = "interaction_stale", messages.Text(requestLocale(r), "server.api.agentquestions.interactionStale")
	case errors.Is(err, agent.ErrInteractionClosed):
		code, message = "interaction_closed", messages.Text(requestLocale(r), "server.api.agentquestions.interactionClosed")
	case errors.Is(err, agent.ErrInteractionStopping):
		code, message = "interaction_stopping", messages.Text(requestLocale(r), "server.api.agentquestions.interactionStopping")
	case errors.Is(err, agent.ErrInteractionDeliveryPending):
		status, code, message = http.StatusBadGateway, "interaction_delivery_pending", messages.Text(requestLocale(r), "server.api.agentquestions.interactionDeliveryPending")
	case errors.Is(err, agent.ErrInvalidInteractionAction), errors.Is(err, agent.ErrInvalidAnswer):
		status, code, message = http.StatusBadRequest, "invalid_interaction_action", messages.Text(requestLocale(r), "server.api.agentquestions.interactionInvalid")
	default:
		return false
	}
	writeJSON(w, status, map[string]string{"code": code, "error": message})
	return true
}
