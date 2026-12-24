package store

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A key saved before the rename names the mock provider's old IDs, which no
// session would start with (Exh-i55c).
func TestAgentKeyFromBeforeTheRenameNamesTheCurrentMock(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	require.NoError(t, st.SetAgentKey(ctx, &AgentKey{OwnerID: 1, Provider: "exhibit-mock", Model: "exhibit-mock-1", KeyCiphertext: "sealed"}))
	k, err := st.GetAgentKey(ctx, 1)
	require.NoError(t, err)
	assert.Equal(t, "jigsmith-mock", k.Provider)
	assert.Equal(t, "jigsmith-mock-1", k.Model)
}
