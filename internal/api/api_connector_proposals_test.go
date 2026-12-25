package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func enableAPIProposals(ro *Router) {
	ro.cfg.Relay.Enabled = true
	ro.cfg.Connections = connectors.New(connectors.Config{CustomEnabled: true, Store: ro.cfg.Store.(*store.SQLiteStore), Box: ro.cfg.Secrets})
}

func TestAPIProposalScope(t *testing.T) {
	ro, registry := newScopedTestRouter(t)
	enableAPIProposals(ro)
	id := createArtifact(t, ro, map[string]any{"title": "App", "body": counterBody})
	other := createArtifact(t, ro, map[string]any{"title": "Other", "body": counterBody})
	grant, err := registry.Issue(1, id, "")
	require.NoError(t, err)
	spec := map[string]any{"name": "Weather", "origin": "https://api.weather.example.com", "auth": "api-key", "header": "X-API-Key", "reason": "Show weather"}
	path := "/api/artifacts/" + id + "/agent-api-proposals"
	w := doWithToken(t, ro, http.MethodPost, path, grant.Token(), spec)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	var first struct {
		Proposal connectors.APIProposal `json:"proposal"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &first))
	require.Equal(t, "pending", first.Proposal.State)
	w = doWithToken(t, ro, http.MethodPost, path, grant.Token(), spec)
	assert.Contains(t, w.Body.String(), first.Proposal.ID)
	w = doWithToken(t, ro, http.MethodPost, "/api/artifacts/"+other+"/agent-api-proposals", grant.Token(), spec)
	assert.Equal(t, http.StatusForbidden, w.Code)
	spec["secret"] = "should-never-be-accepted"
	w = doWithToken(t, ro, http.MethodPost, path, grant.Token(), spec)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.NotContains(t, w.Body.String(), "should-never-be-accepted")
	connections, err := ro.cfg.Connections.List(context.Background(), 1)
	require.NoError(t, err)
	assert.Empty(t, connections)
}

func askMockAPIConnector(t *testing.T, h *piHarness) (session, artifact, requestID string, events <-chan agent.StreamEvent, unsubscribe func()) {
	t.Helper()
	enableAPIProposals(h.router)
	artifact = createArtifact(t, h.router, map[string]any{"title": "Weather", "body": counterBody})
	session = startSessionFor(t, h.router, artifact)
	events, unsubscribe, _ = h.router.cfg.Agent.Get(defaultOwnerID, session).Subscribe()
	w := doJSON(t, h.router, http.MethodPost, "/api/agent/sessions/"+session+"/prompt", map[string]string{"message": "mock-propose-api-connector"})
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	seen := awaitEvent(t, events, func(line string) bool { return strings.Contains(line, `"jigsmith_interaction"`) }, "API proposal")
	var event struct {
		RequestID string `json:"requestId"`
	}
	require.NoError(t, json.Unmarshal([]byte(seen[len(seen)-1]), &event))
	require.NotEmpty(t, event.RequestID)
	return session, artifact, event.RequestID, events, unsubscribe
}

func TestAPIConnectorPrivateApprovalRoundTrip(t *testing.T) {
	for _, approve := range []bool{true, false} {
		t.Run(map[bool]string{true: "approve", false: "deny"}[approve], func(t *testing.T) {
			h := newPiHarness(t)
			session, artifact, requestID, events, unsubscribe := askMockAPIConnector(t, h)
			defer unsubscribe()
			path := "/api/agent/sessions/" + session + "/interactions/" + requestID
			w := doJSON(t, h.router, http.MethodGet, path, nil)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), "https://api.weather.example.com")
			assert.Contains(t, w.Body.String(), `type="password"`)
			assert.NotContains(t, w.Body.String(), `checked`)
			secret := "private-connector-key-only-in-http"
			if approve {
				reviewed := cardReview(t, doJSON(t, h.router, http.MethodGet, path, nil).Body.String())
				for _, bad := range []map[string]any{
					{"revision": 1, "action": "approve", "answers": []any{}},
					{"revision": 1, "action": "deny", "secret": secret},
					{"revision": 1, "action": "reconcile", "secret": secret},
					{"revision": 1, "action": "reconcile"},
					{"revision": 1, "action": "approve", "secret": secret},
					{"revision": 1, "action": "approve", "trusted_origin": "https://evil.example", "secret": secret},
					{"revision": 1, "action": "approve", "trusted_origin": "https://api.weather.example.com", "review": reviewed},
					{"revision": 1, "action": "approve", "trusted_origin": "https://api.weather.example.com", "secret": "sk-proj-fake-key-for-the-wrong-domain"},
					{"revision": 0, "action": "approve", "trusted_origin": "https://api.weather.example.com", "secret": secret},
				} {
					w = doJSON(t, h.router, http.MethodPost, path, bad)
					assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
					assert.NotContains(t, w.Body.String(), secret)
				}
			}
			body := map[string]any{"revision": 1, "action": "deny"}
			if approve {
				body["action"] = "approve"
				body["secret"] = secret
				body["trusted_origin"] = "https://api.weather.example.com"
				body["review"] = cardReview(t, doJSON(t, h.router, http.MethodGet, path, nil).Body.String())
			}
			grant, err := h.router.cfg.AgentCredentials.Issue(defaultOwnerID, artifact, session)
			require.NoError(t, err)
			w = doWithToken(t, h.router, http.MethodPost, path, grant.Token(), body)
			assert.Equal(t, http.StatusForbidden, w.Code)
			w = doJSON(t, h.router, http.MethodPost, path, body)
			require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
			settles(t, events, 1)
			w = doJSON(t, h.router, http.MethodPost, path, body)
			assert.Equal(t, http.StatusConflict, w.Code)
			connections, err := h.router.cfg.Connections.List(context.Background(), defaultOwnerID)
			require.NoError(t, err)
			if approve {
				require.Len(t, connections, 1)
			} else {
				assert.Empty(t, connections)
			}
			grants, err := h.router.cfg.Store.(*store.SQLiteStore).ListConnectionGrants(context.Background(), defaultOwnerID, artifact)
			require.NoError(t, err)
			saved, err := h.router.cfg.Store.GetArtifact(context.Background(), defaultOwnerID, artifact)
			require.NoError(t, err)
			if approve {
				require.Len(t, grants, 1)
				assert.Equal(t, connections[0].ID, grants[0].ConnectionID)
				assert.Equal(t, []string{"https://api.weather.example.com"}, saved.NetworkAllowlist)
			} else {
				assert.Empty(t, grants)
				assert.Empty(t, saved.NetworkAllowlist)
			}
			w = doJSON(t, h.router, http.MethodGet, path, nil)
			assert.NotContains(t, w.Body.String(), secret)
			assert.NotContains(t, w.Body.String(), `type="password"`)
			s := h.router.cfg.Agent.Get(defaultOwnerID, session)
			replay, cancelReplay, _ := s.Subscribe()
			defer cancelReplay()
			for {
				select {
				case line := <-replay:
					assert.NotContains(t, string(line.Data), secret)
				default:
					goto drained
				}
			}
		drained:
			closeAndWait(t, h.router, session)
			history := keptConversation(t, h.router, artifact, session, 1)
			assert.NotContains(t, history.SessionFile, secret)
			h.llm.mu.Lock()
			defer h.llm.mu.Unlock()
			raw, err := json.Marshal(h.llm.turns)
			require.NoError(t, err)
			assert.NotContains(t, string(raw), secret)
		})
	}
}

// A different waiter/session can decide the durable proposal first. Continue
// reads that decision even when this live waiter has not attempted delivery.
func TestAPIConnectorReconcileReadsExistingDecision(t *testing.T) {
	for _, removed := range []bool{false, true} {
		t.Run(map[bool]string{false: "approved", true: "removed"}[removed], func(t *testing.T) {
			h := newPiHarness(t)
			session, artifact, requestID, events, unsubscribe := askMockAPIConnector(t, h)
			defer unsubscribe()
			s := h.router.cfg.Agent.Get(defaultOwnerID, session)
			interaction, ok := s.Interaction(requestID)
			require.True(t, ok)
			ctx := context.Background()
			proposal, err := h.router.cfg.Connections.GetAPIProposal(ctx, defaultOwnerID, artifact, interaction.ProposalID)
			require.NoError(t, err)
			proposal, err = h.router.cfg.Connections.ResolveAPIProposal(ctx, defaultOwnerID, artifact, proposal.ID, true, proposal.Spec.Origin, "private-http-adapter-key", proposal.Review, connectors.UnlimitedLimits())
			require.NoError(t, err)
			if removed {
				require.NoError(t, h.router.cfg.Connections.Revoke(ctx, defaultOwnerID, proposal.ConnectionID))
			}
			path := "/api/agent/sessions/" + session + "/interactions/" + requestID
			w := doJSON(t, h.router, http.MethodGet, path, nil)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), "Continue")
			assert.NotContains(t, w.Body.String(), `type="password"`)
			w = doJSON(t, h.router, http.MethodPost, path, map[string]any{"revision": 1, "action": "reconcile"})
			require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
			settles(t, events, 1)
			w = doJSON(t, h.router, http.MethodGet, path, nil)
			if removed {
				assert.Contains(t, w.Body.String(), "connection was removed")
			} else {
				assert.Contains(t, w.Body.String(), "can use this connection")
			}
			assert.NotContains(t, w.Body.String(), "Continue")
			connections, err := h.router.cfg.Connections.List(ctx, defaultOwnerID)
			require.NoError(t, err)
			assert.Len(t, connections, map[bool]int{false: 1, true: 0}[removed])
		})
	}
}

// An approval unlinked before the agent hears of it must not be reported as
// usable, and the card must offer the link rather than claim success.
func TestAPIConnectorReconcileAfterUnlink(t *testing.T) {
	h := newPiHarness(t)
	session, artifact, requestID, events, unsubscribe := askMockAPIConnector(t, h)
	defer unsubscribe()
	ctx := context.Background()
	interaction, ok := h.router.cfg.Agent.Get(defaultOwnerID, session).Interaction(requestID)
	require.True(t, ok)
	proposal, err := h.router.cfg.Connections.GetAPIProposal(ctx, defaultOwnerID, artifact, interaction.ProposalID)
	require.NoError(t, err)
	proposal, err = h.router.cfg.Connections.ResolveAPIProposal(ctx, defaultOwnerID, artifact, interaction.ProposalID, true, "https://api.weather.example.com", "private-key", proposal.Review, connectors.UnlimitedLimits())
	require.NoError(t, err)
	require.NoError(t, h.router.cfg.Connections.Ungrant(ctx, defaultOwnerID, artifact, proposal.ConnectionID))
	path := "/api/agent/sessions/" + session + "/interactions/" + requestID
	w := doJSON(t, h.router, http.MethodPost, path, map[string]any{"revision": 1, "action": "reconcile"})
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	settles(t, events, 1)
	w = doJSON(t, h.router, http.MethodGet, path, nil)
	assert.Contains(t, w.Body.String(), "use this connection yet")
	assert.Contains(t, w.Body.String(), "connection="+proposal.ConnectionID+"#connection-access")
	assert.NotContains(t, w.Body.String(), "data-connected")
}

func TestAPIConnectorCardForSavedAccountAndConflict(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(map[bool]string{false: "saved", true: "conflict"}[conflict], func(t *testing.T) {
			h := newPiHarness(t)
			enableAPIProposals(h.router)
			ctx := context.Background()
			header := "X-API-Key"
			if conflict {
				header = "X-Other-Key"
			}
			account, err := h.router.cfg.Connections.Create(ctx, defaultOwnerID, connectors.CreateRequest{Name: "My weather", Recipe: "api-key", Origin: "https://api.weather.example.com", Header: header, Secret: "saved-key"}, connectors.UnlimitedLimits())
			require.NoError(t, err)
			artifact := createArtifact(t, h.router, map[string]any{"title": "Weather", "body": counterBody})
			if conflict {
				_, err = h.router.cfg.Connections.Grant(ctx, defaultOwnerID, artifact, connectors.GrantRequest{ConnectionID: account.ID})
				require.NoError(t, err)
			}
			session := startSessionFor(t, h.router, artifact)
			events, unsubscribe, _ := h.router.cfg.Agent.Get(defaultOwnerID, session).Subscribe()
			defer unsubscribe()
			w := doJSON(t, h.router, http.MethodPost, "/api/agent/sessions/"+session+"/prompt", map[string]string{"message": "mock-propose-api-connector"})
			require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
			seen := awaitEvent(t, events, func(line string) bool { return strings.Contains(line, `"jigsmith_interaction"`) }, "API proposal")
			var event struct {
				RequestID string `json:"requestId"`
			}
			require.NoError(t, json.Unmarshal([]byte(seen[len(seen)-1]), &event))
			path := "/api/agent/sessions/" + session + "/interactions/" + event.RequestID
			card := doJSON(t, h.router, http.MethodGet, path, nil).Body.String()
			body := map[string]any{"revision": 1, "action": "approve", "trusted_origin": "https://api.weather.example.com"}
			if conflict {
				assert.Contains(t, card, "My weather")
				assert.NotContains(t, card, `type="submit"`)
				body["secret"] = "new-key"
				w = doJSON(t, h.router, http.MethodPost, path, body)
				assert.GreaterOrEqual(t, w.Code, 400, w.Body.String())
			} else {
				assert.Contains(t, card, "Uses your saved connection")
				assert.NotContains(t, card, `type="password"`)
				reviewed := cardReview(t, card)
				w = doJSON(t, h.router, http.MethodPost, path, body)
				require.Equal(t, http.StatusConflict, w.Code, "approval must echo the card's review")
				body["review"] = reviewed
				w = doJSON(t, h.router, http.MethodPost, path, body)
				require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
				settles(t, events, 1)
			}
			connections, err := h.router.cfg.Connections.List(ctx, defaultOwnerID)
			require.NoError(t, err)
			require.Len(t, connections, 1, "a refused approval leaves no new account")
			grants, err := h.router.cfg.Connections.Grants(ctx, defaultOwnerID, artifact)
			require.NoError(t, err)
			require.Len(t, grants, 1)
			assert.Equal(t, account.ID, grants[0].Connection.ID)
		})
	}
}

// Asking again reopens the durable proposal, not an earlier decision.
func TestAPIConnectorDecidedCardStaysDecided(t *testing.T) {
	p := &connectors.APIProposal{State: "pending"}
	settleProposal(agent.Interaction{}, p)
	assert.Equal(t, "pending", p.State)
	approved := agent.Interaction{DecisionCommitted: true, Decision: agent.InteractionCompleted}
	for _, later := range []string{"pending", "denied"} {
		p.State = later
		settleProposal(approved, p)
		assert.Equal(t, "approved", p.State, later)
		assert.False(t, p.Linked)
	}
	p.State = "approved"
	settleProposal(agent.Interaction{DecisionCommitted: true, Decision: agent.InteractionCancelled}, p)
	assert.Equal(t, "denied", p.State, "a later link does not rewrite a decline")
}

func cardReview(t *testing.T, card string) string {
	t.Helper()
	match := regexp.MustCompile(`data-review="([0-9a-f]+)"`).FindStringSubmatch(card)
	require.NotNil(t, match, card)
	return match[1]
}

// A card left open while the owner connects the account elsewhere has nothing
// left to approve, and a decline must not tell the agent it is unconnected.
func TestAPIConnectorLinkedElsewhereAndCrossSiteApproval(t *testing.T) {
	h := newPiHarness(t)
	session, artifact, requestID, events, unsubscribe := askMockAPIConnector(t, h)
	defer unsubscribe()
	ctx := context.Background()
	path := "/api/agent/sessions/" + session + "/interactions/" + requestID

	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"revision":1,"action":"deny"}`))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	h.router.ServeHTTP(w, req)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())

	account, err := h.router.cfg.Connections.Create(ctx, defaultOwnerID, connectors.CreateRequest{Name: "My weather", Recipe: "api-key", Origin: "https://api.weather.example.com", Header: "X-API-Key", Secret: "saved-key"}, connectors.UnlimitedLimits())
	require.NoError(t, err)
	_, err = h.router.cfg.Connections.Grant(ctx, defaultOwnerID, artifact, connectors.GrantRequest{ConnectionID: account.ID, ApproveOrigins: []string{"https://api.weather.example.com"}})
	require.NoError(t, err)
	card := doJSON(t, h.router, http.MethodGet, path, nil).Body.String()
	assert.Contains(t, card, "data-connected")
	assert.NotContains(t, card, `type="password"`)
	require.NoError(t, h.router.cfg.Connections.Ungrant(ctx, defaultOwnerID, artifact, account.ID))
	assert.Contains(t, doJSON(t, h.router, http.MethodGet, path, nil).Body.String(), "use this connection yet", "linking elsewhere settled the proposal for good")
	_, err = h.router.cfg.Connections.Grant(ctx, defaultOwnerID, artifact, connectors.GrantRequest{ConnectionID: account.ID, ApproveOrigins: []string{"https://api.weather.example.com"}})
	require.NoError(t, err)
	w = doJSON(t, h.router, http.MethodPost, path, map[string]any{"revision": 1, "action": "reconcile"})
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	settles(t, events, 1)
}

func TestAPIConnectorRefusesSitesTheOperatorKeepsOffTheRelay(t *testing.T) {
	h := newPiHarness(t)
	enableAPIProposals(h.router)
	artifact := createArtifact(t, h.router, map[string]any{"title": "Weather", "body": counterBody})
	spec := map[string]string{"name": "Weather", "origin": "https://api.weather.example.com", "auth": "bearer", "reason": "Show weather"}
	path := "/api/artifacts/" + artifact + "/agent-api-proposals"
	h.router.cfg.Relay.OperatorDenyOrigins = []string{"https://api.weather.example.com"}
	w := doJSON(t, h.router, http.MethodPost, path, spec)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	h.router.cfg.Relay.OperatorDenyOrigins = nil
	w = doJSON(t, h.router, http.MethodPost, path, spec)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
}
