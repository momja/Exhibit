package api

import "sync"

// Attachment reservations for prompt dispatch (Exh-b81t).
//
// Resolving a reused attachment and loading its bytes happens under the
// owner's storage lock, but the lock cannot be held across the runtime prompt
// call. A reservation records the active IDs picked while that lock is held,
// and removal takes the same storage lock and refuses any reserved ID. The
// prompt path holds its reservation until admission (or refusal) has handed
// the set to the runtime, which from then on protects the pending/active turn.

type agentAttachmentReservationKey struct {
	OwnerID      int64
	ArtifactID   string
	SessionID    string
	AttachmentID string
}

type agentAttachmentReservationStore struct {
	mu     sync.Mutex
	counts map[agentAttachmentReservationKey]int
}

func (s *agentAttachmentReservationStore) reserve(keys []agentAttachmentReservationKey) {
	if len(keys) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.counts == nil {
		s.counts = make(map[agentAttachmentReservationKey]int, len(keys))
	}
	for _, key := range keys {
		if key.AttachmentID == "" {
			continue
		}
		s.counts[key]++
	}
}

func (s *agentAttachmentReservationStore) release(keys []agentAttachmentReservationKey) {
	if len(keys) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, key := range keys {
		if key.AttachmentID == "" {
			continue
		}
		switch count := s.counts[key]; count {
		case 0:
		case 1:
			delete(s.counts, key)
		default:
			s.counts[key] = count - 1
		}
	}
}

func (s *agentAttachmentReservationStore) reserved(key agentAttachmentReservationKey) bool {
	if key.AttachmentID == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[key] > 0
}
