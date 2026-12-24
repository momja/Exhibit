package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/momja/Exhibit/internal/agentscope"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A crashed server or older binary can leave private session scratch behind,
// including staged attachment copies. Startup reclaims dead owners' dirs while
// preserving another live process's sessions.
func TestNewReclaimsAbandonedScratchAndPreservesLiveProcessDirs(t *testing.T) {
	root := t.TempDir()
	secret := func(dir string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, attachmentsDirName, attachmentsFilesDir), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, attachmentsDirName, attachmentsFilesDir, "private.bin"), []byte("PRIVATE"), 0o600))
	}
	legacy := filepath.Join(root, uuid.NewString())
	deadOwner := filepath.Join(root, sessionWorkDirName(uuid.NewString(), processOwner{pid: os.Getpid(), start: 1}))
	liveOwner := filepath.Join(root, sessionWorkDirName(uuid.NewString(), currentProcessOwner()))
	secret(legacy)
	secret(deadOwner)
	secret(liveOwner)

	_, err := New(Config{PiBin: "/bin/true", WorkRoot: root, Credentials: agentscope.NewRegistry()}, nil)
	require.NoError(t, err)

	_, err = os.Stat(legacy)
	assert.True(t, os.IsNotExist(err), "legacy crash scratch is reclaimed")
	_, err = os.Stat(deadOwner)
	assert.True(t, os.IsNotExist(err), "a dead process owner's scratch is reclaimed")
	_, err = os.Stat(filepath.Join(liveOwner, attachmentsDirName, attachmentsFilesDir, "private.bin"))
	assert.NoError(t, err, "another live process's scratch is preserved")
}
