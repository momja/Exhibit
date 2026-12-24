package connectors

import (
	"encoding/json"
	"testing"

	"github.com/momja/Jigsmith/internal/secrets"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

func TestBackfillPreservesSavedAccountsAndIsolatesUnreadableCredentials(t *testing.T) {
	s, _ := testService(t)
	ctx := t.Context()
	db := s.cfg.Store
	const origin = "https://calendar.example.test"
	native := store.ConnectionRecord{ID: "native", OwnerID: 1, Name: "Calendar", Kind: "native", Provider: "bearer", RecipeJSON: `{"origins":["https://calendar.example.test"],"header":"Authorization","scheme":"Bearer "}`}
	legacy := func(raw string) string {
		sealed, err := s.cfg.Box.Encrypt(raw)
		require.NoError(t, err)
		return "legacy:" + sealed
	}
	native.EncryptedSecret = legacy(`{"value":"fixture"}`)
	require.NoError(t, db.CreateConnection(ctx, &native, -1))
	require.NoError(t, db.PutConnectionGrant(ctx, store.ConnectionGrantRecord{ArtifactID: "app", ConnectionID: native.ID, ViewerID: 1}))
	vendor := store.ConnectionRecord{ID: "nango", OwnerID: 1, Name: "Notes", Kind: "vendor", Provider: "notes", Engine: "nango", RecipeJSON: `{"origins":["https://api.example.test"],"vendor_provider":"notes"}`, EncryptedSecret: legacy(`{"vendor_connection_id":"old-account"}`)}
	require.NoError(t, db.CreateConnection(ctx, &vendor, -1))
	require.NoError(t, db.MarkVendorConnectionReconnect(ctx, 1, vendor.ID))
	broken := vendor
	broken.ID = "broken"
	broken.EncryptedSecret = "legacy:unreadable"
	require.NoError(t, db.CreateConnection(ctx, &broken, -1))
	conflict := vendor
	conflict.ID = "conflict"
	conflict.ExternalRef = "different-account"
	require.NoError(t, db.CreateConnection(ctx, &conflict, -1))
	malformed := vendor
	malformed.ID = "malformed"
	malformed.RecipeJSON = "{"
	require.NoError(t, db.CreateConnection(ctx, &malformed, -1))

	// A mistaken key must not convert an active account into a permanent
	// provider reconnect or reactivate an account flagged by its provider.
	wrong, err := secrets.Load("wrong-key-for-upgrade", "")
	require.NoError(t, err)
	count, unreadable, err := UpgradeLegacyCredentials(ctx, db, wrong, nil)
	require.NoError(t, err)
	require.Zero(t, count)
	require.Equal(t, 5, unreadable)
	before, err := db.GetConnection(ctx, 1, native.ID)
	require.NoError(t, err)
	require.Equal(t, "active", before.Status)
	require.Equal(t, native.EncryptedSecret, before.EncryptedSecret)
	count, unreadable, err = UpgradeLegacyCredentials(ctx, db, s.cfg.Box, nil)
	require.NoError(t, err)
	require.Equal(t, 2, count)
	require.Equal(t, 3, unreadable)
	saved, err := db.GetGrantedConnection(ctx, 1, "app", native.ID)
	require.NoError(t, err)
	require.Equal(t, "active", saved.Status)
	policy, c, err := s.readCredential(saved)
	require.NoError(t, err)
	require.Equal(t, []string{origin}, policy.Origins)
	require.Equal(t, "fixture", c.Value)
	old, err := db.GetConnection(ctx, 1, vendor.ID)
	require.NoError(t, err)
	require.Equal(t, "reconnect", old.Status)
	require.Equal(t, "old-account", old.ExternalRef)
	_, _, err = s.readCredential(old)
	require.NoError(t, err)
	count, unreadable, err = UpgradeLegacyCredentials(ctx, db, s.cfg.Box, nil)
	require.NoError(t, err)
	require.Zero(t, count)
	require.Equal(t, 3, unreadable)
	again, err := db.GetConnection(ctx, 1, native.ID)
	require.NoError(t, err)
	require.Equal(t, saved.EncryptedSecret, again.EncryptedSecret, "startup must not rewrite an upgraded credential")
	accounts, err := s.List(ctx, 1)
	require.NoError(t, err)
	require.Len(t, accounts, 5)
	for _, account := range accounts {
		if account.ID == native.ID {
			continue
		}
		require.Equal(t, VendorNeedsReconnect, account.Status, account.ID)
		require.True(t, account.ReconnectRecommended)
	}
	for _, id := range []string{broken.ID, conflict.ID, malformed.ID} {
		row, err := db.GetConnection(ctx, 1, id)
		require.NoError(t, err)
		_, _, err = s.readCredential(row)
		require.Equal(t, VendorNeedsReconnect, ErrorCode(err))
	}
}

func TestCredentialChangesRequireAValidBinding(t *testing.T) {
	s, _ := testService(t)
	ctx := t.Context()
	c, err := s.Create(ctx, 1, CreateRequest{Name: "API", Recipe: "bearer", Origin: "https://api.example.test", Secret: "fixture-only"}, UnlimitedLimits())
	require.NoError(t, err)
	row, err := s.cfg.Store.GetConnection(ctx, 1, c.ID)
	require.NoError(t, err)
	// Reformatting JSON or renaming the account does not change its policy.
	var data map[string]any
	require.NoError(t, json.Unmarshal([]byte(row.RecipeJSON), &data))
	raw, err := json.MarshalIndent(data, "", "  ")
	require.NoError(t, err)
	row.RecipeJSON = string(raw)
	row.Name = "Display label"
	_, _, err = s.readCredential(row)
	require.NoError(t, err)
	// An unversioned value added after the upgrade is never imported.
	unversioned, err := s.cfg.Box.Encrypt(`{"value":"old fixture"}`)
	require.NoError(t, err)
	require.NoError(t, s.cfg.Store.UpdateConnectionSecret(ctx, 1, c.ID, unversioned))
	count, _, err := UpgradeLegacyCredentials(ctx, s.cfg.Store, s.cfg.Box, nil)
	require.NoError(t, err)
	require.Zero(t, count)
	_, err = s.Grant(ctx, 1, "app", GrantRequest{ConnectionID: c.ID})
	require.Equal(t, VendorNeedsReconnect, ErrorCode(err))
	_, err = s.Reconnect(ctx, 1, c.ID, ReconnectRequest{Secret: "replacement"})
	require.Equal(t, VendorNeedsReconnect, ErrorCode(err), "repair cannot re-authorize unverified settings")
}

func TestUpgradeLeavesInvalidDestinationsUnavailable(t *testing.T) {
	s, _ := testService(t)
	ctx := t.Context()
	db := s.cfg.Store
	sealed, err := s.cfg.Box.Encrypt(`{"vendor_connection_id":"legacy-account"}`)
	require.NoError(t, err)
	policies := map[string]string{
		"no-origins":     `{"origins":[]}`,
		"malformed":      `{"origins":["https://%"]}`,
		"non-https":      `{"origins":["http://localhost"]}`,
		"noncanonical":   `{"origins":["https://API.example.test"]}`,
		"invalid-second": `{"origins":["https://api.example.test","https://calendar.example.test/path"]}`,
		"pinned":         `{"origins":["https://api.example.test"],"vendor_spec":{"origins":["invalid"]}}`,
	}
	for id, policy := range policies {
		row := &store.ConnectionRecord{ID: id, OwnerID: 1, Name: "Notes", Kind: "vendor", Provider: "notes", Engine: "nango", RecipeJSON: policy, EncryptedSecret: "legacy:" + sealed}
		require.NoError(t, db.CreateConnection(ctx, row, -1))
	}

	upgraded, unreadable, err := UpgradeLegacyCredentials(ctx, db, s.cfg.Box, nil)
	require.NoError(t, err)
	require.Zero(t, upgraded)
	require.Equal(t, len(policies), unreadable)
	for id, policy := range policies {
		row, err := db.GetConnection(ctx, 1, id)
		require.NoError(t, err)
		require.Equal(t, "legacy:"+sealed, row.EncryptedSecret, id)
		require.Equal(t, policy, row.RecipeJSON, id)
		require.Empty(t, row.ExternalRef, id)
		account, err := s.metadata(ctx, row)
		require.NoError(t, err)
		require.Equal(t, VendorNeedsReconnect, account.Status, id)
		require.Empty(t, account.Origins, id)
	}
}
