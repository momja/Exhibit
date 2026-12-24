package agent

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/google/uuid"
)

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
	// name any staged or active file in this conversation. The save holds the
	// persistence gate across its read and commit; a privacy or theme write uses
	// the same gate and is brief, so treating the gate as busy is the
	// conservative answer for removal.
	s.mu.Lock()
	if s.persistGate == nil {
		s.persistGate = make(chan struct{}, 1)
	}
	gate := s.persistGate
	s.mu.Unlock()
	select {
	case gate <- struct{}{}:
		<-gate
		return false
	default:
		return true
	}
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

// submissionOwnsActiveTurnLocked reports whether submissionID currently owns
// the live agent turn (an accepted pending/bound set or the active turn).
func (s *Session) submissionOwnsActiveTurnLocked(submissionID string) bool {
	if submissionID == "" {
		return false
	}
	if s.currentSubmissionID == submissionID && s.currentTurnID != "" {
		return true
	}
	if pending := s.pendingAttachment; pending != nil && pending.staged != nil &&
		pending.staged.submissionID == submissionID &&
		(pending.bound || pending.echoed || pending.staged.accepted) {
		return true
	}
	return false
}

var errAttachmentSubmissionNoLongerOwner = errors.New("attachment submission no longer owns the turn")

// waitAttachmentCancelAck keeps this prompt inside promptMu until scoped Stop
// has finished writing any abort for its cancelled screened admission. Without
// it a fresh send could reach Pi before the abort and be interrupted instead.
func (s *Session) waitAttachmentCancelAck(staged *stagedAttachments) {
	if staged == nil {
		return
	}
	s.attachmentMu.Lock()
	ack := staged.cancelAck
	s.attachmentMu.Unlock()
	if ack != nil {
		<-ack
	}
}

// abortPiForCancelledScreening interrupts the exact unaccepted admission Pi
// is still screening. The caller has already verified no other turn owns Pi,
// and this prompt still holds promptMu until the abort line is written.
func (s *Session) abortPiForCancelledScreening(ctx context.Context, staged *stagedAttachments) error {
	line, err := json.Marshal(map[string]any{"type": "abort", "id": uuid.NewString()})
	if err != nil {
		return err
	}
	err = s.writePi(ctx, append(line, '\n'), func() error {
		s.attachmentMu.Lock()
		cancelled := staged != nil && staged.screening && staged.stopped && !staged.accepted
		s.attachmentMu.Unlock()
		if !cancelled {
			return errAttachmentSubmissionNoLongerOwner
		}
		return nil
	})
	if errors.Is(err, errAttachmentSubmissionNoLongerOwner) {
		return nil
	}
	return err
}

// abortPiForSubmission sends Pi's session abort only while the exact
// submission still owns the live turn under writer serialization. It never
// interrupts another turn that started or settled in between. The command is
// not awaited: a slow source preparation must not hold Stop open, and the
// runtime already records the exact turn's stopped outcome here.
func (s *Session) abortPiForSubmission(ctx context.Context, submissionID string) error {
	line, err := json.Marshal(map[string]any{"type": "abort", "id": uuid.NewString()})
	if err != nil {
		return err
	}
	err = s.writePi(ctx, append(line, '\n'), func() error {
		s.attachmentMu.Lock()
		owns := s.submissionOwnsActiveTurnLocked(submissionID)
		s.attachmentMu.Unlock()
		if !owns {
			return errAttachmentSubmissionNoLongerOwner
		}
		return nil
	})
	if errors.Is(err, errAttachmentSubmissionNoLongerOwner) {
		return nil
	}
	return err
}

// AbortAttachmentSubmission cancels one exact client submission for the
// session's lifetime. A Stop may arrive before its multipart body is parsed,
// while files are being staged, while Pi is screening, or after the turn was
// accepted:
//
//   - an unaccepted pending admission is released and its waiter fails with
//     ErrAttachmentStoppedBeforeAcceptance;
//   - an accepted turn keeps its manifest, scratch files and active metadata
//     (its accepted user row still settles), records stopped, and aborts Pi
//     only if this submission still owns the turn when the abort is written;
//   - a different submission owning the turn is never aborted; the target is
//     still tombstoned and ErrAttachmentSubmissionMismatch is returned.
func (s *Session) AbortAttachmentSubmission(ctx context.Context, submissionID string) error {
	if submissionID == "" {
		return ErrAttachmentSubmissionMismatch
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	s.abortMu.Lock()
	defer s.abortMu.Unlock()
	release, err := s.acquireDecision(ctx)
	if err != nil {
		return err
	}

	s.attachmentMu.Lock()
	if s.cancelledSubmissions == nil {
		s.cancelledSubmissions = map[string]bool{}
	}
	s.cancelledSubmissions[submissionID] = true

	pending := s.pendingAttachment
	pendingMatch := pending != nil && pending.staged != nil && pending.staged.submissionID == submissionID
	preserved := pendingMatch && s.submissionOwnsActiveTurnLocked(submissionID)
	var removeStaged *stagedAttachments
	if pendingMatch && !preserved {
		removeStaged = s.cancelUnacceptedPendingAttachmentsLocked()
	} else if preserved {
		s.recordAttachmentTurnOutcomeLocked(pending.staged.turnID, attachmentOutcomeStopped)
	}
	currentMatch := s.currentSubmissionID == submissionID && s.currentTurnID != ""
	if currentMatch {
		s.recordAttachmentTurnOutcomeLocked(s.currentTurnID, attachmentOutcomeStopped)
	}
	ownsActive := preserved || currentMatch
	activeSubmission := ""
	if p := s.pendingAttachment; p != nil && p.staged != nil &&
		(p.bound || p.echoed || p.staged.accepted) {
		activeSubmission = p.staged.submissionID
	}
	if activeSubmission == "" && s.currentTurnID != "" && s.currentSubmissionID != "" {
		activeSubmission = s.currentSubmissionID
	}
	otherOwned := activeSubmission != "" && activeSubmission != submissionID
	var cancelAck chan struct{}
	if removeStaged != nil {
		cancelAck = removeStaged.cancelAck
	}
	s.attachmentMu.Unlock()
	if cancelAck != nil {
		defer close(cancelAck)
	}

	if !ownsActive {
		s.mu.Lock()
		otherRunning := s.streaming
		s.mu.Unlock()
		release()
		if removeStaged != nil {
			s.removeStagedFiles(removeStaged.entries)
		}
		if otherOwned || otherRunning {
			return ErrAttachmentSubmissionMismatch
		}
		if removeStaged != nil && removeStaged.screening {
			return s.abortPiForCancelledScreening(ctx, removeStaged)
		}
		return nil
	}

	s.mu.Lock()
	s.aborting = true
	s.finishDiagnosticsLocked(nil)
	s.interactionsStopped = true
	s.interactionEpoch++
	s.mu.Unlock()
	s.expireInteractions("")
	release()
	if removeStaged != nil {
		s.removeStagedFiles(removeStaged.entries)
	}
	abortErr := s.abortPiForSubmission(ctx, submissionID)
	s.mu.Lock()
	s.aborting = false
	s.mu.Unlock()
	return abortErr
}
