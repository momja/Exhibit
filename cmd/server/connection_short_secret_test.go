package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/secrets"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

func TestShortSecretUpgrade(t *testing.T) {
	if os.Getenv("JIGSMITH_TEST_SHORT_UPGRADE") == "1" {
		os.Args = []string{os.Args[0], "connection", "upgrade", "--legacy-secret-stdin"}
		main()
		return
	}

	const (
		original        = "  \told-fixture-7 \n"
		destination     = "new-external-fixture-secret"
		agentValue      = "synthetic-agent-key"
		connectionValue = "synthetic-connection-key"
	)
	ctx := t.Context()
	dir := t.TempDir()
	db, err := store.OpenSQLite(filepath.Join(dir, "app.db"))
	require.NoError(t, err)
	defer db.Close()
	oldBox, err := secrets.Load(original, "")
	require.NoError(t, err)
	newBox, err := secrets.Load(destination, "")
	require.NoError(t, err)
	sealed, err := oldBox.Encrypt(`{"value":"` + connectionValue + `"}`)
	require.NoError(t, err)
	rec := &store.ConnectionRecord{
		ID: "saved", OwnerID: 1, Name: "Fixture", Kind: "native", Provider: "bearer",
		RecipeJSON:      `{"origins":["https://service.example.test"],"header":"Authorization","scheme":"Bearer "}`,
		EncryptedSecret: "legacy:" + sealed,
	}
	require.NoError(t, db.CreateConnection(ctx, rec, -1))
	// BYO keys belong to all owners, including those with no connections.
	agentSecret, err := oldBox.Encrypt(agentValue)
	require.NoError(t, err)
	require.NoError(t, db.SetAgentKey(ctx, &store.AgentKey{
		OwnerID: 2, Provider: "openai", Model: "fixture-model",
		ThinkingLevel: "medium", KeyCiphertext: agentSecret,
	}))

	type snapshot struct {
		connection string
		agent      store.AgentKey
	}
	read := func() snapshot {
		t.Helper()
		row, err := db.GetConnection(ctx, rec.OwnerID, rec.ID)
		require.NoError(t, err)
		key, err := db.GetAgentKey(ctx, 2)
		require.NoError(t, err)
		require.NotNil(t, key)
		return snapshot{row.EncryptedSecret, *key}
	}
	run := func(input, key string, wantSuccess bool) {
		t.Helper()
		childCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(childCtx, os.Args[0], "-test.run=^TestShortSecretUpgrade$")
		cmd.Env = []string{"JIGSMITH_TEST_SHORT_UPGRADE=1", "DATA_DIR=" + dir, "JIGSMITH_SECRET=" + key}
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		require.NoError(t, childCtx.Err())
		for _, value := range []string{strings.TrimSpace(original), strings.TrimSpace(input), key, agentValue, connectionValue} {
			if value != "" {
				require.False(t, strings.Contains(string(out), value), "upgrade logged a secret")
			}
		}
		if wantSuccess {
			require.NoError(t, err)
		} else {
			var exit *exec.ExitError
			require.ErrorAs(t, err, &exit)
			require.Equal(t, 1, exit.ExitCode(), "expected a clean refusal")
		}
	}

	before := read()
	run("", destination, false)
	run(original, "weak-output", false)
	require.True(t, read() == before, "invalid configuration modified the saved keys")
	// Length validation ignores outer whitespace, but decryption must use
	// the supplied bytes verbatim, including the trailing newline.
	run(strings.TrimSpace(original), destination, false)
	require.True(t, read() == before, "wrong input modified the saved keys")
	require.NoError(t, db.SetAgentKey(ctx, &store.AgentKey{OwnerID: 3, Provider: "openai", KeyCiphertext: "unreadable"}))
	run(original, destination, false)
	require.True(t, read() == before, "an unreadable agent key allowed a partial upgrade")
	require.NoError(t, db.DeleteAgentKey(ctx, 3))

	run(original, destination, true)
	after := read()
	require.True(t, before.connection != after.connection, "legacy connection remained unconverted")
	for box, status := range map[*secrets.Box]string{newBox: "active", oldBox: connectors.VendorNeedsReconnect} {
		service := connectors.New(connectors.Config{Store: db, Box: box})
		accounts, err := service.List(ctx, 1)
		require.NoError(t, err)
		require.Len(t, accounts, 1)
		require.Equal(t, status, accounts[0].Status)
	}
	plain, err := newBox.Decrypt(after.agent.KeyCiphertext)
	require.NoError(t, err)
	require.True(t, plain == agentValue)
	_, err = oldBox.Decrypt(after.agent.KeyCiphertext)
	require.Error(t, err)
	expected := before.agent
	expected.KeyCiphertext = after.agent.KeyCiphertext
	require.True(t, expected == after.agent, "agent preferences and timestamp must survive")

	run(original, destination, true)
	require.True(t, read() == after, "retry rewrote upgraded credentials")
	run(destination, destination, false) // This path accepts only short original secrets.
	run(original, "different-destination-secret", false)
	require.True(t, read() == after, "changed destination rewrote upgraded credentials")
	require.NoFileExists(t, filepath.Join(dir, "secret.key"))
}
