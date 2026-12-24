package agent

import "sort"

// Attachment runtime seams used by the API's private conversation attachment
// routes and janitor (Exh-b81t).
//
// The API owns authorization and storage; these methods expose only the few
// facts it needs about live sessions without handing out session scratch paths
// or blob references.

// AttachmentInUse reports whether ownerID's live session for artifactID and
// sessionID still depends on attachmentID: it is in the pending prompt set, it
// is in the active set of a streaming/prompt-in-flight session, or a
// transcript/privacy write holds the session's persistence gate.
func (m *Manager) AttachmentInUse(ownerID int64, artifactID, sessionID, attachmentID string) bool {
	if m == nil || attachmentID == "" || sessionID == "" {
		return false
	}
	m.mu.Lock()
	s := m.sessions[sessionID]
	m.mu.Unlock()
	if s == nil || s.OwnerID != ownerID || s.ArtifactID() != artifactID {
		return false
	}
	return s.attachmentInUse(attachmentID)
}

func (s *Session) attachmentInUse(attachmentID string) bool {
	active := false
	s.attachmentMu.Lock()
	for _, summary := range s.activeAttachmentSummaries {
		if summary.ID == attachmentID {
			active = true
			break
		}
	}
	accepted := s.acceptedAttachmentIDs[attachmentID]
	pending := false
	if s.pendingAttachment != nil && s.pendingAttachment.staged != nil {
		for _, entry := range s.pendingAttachment.staged.entries {
			if entry.ID == attachmentID {
				pending = true
				break
			}
		}
	}
	s.attachmentMu.Unlock()
	if accepted {
		return true
	}
	if pending {
		return true
	}
	if active {
		s.mu.Lock()
		running := s.streaming || s.promptInFlight || s.aborting
		s.mu.Unlock()
		if running {
			return true
		}
	}
	// A pending transcript save reads the exact accepted prefix, which may
	// name any staged or active file in this conversation. The save holds
	// persistMu across its read and commit; a privacy write uses the same
	// gate and is brief, so treating the gate as busy is the conservative
	// answer for removal.
	if !s.persistMu.TryLock() {
		return true
	}
	s.persistMu.Unlock()
	return false
}

// PromptBlockedByGuardrail reports whether the prompt that just returned was
// handled by the usage-policy guard rather than sent to the model. The prompt
// gate is serial, so the answer belongs to the caller that held it.
func (s *Session) PromptBlockedByGuardrail() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.guardBlocked
}

// ProtectedAttachmentIDs returns attachment IDs owned by any live session of
// ownerID: active sets, pending prompt sets, and accepted files whose save has
// not completed. The attachment janitor never expires these rows, even if
// their staging lease has passed.
func (m *Manager) ProtectedAttachmentIDs(ownerID int64) []string {
	return m.protectedAttachmentIDs(func(s *Session) bool { return s.OwnerID == ownerID })
}

// AllProtectedAttachmentIDs is ProtectedAttachmentIDs across every owner, for
// the process-wide startup sweep.
func (m *Manager) AllProtectedAttachmentIDs() []string {
	return m.protectedAttachmentIDs(func(*Session) bool { return true })
}

func (m *Manager) protectedAttachmentIDs(include func(*Session) bool) []string {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	sessions := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		if include(s) {
			sessions = append(sessions, s)
		}
	}
	m.mu.Unlock()

	seen := map[string]bool{}
	for _, s := range sessions {
		s.attachmentMu.Lock()
		for _, summary := range s.activeAttachmentSummaries {
			if summary.ID != "" {
				seen[summary.ID] = true
			}
		}
		if s.pendingAttachment != nil && s.pendingAttachment.staged != nil {
			for _, entry := range s.pendingAttachment.staged.entries {
				if entry.ID != "" {
					seen[entry.ID] = true
				}
			}
		}
		for id := range s.acceptedAttachmentIDs {
			if id != "" {
				seen[id] = true
			}
		}
		s.attachmentMu.Unlock()
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}
