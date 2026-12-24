package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/agentscope"
	"github.com/momja/Jigsmith/internal/blob"
	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// Inventory may need a remote source read. Ordinary permission decisions
// must be able to finish while that storage is unavailable.
type unavailablePermissionBlob struct{ blob.Store }

func (unavailablePermissionBlob) Get(context.Context, string) (io.ReadCloser, error) {
	return nil, fs.ErrNotExist
}

func TestAgentPermissionRoutes(t *testing.T) {
	const path = "/api/artifacts/one/agent-permissions"
	scope := agentscope.Scope{OwnerID: defaultOwnerID, ArtifactID: "one", Modify: true}
	require.True(t, agentScopeAllows(scope, http.MethodGet, path))
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		require.False(t, agentScopeAllows(scope, method, path))
	}
	for _, forbidden := range []string{path + "/allow", "/api/artifacts/two/agent-permissions", "/api/agent/sessions/one/interactions/one"} {
		require.False(t, agentScopeAllows(scope, http.MethodGet, forbidden))
		require.False(t, agentScopeAllows(scope, http.MethodPost, forbidden))
	}
	for _, closed := range []agentscope.Scope{
		{}, {ArtifactID: "one"}, {Library: true}, {Library: true, Modify: true},
		{ArtifactID: "one", Modify: true, DeviceID: "phone"},
		{ArtifactID: "one", Modify: true, Document: agentscope.Gallery},
		{ArtifactID: "one", Modify: true, Document: agentscope.Home},
		{ArtifactID: "one", Modify: true, Document: agentscope.ThemeSource},
	} {
		require.False(t, agentScopeAllows(closed, http.MethodGet, path), "%+v", closed)
	}
	require.Equal(t, http.StatusForbidden, doJSON(t, newTestRouter(t), http.MethodGet, path, nil).Code)
}

func TestAgentPermissionQuery(t *testing.T) {
	for _, invalid := range []string{
		"other=x", "page=-1", "page=0", "page=9007199254740992", "page=1&page=2", "origin=", "origin=%zz",
		"origin=https://example.test&origin=https://elsewhere.test", "origin=https://example.test&page=1",
		"origin=http://example.test", "origin=https://*.example.test", "origin=https://user:pass@example.test",
		"origin=https://example.test/path", "origin=https://example.test%3F", "origin=https://example.test%23",
		"origin=https://" + strings.Repeat("x", store.MaxPermissionOriginBytes), strings.Repeat("x", 2000),
	} {
		_, _, ok := permissionQuery(invalid)
		require.False(t, ok, invalid)
	}
	site, page, ok := permissionQuery("origin=https%3A%2F%2FEXAMPLE.test.%3A443%2F")
	require.True(t, ok)
	require.Equal(t, "https://example.test", site)
	require.Zero(t, page)
	site, page, ok = permissionQuery("page=2")
	require.True(t, ok)
	require.Empty(t, site)
	require.Equal(t, uint64(2), page)
}

type permissionTurn struct {
	router                      *Router
	artifact, session, id, path string
	events                      <-chan agent.StreamEvent
	unsubscribe                 func()
}

func requestPermission(t *testing.T, h *piHarness, artifact, session, prompt string) permissionTurn {
	t.Helper()
	s := h.router.cfg.Agent.Get(defaultOwnerID, session)
	events, unsubscribe, oldest := s.Subscribe()
	require.NotZero(t, oldest)
	// Subscribe replays the conversation. A second request in the same
	// conversation must wait for this turn's card, never the previous one.
	for cursor := s.AttachmentState().Sequence; oldest <= cursor; oldest++ {
		require.Equal(t, oldest, (<-events).Sequence)
	}
	base := "/api/agent/sessions/" + session
	w := doJSON(t, h.router, http.MethodPost, base+"/prompt", map[string]string{"message": prompt})
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	lines := awaitEvent(t, events, func(line string) bool {
		return strings.Contains(line, `"jigsmith_interaction"`) && strings.Contains(line, `"kind":"permission"`) || strings.Contains(line, `"agent_settled"`)
	}, "Pi to request a permission")
	var event struct {
		RequestID string `json:"requestId"`
	}
	require.NoError(t, json.Unmarshal([]byte(lines[len(lines)-1]), &event))
	require.NotEmpty(t, event.RequestID, "expected a permission card, received %s", strings.Join(lines, "\n"))
	return permissionTurn{h.router, artifact, session, event.RequestID, base + "/interactions/" + event.RequestID, events, unsubscribe}
}

func (turn permissionTurn) card(t *testing.T) string {
	t.Helper()
	w := doJSON(t, turn.router, http.MethodGet, turn.path, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	return w.Body.String()
}

func (turn permissionTurn) decision(t *testing.T, action string) map[string]any {
	t.Helper()
	body := turn.card(t)
	match := regexp.MustCompile(`data-review="([^"]*)"`).FindStringSubmatch(body)
	require.Len(t, match, 2, body)
	return map[string]any{
		"action": action, "revision": 1, "review": match[1],
		"channel": turn.router.tokens.ArtifactChannel(turn.artifact, defaultOwnerID),
	}
}

func (turn permissionTurn) settle(t *testing.T) {
	t.Helper()
	defer turn.unsubscribe()
	awaitEvent(t, turn.events, func(line string) bool { return strings.Contains(line, `"agent_settled"`) }, "the permission tool to settle")
}

func TestPiPermissionDecision(t *testing.T) {
	h := newPiHarness(t)
	ro := h.router
	id := createArtifact(t, ro, map[string]any{"title": "Recipe book", "body": "<h1>My recipes</h1>"})
	session := startSessionFor(t, ro, id)
	turn := requestPermission(t, h, id, session, "Let me copy the shopping list.")
	card := turn.card(t)
	require.Contains(t, card, "read and write your clipboard")
	require.Contains(t, card, "Copy the ingredients")
	require.Contains(t, card, `value="allow"`)
	for _, names := range h.llm.declaredToolSets() {
		require.Contains(t, names, "get_permissions")
		require.Contains(t, names, "request_permission")
	}
	require.Contains(t, h.llm.toolCallNames(), "get_permissions")
	require.Contains(t, strings.Join(h.llm.messagesInRole("tool"), "\n"), `"clipboard":{"approved":false,"status":"ask"}`)
	before, err := ro.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.False(t, before.ClipboardApproved)
	answer := turn.decision(t, "allow")
	require.NotEmpty(t, answer["review"])

	// Neither another agent with a matching scope/session ID nor the
	// compatibility question or ordinary chat paths can approve the card.
	other, err := ro.cfg.AgentCredentials.Issue(defaultOwnerID, id, session)
	require.NoError(t, err)
	require.Equal(t, http.StatusForbidden, doWithToken(t, ro, http.MethodGet, "/api/artifacts/"+id+"/agent-permissions", other.Token(), nil).Code)
	require.Equal(t, http.StatusForbidden, doWithToken(t, ro, http.MethodPost, turn.path, other.Token(), answer).Code)
	w := doJSON(t, ro, http.MethodPost, "/api/agent/sessions/"+session+"/questions/"+turn.id, map[string]string{"message": "Allow"})
	require.Equal(t, http.StatusConflict, w.Code)
	w = doJSON(t, ro, http.MethodPost, "/api/agent/sessions/"+session+"/prompt", map[string]string{"message": "Allow"})
	require.Equal(t, http.StatusConflict, w.Code)
	require.Contains(t, w.Body.String(), "Review the permission")
	w = doJSON(t, ro, http.MethodPost, turn.path, answer)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	turn.settle(t)
	require.Equal(t, http.StatusConflict, doJSON(t, ro, http.MethodPost, turn.path, answer).Code)
	current, err := ro.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, current.ClipboardApproved)
	require.False(t, current.CameraApproved)
	require.Equal(t, before.SourceRevision, current.SourceRevision)
	require.Equal(t, before.VersionSeq, current.VersionSeq)
	require.NotContains(t, turn.card(t), "<form")
	require.Contains(t, turn.card(t), "Allowed")
	result := strings.Join(h.llm.messagesInRole("tool"), "\n")
	require.Contains(t, result, "Jigsmith confirmed this permission")
	require.NotContains(t, result, answer["channel"])
	require.NotContains(t, result, answer["review"])
	kept := keptConversation(t, ro, id, session, 1)
	require.NotContains(t, kept.SessionFile, answer["channel"])
	require.NotContains(t, kept.SessionFile, answer["review"])
}

func TestPiPermissionSiteRechecksServerAccess(t *testing.T) {
	h := newPiHarness(t)
	ctx, ro := t.Context(), h.router
	ro.cfg.Relay.Enabled = true
	const site = "https://recipes.example.com"
	id := createArtifact(t, ro, map[string]any{"title": "Recipe book", "body": "<h1>Recipes</h1>"})
	turn := requestPermission(t, h, id, startSessionFor(t, ro, id), "Look up recipes by ingredient.")
	// The same site approval acquires a second consequence when the owner
	// enables server requests in another tab.
	first := turn.decision(t, "allow")
	require.NotContains(t, turn.card(t), "change or delete data")
	db := ro.cfg.Store.(*store.SQLiteStore)
	require.NoError(t, db.SetRelayGrant(ctx, defaultOwnerID, id, store.RelayGrant{Allowed: true}))
	require.Contains(t, turn.card(t), "change or delete data")
	second := turn.decision(t, "allow")
	require.NotEqual(t, first["review"], second["review"])
	require.Equal(t, http.StatusConflict, doJSON(t, ro, http.MethodPost, turn.path, first).Code)

	// Destination policy is outside the database revision but still affects
	// the disclosure. Changing it requires a fresh decision too.
	ro.cfg.Relay.OperatorDenyOrigins = []string{site}
	require.NotContains(t, turn.card(t), "change or delete data")
	require.Equal(t, http.StatusConflict, doJSON(t, ro, http.MethodPost, turn.path, second).Code)
	a, err := db.GetArtifact(ctx, defaultOwnerID, id)
	require.NoError(t, err)
	require.Empty(t, a.NetworkAllowlist)
	require.Equal(t, http.StatusNoContent, doJSON(t, ro, http.MethodPost, turn.path, turn.decision(t, "decline")).Code)
	turn.settle(t)
}

func TestPiPermissionRechecksOwnerRevisionAndSource(t *testing.T) {
	h := newPiHarness(t)
	ro := h.router
	id := createArtifact(t, ro, map[string]any{"title": "Recipe book", "body": "<h1>Recipes</h1>"})
	session := startSessionFor(t, ro, id)
	s := ro.cfg.Agent.Get(defaultOwnerID, session)
	turn := requestPermission(t, h, id, session, "Look up recipes by ingredient.")
	const site = "https://recipes.example.com"
	card := turn.card(t)
	require.Contains(t, strings.ReplaceAll(card, "<wbr>", ""), site)
	answer := turn.decision(t, "allow")
	require.NotEmpty(t, answer["review"])
	for _, tc := range []struct {
		key   string
		value any
		want  int
	}{
		{"channel", "", http.StatusForbidden}, {"channel", ro.tokens.ArtifactChannel(id, 42), http.StatusForbidden},
		{"channel", ro.tokens.ArtifactChannel("different", defaultOwnerID), http.StatusForbidden},
		{"action", "patch", http.StatusBadRequest}, {"action", "reconcile", http.StatusBadRequest},
		{"revision", 0, http.StatusBadRequest}, {"revision", 2, http.StatusConflict},
		{"review", "", http.StatusConflict}, {"review", "different", http.StatusConflict},
		{"origin", "https://other.example", http.StatusBadRequest}, {"permission", "downloads", http.StatusBadRequest},
	} {
		bad := maps.Clone(answer)
		bad[tc.key] = tc.value
		w := doJSON(t, ro, http.MethodPost, turn.path, bad)
		require.Equal(t, tc.want, w.Code, "%s=%v returned %s", tc.key, tc.value, w.Body.String())
	}
	raw, err := json.Marshal(answer)
	require.NoError(t, err)
	for _, extra := range []string{`"action":"decline",`, `"Action":"decline",`, `"review":"",`} {
		r := httptest.NewRequest(http.MethodPost, turn.path, strings.NewReader("{"+extra+string(raw[1:])))
		r.Header.Set("Authorization", authHeader())
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		ro.ServeHTTP(w, r)
		require.Equal(t, http.StatusBadRequest, w.Code)
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		r := httptest.NewRequest(method, turn.path, bytes.NewReader(raw))
		r.Header.Set("Authorization", authHeader())
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", ro.cfg.RenderOrigin)
		r.Header.Set("Sec-Fetch-Site", "same-site")
		w := httptest.NewRecorder()
		ro.ServeHTTP(w, r)
		require.Equal(t, http.StatusForbidden, w.Code)
		require.NotContains(t, w.Body.String(), site)
	}
	// Even changing away and back invalidates the first tab's button.
	_, err = s.SetStatePrivate(t.Context(), true)
	require.NoError(t, err)
	_, err = s.SetStatePrivate(t.Context(), false)
	require.NoError(t, err)
	w := doJSON(t, ro, http.MethodPost, turn.path, answer)
	require.Equal(t, http.StatusConflict, w.Code)
	require.Contains(t, w.Body.String(), "permission_changed")
	refreshed := turn.decision(t, "allow")
	require.NotEqual(t, answer["review"], refreshed["review"])
	require.NoError(t, ro.cfg.Store.SetOriginDecision(t.Context(), defaultOwnerID, id, site, store.DecisionBlock, "user"))
	w = doJSON(t, ro, http.MethodPost, turn.path, refreshed)
	require.Equal(t, http.StatusConflict, w.Code)
	require.NotContains(t, turn.card(t), `value="allow"`)
	w = doJSON(t, ro, http.MethodPost, turn.path, turn.decision(t, "continue"))
	require.Equal(t, http.StatusNoContent, w.Code)
	turn.settle(t)
	state, err := ro.cfg.Store.ArtifactPermissions(t.Context(), defaultOwnerID, id, site, "")
	require.NoError(t, err)
	require.Equal(t, store.DecisionBlock, state.SiteDecision)

	camera := requestPermission(t, h, id, session, "Use the camera to scan a recipe.")
	defer camera.unsubscribe()
	cameraAnswer := camera.decision(t, "allow")
	w = doJSON(t, ro, http.MethodPatch, "/api/artifacts/"+id, map[string]any{
		"body": "<h1>Another version</h1>", "expected_source_revision": state.Artifact.SourceRevision,
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	ro.cfg.Actions = testActionRunner(t)
	ro.cfg.Blob = unavailablePermissionBlob{ro.cfg.Blob}
	w = doJSON(t, ro, http.MethodPost, camera.path, cameraAnswer)
	require.Equal(t, http.StatusConflict, w.Code)
	require.Contains(t, w.Body.String(), "permission_changed")
	require.NotContains(t, camera.card(t), `value="allow"`)
	require.NoError(t, s.Abort(t.Context()))
	require.Equal(t, http.StatusConflict, doJSON(t, ro, http.MethodPost, camera.path, cameraAnswer).Code)
	a, err := ro.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.False(t, a.CameraApproved)
	require.Empty(t, a.NetworkAllowlist)
	keptConversation(t, ro, id, session, 2)
}

func TestPiPermissionStopAfterSave(t *testing.T) {
	turn, _ := savedPermissionAwaitingDelivery(t, newPiHarness(t))
	defer turn.unsubscribe()
	s := turn.router.cfg.Agent.Get(defaultOwnerID, turn.session)
	require.NoError(t, s.Abort(t.Context()))
	a, err := turn.router.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, turn.artifact)
	require.NoError(t, err)
	require.True(t, a.DownloadsApproved)
	body := turn.card(t)
	require.Contains(t, body, "Permission was saved before the request stopped.")
	require.NotContains(t, body, "Permission request cancelled")
	require.NotContains(t, body, `value="reconcile"`)
	keptConversation(t, turn.router, turn.artifact, turn.session, 1)
}

func savedPermissionAwaitingDelivery(t *testing.T, h *piHarness) (permissionTurn, map[string]any) {
	t.Helper()
	ro := h.router
	id := createArtifact(t, ro, map[string]any{"title": "Recipe book", "body": "<h1>Recipes</h1>"})
	session := startSessionFor(t, ro, id)
	turn := requestPermission(t, h, id, session, "Let me download my recipes.")
	s := ro.cfg.Agent.Get(defaultOwnerID, session)
	original := turn.decision(t, "allow")
	// Model the browser disconnecting after the store has committed the
	// choice, before the Pi process receives the acknowledgment.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := s.ResolveInteraction(ctx, turn.id, 1, agent.InteractionPermission,
		func(ctx context.Context, current agent.Interaction) (agent.InteractionCompletion, error) {
			card, err := ro.permissionCard(ctx, s, current)
			require.NoError(t, err)
			require.Equal(t, original["review"], card.Review)
			require.NoError(t, ro.cfg.Store.ApprovePermission(ctx, defaultOwnerID, id, "downloads", "", card.storeRevision))
			cancel()
			return agent.PermissionSaved(true), nil
		})
	require.ErrorIs(t, err, agent.ErrInteractionDeliveryPending)
	require.Contains(t, turn.card(t), `value="reconcile"`)
	require.NotContains(t, turn.card(t), `value="allow"`)
	return turn, original
}

func TestPiPermissionReconcileAfterRevocation(t *testing.T) {
	h := newPiHarness(t)
	turn, original := savedPermissionAwaitingDelivery(t, h)
	ro, id := turn.router, turn.artifact
	w := doJSON(t, ro, http.MethodPatch, "/api/artifacts/"+id, map[string]any{"downloads_approved": false})
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, http.StatusConflict, doJSON(t, ro, http.MethodPost, turn.path, original).Code)
	retry := turn.decision(t, "reconcile")
	retry["revision"] = 2
	ro.cfg.Actions = testActionRunner(t)
	ro.cfg.Blob = unavailablePermissionBlob{ro.cfg.Blob}
	w = doJSON(t, ro, http.MethodPost, turn.path, retry)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	turn.settle(t)
	a, err := ro.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.False(t, a.DownloadsApproved)
	require.NotContains(t, turn.card(t), "Allowed")
	require.Contains(t, turn.card(t), "Permission was withdrawn.")
	tool := strings.Join(h.llm.messagesInRole("tool"), "\n")
	require.Contains(t, tool, "withdrawn")
	require.NotContains(t, tool, "Jigsmith confirmed this permission")
	keptConversation(t, ro, id, turn.session, 1)
}

func TestPiPermissionInventoryPrivate(t *testing.T) {
	h := newPiHarness(t)
	ro := h.router
	ctx := t.Context()
	rt := withPlatformInference(t, ro)
	account := enablePickerAccount(t, ro)
	ro.cfg.Relay.SchedulesEnabled = true
	id := createArtifact(t, ro, map[string]any{"title": "Recipe book", "body": "<h1>Source marker</h1>"})
	db := ro.cfg.Store.(*store.SQLiteStore)
	require.NoError(t, db.SetState(ctx, store.OwnerID(defaultOwnerID), id, store.ViewerID(defaultOwnerID), "saved-key-marker", "saved-value-marker"))
	_, err := ro.cfg.Connections.Grant(ctx, defaultOwnerID, id, connectors.GrantRequest{ConnectionID: account.ID})
	require.NoError(t, err)
	require.NoError(t, db.PutRelaySchedule(ctx, store.RelaySchedule{
		ArtifactID: id, ViewerID: defaultOwnerID, ID: "schedule-marker", Enabled: true, IntervalSeconds: 3600,
		URL: "https://reading.example.test/secret-path?value=private", StateKey: "schedule-state-marker",
	}, 1))
	for i := range store.PermissionPageSize + 1 {
		require.NoError(t, db.SetOriginDecision(ctx, defaultOwnerID, id, fmt.Sprintf("https://site%02d.example", i), store.DecisionAllow, "user"))
	}
	require.NoError(t, db.SetOriginDecision(ctx, defaultOwnerID, id, "https://blocked.example", store.DecisionBlock, "runtime"))
	require.NoError(t, db.UpdateArtifact(ctx, defaultOwnerID, id, map[string]any{
		"agent_state_private": true, "share_state_mode": "shared", "network_unrestricted": true, "share_attribution": "hide",
		"camera_approved": true,
	}))
	session := startSessionFor(t, ro, id)
	s := ro.cfg.Agent.Get(defaultOwnerID, session)
	events, unsubscribe, _ := s.Subscribe()
	defer unsubscribe()
	w := doJSON(t, ro, http.MethodPost, "/api/agent/sessions/"+session+"/prompt", map[string]string{"message": "Check artifact permissions"})
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	awaitEvent(t, events, func(line string) bool { return strings.Contains(line, `"agent_settled"`) }, "Pi to inspect permissions")
	var result string
	for _, tool := range h.llm.messagesInRole("tool") {
		if strings.Contains(tool, "Current artifact permissions") {
			result = tool
			break
		}
	}
	require.NotEmpty(t, result)
	for _, forbidden := range []string{account.ID, "Reading list", "private-picker-secret", "reading.example.test",
		"schedule-marker", "secret-path", "schedule-state-marker", "saved-key-marker", "saved-value-marker", "Source marker",
		"platform-secret", "chat-model-x", "judge-model-y", "payer", "source_revision", "version_seq", "owner_id", "viewer_id"} {
		require.NotContains(t, result, forbidden)
	}
	for _, want := range []string{
		`"next_page":1`, `"network_unrestricted":true`, `"shared_data":true`, `"share_attribution":"hide"`,
		`"private_state":true`, `"agent_state_private":true`, `"state_write":"private"`, `"action_policy":"private"`,
		`"direct_open":false`, `"camera":{"approved":true,"status":"unavailable"}`, `"connections_linked":true`,
		`"scheduled_refresh":true`, `"ai_pending":true`, `"ai_available":false`,
	} {
		require.Contains(t, result, want)
	}
	require.Equal(t, store.PermissionPageSize, strings.Count(result, `"decision":"allow"`))
	require.NotContains(t, result, "blocked.example")
	require.NotContains(t, result, "https://site32.example")
	require.Zero(t, rt.calls())
	require.Zero(t, rt.lookups)

	// Unlinking an account does not remove the retained private-frame policy.
	require.NoError(t, ro.cfg.Connections.Ungrant(ctx, defaultOwnerID, id, account.ID))
	_, err = s.SetStatePrivate(ctx, false)
	require.NoError(t, err)
	inspect := func(origin string) *permissionAssessment {
		p, err := ro.assessPermissions(ctx, s, origin, "")
		require.NoError(t, err)
		return p
	}
	p := inspect("https://blocked.example")
	require.False(t, p.ConnectionsLinked)
	require.False(t, p.DirectOpen)
	require.True(t, p.AgentStatePrivate)
	require.False(t, p.PrivateState)
	require.Equal(t, "denied", p.Permissions["site"].Status)
	require.True(t, p.Sites[0].Direct)
	require.False(t, p.Sites[0].RelayEligible)
	const site = "https://recipes.example.com"
	require.Equal(t, "ask", inspect(site).Permissions["site"].Status)
	ro.cfg.Relay.OperatorDenyOrigins = []string{site}
	require.Equal(t, "covered", inspect(site).Permissions["site"].Status)
	require.NoError(t, db.SetOriginDecision(ctx, defaultOwnerID, id, site, store.DecisionAllow, "user"))
	require.False(t, inspect(site).Sites[0].RelayEligible)
	ro.cfg.Relay.OperatorDenyOrigins = nil
	require.True(t, inspect(site).Sites[0].RelayEligible)
	require.Equal(t, "unavailable", inspect(ro.cfg.AppOrigin).Permissions["site"].Status)
	require.Equal(t, "unavailable", inspect(ro.cfg.RenderOrigin).Permissions["site"].Status)
	kept := keptConversation(t, ro, id, session, 1)
	require.NotContains(t, kept.SessionFile, "saved-value-marker")
	require.NotContains(t, kept.SessionFile, "private-picker-secret")
}

func TestPiPermissionAIAndRelayConsent(t *testing.T) {
	h := newPiHarness(t)
	ro := h.router
	ctx := t.Context()
	rt := withPlatformInference(t, ro)
	ro.cfg.Relay.Enabled = true
	ro.cfg.Relay.SchedulesEnabled = true
	id := createArtifact(t, ro, map[string]any{"title": "Recipe book", "body": "<h1>Recipes</h1>"})
	session := startSessionFor(t, ro, id)
	s := ro.cfg.Agent.Get(defaultOwnerID, session)
	ai := requestPermission(t, h, id, session, "Suggest substitutions with AI.")
	body := ai.card(t)
	require.Contains(t, body, "Jigsmith allowance")
	require.Contains(t, body, "saved data")
	require.NotContains(t, body, "platform-secret")
	require.Zero(t, rt.lookups)
	first := ai.decision(t, "allow")
	// A different AI disclosure invalidates the open card.
	available := ro.cfg.Inference.Availability(ctx, defaultOwnerID)
	require.True(t, available.Complete)
	require.Equal(t, http.StatusConflict, doJSON(t, ro, http.MethodPost, ai.path, first).Code)
	w := doJSON(t, ro, http.MethodPost, ai.path, ai.decision(t, "allow"))
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	ai.settle(t)
	p, err := ro.assessPermissions(ctx, s, "", "")
	require.NoError(t, err)
	require.True(t, p.AIAvailable && p.AIComplete && p.AIDecide && p.AIImages)
	require.False(t, p.AIPending)
	require.True(t, p.Permissions["ai"].Approved)
	require.False(t, p.Permissions["relay"].Approved)
	require.False(t, p.ConnectionsEnabled)
	require.True(t, p.SchedulesEnabled)
	require.Contains(t, p.Reviews, "schedules")
	require.Zero(t, rt.calls())
	relay := requestPermission(t, h, id, session, "Use server requests for recipe search.")
	require.Contains(t, relay.card(t), "change or delete data")
	w = doJSON(t, ro, http.MethodPost, relay.path, relay.decision(t, "allow"))
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	relay.settle(t)
	db := ro.cfg.Store.(*store.SQLiteStore)
	owner, err := db.GetRelayGrant(ctx, defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, owner.Allowed)
	recipient, err := db.GetRelayGrant(ctx, 9, id)
	require.NoError(t, err)
	require.False(t, recipient.Allowed)
	require.NoError(t, db.SetRelayGrant(ctx, defaultOwnerID, id, store.RelayGrant{}))
	p, err = ro.assessPermissions(ctx, s, "", "")
	require.NoError(t, err)
	require.Equal(t, "denied", p.Permissions["relay"].Status)
	require.True(t, p.Permissions["ai"].Approved)
	a, err := db.GetArtifact(ctx, defaultOwnerID, id)
	require.NoError(t, err)
	require.Empty(t, a.NetworkAllowlist)
	require.Empty(t, a.ShareGrantCount)

	// An origin is a separate decision even when the viewer has just
	// approved and revoked relay. A site grant cannot re-enable relay.
	site := requestPermission(t, h, id, session, "Look up recipes by ingredient.")
	w = doJSON(t, ro, http.MethodPost, site.path, site.decision(t, "allow"))
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	site.settle(t)
	a, err = db.GetArtifact(ctx, defaultOwnerID, id)
	require.NoError(t, err)
	require.Equal(t, []string{"https://recipes.example.com"}, a.NetworkAllowlist)
	owner, err = db.GetRelayGrant(ctx, defaultOwnerID, id)
	require.NoError(t, err)
	require.False(t, owner.Allowed)
	keptConversation(t, ro, id, session, 3)
}

func TestPiPermissionPagingPastOmittedOrigins(t *testing.T) {
	h := newPiHarness(t)
	ro, ctx := h.router, t.Context()
	const allowed = "https://z.example"
	id := createArtifact(t, ro, map[string]any{"title": "Recipe book", "body": "<h1>Recipes</h1>"})
	a, err := ro.cfg.Store.GetArtifact(ctx, defaultOwnerID, id)
	require.NoError(t, err)
	setup := &store.ArtifactSetup{Agent: "Library builder"}
	// The source scanner includes remote HTTP references even though
	// Jigsmith cannot approve them. They sort before approved HTTPS sites.
	for i := range store.PermissionPageSize {
		setup.Sites = append(setup.Sites, fmt.Sprintf("http://hidden%02d.example", i))
	}
	_, err = ro.cfg.Store.CommitVersion(ctx, defaultOwnerID, id, store.VersionChange{
		CheckOnly: true, ExpectedSourceRevision: &a.SourceRevision, Setup: setup,
	})
	require.NoError(t, err)
	require.NoError(t, ro.cfg.Store.SetOriginDecision(ctx, defaultOwnerID, id, allowed, store.DecisionAllow, "user"))
	s := ro.cfg.Agent.Get(defaultOwnerID, startSessionFor(t, ro, id))
	read := func(page uint64) permissionReport {
		t.Helper()
		after, ok := s.PermissionPage(page)
		require.True(t, ok)
		v, err := ro.permissionInventory(ctx, s, "")
		require.NoError(t, err)
		require.NoError(t, ro.permissionSitePage(ctx, s, v, after))
		report := v.permissionReport
		raw, err := json.Marshal(report)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "hidden")
		return report
	}
	first := read(0)
	require.Empty(t, first.Sites)
	require.True(t, first.Omitted)
	require.NotZero(t, first.NextPage)
	next := read(first.NextPage)
	require.Equal(t, []permissionSite{{Origin: allowed, Decision: store.DecisionAllow, Direct: true}}, next.Sites)
	require.Zero(t, next.NextPage)
}
