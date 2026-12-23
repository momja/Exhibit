package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	jsonv2 "github.com/go-json-experiment/json"
	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/mcpapi"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// The owner sees the same permissions and billing terms as Review access.
// Only a server-defined decision can carry a review revision.
// There are no account IDs, URLs or descriptions in the action payload.
type permissionCard struct {
	accessRequest
	Review, ReviewURL                   string
	NamedShares, PublicLink, SharedData bool
	AnySite                             bool
	// Site approval is shared. Consent to use the server is per viewer.
	SiteSupportsRelay, OwnerAllowsRelay bool
	Version                             int
	storeRevision                       string
}

// Give narrow cards safe line breaks after the scheme and between host labels.
// The visible text (including a non-default port) remains the exact origin.
func (c *permissionCard) OriginParts() []string {
	scheme, host, ok := strings.Cut(c.Origin, "://")
	if !ok {
		return []string{c.Origin}
	}
	return append([]string{scheme + "://"}, strings.SplitAfter(host, ".")...)
}

func (ro *Router) permissionOwner(w http.ResponseWriter, r *http.Request) bool {
	if !ro.mayManageAgentGrants(r) || !ro.fromAppPage(r) {
		writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.navigation.reopenAsViewer"))
		return false
	}
	return true
}

func (ro *Router) permissionCard(ctx context.Context, s *agent.Session, interaction agent.Interaction) (*permissionCard, error) {
	req := interaction.Permission
	card := &permissionCard{accessRequest: accessRequest{
		AccessItem: mcpapi.AccessItem{Kind: req.Kind, Origin: req.Origin}, Reason: req.Reason,
	}, Version: req.Version}
	if !interaction.Pending() || interaction.DeliveryPending {
		return card, nil
	}
	reviewKind := req.Kind
	if req.ReviewOnly {
		reviewKind = "" // Navigation has no decision to sign or commit.
	}
	var v *permissionAssessment
	var err error
	if req.ReviewOnly && req.Kind == "actions" {
		v, err = ro.permissionInventory(ctx, s, "")
	} else {
		v, err = ro.assessPermissions(ctx, s, req.Origin, reviewKind)
	}
	if err != nil {
		return nil, err
	}
	if v.SourceRevision != req.SourceRevision || v.Version != req.Version {
		card.Status = "changed"
		return card, nil
	}
	// Only named viewers can opt in to AI. A public link shows the owner's
	// saved results even when named viewers keep their data separate.
	card.NamedShares, card.PublicLink, card.SharedData = v.NamedShares, v.PublicLink, v.SharedData
	card.AnySite = v.NetworkUnrestricted
	card.SiteSupportsRelay = req.Kind == "site" && ro.supportsRelaySite(req.Origin, v.permissionReport)
	card.OwnerAllowsRelay = card.SiteSupportsRelay && v.state.RelayAllowed
	card.Payer, card.NoKey = v.ai.Payer, v.ai.Reason == "no_key"
	card.Status = v.Permissions[req.Kind].Status
	if slices.Contains(v.Reviews, req.Kind) {
		card.Status = "review"
	}
	switch card.Status {
	case "ask":
		if req.ReviewOnly {
			card.Status = "changed"
			return card, nil
		}
		// A stale tab, a restarted conversation, a change of privacy or a
		// different payer must never silently approve a changed disclosure.
		card.storeRevision = v.state.Revision
		body, _ := json.Marshal([]any{s.StreamID, interaction.ID, req, card.storeRevision,
			card.Payer, v.PrivateState, v.privacyRevision, v.AIAvailable, v.AIPending, v.RelayEnabled, card.SiteSupportsRelay})
		sum := sha256.Sum256(body)
		card.Review = base64.RawURLEncoding.EncodeToString(sum[:])
	case "review":
		// These links open existing owner components. Continuing afterwards
		// delivers only "reviewed", even when nothing there was changed.
		id := s.ArtifactID()
		switch req.Kind {
		case "sharing": // Share is a dialog in this page.
		case "actions":
			card.ReviewURL = "/artifacts/" + url.PathEscape(id) + "/edit#actions-panel"
		case "connections":
			card.ReviewURL = "/connections?artifact=" + url.QueryEscape(id)
		case "schedules":
			card.ReviewURL = "/connections?advanced=1&artifact=" + url.QueryEscape(id) + "#schedule-url"
		case "site", "ai", "relay":
			card.ReviewURL = "/artifacts/" + url.PathEscape(id) + "?review_access=" + url.QueryEscape(v.state.SetupID)
		}
	case "":
		card.Status = "unavailable"
	}
	return card, nil
}

// The URL and the live interaction select the artifact and proposed target.
// A client can only allow that exact suggestion, decline, or finish a handoff.
// The generic adapter orders one decision against Stop and other tabs.
func (ro *Router) agentPermissionAction(w http.ResponseWriter, r *http.Request, s *agent.Session, interaction agent.Interaction) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !ro.permissionOwner(w, r) {
		return
	}
	var in struct {
		Revision uint64 `json:"revision"`
		Action   string `json:"action"`
		Channel  string `json:"channel"`
		Review   string `json:"review"`
	}
	narrowBody(w, r, 2048)
	payload, ok := readRequestBody(w, r)
	if !ok {
		return
	}
	// A decision must be unambiguous. Reject duplicate or differently
	// cased members as well as any attempt to include a new target.
	if jsonv2.Unmarshal(payload, &in, jsonv2.RejectUnknownMembers(true)) != nil {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.agentquestions.interactionInvalid"))
		return
	}
	if in.Channel == "" || !ro.artifactChannelMatches(r, s.ArtifactID(), in.Channel) {
		writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.navigation.reopenAsViewer"))
		return
	}
	resolve := s.ResolveInteraction
	if in.Action == "reconcile" {
		resolve = s.RedeliverInteraction
	}
	err := resolve(r.Context(), interaction.ID, in.Revision, agent.InteractionPermission,
		func(ctx context.Context, current agent.Interaction) (agent.InteractionCompletion, error) {
			var empty agent.InteractionCompletion
			req := current.Permission
			switch in.Action {
			case "decline":
				return agent.PermissionDeclined(), nil
			case "continue":
				return agent.PermissionReviewed(), nil
			case "reconcile":
				// A retry cannot re-grant a revoked permission.
				v, err := ro.assessPermissions(ctx, s, req.Origin, "")
				if err != nil {
					return empty, err
				}
				return agent.PermissionSaved(v.Permissions[req.Kind].Approved), nil
			case "allow":
				if req.ReviewOnly {
					return empty, store.ErrSetupConflict
				}
				card, err := ro.permissionCard(ctx, s, current)
				if err != nil {
					return empty, err
				}
				if card.Status != "ask" || in.Review == "" || in.Review != card.Review {
					return empty, store.ErrSetupConflict
				}
				if err := ro.cfg.Store.ApprovePermission(ctx, s.OwnerID, s.ArtifactID(), req.Kind, req.Origin, card.storeRevision); err != nil {
					return empty, err
				}
				return agent.PermissionSaved(true), nil
			default:
				return empty, agent.ErrInvalidInteractionAction
			}
		})
	if writeInteractionResult(w, r, err) {
		return
	}
	if errors.Is(err, store.ErrSetupConflict) {
		writeJSON(w, http.StatusConflict, map[string]string{
			"code": "permission_changed", "error": messages.Text(requestLocale(r), "server.agent.permissionChanged"),
		})
		return
	}
	writeArtifactError(w, r, "respond to permission request", err)
}
