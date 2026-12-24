package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/secrets"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// Run the server with only synthetic credentials. Omitting the single listener
// origins deliberately stops a normal boot after connector setup, before serving.
func TestOnlyOperatorUpgradeCanImportLegacyConnections(t *testing.T) {
	if mode := os.Getenv("JIGSMITH_TEST_CONNECTION_BOOT"); mode != "" {
		os.Args = os.Args[:1]
		if mode == "upgrade" {
			os.Args = append(os.Args, "connection", "upgrade")
		}
		main()
		return
	}
	ctx := t.Context()
	data := t.TempDir()
	const secret = "test-server-upgrade-fixture"
	box, err := secrets.Load(secret, "")
	require.NoError(t, err)
	legacy, err := box.Encrypt(`{"value":"old fixture"}`)
	require.NoError(t, err)
	db, err := store.OpenSQLite(filepath.Join(data, "app.db"))
	require.NoError(t, err)
	defer db.Close()
	rec := &store.ConnectionRecord{
		ID: "saved", OwnerID: 1, Kind: "native", Provider: "bearer", Name: "Fixture",
		RecipeJSON:      `{"origins":["https://service.example.test"],"header":"Authorization","scheme":"Bearer "}`,
		EncryptedSecret: "legacy:" + legacy,
	}
	require.NoError(t, db.CreateConnection(ctx, rec, -1))

	boot := func(mode string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestOnlyOperatorUpgradeCanImportLegacyConnections$")
		cmd.Env = []string{"JIGSMITH_TEST_CONNECTION_BOOT=" + mode, "DATA_DIR=" + data,
			"JIGSMITH_SECRET=" + secret, "LOG_LEVEL=error", "RELAY_ENABLED=true",
			"CONNECTORS_ENABLED=true", "SINGLE_LISTENER=true"}
		out, err := cmd.CombinedOutput()
		require.NoError(t, ctx.Err())
		if mode == "upgrade" {
			require.NoError(t, err, "%s", out)
		} else {
			require.Error(t, err)
			require.Contains(t, string(out), "single listener")
		}
	}
	s := connectors.New(connectors.Config{Store: db, Box: box, CustomEnabled: true})
	boot("upgrade")
	rows, err := s.List(ctx, 1)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "active", rows[0].Status)
	for _, encoded := range []string{legacy, "legacy:" + legacy} {
		require.NoError(t, db.UpdateConnectionSecret(ctx, 1, rec.ID, encoded))
		boot("serve")
		saved, err := db.GetConnection(ctx, 1, rec.ID)
		require.NoError(t, err)
		require.Equal(t, encoded, saved.EncryptedSecret, "ordinary boot must never authorize legacy import")
		_, err = s.Reconnect(ctx, 1, rec.ID, connectors.ReconnectRequest{Secret: "fixture"})
		require.Equal(t, connectors.VendorNeedsReconnect, connectors.ErrorCode(err))
	}
}
