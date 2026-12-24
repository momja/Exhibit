package agent

import "strings"

// Bounded attachment turn outcomes (Exh-b81t). A page can replay a submission
// after losing the response; only knowledge of that exact turn ID may say what
// happened to it. Unknown is always safe and never claims completion.
const (
	attachmentOutcomeRunning = "running"
	attachmentOutcomeDone    = "done"
	attachmentOutcomeFailed  = "failed"
	attachmentOutcomeStopped = "stopped"
	attachmentOutcomeUnknown = "unknown"

	attachmentFailureImage      = "image"
	attachmentFailureContext    = "context"
	attachmentFailureProjection = "projection"

	maxAttachmentTurnOutcomes = 128
	maxAttachmentRefTurns     = 128
)

func safeAttachmentFailureCode(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "", attachmentFailureProjection:
		if code == "" {
			return ""
		}
		return attachmentFailureProjection
	case attachmentFailureImage:
		return attachmentFailureImage
	case attachmentFailureContext:
		return attachmentFailureContext
	default:
		return attachmentFailureProjection
	}
}

// AttachmentTurnOutcome reports only what is known about turnID in bounded
// runtime state: running, done, failed, stopped or unknown. A different turn
// running now is never treated as this one's outcome.
func (s *Session) AttachmentTurnOutcome(turnID string) string {
	outcome, _ := s.AttachmentTurnSnapshot(turnID)
	return outcome
}

// AttachmentTurnSnapshot returns the exact outcome known for turnID and the
// attachment turn currently running in this process, atomically under the
// same lock. A caller can never pair one turn's outcome with another turn's
// running flag.
func (s *Session) AttachmentTurnSnapshot(turnID string) (outcome string, runningTurnID string) {
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	outcome = attachmentOutcomeUnknown
	if turnID != "" {
		if known := s.turnOutcomes[turnID]; known != "" {
			outcome = known
		}
	}
	return outcome, s.currentTurnID
}

// addAttachmentEffectTurnID stamps an attributable outcome effect with the
// current attachment turn's identity. Legacy turns have no attachment turn
// identity, so their events are left byte-for-byte unchanged. The caller must
// not hold attachmentMu.
func (s *Session) addAttachmentEffectTurnID(fields map[string]any) {
	s.attachmentMu.Lock()
	turnID := s.currentTurnID
	s.attachmentMu.Unlock()
	if turnID != "" {
		fields["turn_id"] = turnID
	}
}

func (s *Session) rememberAttachmentRefLocked(ref, turnID string) {
	if ref == "" || turnID == "" {
		return
	}
	if s.attachmentRefTurns == nil {
		s.attachmentRefTurns = map[string]string{}
	}
	if _, exists := s.attachmentRefTurns[ref]; !exists {
		s.attachmentRefOrder = append(s.attachmentRefOrder, ref)
	}
	s.attachmentRefTurns[ref] = turnID
	for len(s.attachmentRefOrder) > maxAttachmentRefTurns {
		old := s.attachmentRefOrder[0]
		s.attachmentRefOrder = s.attachmentRefOrder[1:]
		delete(s.attachmentRefTurns, old)
	}
}

func (s *Session) attachmentTurnIDForRefLocked(ref string) string {
	if s.attachmentRefTurns == nil {
		return ""
	}
	return s.attachmentRefTurns[ref]
}

// recordAttachmentTurnOutcomeLocked keeps the first terminal outcome for one
// turn. Running can become any terminal state; a terminal answer such as a
// failed projection or Stop is never overwritten by a later settle.
func (s *Session) recordAttachmentTurnOutcomeLocked(turnID, outcome string) {
	if turnID == "" {
		return
	}
	if s.turnOutcomes == nil {
		s.turnOutcomes = map[string]string{}
	}
	existing := s.turnOutcomes[turnID]
	if existing != "" && existing != attachmentOutcomeRunning {
		return
	}
	if existing == outcome {
		return
	}
	if existing == "" {
		s.turnOutcomeOrder = append(s.turnOutcomeOrder, turnID)
	}
	s.turnOutcomes[turnID] = outcome
	for len(s.turnOutcomeOrder) > maxAttachmentTurnOutcomes {
		old := s.turnOutcomeOrder[0]
		s.turnOutcomeOrder = s.turnOutcomeOrder[1:]
		delete(s.turnOutcomes, old)
	}
}

// noteAttachmentPromptAccepted records the turn identity as soon as Pi accepts
// the prompt response. Binding still must be observed before settling can call
// the turn done.
func (s *Session) noteAttachmentPromptAccepted(staged *stagedAttachments) {
	if staged == nil {
		return
	}
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	staged.accepted = true
	s.rememberAttachmentRefLocked(staged.ref, staged.turnID)
	s.recordAttachmentTurnOutcomeLocked(staged.turnID, attachmentOutcomeRunning)
	s.currentSubmissionID = staged.submissionID
	if s.currentTurnID != staged.turnID {
		s.currentTurnID = staged.turnID
		s.currentTurnRef = staged.ref
		s.currentTurnBound = false
		s.currentTurnHasAttachments = len(staged.entries) > 0
		s.currentTurnProviderFailed = false
	}
}

func (s *Session) noteAttachmentTurnProviderError(failed bool) {
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	if s.currentTurnID == "" {
		return
	}
	s.currentTurnProviderFailed = failed
}

// attachmentTurnCarriesPrivateFiles reports whether provider diagnostics from
// the active turn must be sanitized before leaving this process or being kept.
func (s *Session) attachmentTurnCarriesPrivateFiles() bool {
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	return s.currentTurnID != "" && s.currentTurnHasAttachments
}

func (s *Session) finishAttachmentTurnOnSettle() string {
	id, _ := s.finishAttachmentTurnOnSettleWithOutcome()
	return id
}

// finishAttachmentTurnOnSettleWithOutcome returns the exact settled turn ID
// and its terminal outcome together under the same lock, so the SSE
// agent_settled event can carry both without pairing an ID with another turn's
// result. A stopped or failed turn keeps that terminal outcome.
func (s *Session) finishAttachmentTurnOnSettleWithOutcome() (string, string) {
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	id := s.currentTurnID
	if id == "" {
		return "", ""
	}
	outcome := s.turnOutcomes[id]
	if outcome == "" || outcome == attachmentOutcomeRunning {
		outcome = attachmentOutcomeFailed
		if s.currentTurnBound && !s.currentTurnProviderFailed {
			outcome = attachmentOutcomeDone
		}
		s.recordAttachmentTurnOutcomeLocked(id, outcome)
	}
	if outcome == "" {
		outcome = attachmentOutcomeUnknown
	}
	s.currentTurnID = ""
	s.currentTurnRef = ""
	s.currentSubmissionID = ""
	s.currentTurnBound = false
	s.currentTurnHasAttachments = false
	s.currentTurnProviderFailed = false
	return id, outcome
}

func (s *Session) stopCurrentAttachmentTurn() {
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	if s.currentTurnID != "" {
		s.recordAttachmentTurnOutcomeLocked(s.currentTurnID, attachmentOutcomeStopped)
	}
}

// stopUnboundPendingAttachments cancels exactly the prompt still waiting for
// acceptance and wakes its RPC waiter with ErrAttachmentStoppedBeforeAcceptance.
// The accepted active set from earlier turns is untouched.
func (s *Session) stopUnboundPendingAttachments() {
	s.attachmentMu.Lock()
	pending := s.pendingAttachment
	if pending == nil || pending.bound {
		s.attachmentMu.Unlock()
		return
	}
	staged := pending.staged
	if staged != nil && (staged.accepted || pending.echoed) {
		// Pi accepted the prompt or echoed its user row. Keep the one-use
		// manifest and scratch files so the extension can still bind the
		// accepted row and its projection/persistence never loses the files.
		s.recordAttachmentTurnOutcomeLocked(staged.turnID, attachmentOutcomeStopped)
		s.attachmentMu.Unlock()
		return
	}
	s.pendingAttachment = nil
	if staged != nil {
		s.removePromptManifestLocked(staged.ref)
		s.recordAttachmentTurnOutcomeLocked(staged.turnID, attachmentOutcomeStopped)
		staged.stopped = true
		if staged.stop != nil {
			close(staged.stop)
			staged.stop = nil
		}
	}
	_ = s.writeAttachmentManifestLocked()
	s.attachmentMu.Unlock()
	if staged != nil {
		s.removeStagedFiles(staged.entries)
	}
}

// cancelUnacceptedPendingAttachmentsLocked cancels an unbound, unaccepted
// pending set under attachmentMu and returns it for file cleanup. A bound or
// accepted set is left intact for its accepted user row.
func (s *Session) cancelUnacceptedPendingAttachmentsLocked() *stagedAttachments {
	pending := s.pendingAttachment
	if pending == nil || pending.bound {
		return nil
	}
	staged := pending.staged
	if staged != nil && (staged.accepted || pending.echoed) {
		return nil
	}
	s.pendingAttachment = nil
	if staged != nil {
		s.removePromptManifestLocked(staged.ref)
		s.recordAttachmentTurnOutcomeLocked(staged.turnID, attachmentOutcomeStopped)
		staged.stopped = true
		if staged.cancelAck == nil {
			staged.cancelAck = make(chan struct{})
		}
		if staged.stop != nil {
			close(staged.stop)
			staged.stop = nil
		}
	}
	_ = s.writeAttachmentManifestLocked()
	return staged
}

func (s *Session) attachmentSubmissionCancelled(submissionID string) bool {
	if submissionID == "" {
		return false
	}
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	return s.cancelledSubmissions[submissionID]
}

func (s *Session) noteAttachmentAdmissionStopped(admission ResolvedAttachmentSet) {
	if admission == nil {
		return
	}
	turnID := admission.AttachmentTurnID()
	if turnID == "" {
		return
	}
	s.attachmentMu.Lock()
	s.recordAttachmentTurnOutcomeLocked(turnID, attachmentOutcomeStopped)
	s.attachmentMu.Unlock()
}

func (s *Session) attachmentAdmissionStopped(staged *stagedAttachments) bool {
	if staged == nil {
		return false
	}
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	return staged.stopped
}

// finishAttachmentTurnOnExit is used when the subprocess ends without an
// agent_settled event. A turn without exact settlement is never marked done.
func (s *Session) finishAttachmentTurnOnExit() {
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	if s.currentTurnID == "" {
		return
	}
	if outcome := s.turnOutcomes[s.currentTurnID]; outcome == "" || outcome == attachmentOutcomeRunning {
		s.recordAttachmentTurnOutcomeLocked(s.currentTurnID, attachmentOutcomeFailed)
	}
	s.currentTurnID = ""
	s.currentTurnRef = ""
	s.currentSubmissionID = ""
	s.currentTurnBound = false
	s.currentTurnHasAttachments = false
	s.currentTurnProviderFailed = false
}
