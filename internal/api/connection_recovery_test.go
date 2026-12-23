package api

import (
	"net/http"
	"testing"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/store"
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
	require.Contains(t, directory, `aria-label="Remove connection for Work calendar"`)
	require.Contains(t, directory, `aria-label="Remove connection for Work notes"`)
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
		require.Contains(t, body, "Remove connection")
		require.NotContains(t, body, "Never used")
	}
}

func TestRemoveUnavailableConnectionFromMemberSession(t *testing.T) {
	in := newDeleteInstance(t)
	db := in.st.(*store.SQLiteStore)
	in.ro.cfg.Relay.Enabled = true
	in.ro.cfg.Connections = connectors.New(connectors.Config{Store: db, Box: in.ro.cfg.Secrets})
	ctx := t.Context()
	// Both accounts await an offline upgrade. They are still unavailable
	// to Jigsmith even if an operator could recover them later.
	sealed, err := in.ro.cfg.Secrets.Encrypt(`{"value":"fixture"}`)
	require.NoError(t, err)
	for id, owner := range map[string]int64{"mine": in.member.ID, "theirs": in.admin.ID} {
		require.NoError(t, db.CreateConnection(ctx, &store.ConnectionRecord{
			ID: id, OwnerID: owner, Name: "Work", Kind: "native", Provider: "bearer",
			RecipeJSON: `{"origins":["https://example.test"],"header":"Authorization"}`, EncryptedSecret: "legacy:" + sealed,
		}, -1))
	}
	confirm := map[string]bool{"confirm_local_removal": true}
	w := in.do(t, http.MethodPost, "/api/connections/theirs/remove-unavailable", confirm)
	require.Equal(t, http.StatusNotFound, w.Code)
	w = in.do(t, http.MethodPost, "/api/connections/mine/remove-unavailable", confirm)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	_, err = db.GetConnection(ctx, in.admin.ID, "theirs")
	require.NoError(t, err)
}

func TestRemoveUnavailableConnectionRequiresConfirmationAndCurrentOwner(t *testing.T) {
	ro, registry := newScopedTestRouter(t)
	ro.cfg.Relay.Enabled = true
	db := ro.cfg.Store.(*store.SQLiteStore)
	ro.cfg.Connections = connectors.New(connectors.Config{Store: db, Box: ro.cfg.Secrets, CustomEnabled: true})
	ctx := t.Context()
	artifact := createOwnArtifact(t, ro)
	account, err := ro.cfg.Connections.Create(ctx, 1, connectors.CreateRequest{
		Name: "Notes", Recipe: "bearer", Origin: "https://notes.example.test", Secret: "fixture",
	}, connectors.UnlimitedLimits())
	require.NoError(t, err)
	_, err = ro.cfg.Connections.Grant(ctx, 1, artifact, connectors.GrantRequest{ConnectionID: account.ID})
	require.NoError(t, err)
	require.NoError(t, db.SetState(ctx, 1, artifact, 1, "notes", "saved result"))

	path := "/api/connections/" + account.ID + "/remove-unavailable"
	confirm := map[string]bool{"confirm_local_removal": true}
	// A stale page must never bypass Disconnect after the account recovers.
	w := doJSON(t, ro, http.MethodPost, path, confirm)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "Disconnect")
	require.NoError(t, db.UpdateConnectionSecret(ctx, 1, account.ID, "legacy:unreadable"))
	for _, body := range []any{nil, map[string]bool{}, map[string]bool{"confirm_local_removal": false}, map[string]bool{"confirm": true}} {
		w = doJSON(t, ro, http.MethodPost, path, body)
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	}
	agent, err := registry.Issue(1, artifact, "")
	require.NoError(t, err)
	w = doWithToken(t, ro, http.MethodPost, path, agent.Token(), confirm)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	_, err = db.GetGrantedConnection(ctx, 1, artifact, account.ID)
	require.NoError(t, err)

	w = doJSON(t, ro, http.MethodPost, path, confirm)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	_, err = db.GetConnection(ctx, 1, account.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	grants, err := db.ListConnectionGrants(ctx, 1, artifact)
	require.NoError(t, err)
	require.Empty(t, grants)
	state, err := db.GetStateAsViewer(ctx, 1, artifact)
	require.NoError(t, err)
	require.Equal(t, "saved result", state["notes"])
	require.Equal(t, http.StatusNotFound, doJSON(t, ro, http.MethodPost, path, confirm).Code)
}
