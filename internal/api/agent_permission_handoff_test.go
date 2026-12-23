package api

import (
	"context"
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// A settings handoff has no Allow button, no review revision and no effect
// even if the page POSTs the allow action directly. Verify the destination
// is an actual, owner-scoped page and that its private contents stay there.
func (turn permissionTurn) handoff(t *testing.T, destination, control string) {
	t.Helper()
	body := turn.card(t)
	require.NotContains(t, body, `value="allow"`)
	require.Contains(t, body, `value="continue"`)
	require.Contains(t, body, `data-review=""`)
	if destination != "" {
		href := regexp.MustCompile(`href="([^"]+)" target="_blank" rel="noopener noreferrer"`).FindStringSubmatch(body)
		require.Len(t, href, 2, body)
		require.Equal(t, destination, html.UnescapeString(href[1]))
		path, _, _ := strings.Cut(destination, "#")
		page := doJSON(t, turn.router, http.MethodGet, path, nil)
		require.Equal(t, http.StatusOK, page.Code, path)
		require.Contains(t, page.Body.String(), control)
	} else {
		require.Contains(t, body, control)
	}
	bad := turn.decision(t, "allow")
	bad["review"] = "not-a-decision"
	w := doJSON(t, turn.router, http.MethodPost, turn.path, bad)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "permission_changed")
	w = doJSON(t, turn.router, http.MethodPost, turn.path, turn.decision(t, "continue"))
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	turn.settle(t)
	require.NotContains(t, turn.card(t), "Allowed")
}

func TestPiPermissionOwnerHandoffs(t *testing.T) {
	h := newPiHarness(t)
	ro := h.router
	ctx := t.Context()
	account := enablePickerAccount(t, ro)
	ro.cfg.Relay.SchedulesEnabled = true
	id := hostedTracker(t, ro)
	session := startSessionFor(t, ro, id)
	s := ro.cfg.Agent.Get(defaultOwnerID, session)
	assess := func() *permissionAssessment {
		p, err := ro.permissionInventory(ctx, s, "")
		require.NoError(t, err)
		return p
	}
	p := assess()
	require.ElementsMatch(t, []string{"connections", "schedules", "sharing", "actions"}, p.Reviews)
	require.Equal(t, "none", p.ActionPolicy)
	require.Equal(t, "review", p.ModifyActions)
	require.Equal(t, "unavailable", p.StateWrite)
	requestPermission(t, h, id, session, "Review my recipe accounts.").handoff(t,
		"/connections?artifact="+id, "Reading list")
	requestPermission(t, h, id, session, "Keep my recipe list up to date.").handoff(t,
		"/connections?advanced=1&artifact="+id+"#schedule-url", `id="schedule-url"`)
	requestPermission(t, h, id, session, "Review sharing for my recipes.").handoff(t,
		"", `data-action="agent-permission#share"`)
	requestPermission(t, h, id, session, "Review how I can log runs.").handoff(t,
		"/artifacts/"+id+"/edit#actions-panel", `name="modify"`)
	result := strings.Join(h.llm.messagesInRole("tool"), "\n")
	require.Contains(t, result, "continuing does not grant permission")
	for _, forbidden := range []string{"Jigsmith confirmed this permission", "private-picker-secret", account.ID, "Reading list", "/connections?artifact=", "#schedule-url"} {
		require.NotContains(t, result, forbidden)
	}
	p = assess()
	require.False(t, p.PublicLink || p.NamedShares || p.SharedData || p.ConnectionsLinked || p.ScheduledRefresh)
	require.False(t, p.Permissions["relay"].Approved)
	require.Equal(t, "none", p.ActionPolicy)
	// Only approving this exact version in the owner's App actions
	// settings allows Modify to use the agent-facing actions.
	approveTracker(t, ro, id)
	p = assess()
	require.Equal(t, "approved", p.ActionPolicy)
	require.Equal(t, "approved", p.ModifyActions)
	require.Equal(t, "actions", p.StateWrite)
	_, err := s.SetStatePrivate(ctx, true)
	require.NoError(t, err)
	p = assess()
	require.Equal(t, "private", p.ModifyActions)
	require.Equal(t, "private", p.ActionPolicy)
	require.NotContains(t, p.Reviews, "actions")
	_, err = s.SetStatePrivate(ctx, false)
	require.NoError(t, err)
	w := doJSON(t, ro, http.MethodPatch, "/api/artifacts/"+id, map[string]any{
		"expected_source_revision": p.SourceRevision, "body": runTrackerSource(t) + "<!--New version-->",
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	p = assess()
	require.Equal(t, "stale", p.ActionPolicy)
	require.Equal(t, "review", p.ModifyActions)
	require.Equal(t, "unavailable", p.StateWrite)
	policy, err := ro.stateStore.GetActionPolicy(ctx, defaultOwnerID, id)
	require.NoError(t, err)
	w = doJSON(t, ro, http.MethodPut, "/api/artifacts/"+id+"/actions/approval", map[string]any{
		"source_revision": p.SourceRevision, "approval": policy.Approval, "suspend": true,
	})
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	require.Equal(t, "paused", assess().ActionPolicy)
	kept := keptConversation(t, ro, id, session, 4)
	require.NotContains(t, kept.SessionFile, "private-picker-secret")
}

func TestPiPermissionKeepsExistingReviewAndDenial(t *testing.T) {
	h := newPiHarness(t)
	ro := h.router
	withPlatformInference(t, ro)
	ctx := t.Context()
	const site = "https://recipes.example.com"
	id := createArtifact(t, ro, map[string]any{"title": "Recipe book", "body": "<h1>Recipes</h1>"})
	a, err := ro.cfg.Store.GetArtifact(ctx, defaultOwnerID, id)
	require.NoError(t, err)
	save := func(sites ...string) *accessReview {
		_, err := ro.cfg.Store.CommitVersion(ctx, defaultOwnerID, id, store.VersionChange{
			CheckOnly: true, ExpectedSourceRevision: &a.SourceRevision,
			Setup: &store.ArtifactSetup{Agent: "Library builder", AI: &store.SetupAI{Reason: "Summarize."}, Sites: sites},
		})
		require.NoError(t, err)
		return ownerReview(t, ro, id)
	}
	review := save(site)
	session := startSessionFor(t, ro, id)
	s := ro.cfg.Agent.Get(defaultOwnerID, session)
	v, err := ro.assessPermissions(ctx, s, site, "")
	require.NoError(t, err)
	require.Equal(t, "review", v.Permissions["site"].Status)
	require.Equal(t, "review", v.Permissions["ai"].Status)
	handoff := "/artifacts/" + id + "?review_access=" + review.Setup.ID
	requestPermission(t, h, id, session, "Look up recipes by ingredient.").handoff(t, handoff, site)
	w := submitReview(t, ro, ownerReview(t, ro, id), "site:"+site, "decline")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = submitReview(t, ro, ownerReview(t, ro, id), "", "defer")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	// A new setup may drop unanswered items while retaining the record
	// that they were requested. Neither counts as an owner refusal.
	const seen, requested = "https://seen.example", "https://requested.example"
	w = submitReview(t, ro, save(seen), "", "seen")
	require.Equal(t, http.StatusOK, w.Code)
	save(requested)
	save("https://another.example")
	ro.cfg.Relay.Enabled = true
	require.NoError(t, ro.cfg.Store.UpdateArtifact(ctx, defaultOwnerID, id, map[string]any{"network_unrestricted": true}))
	for _, retired := range []string{seen, requested} {
		p, err := ro.assessPermissions(ctx, s, retired, "")
		require.NoError(t, err)
		require.Equal(t, "ask", p.Permissions["site"].Status)
		card, err := ro.permissionCard(ctx, s, agent.Interaction{
			Kind: agent.InteractionPermission, State: agent.InteractionPending,
			Permission: agent.PermissionRequest{
				Kind: "site", Origin: retired, Version: p.Version, SourceRevision: p.SourceRevision,
			},
		})
		require.NoError(t, err)
		require.NotEmpty(t, card.Review)
		require.Empty(t, card.ReviewURL)
	}
	v, err = ro.assessPermissions(ctx, s, site, "")
	require.NoError(t, err)
	require.Equal(t, "denied", v.Permissions["site"].Status)
	require.Equal(t, "deferred", v.Permissions["ai"].Status)
	require.False(t, v.Permissions["site"].Approved)
	require.False(t, v.Permissions["ai"].Approved)
	rows, err := ro.cfg.Store.PermissionSites(ctx, defaultOwnerID, id, store.PermissionSiteQuery{})
	require.NoError(t, err)
	require.Equal(t, []store.PermissionSite{{Origin: "https://another.example"}}, rows)
	keptConversation(t, ro, id, session, 1)
}

func TestPiPermissionActionsRequireAnAgentAction(t *testing.T) {
	h := newPiHarness(t)
	ro := h.router
	id := hostedTracker(t, ro)
	s := ro.cfg.Agent.Get(defaultOwnerID, startSessionFor(t, ro, id))
	assess := func() *permissionAssessment {
		p, err := ro.permissionInventory(t.Context(), s, "")
		require.NoError(t, err)
		return p
	}
	p := assess()
	require.Contains(t, p.Reviews, "actions")
	tracker := runTrackerSource(t)
	for _, source := range []string{
		"<h1>Recipe book</h1>",
		strings.ReplaceAll(tracker, `"agents": true`, `"agents": false`),
	} {
		w := doJSON(t, ro, http.MethodPatch, "/api/artifacts/"+id, map[string]any{
			"expected_source_revision": p.SourceRevision, "body": source,
		})
		require.Equal(t, http.StatusOK, w.Code)
		p = assess()
		require.NotContains(t, p.Reviews, "actions")
		require.Equal(t, "unavailable", p.ModifyActions)
		require.Equal(t, "unavailable", p.StateWrite)
	}
}

func TestPiPermissionAnySiteWithSetup(t *testing.T) {
	h := newPiHarness(t)
	ro, ctx := h.router, t.Context()
	const site = "https://recipes.example.com"
	id := createArtifact(t, ro, map[string]any{"title": "Recipe book", "body": "<h1>Recipes</h1>"})
	a, err := ro.cfg.Store.GetArtifact(ctx, defaultOwnerID, id)
	require.NoError(t, err)
	_, err = ro.cfg.Store.CommitVersion(ctx, defaultOwnerID, id, store.VersionChange{
		CheckOnly: true, ExpectedSourceRevision: &a.SourceRevision,
		Setup: &store.ArtifactSetup{Agent: "Library builder", Sites: []string{site}},
	})
	require.NoError(t, err)
	require.NoError(t, ro.cfg.Store.UpdateArtifact(ctx, defaultOwnerID, id, map[string]any{"network_unrestricted": true}))
	session := startSessionFor(t, ro, id)
	s := ro.cfg.Agent.Get(defaultOwnerID, session)
	check := func(status string) {
		t.Helper()
		p, err := ro.assessPermissions(ctx, s, site, "")
		require.NoError(t, err)
		require.True(t, p.Sites[0].Direct)
		require.False(t, p.Sites[0].RelayEligible)
		require.Equal(t, status, p.Permissions["site"].Status)
	}
	check("covered")
	ro.cfg.Relay.Enabled = true
	check("ask")
	// A named viewer may already allow server requests even if the owner
	// does not. Adding a destination cannot give either person consent.
	db := ro.cfg.Store.(*store.SQLiteStore)
	_, err = db.UpsertUser(ctx, "local:owner", "owner@example.test")
	require.NoError(t, err)
	viewer, err := db.UpsertUser(ctx, "recipient", "recipient@example.test")
	require.NoError(t, err)
	_, err = db.CreateGrant(ctx, defaultOwnerID, id, viewer.ID)
	require.NoError(t, err)
	require.NoError(t, db.SetRelayGrant(ctx, viewer.ID, id, store.RelayGrant{Allowed: true}))
	turn := requestPermission(t, h, id, session, "Look up recipes by ingredient.")
	defer turn.unsubscribe()
	body := turn.card(t)
	require.Contains(t, body, `value="allow"`)
	require.NotContains(t, body, "?review_access=")
	require.Contains(t, body, "They stay off for you")
	require.Contains(t, body, "Each person controls their own server requests")
	require.NoError(t, db.SetRelayGrant(ctx, defaultOwnerID, id, store.RelayGrant{Allowed: true}))
	body = turn.card(t)
	require.Contains(t, body, "change or delete data")
	require.Contains(t, body, "Each person controls their own server requests")
	require.NotContains(t, body, "Send data to this site")
	require.NoError(t, ro.cfg.Store.SetOriginDecision(ctx, defaultOwnerID, id, site, store.DecisionBlock, "user"))
	check("denied")
	require.NotContains(t, turn.card(t), `value="allow"`)
	require.NoError(t, s.Abort(ctx))
	keptConversation(t, ro, id, session, 1)
}

func TestPiPermissionServiceOnlySite(t *testing.T) {
	h := newPiHarness(t)
	ro, ctx := h.router, t.Context()
	enableCalendarConnections(ro)
	const site = "https://calendar.example.test"
	token := libraryGrantForSave(t, ro)
	created := doWithToken(t, ro, http.MethodPost, "/api/artifacts", token, map[string]any{
		"body": "<main>Agenda</main>",
		"setup": map[string]any{"connections": []map[string]any{{
			"provider": "team-calendar", "reason": "Show scheduled meetings.", "optional": true,
		}}},
	})
	id := readLibrarySave(t, created, http.StatusCreated).Artifact.ID
	review := ownerReview(t, ro, id)
	require.Empty(t, review.Setup.Sites)
	require.Equal(t, site, review.Items[1].Origin)

	session := startSessionFor(t, ro, id)
	s := ro.cfg.Agent.Get(defaultOwnerID, session)
	events, unsubscribe, _ := s.Subscribe()
	defer unsubscribe()
	w := doJSON(t, ro, http.MethodPost, "/api/agent/sessions/"+session+"/prompt", map[string]string{"message": "Check artifact permissions"})
	require.Equal(t, http.StatusAccepted, w.Code)
	awaitEvent(t, events, func(line string) bool { return strings.Contains(line, `"agent_settled"`) }, "Pi to inspect permissions")
	result := strings.Join(h.llm.messagesInRole("tool"), "\n")
	require.Contains(t, result, `"origin":"`+site+`","decision":"undecided"`)
	for _, private := range []string{"Show scheduled meetings.", "team-calendar", "private-operator-key", review.Setup.ID, review.Setup.Connections[0].Fingerprint} {
		require.NotContains(t, result, private)
	}
	list := func() []permissionSite {
		t.Helper()
		v, err := ro.permissionInventory(ctx, s, "")
		require.NoError(t, err)
		require.NoError(t, ro.permissionSitePage(ctx, s, v, ""))
		return v.Sites
	}
	ro.cfg.Relay.OperatorDenyOrigins = []string{site}
	require.Empty(t, list(), "a disabled service has no current destination")
	ro.cfg.Relay.OperatorDenyOrigins = nil
	require.Len(t, list(), 1)
	ro.cfg.Connections = connectors.New(connectors.Config{
		Store: ro.cfg.Store.(*store.SQLiteStore), Box: ro.cfg.Secrets, VendorEnabled: true,
		Vendor: connectors.VendorConfig{SecretKey: "private-operator-key", Providers: map[string]connectors.VendorProvider{
			"team-calendar": {Name: "New calendar", Toolkit: "other", Origins: []string{"https://other.example.test"}},
		}},
	})
	require.True(t, ro.setupProviders().find("team-calendar").Enabled)
	require.Empty(t, list(), "a reused alias must not substitute another destination")
	enableCalendarConnections(ro)
	require.NoError(t, ro.cfg.Store.SetOriginDecision(ctx, defaultOwnerID, id, site, store.DecisionAllow, "user"))
	require.Equal(t, []permissionSite{{Origin: site, Decision: store.DecisionAllow, Direct: true, RelayEligible: true}}, list())
	kept := keptConversation(t, ro, id, session, 1)
	require.NotContains(t, kept.SessionFile, "private-operator-key")
}

type permissionReviewStore struct {
	*store.SQLiteStore
	reads int
}

func (db *permissionReviewStore) GetArtifactSetup(ctx context.Context, ownerID int64, id string) (*store.ArtifactSetup, error) {
	db.reads++
	return db.SQLiteStore.GetArtifactSetup(ctx, ownerID, id)
}

func TestPiPermissionAnySiteKeepsServiceReview(t *testing.T) {
	h := newPiHarness(t)
	ro, ctx := h.router, t.Context()
	enableCalendarConnections(ro)
	const site = "https://calendar.example.test"
	token := libraryGrantForSave(t, ro)
	created := doWithToken(t, ro, http.MethodPost, "/api/artifacts", token, map[string]any{
		"body": `<h1>Agenda</h1><img src="https://calendar.example.test/photo">`,
		"setup": map[string]any{"connections": []map[string]any{{
			"provider": "team-calendar", "reason": "Show scheduled meetings.",
		}}},
	})
	id := readLibrarySave(t, created, http.StatusCreated).Artifact.ID
	require.NoError(t, ro.cfg.Store.UpdateArtifact(ctx, defaultOwnerID, id, map[string]any{"network_unrestricted": true}))
	review := ownerReview(t, ro, id)
	require.Contains(t, review.Setup.Sites, site)
	require.Equal(t, "Google Calendar", review.Items[1].Services)
	s := ro.cfg.Agent.Get(defaultOwnerID, startSessionFor(t, ro, id))
	v, err := ro.permissionInventory(ctx, s, site)
	require.NoError(t, err)
	require.Equal(t, "review", v.Permissions["site"].Status)
	db := &permissionReviewStore{SQLiteStore: ro.cfg.Store.(*store.SQLiteStore)}
	ro.cfg.Store = db
	req := agent.Interaction{
		Kind: agent.InteractionPermission, State: agent.InteractionPending,
		Permission: agent.PermissionRequest{
			Kind: "site", Origin: site, ReviewOnly: true, Version: v.Version, SourceRevision: v.SourceRevision,
		},
	}
	for range 2 {
		card, err := ro.permissionCard(ctx, s, req)
		require.NoError(t, err)
		require.Equal(t, "/artifacts/"+id+"?review_access="+review.Setup.ID, card.ReviewURL)
		require.Empty(t, card.Review)
		require.Zero(t, db.reads, "a single destination must not materialize the full review")
	}
}
