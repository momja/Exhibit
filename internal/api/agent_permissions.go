package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/momja/Exhibit/internal/actions"
	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/inference"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/origin"
	"github.com/momja/Exhibit/internal/store"
)

// Only this projection goes to Pi. Stored approval and current usability can
// differ, for example when AI is disabled or a private frame cannot open a
// camera. No source, saved data, account, key, payer, share or device records.
type permissionDecision struct {
	Approved bool   `json:"approved"`
	Status   string `json:"status"`
}

type permissionSite struct {
	Origin        string `json:"origin"`
	Decision      string `json:"decision"`
	Direct        bool   `json:"direct"`
	RelayEligible bool   `json:"relay_eligible"`
}

type permissionReport struct {
	SourceRevision      string                        `json:"source_revision"`
	Version             int                           `json:"version"`
	Permissions         map[string]permissionDecision `json:"permissions"`
	Reviews             []string                      `json:"reviews"`
	NetworkUnrestricted bool                          `json:"network_unrestricted"`
	Sites               []permissionSite              `json:"sites"`
	NextPage            uint64                        `json:"next_page,omitempty"`
	Omitted             bool                          `json:"omitted,omitempty"`
	DirectOpen          bool                          `json:"direct_open"`
	AIAvailable         bool                          `json:"ai_available"`
	AIPending           bool                          `json:"ai_pending"`
	AIComplete          bool                          `json:"ai_complete"`
	AIDecide            bool                          `json:"ai_decide"`
	AIImages            bool                          `json:"ai_images"`
	RelayEnabled        bool                          `json:"relay_enabled"`
	ConnectionsEnabled  bool                          `json:"connections_enabled"`
	ConnectionsLinked   bool                          `json:"connections_linked"`
	SchedulesEnabled    bool                          `json:"schedules_enabled"`
	ScheduledRefresh    bool                          `json:"scheduled_refresh"`
	NamedShares         bool                          `json:"named_shares"`
	PublicLink          bool                          `json:"public_link"`
	SharedData          bool                          `json:"shared_data"`
	ShareAttribution    string                        `json:"share_attribution"`
	AgentStatePrivate   bool                          `json:"agent_state_private"`
	PrivateState        bool                          `json:"private_state"`
	ModifyActions       string                        `json:"modify_actions"`
	ActionPolicy        string                        `json:"action_policy"`
	StateWrite          string                        `json:"state_write"`
}

// The report and the owner card use the same policy. The latter also binds
// the precise store revision, conversation privacy and billing disclosure.
type permissionAssessment struct {
	permissionReport
	state           *store.PermissionState
	ai              inference.Availability
	privacyRevision uint64
	serviceSites    []string
}

// A decision can outlive its declaration. Only hand off to Review access
// when it still presents this exact item.
func (v *permissionAssessment) setupCovers(kind string) bool {
	switch kind {
	case "ai":
		return v.state.AIDeclared
	case "relay":
		return len(v.serviceSites) != 0
	case "site":
		return v.state.SiteDeclared || slices.Contains(v.serviceSites, v.state.Site)
	}
	return false
}

// An exact origin lookup is independent of paging. Do not log or echo
// malformed input, which may include a URL with embedded credentials.
func permissionQuery(raw string) (site string, page uint64, ok bool) {
	if raw == "" {
		return "", 0, true
	}
	if len(raw) > 3*store.MaxPermissionOriginBytes+len("origin=") {
		return "", 0, false
	}
	q, err := url.ParseQuery(raw)
	if err != nil || len(q) != 1 {
		return "", 0, false
	}
	if len(q["page"]) == 1 {
		page, err := strconv.ParseUint(q.Get("page"), 10, 53)
		return "", page, err == nil && page > 0
	}
	value := q.Get("origin")
	if len(q["origin"]) != 1 || len(value) > store.MaxPermissionOriginBytes || strings.Contains(value, "#") {
		return "", 0, false
	}
	site, err = origin.NormalizeOrigin(value)
	return site, 0, err == nil
}

func (ro *Router) agentPermissions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	ctx := r.Context()
	s := ro.cfg.Agent.ModifySession(agentGrantFromCtx(ctx))
	if s == nil || s.ArtifactID() != urlParamID(r, "artifactID") {
		writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.middleware.agentCredentialCannotAccessRoute"))
		return
	}
	site, page, ok := permissionQuery(r.URL.RawQuery)
	after, current := s.PermissionPage(page)
	if !ok || !current {
		writeError(w, http.StatusBadRequest, "Supply one exact origin or a current page from this session.")
		return
	}
	assessment, err := ro.permissionInventory(ctx, s, site)
	if err != nil {
		writeArtifactError(w, r, "inspect artifact permissions", err)
		return
	}
	if site == "" {
		if err := ro.permissionSitePage(ctx, s, assessment, after); err != nil {
			writeArtifactError(w, r, "read permission sites", err)
			return
		}
	}
	writeJSON(w, http.StatusOK, assessment.permissionReport)
}

func (ro *Router) permissionSitePage(ctx context.Context, s *agent.Session, v *permissionAssessment, after string) error {
	report := &v.permissionReport
	rows, err := ro.cfg.Store.PermissionSites(ctx, s.OwnerID, s.ArtifactID(), store.PermissionSiteQuery{
		After: after, SetupID: v.state.SetupID, ServiceSites: v.serviceSites,
	})
	if err != nil {
		return err
	}
	if len(rows) > store.PermissionPageSize {
		rows = rows[:store.PermissionPageSize]
		// Advance even if every entry on the page must be withheld.
		report.NextPage = s.NextPermissionPage(rows[len(rows)-1].Origin)
	}
	for _, row := range rows {
		normalized, err := origin.NormalizeOrigin(row.Origin)
		if err != nil || normalized != row.Origin || (row.Decision != "" && row.Decision != store.DecisionAllow && row.Decision != store.DecisionBlock) {
			report.Omitted = true
			continue
		}
		report.Sites = append(report.Sites, ro.permissionSite(row.Origin, row.Decision, *report))
	}
	return nil
}

func (ro *Router) permissionSite(site, decision string, report permissionReport) permissionSite {
	if decision == "" {
		decision = "undecided"
	}
	// Any site relaxes the document CSP only. Relay still needs an explicit
	// approved HTTPS origin, viewer consent and the runtime egress checks.
	allowed := decision == store.DecisionAllow
	return permissionSite{Origin: site, Decision: decision, Direct: report.NetworkUnrestricted || allowed,
		RelayEligible: allowed && report.RelayEnabled && strings.HasPrefix(site, "https://") && !ro.relaySiteUnavailable(site)}
}

// Manifest reads may involve remote blob storage. Only inventory and the
// actions handoff need one. The decision gate must never wait for a blob.
func (ro *Router) permissionInventory(ctx context.Context, s *agent.Session, site string) (*permissionAssessment, error) {
	v, err := ro.assessPermissions(ctx, s, site, "")
	if err != nil || v.PrivateState || ro.cfg.Actions == nil {
		return v, err
	}
	hasActions, err := s.HasAgentActions(v.SourceRevision, func() (bool, error) {
		blob, err := ro.cfg.Blob.Get(ctx, v.state.Artifact.SourceBlobID)
		if err != nil {
			return false, err
		}
		defer blob.Close()
		manifest, err := actions.Read(blob)
		if errors.Is(err, actions.ErrInvalid) {
			return false, nil
		}
		return manifest.HasAgentActions(), err
	})
	if err != nil {
		return nil, err
	}
	if hasActions {
		v.Reviews = append(v.Reviews, "actions")
		v.ModifyActions = "review"
		if v.state.ModifyActions {
			v.ModifyActions, v.StateWrite = "approved", "actions"
		}
	}
	return v, nil
}

func (ro *Router) assessPermissions(ctx context.Context, s *agent.Session, site, reviewKind string) (*permissionAssessment, error) {
	state, err := ro.cfg.Store.ArtifactPermissions(ctx, s.OwnerID, s.ArtifactID(), site, reviewKind)
	if err != nil {
		return nil, err
	}
	a := state.Artifact
	private, privacyRevision, err := s.StatePrivate(func() (bool, error) { return a.AgentStatePrivate, nil })
	if err != nil {
		return nil, err
	}
	ai := ro.cfg.Inference.CachedAvailability(ctx, s.OwnerID)
	_, hasRelay := ro.relayStore()
	authenticated := ro.loginEnabled() || ro.cfg.AuthToken != ""
	report := permissionReport{
		SourceRevision: a.SourceRevision, Version: a.VersionSeq, NetworkUnrestricted: a.NetworkUnrestricted, Sites: []permissionSite{},
		Permissions: map[string]permissionDecision{}, Reviews: []string{"sharing"}, DirectOpen: !state.Protected,
		AIAvailable: authenticated && (ai.Complete || ai.Decide), AIPending: authenticated && ai.Pending,
		AIComplete: authenticated && ai.Complete, AIDecide: authenticated && ai.Decide, AIImages: authenticated && ai.Images,
		RelayEnabled:      ro.cfg.Relay.Enabled && hasRelay && authenticated,
		ConnectionsLinked: state.ConnectionsLinked, NamedShares: a.ShareGrantCount > 0, PublicLink: a.SharePublicLink,
		SharedData: a.ShareStateMode == store.ShareStateShared, ShareAttribution: a.ShareAttribution,
		AgentStatePrivate: a.AgentStatePrivate, PrivateState: private, ScheduledRefresh: state.ScheduledRefresh,
		ActionPolicy: state.ActionPolicy, ModifyActions: "unavailable", StateWrite: "legacy",
	}
	report.ConnectionsEnabled = report.RelayEnabled && ro.cfg.Connections != nil
	report.SchedulesEnabled = report.RelayEnabled && ro.cfg.Relay.SchedulesEnabled
	if report.ConnectionsEnabled {
		report.Reviews = append(report.Reviews, "connections")
	}
	if report.SchedulesEnabled {
		report.Reviews = append(report.Reviews, "schedules")
	}
	switch {
	case private:
		report.ActionPolicy, report.ModifyActions, report.StateWrite = "private", "private", "private"
	case ro.cfg.Actions != nil || state.ActionPolicy != "none":
		report.StateWrite = "unavailable"
	}
	add := func(kind string, approved, enabled bool, decision string) {
		status := "ask"
		switch {
		case !enabled:
			status = "unavailable"
		case approved:
			status = "approved"
		case decision == "denied" || decision == "deferred":
			status = decision
		case decision == "approved":
			// The live permission was withdrawn since a previous review.
			status = "deferred"
		case state.SetupID != "" && decision != "":
			status = "review"
		}
		report.Permissions[kind] = permissionDecision{Approved: approved, Status: status}
	}
	add("downloads", a.DownloadsApproved, true, "")
	add("clipboard", a.ClipboardApproved, true, "")
	add("links", a.LinksApproved, true, "")
	add("camera", a.CameraApproved, report.DirectOpen, "")
	add("microphone", a.MicrophoneApproved, report.DirectOpen, "")
	add("geolocation", a.GeolocationApproved, report.DirectOpen, "")
	add("ai", a.InferenceApproved, report.AIAvailable || report.AIPending, state.AIDecision)
	add("relay", state.RelayAllowed, report.RelayEnabled, state.RelayDecision)
	// Resolve only the requested providers, never accounts or all site
	// decisions. A single site check must not build the entire owner review.
	var serviceSites []string
	if len(state.SetupConnections) > 0 {
		providers := ro.setupProviders()
		for _, req := range state.SetupConnections {
			p := ro.setupProvider(providers, req)
			serviceSites = append(serviceSites, p.Origins...)
		}
	}
	if site != "" {
		entry := ro.permissionSite(site, state.SiteDecision, report)
		report.Sites = []permissionSite{entry}
		decision := state.SiteReview
		if state.SiteDecision == store.DecisionBlock {
			decision = "denied"
		}
		eligible := site != canonicalOrigin(ro.cfg.RenderOrigin) && site != canonicalOrigin(ro.cfg.AppOrigin)
		add("site", state.SiteDecision == store.DecisionAllow, eligible, decision)
		// Review access already shows scanned sites as Allowed under Any
		// site. Only a separate, explicit relay destination may remain.
		// Respect declines, deferrals and withdrawals in either mode.
		status := report.Permissions["site"].Status
		if a.NetworkUnrestricted && (status == "ask" || status == "review") {
			eligibleForRelay := report.RelayEnabled && strings.HasPrefix(site, "https://") && !ro.relaySiteUnavailable(site)
			switch {
			case !eligibleForRelay:
				status = "covered"
			case status == "review" && state.SiteDeclared && !slices.Contains(serviceSites, site):
				// The existing review already marks this scanned site as
				// allowed. Service destinations keep their named review.
				status = "ask"
			}
			report.Permissions["site"] = permissionDecision{Status: status}
		}
	}
	return &permissionAssessment{
		permissionReport: report, state: state, ai: ai, privacyRevision: privacyRevision, serviceSites: serviceSites,
	}, nil
}
