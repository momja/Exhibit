package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/secrets"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOwnerConnectionChangesDoNotAuthorizeRecipientRelay(t *testing.T) {
	ro := newTestRouter(t)
	ro.cfg.Relay.Enabled = true
	s := ro.cfg.Store.(*store.SQLiteStore)
	ro.cfg.Connections = connectors.New(connectors.Config{CustomEnabled: true, Store: s, Box: ro.cfg.Secrets})
	ro.cfg.ConnectionPolicy = ro.cfg.Connections
	ctx := context.Background()
	owner, err := s.UpsertUser(ctx, "custody-owner", "owner@example.test")
	require.NoError(t, err)
	require.EqualValues(t, 1, owner.ID)
	recipient, err := s.UpsertUser(ctx, "custody-recipient", "recipient@example.test")
	require.NoError(t, err)
	id := createOwnArtifact(t, ro)
	_, err = s.CreateGrant(ctx, owner.ID, id, recipient.ID)
	require.NoError(t, err)
	for _, origin := range []string{"https://api.example.test", "https://old.example.test", "https://new.example.test"} {
		require.NoError(t, s.SetOriginDecision(ctx, owner.ID, id, origin, store.DecisionAllow, "test"))
	}
	connection, err := ro.cfg.Connections.Create(ctx, owner.ID, connectors.CreateRequest{Name: "Shared API", Recipe: "bearer", Origin: "https://api.example.test", Secret: "shared-secret"}, connectors.UnlimitedLimits())
	require.NoError(t, err)
	grant := connectors.GrantRequest{ConnectionID: connection.ID, PermittedEgress: []string{"https://old.example.test"}}
	_, err = ro.cfg.Connections.Grant(ctx, owner.ID, id, grant)
	require.NoError(t, err)
	grants, err := ro.cfg.Connections.Grants(ctx, recipient.ID, id)
	require.NoError(t, err)
	assert.Empty(t, grants, "sharing a tool never delegates account access")
	a, err := s.GetArtifactReadableBy(ctx, store.ViewerID(recipient.ID), id)
	require.NoError(t, err)
	before, err := ro.relayPolicy(ctx, recipient.ID, a)
	require.NoError(t, err)
	require.NoError(t, s.RetainSharedConnectionDataPolicies(ctx, recipient.ID, id))
	after, err := ro.relayPolicy(ctx, recipient.ID, a)
	require.NoError(t, err)
	assert.Equal(t, before, after, "owner grants must not enter a recipient’s relay policy")

	grant.PermittedEgress = []string{"https://new.example.test"}
	_, err = ro.cfg.Connections.Grant(ctx, owner.ID, id, grant)
	require.NoError(t, err)
	before, err = ro.relayPolicy(ctx, recipient.ID, a)
	require.NoError(t, err)
	require.NoError(t, s.RetainSharedConnectionDataPolicies(ctx, recipient.ID, id))
	after, err = ro.relayPolicy(ctx, recipient.ID, a)
	require.NoError(t, err)
	assert.Equal(t, before, after, "recording a duplicate provenance copy does not invalidate its host")

	require.NoError(t, ro.cfg.Connections.Revoke(ctx, owner.ID, connection.ID))
	before, err = ro.relayPolicy(ctx, recipient.ID, a)
	require.NoError(t, err)
	require.NoError(t, ro.cfg.Connections.ClearData(ctx, owner.ID, id))
	after, err = ro.relayPolicy(ctx, recipient.ID, a)
	require.NoError(t, err)
	assert.Equal(t, before, after, "owner reset cannot alter the recipient's retained provenance")
}

// Exh-3qkq: a deploy restarts the server while pages stay open. The policy
// token such a page sends with each save was signed before the restart and
// still has to match afterwards, or every open page's next save is refused.
func TestRelayPolicySurvivesARestart(t *testing.T) {
	ro := newTestRouter(t)
	id := createArtifact(t, ro, map[string]any{"body": "<p>water</p>"})
	policy, err := ro.relayPolicy(t.Context(), defaultOwnerID, mustArtifact(t, ro, id))
	require.NoError(t, err)
	save := func(server *Router) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPut, "/api/artifacts/"+id+"/state", strings.NewReader(`{"key":"water","value":"4"}`))
		r.Header.Set("Authorization", authHeader())
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Jigsmith-Relay-Policy", policy)
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		return w
	}

	restarted := save(NewRouter(ro.cfg))
	assert.Equal(t, http.StatusNoContent, restarted.Code, restarted.Body.String())

	// The key comes from the server secret, so a server with another secret
	// still refuses the old page.
	other, err := secrets.Load("another-secret", "")
	require.NoError(t, err)
	cfg := ro.cfg
	cfg.Secrets = other
	moved := save(NewRouter(cfg))
	assert.Equal(t, http.StatusConflict, moved.Code)
	assert.Contains(t, moved.Body.String(), "relay_policy_changed")
}
