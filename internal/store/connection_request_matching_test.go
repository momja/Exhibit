package store

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConnectionRequestsRetireSatisfiedGrantsBeforeCounting(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	putVersioned(t, s, "app")
	account := &ConnectionRecord{
		ID: "calendar", Name: "Work", OwnerID: 1, Provider: "calendar", Kind: "vendor", Engine: "composio",
		RecipeJSON: `{"origins":["https://calendar.example"]}`, EncryptedSecret: "sealed",
	}
	require.NoError(t, s.CreateConnection(ctx, account, -1))
	grant := ConnectionGrantRecord{ConnectionID: account.ID, ArtifactID: "app", ViewerID: 1}
	require.NoError(t, s.PutConnectionGrant(ctx, grant))

	// A previously repaired grant left a hidden suggestion at capacity.
	for i := range 7 {
		_, err := s.RequestArtifactConnection(ctx, 1, "app", fmt.Sprintf("other-%d", i), "Another provider")
		require.NoError(t, err)
	}
	stale := func() {
		_, err := s.db.ExecContext(ctx, `INSERT INTO artifact_connection_requests (id,owner_id,artifact_id,provider,reason)
 VALUES ('stale',1,'app','calendar','Show my meetings')`)
		require.NoError(t, err)
	}
	stale()
	requests := s.ConnectionRequests(func(c *ConnectionRecord) bool {
		require.Empty(t, c.EncryptedSecret)
		require.Empty(t, c.ExternalRef)
		return c.Engine == "composio" && c.Provider == account.Provider && c.RecipeJSON == account.RecipeJSON
	}, nil)
	next, err := requests.RequestArtifactConnection(ctx, 1, "app", "mail", "Show mail")
	require.NoError(t, err)
	require.NotNil(t, next)

	// The grant landed before the agent's request. Satisfaction takes
	// precedence over the request limit even at eight outstanding prompts.
	existing, err := requests.RequestArtifactConnection(ctx, 1, "app", "calendar", "Show meetings")
	require.NoError(t, err)
	require.Nil(t, existing)
	_, err = requests.RequestArtifactConnection(ctx, 1, "app", "new", "Show more")
	require.ErrorIs(t, err, ErrConnectionRequestLimit)
	require.NoError(t, requests.DeleteArtifactConnectionRequest(ctx, 1, "app", next.ID))
	stale()
	rows, err := requests.ListArtifactConnectionRequests(ctx, 1, "app")
	require.NoError(t, err)
	require.Len(t, rows, 7)
	require.NoError(t, s.DeleteConnectionGrant(ctx, 1, "app", account.ID))
	rows, err = requests.ListArtifactConnectionRequests(ctx, 1, "app")
	require.NoError(t, err)
	require.Len(t, rows, 7, "unlinking cannot revive resolved suggestions")
}

func TestConnectionRequestsKeepIncompatibleProviderDuringRepair(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	putVersioned(t, s, "app")
	account := &ConnectionRecord{ID: "old", OwnerID: 1, Name: "Old account", Provider: "work", Kind: "vendor", Engine: "nango",
		RecipeJSON: `{"origins":["https://old.example"]}`, EncryptedSecret: "sealed"}
	require.NoError(t, s.CreateConnection(ctx, account, -1))
	requests := s.ConnectionRequests(func(*ConnectionRecord) bool { return false }, nil)
	req, err := requests.RequestArtifactConnection(ctx, 1, "app", "work", "Connect the current service")
	require.NoError(t, err)
	require.NotNil(t, req)
	grant := ConnectionGrantRecord{ConnectionID: account.ID, ArtifactID: "app", ViewerID: 1}
	require.NoError(t, s.SaveConnectionConsent(ctx, grant, ConnectionConsent{RequestID: req.ID}))
	require.NoError(t, s.MarkVendorConnectionReconnect(ctx, 1, account.ID))
	require.NoError(t, s.RepairConnectionForProvider(ctx, account, "replacement", "ca_new", ""))
	rows, err := requests.ListArtifactConnectionRequests(ctx, 1, "app")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, req.ID, rows[0].ID)
}
