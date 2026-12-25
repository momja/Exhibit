package api

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/momja/Jigsmith/internal/agent"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

func (ro *Router) agentProposeAPIConnector(w http.ResponseWriter, r *http.Request) {
	if ro.connectionRequestStore(w, r) == nil {
		return
	}
	var spec connectors.APIProposalSpec
	if !decodeStrictJSON(w, r, &spec) {
		return
	}
	// A site the operator keeps off the relay could be linked and never used.
	// Refuse before there is a card to approve.
	if valid, err := connectors.ValidateAPIProposal(spec); err == nil && ro.relaySiteUnavailable(valid.Origin) {
		writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.apiconnectorproposals.siteUnavailable"))
		return
	}
	proposal, err := ro.cfg.Connections.ProposeAPI(r.Context(), ownerIDFromCtx(r.Context()), urlParamID(r, "artifactID"), spec)
	if err != nil {
		connectionError(w, err)
		return
	}
	// The account can be unlinked while the answer is being put together.
	if proposal.State == "approved" && !proposal.Linked {
		proposal.State = "disconnected"
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusAccepted, map[string]any{"proposal": proposal})
}

// Private action input stays in the HTTP/domain adapter. It is never a shared
// interaction response or a model-facing result.
func (ro *Router) agentAPIConnectorAction(w http.ResponseWriter, r *http.Request, s *agent.Session, interaction agent.Interaction) {
	// Approval grants an account, so it is held to the same guard as the
	// ordinary grant route.
	if !ro.relayHumanRequest(w, r) || ro.connectionRequestStore(w, r) == nil {
		return
	}
	var req struct {
		Revision      uint64 `json:"revision"`
		Action        string `json:"action"`
		Secret        string `json:"secret"`
		TrustedOrigin string `json:"trusted_origin"`
		Review        string `json:"review"`
	}
	if !decodeStrictJSON(w, r, &req) {
		return
	}
	if (req.Action != "approve" && req.Action != "deny" && req.Action != "reconcile") || (req.Action != "approve" && (req.Secret != "" || req.TrustedOrigin != "" || req.Review != "")) {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.apiconnectorproposals.chooseApproveConnectionDeclinePrivateCard"))
		return
	}
	defer func() { req.Secret = "" }()
	var err error
	if req.Action == "reconcile" {
		resolve := s.ResolveInteraction
		if interaction.DeliveryPending {
			resolve = s.RedeliverInteraction
		}
		err = resolve(r.Context(), interaction.ID, req.Revision, agent.InteractionAPIConnector,
			func(ctx context.Context, current agent.Interaction) (agent.InteractionCompletion, error) {
				result, err := ro.cfg.Connections.GetAPIProposal(ctx, s.OwnerID, s.ArtifactID(), current.ProposalID)
				if err != nil {
					return agent.InteractionCompletion{}, err
				}
				settleProposal(current, result)
				return proposalOutcome(result)
			})
	} else {
		allowance, allowanceErr := ro.resolveAllowance(r.Context(), s.OwnerID)
		if allowanceErr != nil {
			writeError(w, http.StatusServiceUnavailable, messages.Text(requestLocale(r), "server.api.status.connectionAllowanceUnresolved"))
			return
		}
		err = s.ResolveInteraction(r.Context(), interaction.ID, req.Revision, agent.InteractionAPIConnector,
			func(ctx context.Context, current agent.Interaction) (agent.InteractionCompletion, error) {
				result, err := ro.cfg.Connections.ResolveAPIProposal(ctx, s.OwnerID, s.ArtifactID(), current.ProposalID, req.Action == "approve", req.TrustedOrigin, req.Secret, req.Review, allowance.Connections)
				if err != nil {
					return agent.InteractionCompletion{}, err
				}
				if req.Action == "approve" && result.Linked {
					logOriginDecision(r, s.ArtifactID(), result.Spec.Origin, store.DecisionAllow, "connection-consent")
				}
				return proposalOutcome(result)
			})
	}
	req.Secret = ""
	if writeInteractionResult(w, r, err) {
		return
	}
	var mismatch *connectors.CredentialOriginError
	if errors.As(err, &mismatch) {
		writeError(w, http.StatusBadRequest, credentialMismatchMessage(requestLocale(r), mismatch))
		return
	}
	if errors.Is(err, store.ErrProposalChanged) {
		writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.api.apiconnectorproposals.savedAccountsChanged"))
		return
	}
	if errors.Is(err, store.ErrProposalBlocked) {
		writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.api.apiconnectorproposals.siteBlocked"))
		return
	}
	connectionError(w, err)
}

// An approval unlinked since it was made gives the agent nothing to use.
func proposalOutcome(p *connectors.APIProposal) (agent.InteractionCompletion, error) {
	if p.State == "approved" && !p.Linked {
		return agent.APIConnectorCompletion("disconnected")
	}
	return agent.APIConnectorCompletion(p.State)
}

// settleProposal keeps a decided card decided. The durable proposal can move on
// afterwards, reopened by an unlink or linked from Connections, but neither
// changes what an earlier interaction decided.
func settleProposal(interaction agent.Interaction, p *connectors.APIProposal) {
	switch {
	case interaction.Decision == agent.InteractionCancelled:
		p.State = "denied"
	case interaction.Decision == agent.InteractionCompleted && (p.State == "pending" || p.State == "denied"):
		p.State = "approved"
	}
}

// proposalCard adds what the person must see before connecting: the artifact,
// a saved account that needs no key, and anything that stands in the way.
func (ro *Router) proposalCard(ctx context.Context, ownerID int64, data *agentInteractionData) error {
	artifact, err := ro.cfg.Store.GetArtifact(ctx, ownerID, data.Proposal.ArtifactID)
	if err != nil {
		return err
	}
	if artifact == nil {
		return store.ErrNotFound
	}
	data.Artifact = artifact
	decisions, err := ro.cfg.Store.ListOriginDecisions(ctx, ownerID, artifact.ID)
	if err != nil {
		return err
	}
	for _, d := range decisions {
		if d.Origin == data.Proposal.Spec.Origin && d.Decision == store.DecisionBlock {
			data.Blocked = true
		}
	}
	accounts, err := ro.cfg.Connections.List(ctx, ownerID)
	if err != nil {
		return err
	}
	for _, account := range accounts {
		if account.ID == data.Proposal.ConnectionID {
			data.SavedAccount, data.SavedAuth = account.Name, account.Provider
		}
	}
	grants, err := ro.cfg.Connections.Grants(ctx, ownerID, artifact.ID)
	if err != nil {
		return err
	}
	for _, grant := range grants {
		if grant.Connection.ID != data.Proposal.ConnectionID && slices.Contains(grant.Connection.Origins, data.Proposal.Spec.Origin) {
			data.Conflict = grant.Connection.Name
		}
	}
	return nil
}
