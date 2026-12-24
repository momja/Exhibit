package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/mcpapi"
	"github.com/momja/Jigsmith/internal/origin"
	"github.com/momja/Jigsmith/internal/store"
)

// accessRequest is the row shown for an owner decision or a suggestion in
// Modify and Connections. A suggestion can only be reviewed or dismissed.
type accessRequest struct {
	mcpapi.AccessItem
	Key        string
	Name       string
	Icon       string `json:"-"` // Presentation only, outside the approval revision.
	Reason     string
	Services   string
	Optional   bool
	New        bool
	Unanswered bool
	URL        string
	Payer      string
	NoKey      bool
	AIShared   bool                             `json:"-"`
	UnseenID   string                           `json:"-"`
	Suggestion *store.ArtifactConnectionRequest `json:"-"`
	Accounts   []connectionReview               `json:"-"`
	AddURL     string                           `json:"-"`
	service    agentConnectionProvider
	linkedID   string
}

func (p agentConnectionProvider) request(reason string, grants []connectors.Grant) accessRequest {
	row := accessRequest{AccessItem: mcpapi.AccessItem{Kind: "connection", Provider: p.ID},
		Reason: reason, Name: p.Name, Icon: p.icon, service: p}
	if !p.Enabled {
		row.Status = "unavailable"
	} else if linked := p.grant(grants); linked != nil {
		row.linkedID = linked.ID
		row.Status = "needs_reconnect"
		if linked.Status == "active" {
			row.Status = "approved"
		}
	}
	return row
}

type accessReview struct {
	Setup                       *store.ArtifactSetup
	Title                       string
	Shared, SharedData, AnySite bool
	Items                       []accessRequest
	Revision                    string
	// Built-in suggestions are delivery-only. They never enter an agent's
	// setup declaration, the consent revision or runtime permissions.
	Suggestions []accessRequest
}

// InitialItems keeps the runtime prompt decisions on the page. Fetch the
// suggestion rows and personal account choices only when opening the dialog.
func (v accessReview) InitialItems() accessReview {
	v.Suggestions = nil
	return v
}

func (v *accessReview) HasItems() bool {
	return v != nil && (len(v.Items) != 0 || len(v.Suggestions) != 0)
}

// A single service can belong to both agents. In that case its receipt
// lives on the manifest row, independently of the dialog's seen decision.
func (v *accessReview) MissedSuggestions() bool {
	unseen := func(row accessRequest) bool { return row.UnseenID != "" }
	return slices.ContainsFunc(v.Suggestions, unseen) || slices.ContainsFunc(v.Items, unseen)
}

func (v *accessReview) HasSuggestions() bool {
	return len(v.Suggestions) != 0 || v.MissedSuggestions()
}

func (v *accessReview) resume(id string) bool {
	return id != "" && v.HasItems() && (id == v.Setup.ID || id == "connections")
}

func (v *accessReview) NeedsReview() bool {
	return v.MissedSuggestions() || slices.ContainsFunc(v.Items, func(item accessRequest) bool { return item.New })
}

// A declared capability stays in Review access after dismissal, denial
// or revocation. Only capabilities outside it can prompt at first use.
func (v *accessReview) covers(kind string) bool {
	return v != nil && slices.ContainsFunc(v.Items, func(item accessRequest) bool { return item.Kind == kind })
}

func (v *accessReview) status() *mcpapi.SetupStatus {
	status := &mcpapi.SetupStatus{NeedsReview: v.NeedsReview(), Items: []mcpapi.AccessItem{}}
	for _, item := range v.Items {
		status.Items = append(status.Items, item.AccessItem)
	}
	return status
}

// No decision in the suggestions table can confer access. A current grant
// wins and a revoked grant is left for manual review, even after a rewrite.
func (v *accessReview) add(item accessRequest) {
	decision := v.Setup.Decisions[item.Key]
	if item.Status == "" || item.Status == "needs_reconnect" {
		item.New = decision == ""
		item.Unanswered = item.New || decision == "seen"
		switch {
		case decision == "denied":
			item.Status = "denied"
		case item.Status == "needs_reconnect":
		case !item.Unanswered:
			item.Status = "deferred"
		default:
			item.Status = "pending"
		}
	}
	v.Items = append(v.Items, item)
}

// A review is bound to the exact set of decisions, service identities,
// available features and payer the owner saw. A harmless change to the title
// doesn't change which items should prompt again.
func (v *accessReview) seal() {
	body, _ := json.Marshal([]any{v.Setup.ReviewRevision(), v.Items, v.Shared, v.SharedData, v.AnySite})
	sum := sha256.Sum256(body)
	v.Revision = base64.RawURLEncoding.EncodeToString(sum[:])
}

func (ro *Router) mcpSetupStatus(ctx context.Context, a *store.Artifact, setup *store.ArtifactSetup) *mcpapi.SetupStatus {
	if setup == nil {
		return nil
	}
	v, err := ro.loadReview(ctx, a, setup)
	if err != nil {
		// Saving already succeeded. Never turn a failed follow-up read into
		// a reason to create a duplicate or claim everything is ready.
		return nil
	}
	return v.status()
}

func (ro *Router) loadReview(ctx context.Context, a *store.Artifact, setup *store.ArtifactSetup) (*accessReview, error) {
	var access linkedAccess
	var providers requestProviders
	if len(setup.Connections) != 0 {
		var err error
		providers = ro.setupProviders()
		access, err = ro.linkedAccess(ctx, a)
		if err != nil {
			return nil, err
		}
	}
	return ro.assessSetup(ctx, a, setup, access, providers)
}

func newAccessReview(a *store.Artifact, setup *store.ArtifactSetup) *accessReview {
	return &accessReview{
		Setup: setup, Title: a.Title, Shared: a.SharePublicLink || a.ShareGrantCount != 0,
		SharedData: a.ShareStateMode == store.ShareStateShared, AnySite: a.NetworkUnrestricted,
	}
}

// Review access and Modify must agree on which destinations a service
// requires. Reusing an alias cannot substitute another name or destination.
func (ro *Router) setupProvider(providers requestProviders, req store.SetupConnection) agentConnectionProvider {
	p := providers.find(req.Provider)
	if !p.Enabled || req.Fingerprint == "" || req.Fingerprint != ro.cfg.Connections.RequestFingerprint(p.ID) {
		return agentConnectionProvider{ID: req.Provider}
	}
	return p
}

func (ro *Router) assessSetup(ctx context.Context, a *store.Artifact, setup *store.ArtifactSetup, access linkedAccess, providers requestProviders) (*accessReview, error) {
	if a.ID != setup.ArtifactID || store.ContentRevision(a.SourceBlobID) != setup.SourceRevision {
		return nil, store.ErrSetupConflict
	}
	v := newAccessReview(a, setup)
	// A site shared by multiple services and the source scan is one choice.
	// Any site covers direct browsing only. Relay checks the explicit list.
	sites := map[string]siteNeed{}
	for _, site := range setup.Sites {
		sites[site] = siteNeed{}
	}
	hasService, optionalRelay := false, true
	for _, req := range setup.Connections {
		p := ro.setupProvider(providers, req)
		item := p.request(req.Reason, access.grants)
		item.Key = "connection:" + req.Provider + ":" + req.Fingerprint
		item.Optional = req.Optional
		if !p.Enabled {
			v.add(item)
			continue
		}
		for _, o := range p.Origins {
			need := sites[o]
			need.services = append(need.services, p.Name)
			need.required = need.required || !req.Optional
			sites[o] = need
		}
		hasService = true
		optionalRelay = optionalRelay && req.Optional
		if item.Status != "approved" {
			item.URL = setupConnectionURL(a.ID, setup.ID, p.ID)
		}
		v.add(item)
	}
	if err := ro.assessSites(ctx, v, a, sites); err != nil {
		return nil, err
	}
	if hasService {
		item := accessRequest{AccessItem: mcpapi.AccessItem{Kind: "relay"}, Key: "relay", Optional: optionalRelay}
		if access.relay {
			item.Status = "approved"
		}
		v.add(item)
	}
	if ai := setup.AI; ai != nil {
		item := accessRequest{AccessItem: mcpapi.AccessItem{Kind: "ai"}, Key: "ai", Reason: ai.Reason, Optional: ai.Optional, AIShared: v.Shared}
		av := ro.cfg.Inference.CachedAvailability(ctx, a.OwnerID)
		item.Payer = av.Payer
		item.NoKey = av.Reason == "no_key"
		if !av.Complete && !av.Decide && !av.Pending {
			item.Status = "unavailable"
		} else if a.InferenceApproved {
			item.Status = "approved"
		}
		v.add(item)
	}
	v.seal()
	return v, nil
}

type siteNeed struct {
	services []string
	required bool
}

func (ro *Router) assessSites(ctx context.Context, v *accessReview, a *store.Artifact, sites map[string]siteNeed) error {
	if len(sites) == 0 {
		return nil
	}
	records, err := ro.cfg.Store.ListOriginDecisions(ctx, a.OwnerID, a.ID)
	if err != nil {
		return err
	}
	decisions := make(map[string]string)
	for _, record := range records {
		decisions[record.Origin] = record.Decision
	}
	var origins []string
	for site := range sites {
		origins = append(origins, site)
	}
	slices.Sort(origins)
	for _, site := range origins {
		item := accessRequest{AccessItem: mcpapi.AccessItem{Kind: "site", Origin: site}, Key: "site:" + site}
		need := sites[site]
		item.Services = strings.Join(need.services, ", ")
		item.Optional = len(need.services) != 0 && !need.required
		normalized, err := origin.NormalizeOrigin(site)
		switch {
		case decisions[site] == store.DecisionAllow || (len(need.services) == 0 && a.NetworkUnrestricted):
			item.Status = "approved"
		case err != nil || normalized != site || site == canonicalOrigin(ro.cfg.RenderOrigin):
			item.Status = "unavailable"
		case decisions[site] == store.DecisionBlock:
			item.Status = "denied"
		}
		v.add(item)
	}
	return nil
}

var errInvalidReview = errors.New("invalid access review selection")

// Resolve a single explicit button against a fresh server assessment. No
// account IDs, permission flags or new destinations come from the browser.
func (v *accessReview) choice(key, decision string) (store.SetupChoice, error) {
	c := store.SetupChoice{ExpectedDecisions: v.Setup.Decisions, ExpectedAccessRevision: v.Setup.AccessRevision, Decisions: map[string]string{}}
	for _, item := range v.Items {
		if key == "" {
			switch {
			case decision == "seen" && item.New:
				c.Decisions[item.Key] = "seen"
			case decision == "defer" && item.Unanswered:
				c.Decisions[item.Key] = "deferred"
			}
			continue
		}
		if key != item.Key || item.Status == "approved" || item.Status == "unavailable" {
			continue
		}
		switch decision {
		case "decline":
			if item.Status == "denied" {
				return c, errInvalidReview
			}
			c.Decisions[key] = "denied"
			if item.Kind == "site" {
				c.BlockSites = []string{item.Origin}
			}
		case "allow":
			switch item.Kind {
			case "ai":
				c.ApproveAI = true
			case "site":
				c.AllowSites = []string{item.Origin}
			case "relay":
				c.ApproveRelay = true
			default:
				// Account linking always uses the separate Connections flow.
				return c, errInvalidReview
			}
			c.Decisions[key] = "approved"
		default:
			return c, errInvalidReview
		}
		return c, nil
	}
	if key == "" && (decision == "defer" || decision == "seen") {
		return c, nil
	}
	return c, errInvalidReview
}
