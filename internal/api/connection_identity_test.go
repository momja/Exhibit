package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/momja/Exhibit/internal/connectors"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/require"
)

func TestConnectionBindingsKeepTheirPinnedService(t *testing.T) {
	ctx := t.Context()
	ro := newTestRouter(t)
	ro.cfg.Relay.Enabled = true
	st := ro.cfg.Store.(*store.SQLiteStore)
	id := createOwnArtifact(t, ro)
	account := &store.ConnectionRecord{
		ID: "original", Name: "Work", Kind: "vendor", Provider: "team", Engine: "composio", OwnerID: 1,
		RecipeJSON: `{"origins":["https://api.linear.app"],"vendor_provider":"team","vendor_spec":{"name":"Linear","toolkit":"linear","engine":"composio","delivery_mode":"forward","origins":["https://api.linear.app"]}}`,
	}
	sealed, err := ro.cfg.Secrets.Encrypt(`{"vendor_connection_id":"ca_fixture"}`)
	require.NoError(t, err)
	account.EncryptedSecret = sealed
	require.NoError(t, st.CreateConnection(ctx, account, -1))
	require.NoError(t, st.SetOriginDecision(ctx, 1, id, "https://api.linear.app", store.DecisionAllow, "test"))
	configure := func(label, toolkit, origin string) {
		ro.cfg.Connections = connectors.New(connectors.Config{Store: st, Box: ro.cfg.Secrets, VendorEnabled: true,
			Vendor: connectors.VendorConfig{ComposioAPIKey: "fixture", Providers: map[string]connectors.VendorProvider{
				"team": {Name: label, Toolkit: toolkit, Engine: "composio", AuthConfigID: "ac_fixture", Origins: []string{origin}},
			}},
		})
	}
	path := "/api/artifacts/" + id + "/agent-connections"
	suggest := func() int {
		return doJSON(t, ro, http.MethodPost, path, map[string]string{"provider": "team", "reason": "Show my data."}).Code
	}
	configure("Linear for Teams", "linear", "https://api.linear.app")
	grant := connectors.GrantRequest{ConnectionID: account.ID}
	_, err = ro.cfg.Connections.Grant(ctx, 1, id, grant)
	require.NoError(t, err)
	label, err := ro.promptConnection(ctx, 1, id, account.ID)
	require.NoError(t, err)
	require.Equal(t, "Linear for Teams", label, "a harmless label change keeps the same app")
	require.Equal(t, http.StatusOK, suggest())

	for _, changed := range []struct{ toolkit, origin string }{
		{"googlecalendar", "https://api.linear.app"},
		{"linear", "https://www.googleapis.com"},
	} {
		configure("Calendar", changed.toolkit, changed.origin)
		label, err = ro.promptConnection(ctx, 1, id, account.ID)
		require.NoError(t, err)
		require.Empty(t, label)
		w := doJSON(t, ro, http.MethodGet, "/connections?artifact="+id, nil)
		require.Contains(t, w.Body.String(), "Linear")
		require.Contains(t, w.Body.String(), "Sign-in settings have changed")
		require.Contains(t, w.Body.String(), `aria-label="Connect Calendar"`)
		require.Equal(t, http.StatusAccepted, suggest())
		// An independent grant or repair of the old account cannot resolve
		// a suggestion for the replacement service.
		_, err = ro.cfg.Connections.Grant(ctx, 1, id, grant)
		require.NoError(t, err)
		w = doJSON(t, ro, http.MethodGet, "/partials/agent-connection-requests?artifact="+id, nil)
		require.Contains(t, w.Body.String(), "Connect Calendar?")
		require.Contains(t, w.Body.String(), "provider=vendor%3Ateam")
		require.NotContains(t, w.Body.String(), "connection=original")
		w = doJSON(t, ro, http.MethodGet, path, nil)
		var got struct{ Connections []agentConnectionMetadata }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
		require.Len(t, got.Connections, 1)
		require.Empty(t, got.Connections[0].Provider, "an old grant must not appear to be a link for the replacement service")
		require.True(t, got.Connections[0].Linked)
		require.Equal(t, []string{"https://api.linear.app"}, got.Connections[0].Origins)
	}
}

func TestConnectionDirectoryResolvesProviderCollisions(t *testing.T) {
	ro := newTestRouter(t)
	ro.cfg.Relay.Enabled = true
	st := ro.cfg.Store.(*store.SQLiteStore)
	id := createOwnArtifact(t, ro)
	managed := map[string]connectors.VendorProvider{}
	for _, key := range []string{"vendor", "github", "bearer"} {
		managed[key] = connectors.VendorProvider{Name: "Managed " + key, Origins: []string{"https://" + key + ".example.test"}}
	}
	service := connectors.New(connectors.Config{Store: st, Box: ro.cfg.Secrets, CustomEnabled: true, OAuthEnabled: true, GitHub: connectors.OAuthProvider{ClientID: "fixture", ClientSecret: "fixture"},
		VendorEnabled: true, Vendor: connectors.VendorConfig{SecretKey: "test", Providers: managed}})
	ro.cfg.Connections = service
	directory := connectionApps(service.Providers(), service.VendorProviders())
	require.Contains(t, directory.apps, "github")
	require.Contains(t, directory.apps, "vendor:github")
	// Already having a direct GitHub link must not satisfy the managed
	// request, or offer the direct account for that review.
	sealed, err := ro.cfg.Secrets.Encrypt(`{"oauth_token":{"access_token":"fixture"}}`)
	require.NoError(t, err)
	direct := &store.ConnectionRecord{ID: "direct", OwnerID: 1, Name: "GitHub", Provider: "github", Kind: "oauth",
		RecipeJSON: `{"origins":["https://api.github.com"]}`, EncryptedSecret: sealed}
	require.NoError(t, st.CreateConnection(t.Context(), direct, -1))
	_, err = service.Grant(t.Context(), 1, id, connectors.GrantRequest{ConnectionID: direct.ID})
	require.NoError(t, err)
	bearer, err := service.Create(t.Context(), 1, connectors.CreateRequest{Name: "Other", Recipe: "bearer", Origin: "https://custom.example.test", Secret: "fixture"}, connectors.UnlimitedLimits())
	require.NoError(t, err)
	for key := range managed {
		w := doJSON(t, ro, http.MethodPost, "/api/artifacts/"+id+"/agent-connections", map[string]string{"provider": key, "reason": "Show this service."})
		require.Equal(t, http.StatusAccepted, w.Code)
		require.Contains(t, w.Body.String(), "provider=vendor%3A"+key)
	}
	pending, err := service.Requests().ListArtifactConnectionRequests(t.Context(), 1, id)
	require.NoError(t, err)
	require.Len(t, pending, 3)
	for _, request := range pending {
		if request.Provider == "bearer" {
			_, err = service.Grant(t.Context(), 1, id, connectors.GrantRequest{ConnectionID: bearer.ID, RequestID: request.ID})
			require.NoError(t, err)
		}
	}
	w := doJSON(t, ro, http.MethodGet, "/partials/agent-connection-requests?artifact="+id, nil)
	require.Contains(t, w.Body.String(), "provider=vendor%3Abearer")
	require.NotContains(t, w.Body.String(), "connection="+bearer.ID)
	require.Contains(t, w.Body.String(), "provider=vendor%3Agithub")
	require.NotContains(t, w.Body.String(), "connection="+direct.ID)
}

func TestConnectionChatKeepsDistinctCustomPorts(t *testing.T) {
	ro := newTestRouter(t)
	ro.cfg.Relay.Enabled = true
	st := ro.cfg.Store.(*store.SQLiteStore)
	service := connectors.New(connectors.Config{Store: st, Box: ro.cfg.Secrets, CustomEnabled: true})
	ro.cfg.Connections = service
	id := createOwnArtifact(t, ro)
	ctx := t.Context()
	for _, host := range []string{"api.example.test:8443", "api.example.test:9443"} {
		origin := "https://" + host
		c, err := service.Create(ctx, 1, connectors.CreateRequest{Name: "Other", Recipe: "bearer", Origin: origin, Secret: "fixture"}, connectors.UnlimitedLimits())
		require.NoError(t, err)
		_, err = service.Grant(ctx, 1, id, connectors.GrantRequest{ConnectionID: c.ID})
		require.NoError(t, err)
		require.NoError(t, st.SetOriginDecision(ctx, 1, id, origin, store.DecisionAllow, "test"))
		label, err := ro.promptConnection(ctx, 1, id, c.ID)
		require.NoError(t, err)
		require.Equal(t, host, label)
	}
}
