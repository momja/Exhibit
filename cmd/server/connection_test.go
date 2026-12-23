package main

import (
	"path/filepath"
	"testing"

	"github.com/momja/Jigsmith/internal/secrets"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

func TestConnectionRecoveryRequiresExactTargetAndRemoteRevocation(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	t.Setenv("JIGSMITH_SECRET", "connection-recovery-test-only")
	t.Setenv("JIGSMITH_SECRET_FILE", "")
	confirm := []string{"forget-unreadable", "1", "lost", "--remote-revoked"}
	require.Error(t, connectionCommand(ctx, confirm))
	require.NoFileExists(t, filepath.Join(dir, "app.db"))
	box, err := secrets.LoadServer(dir, true)
	require.NoError(t, err)
	db, err := store.OpenSQLite(filepath.Join(dir, "app.db"))
	require.NoError(t, err)
	defer db.Close()
	sealed, err := box.Encrypt(`{"oauth_token":{"access_token":"fixture"}}`)
	require.NoError(t, err)
	for _, account := range []store.ConnectionRecord{
		{ID: "lost", Kind: "oauth", Provider: "github", EncryptedSecret: "legacy:unreadable"},
		{ID: "recoverable", Kind: "oauth", Provider: "github", EncryptedSecret: "legacy:" + sealed},
		{ID: "custom", Kind: "native", Provider: "bearer", EncryptedSecret: "legacy:unreadable"},
	} {
		account.OwnerID = 1
		account.RecipeJSON = `{"origins":["https://api.github.com"],"header":"Authorization","scheme":"Bearer "}`
		require.NoError(t, db.CreateConnection(ctx, &account, -1))
	}

	for _, args := range [][]string{
		{}, {"forget-unreadable"}, {"forget-unreadable", "1", "lost"},
		{"forget-unreadable", "1", "lost", "--force"},
		{"forget-unreadable", "1", "lost", "--remote-revoked", "extra"},
		{"forget-unreadable", "0", "lost", "--remote-revoked"},
		{"forget-unreadable", "2", "lost", "--remote-revoked"},
		{"forget-unreadable", "1", "los", "--remote-revoked"},
		{"forget-unreadable", "1", "recoverable", "--remote-revoked"},
		{"forget-unreadable", "1", "custom"},
	} {
		require.Error(t, connectionCommand(ctx, args), "%v", args)
	}
	t.Run("missing server key", func(t *testing.T) {
		t.Setenv("JIGSMITH_SECRET", "")
		require.Error(t, connectionCommand(ctx, confirm))
		require.NoFileExists(t, filepath.Join(dir, "secret.key"))
	})
	require.NoError(t, connectionCommand(ctx, confirm))
	_, err = db.GetConnection(ctx, 1, "lost")
	require.ErrorIs(t, err, store.ErrNotFound)
	remaining, err := db.ListConnections(ctx, 1)
	require.NoError(t, err)
	require.Len(t, remaining, 2)
	// An unreadable account cannot prove it was originally local-only.
	require.NoError(t, connectionCommand(ctx, []string{"forget-unreadable", "1", "custom", "--remote-revoked"}))
	_, err = db.GetConnection(ctx, 1, "custom")
	require.ErrorIs(t, err, store.ErrNotFound)
}
