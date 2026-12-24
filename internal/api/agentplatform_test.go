package api

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A deployment configured before the rename names the mock provider's old IDs
// (Exh-i55c).
func TestPlatformKeyFromEnvAcceptsTheOldMockIDs(t *testing.T) {
	t.Setenv("AGENT_API_KEY", "key")
	t.Setenv("AGENT_PROVIDER", "exhibit-mock")
	t.Setenv("AGENT_MODEL", "exhibit-mock-1")
	key, err := PlatformKeyFromEnv()
	require.NoError(t, err)
	assert.Equal(t, "jigsmith-mock", key.Provider)
	assert.Equal(t, "jigsmith-mock-1", key.Model)
}
