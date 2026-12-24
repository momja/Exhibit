package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A crash can leave staged attachment bytes in private session scratch. The
// server must reclaim dead owners' directories at startup even when Pi is not
// installed, because History and account deletion remain available without it.
func TestStartupReclaimsAbandonedAgentScratchWithoutPi(t *testing.T) {
	if os.Getenv("EXHIBIT_TEST_SCRATCH_BOOT") == "1" {
		os.Args = os.Args[:1]
		main()
		return
	}
	dir := t.TempDir()
	workRoot := filepath.Join(dir, "agent")
	scratchDirs := []string{
		filepath.Join(workRoot, uuid.NewString()),
		filepath.Join(workRoot, uuid.NewString()+"~2147483647~1"),
	}
	for _, sessionDir := range scratchDirs {
		filesDir := filepath.Join(sessionDir, "attachments", "files")
		require.NoError(t, os.MkdirAll(filesDir, 0700))
		require.NoError(t, os.WriteFile(filepath.Join(filesDir, "private.bin"), []byte("PRIVATE-STAGED-BYTES"), 0600))
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStartupReclaimsAbandonedAgentScratchWithoutPi$")
	cmd.Env = []string{
		"EXHIBIT_TEST_SCRATCH_BOOT=1",
		"DATA_DIR=" + dir,
		"LOG_LEVEL=error",
		"PI_BIN=" + filepath.Join(dir, "missing-pi"),
		"SINGLE_LISTENER=true",
	}
	out, err := cmd.CombinedOutput()
	require.Error(t, err, "boot stops at the later single-listener check")
	require.NoError(t, ctx.Err())
	require.Contains(t, string(out), "single listener")
	for _, sessionDir := range scratchDirs {
		_, statErr := os.Stat(sessionDir)
		assert.True(t, os.IsNotExist(statErr), "dead session scratch survived startup without Pi: %s", sessionDir)
	}
}
