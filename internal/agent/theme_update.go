package agent

import (
	"errors"

	"github.com/momja/Jigsmith/internal/agentscope"
)

// ErrThemeUpdateRunning is Create refusing a second theme update of an
// artifact while the first is still at work on the same source.
var ErrThemeUpdateRunning = errors.New("a theme update is already running for this artifact")

// RunningThemeUpdate returns the session adding theme support to one of
// ownerID's artifacts, or nil. The job outlives the page that started it, so
// this is how a page opened later finds it.
func (m *Manager) RunningThemeUpdate(ownerID int64, artifactID string) *Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runningThemeUpdateLocked(ownerID, artifactID)
}

// A theme update runs one prompt, so it is at work from the moment it exists
// until that run settles or the guardrail refuses it, which emits no settle.
// Waiting for streaming instead would miss startup.
func (m *Manager) runningThemeUpdateLocked(ownerID int64, artifactID string) *Session {
	for _, s := range m.sessions {
		if s.OwnerID != ownerID {
			continue
		}
		scope := s.grant.Scope()
		if scope.Document != agentscope.ThemeSource || scope.ArtifactID != artifactID {
			continue
		}
		s.mu.Lock()
		running := !s.settled && !s.guardBlocked && !s.closed && !s.stopping
		s.mu.Unlock()
		if running {
			return s
		}
	}
	return nil
}

// reserveThemeUpdate holds an artifact's theme update while its process
// starts, before the session is registered. It reports false if one is
// already starting or running.
func (m *Manager) reserveThemeUpdate(ownerID int64, artifactID string) (release func(), ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.startingThemes[artifactID] || m.runningThemeUpdateLocked(ownerID, artifactID) != nil {
		return nil, false
	}
	if m.startingThemes == nil {
		m.startingThemes = make(map[string]bool)
	}
	m.startingThemes[artifactID] = true
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.startingThemes, artifactID)
	}, true
}
