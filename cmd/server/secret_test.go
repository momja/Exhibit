package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Exercise the real startup path without binding a listener or inheriting
// any credentials. An invalid later setting stops older servers safely.
func TestConnectorStartupRequiresExternalKey(t *testing.T) {
	if os.Getenv("JIGSMITH_TEST_SECRET_STARTUP") == "1" {
		os.Args = os.Args[:1]
		main()
		return
	}

	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestConnectorStartupRequiresExternalKey$")
	cmd.Env = []string{
		"JIGSMITH_TEST_SECRET_STARTUP=1", "DATA_DIR=" + dir, "LOG_LEVEL=error",
		"RELAY_ENABLED=true", "CONNECTORS_ENABLED=true", "AGENT_THINKING_LEVEL=stop-before-serving",
	}
	output, err := cmd.CombinedOutput()
	require.Error(t, err)
	require.NoError(t, ctx.Err())
	assert.Contains(t, string(output), "JIGSMITH_SECRET")
	assert.NoFileExists(t, filepath.Join(dir, "secret.key"))
}
