package api

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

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
	NextOffset          int                           `json:"next_offset,omitempty"`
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
}

// An exact origin lookup is independent of paging. Do not log or echo
// malformed input, which may include a URL with embedded credentials.
func permissionQuery(raw string) (string, int, bool) {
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
	if len(q["origin"]) == 1 {
		value := q.Get("origin")
		site, err := origin.NormalizeOrigin(value)
		return site, 0, err == nil && len(value) <= store.MaxPermissionOriginBytes && !strings.Contains(value, "#")
	}
	if len(q["offset"]) == 1 {
		n, err := strconv.ParseUint(q.Get("offset"), 10, 31)
		return "", int(n), err == nil
	}
	return "", 0, false
}

func (ro *Router) agentPermissions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	ctx := r.Context()
	s := ro.cfg.Agent.ModifySession(agentGrantFromCtx(ctx))
	if s == nil || s.ArtifactID() != urlParamID(r, "artifactID") {
		writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.middleware.agentCredentialCannotAccessRoute"))
		return
	}
	site, offset, ok := permissionQuery(r.URL.RawQuery)
	if !ok {
		writeError(w, http.StatusBadRequest, "Supply one exact origin or a nonnegative site offset.")
		return
	}
	assessment, err := ro.assessPermissions(ctx, s, site, "")
	if err != nil {
		writeArtifactError(w, r, "inspect artifact permissions", err)
		return
	}
	report := assessment.permissionReport
	if site == "" {
		rows, err := ro.cfg.Store.PermissionSites(ctx, s.OwnerID, s.ArtifactID(), offset)
		if err != nil {
			writeArtifactError(w, r, "read permission sites", err)
			return
		}
		if len(rows) > store.PermissionPageSize {
			rows = rows[:store.PermissionPageSize]
			report.NextOffset = offset + len(rows)
		}
		for _, row := range rows {
			normalized, err := origin.NormalizeOrigin(row.Origin)
			if err != nil || normalized != row.Origin || (row.Decision != "" && row.Decision != store.DecisionAllow && row.Decision != store.DecisionBlock) {
				report.Omitted = true
				continue
			}
			report.Sites = append(report.Sites, ro.permissionSite(row.Origin, row.Decision, report))
		}
	}
	writeJSON(w, http.StatusOK, report)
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
	case ro.cfg.Actions != nil:
		report.Reviews = append(report.Reviews, "actions")
		report.ModifyActions, report.StateWrite = "review", "unavailable"
		if state.ModifyActions {
			report.ModifyActions, report.StateWrite = "approved", "actions"
		}
	case state.ActionPolicy != "none":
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
	if site != "" {
		entry := ro.permissionSite(site, state.SiteDecision, report)
		report.Sites = []permissionSite{entry}
		decision := state.SiteReview
		if state.SiteDecision == store.DecisionBlock {
			decision = "denied"
		}
		eligible := site != canonicalOrigin(ro.cfg.RenderOrigin) && site != canonicalOrigin(ro.cfg.AppOrigin)
		add("site", state.SiteDecision == store.DecisionAllow, eligible, decision)
		if report.Permissions["site"].Status == "ask" && a.NetworkUnrestricted && (!report.RelayEnabled || !strings.HasPrefix(site, "https://") || ro.relaySiteUnavailable(site)) {
			report.Permissions["site"] = permissionDecision{Status: "covered"}
		}
	}
	return &permissionAssessment{permissionReport: report, state: state, ai: ai, privacyRevision: privacyRevision}, nil
}
