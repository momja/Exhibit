package agent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/momja/Exhibit/internal/agentscope"
)

// Only a Modify conversation makes its own privacy choice (Exh-uf6a). A
// background job and a session from the native app follow the artifact's
// setting, so neither can be given a choice through its id.
func TestOnlyAConversationMakesItsOwnPrivacyChoice(t *testing.T) {
	reg := agentscope.NewRegistry()
	for name, scope := range map[string]struct{ document, device string }{
		"a widget job":           {document: agentscope.Gallery},
		"a theme job":            {document: agentscope.ThemeSource},
		"a native app's session": {device: "device-1"},
	} {
		grant, err := reg.IssueSession(1, "art-1", "session-1", scope.document, scope.device)
		require.NoError(t, err, name)
		s := &Session{grant: grant}
		_, err = s.SetStatePrivate(context.Background(), false)
		assert.ErrorIs(t, err, ErrNoPrivacyChoice, name)
		assert.Nil(t, grant.StateChoice(), name+" follows the artifact's setting")
	}
}

// A choice made while the artifact's default is read wins, with its own
// revision: from the moment it was made it was the rule.
func TestAChoiceMadeWhileTheDefaultIsReadWins(t *testing.T) {
	grant, err := agentscope.NewRegistry().IssueSession(1, "art-1", "session-1", "", "")
	require.NoError(t, err)
	s := &Session{grant: grant}
	private, revision, err := s.StatePrivate(func() (bool, error) {
		s.mu.Lock()
		grant.SetStatePrivate(true)
		s.privacyRevision++
		s.mu.Unlock()
		return false, nil
	})
	require.NoError(t, err)
	assert.True(t, private)
	assert.Equal(t, uint64(1), revision)
}
