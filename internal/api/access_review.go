package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/momja/Exhibit/internal/origin"
	"github.com/momja/Exhibit/internal/store"
)

// These are the only fields of the owner's review that leave Exhibit. Keep
// display text, sign-in destinations, payment and decision history private.
type reviewItemStatus struct {
	Kind     string `json:"kind"`
	Provider string `json:"provider,omitempty"`
	Origin   string `json:"origin,omitempty"`
	Status   string `json:"status"`
}

type reviewStatus struct {
	NeedsReview bool               `json:"needs_review"`
	Items       []reviewItemStatus `json:"items"`
}

type reviewItem struct {
	reviewItemStatus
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
}

type accessReview struct {
	Setup                       *store.ArtifactSetup
	Title                       string
	Shared, SharedData, AnySite bool
	Items                       []reviewItem
	Revision                    string
}

func (v *accessReview) NeedsReview() bool {
	return slices.ContainsFunc(v.Items, func(item reviewItem) bool { return item.New })
}

func (v *accessReview) status() *reviewStatus {
	status := &reviewStatus{NeedsReview: v.NeedsReview(), Items: []reviewItemStatus{}}
	for _, item := range v.Items {
		status.Items = append(status.Items, item.reviewItemStatus)
	}
	return status
}

// No decision in the suggestions table can confer access. A current grant
// wins and a revoked grant is left for manual review, even after a rewrite.
func (v *accessReview) add(item reviewItem) {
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

func (ro *Router) mcpSetupStatus(ctx context.Context, a *store.Artifact, setup *store.ArtifactSetup) *reviewStatus {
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
	if len(setup.Connections) != 0 {
		var err error
		access, err = ro.linkedAccess(ctx, a)
		if err != nil {
			return nil, err
		}
	}
	return ro.assessSetup(ctx, a, setup, access)
}

func (ro *Router) assessSetup(ctx context.Context, a *store.Artifact, setup *store.ArtifactSetup, access linkedAccess) (*accessReview, error) {
	if a.ID != setup.ArtifactID || store.ContentRevision(a.SourceBlobID) != setup.SourceRevision {
		return nil, store.ErrSetupConflict
	}
	v := &accessReview{
		Setup: setup, Title: a.Title, Shared: a.SharePublicLink || a.ShareGrantCount != 0,
		SharedData: a.ShareStateMode == store.ShareStateShared, AnySite: a.NetworkUnrestricted,
	}
	providers := ro.setupProviders()
	// A site shared by multiple services and the source scan is one choice.
	// Any site covers direct browsing only. Relay checks the explicit list.
	sites := map[string]siteNeed{}
	for _, site := range setup.Sites {
		sites[site] = siteNeed{}
	}
	hasService, optionalRelay := false, true
	for _, req := range setup.Connections {
		item := reviewItem{
			reviewItemStatus: reviewItemStatus{Kind: "connection", Provider: req.Provider},
			Key:              "connection:" + req.Provider + ":" + req.Fingerprint, Reason: req.Reason, Optional: req.Optional,
		}
		p := providers.find(req.Provider)
		if !p.Enabled || !setup.RequestsConnection(setup.ID, p.ID, ro.cfg.Connections.RequestFingerprint(p.ID)) {
			// Reusing an alias must not substitute another name or destination.
			item.Status = "unavailable"
			v.add(item)
			continue
		}
		item.Name, item.Icon = p.Name, p.icon
		for _, o := range p.Origins {
			need := sites[o]
			need.services = append(need.services, p.Name)
			need.required = need.required || !req.Optional
			sites[o] = need
		}
		hasService = true
		optionalRelay = optionalRelay && req.Optional
		for _, grant := range access.grants {
			if p.matches(grant.Connection) {
				item.Status = "needs_reconnect"
				if grant.Connection.Status == "active" {
					item.Status = "approved"
					break
				}
			}
		}
		if item.Status != "approved" {
			item.URL = setupConnectionURL(a.ID, setup.ID, p.ID)
		}
		v.add(item)
	}
	if err := ro.assessSites(ctx, v, a, sites); err != nil {
		return nil, err
	}
	if hasService {
		item := reviewItem{reviewItemStatus: reviewItemStatus{Kind: "relay"}, Key: "relay", Optional: optionalRelay}
		if access.relay {
			item.Status = "approved"
		}
		v.add(item)
	}
	if ai := setup.AI; ai != nil {
		item := reviewItem{reviewItemStatus: reviewItemStatus{Kind: "ai"}, Key: "ai", Reason: ai.Reason, Optional: ai.Optional}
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
		item := reviewItem{reviewItemStatus: reviewItemStatus{Kind: "site", Origin: site}, Key: "site:" + site}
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
