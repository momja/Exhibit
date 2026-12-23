package agent

import (
	"testing"

	"github.com/momja/Jigsmith/internal/agentscope"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunningThemeUpdateFindsOnlyAnUnfinishedJob(t *testing.T) {
	registry := agentscope.NewRegistry()
	for _, tc := range []struct {
		name     string
		owner    int64
		artifact string
		document string
		change   func(*Session)
		running  bool
	}{
		{"starting", 1, "a", agentscope.ThemeSource, func(s *Session) { s.prepared = true }, true},
		{"streaming", 1, "a", agentscope.ThemeSource, func(s *Session) { s.streaming = true }, true},
		{"settled", 1, "a", agentscope.ThemeSource, func(s *Session) { s.settled = true }, false},
		{"refused by the guardrail", 1, "a", agentscope.ThemeSource, func(s *Session) { s.prepared, s.guardBlocked = true, true }, false},
		{"stopping", 1, "a", agentscope.ThemeSource, func(s *Session) { s.stopping = true }, false},
		{"closed", 1, "a", agentscope.ThemeSource, func(s *Session) { s.closed = true }, false},
		{"another owner", 2, "a", agentscope.ThemeSource, func(*Session) {}, false},
		{"another artifact", 1, "b", agentscope.ThemeSource, func(*Session) {}, false},
		{"another job", 1, "a", agentscope.Home, func(*Session) {}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grant, err := registry.IssueDocument(tc.owner, tc.artifact, tc.name, tc.document)
			require.NoError(t, err)
			s := &Session{ID: tc.name, OwnerID: tc.owner, grant: grant}
			tc.change(s)
			m := &Manager{sessions: map[string]*Session{s.ID: s}}
			assert.Equal(t, tc.running, m.RunningThemeUpdate(1, "a") == s)
			_, free := m.reserveThemeUpdate(1, "a")
			assert.Equal(t, !tc.running, free)
		})
	}
}

func TestThemeUpdateReservationCoversStartup(t *testing.T) {
	m := &Manager{sessions: map[string]*Session{}}
	release, ok := m.reserveThemeUpdate(1, "a")
	require.True(t, ok)
	_, ok = m.reserveThemeUpdate(1, "a")
	assert.False(t, ok, "a second update cannot start beside the first")
	_, ok = m.reserveThemeUpdate(1, "b")
	assert.True(t, ok, "another artifact is independent")
	release()
	_, ok = m.reserveThemeUpdate(1, "a")
	assert.True(t, ok)
}
