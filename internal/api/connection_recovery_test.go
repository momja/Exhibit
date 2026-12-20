package api

import (
	"net/http"
	"testing"

	"github.com/momja/Exhibit/internal/connectors"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/require"
)

func TestConnectionRecoveryExplainsUnverifiedAccountsWithoutOfferingSignIn(t *testing.T) {
	ro := newTestRouter(t)
	ro.cfg.Relay.Enabled = true
	db := ro.cfg.Store.(*store.SQLiteStore)
	ro.cfg.Connections = connectors.New(connectors.Config{Store: db, Box: ro.cfg.Secrets, CustomEnabled: true})
	ro.cfg.ConnectionPolicy = ro.cfg.Connections
	artifact := createOwnArtifact(t, ro)
	for _, c := range []store.ConnectionRecord{
		{ID: "notes", Name: "Work notes", Kind: "vendor", Provider: "unverified-provider", Engine: "composio"},
		{ID: "calendar", Name: "Work calendar", Kind: "native", Provider: "bearer"},
	} {
		c.OwnerID = 1
		c.RecipeJSON = `{"origins":["https://unverified.example.test"],"header":"Authorization","scheme":"Bearer "}`
		c.EncryptedSecret = "legacy:unreadable"
		require.NoError(t, db.CreateConnection(t.Context(), &c, -1))
	}
	page := func(path string) string {
		t.Helper()
		w := doJSON(t, ro, http.MethodGet, path, nil)
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		for _, hidden := range []string{"unverified.example.test", "unverified-provider", "connections#reconnect", "connections#repair", "connections#grant", "Reconnect needed"} {
			require.NotContains(t, body, hidden)
		}
		return body
	}
	directory := page("/connections")
	require.Contains(t, directory, "Account unavailable")
	require.Contains(t, directory, "Get help")
	require.NotContains(t, directory, "reconnect=")
	require.NotContains(t, directory, `data-action="connections#revoke"`)
	disconnect := doJSON(t, ro, http.MethodDelete, "/api/connections/calendar", nil)
	require.Equal(t, http.StatusConflict, disconnect.Code, disconnect.Body.String())
	require.Contains(t, disconnect.Body.String(), "needs_reconnect")
	require.Contains(t, disconnect.Body.String(), "get help")
	for _, path := range []string{
		"/connections?connection=notes",
		"/connections?reconnect=notes",
		"/connections?reconnect=calendar&advanced=1",
		"/partials/connections?connection=calendar&preview=true&artifact=" + artifact,
	} {
		body := page(path)
		require.Contains(t, body, "check the server key")
		require.Contains(t, body, `aria-label="Copy connection ID"`)
		require.NotContains(t, body, "Never used")
	}
}
