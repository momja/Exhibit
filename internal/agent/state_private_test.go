package agent

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/momja/Jigsmith/internal/agentscope"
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

// A prompt refused for its privacy is neither sent nor published: a running
// turn goes on reading its own selection, and its saves keep its own label.
func TestAPromptRefusedForItsPrivacyChangesNothing(t *testing.T) {
	grant, err := agentscope.NewRegistry().IssueSession(1, "art-1", "session-1", "", "")
	require.NoError(t, err)
	grant.SetPrompt("the running turn's prompt")
	input := &questionStdin{}
	workDir := t.TempDir()
	s := &Session{grant: grant, stdin: input, workDir: workDir, mgr: &Manager{},
		subs: map[*eventSubscriber]struct{}{}, pending: map[string]chan rpcResponse{}, streaming: true}

	err = s.PromptHeldTo(context.Background(), false, func() (bool, error) { return true, nil },
		false, "a prompt sent while open", nil, []string{"<p>marked</p>"}, "America/New_York")
	require.ErrorIs(t, err, ErrPrivacyChanged)
	assert.Empty(t, input.Bytes(), "nothing reached the agent")
	assert.Equal(t, "the running turn's prompt", grant.Prompt())
	entries, err := os.ReadDir(workDir)
	require.NoError(t, err)
	assert.Empty(t, entries, "no selection or time zone was written")

	err = s.PromptHeldTo(context.Background(), false, func() (bool, error) { return false, errors.New("disk") },
		false, "a prompt sent while open", nil, nil, "")
	assert.ErrorIs(t, err, ErrPrivacyUnknown)
}

// A conversation's choice does not change while a prompt checked against the
// old one is being written to the agent: the change waits for the write.
func TestAChoiceWaitsForAPromptBeingWritten(t *testing.T) {
	grant, err := agentscope.NewRegistry().IssueSession(1, "", "session-1", "", "")
	require.NoError(t, err)
	s := &Session{grant: grant, subs: map[*eventSubscriber]struct{}{}}

	s.writeMu.Lock() // a prompt, checked and being written
	changed := make(chan uint64)
	go func() {
		revision, err := s.SetStatePrivate(context.Background(), true)
		assert.NoError(t, err)
		changed <- revision
	}()
	select {
	case <-changed:
		t.Fatal("the choice changed while the prompt was being written")
	case <-time.After(50 * time.Millisecond):
	}
	assert.Nil(t, grant.StateChoice())
	s.writeMu.Unlock()
	assert.Equal(t, uint64(1), <-changed)
	require.NotNil(t, grant.StateChoice())
	assert.True(t, *grant.StateChoice())
}
