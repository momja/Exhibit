package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"
)

// Compact per-process submission receipts (Exh-b81t). A receipt correlates one
// browser-generated submission id with the prompt it admitted, without caching
// request bytes or response bodies. A resumed conversation has a new process
// and therefore a new receipt scope.
const (
	SubmissionUnknown  = "unknown"
	SubmissionPending  = "pending"
	SubmissionAccepted = "accepted"
	SubmissionDone     = "done"
	SubmissionStopped  = "stopped"
	SubmissionFailed   = "failed"
	SubmissionRefused  = "refused"

	maxSubmissionsPerSession = 128
)

var (
	ErrInvalidSubmissionID = errors.New("invalid submission id")
	ErrSubmissionConflict  = errors.New("this message id was already used for a different message")
	ErrSubmissionCapacity  = errors.New("this conversation has too many message receipts")
	ErrSubmissionStopped   = errors.New("this message was stopped before it was sent")
	ErrPromptBlocked       = errors.New("this message was blocked by the usage-policy screen")
)

var submissionIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// ValidSubmissionID reports whether id is a bounded, header-safe submission
// identifier. The browser sends a random UUID; tests and other clients may use
// other opaque tokens with the same restricted alphabet.
func ValidSubmissionID(id string) bool {
	return submissionIDPattern.MatchString(id)
}

// SubmissionRefusal is the compact safe refusal disposition retained for an
// exact retry. It never contains prompt content, credentials, or a response body.
type SubmissionRefusal struct {
	Status          int
	Code            string
	Message         string
	PrivateState    *bool
	PrivacyRevision uint64
}

// SubmissionResult is the current disposition of one submission id.
type SubmissionResult struct {
	ID       string
	Status   string
	Sequence uint64
	Replayed bool
	Refusal  *SubmissionRefusal
}

// SubmissionTicket is the receipt shape exposed on a reconnect ticket.
type SubmissionTicket struct {
	ID                  string           `json:"id"`
	Status              string           `json:"status"`
	Sequence            uint64           `json:"sequence"`
	PendingInteractions []map[string]any `json:"pending_interactions"`
}

type submissionReceipt struct {
	id             string
	fingerprint    [32]byte
	hasFingerprint bool
	status         string
	sequence       uint64
	refusal        *SubmissionRefusal
	stopRequested  bool
	providerFailed bool
	dispatched     bool
	fromFence      bool
	done           chan struct{}
	doneClosed     bool
}

type submissionRun struct {
	id         string
	receipt    *submissionReceipt
	dispatched bool
	rejected   bool
}

// eventMeta says how one published stream record relates to a submission.
type eventMeta struct {
	attribute    bool
	accept       bool
	guardBlocked bool
	// submission names the receipt this record belongs to when it must not
	// follow whichever turn happens to be active at publish time.
	submission   string
	settle       *submissionReceipt
	settleStatus string
}

func cloneSubmissionRefusal(in *SubmissionRefusal) *SubmissionRefusal {
	if in == nil {
		return nil
	}
	out := *in
	if in.PrivateState != nil {
		v := *in.PrivateState
		out.PrivateState = &v
	}
	return &out
}

func newSubmissionReceipt(id string, fingerprint [32]byte, sequence uint64) *submissionReceipt {
	return &submissionReceipt{
		id:             id,
		fingerprint:    fingerprint,
		hasFingerprint: true,
		status:         SubmissionPending,
		sequence:       sequence,
		done:           make(chan struct{}),
	}
}

func (s *Session) closeSubmissionDoneLocked(r *submissionReceipt) {
	if r != nil && !r.doneClosed {
		close(r.done)
		r.doneClosed = true
	}
}

func (s *Session) submissionResultLocked(r *submissionReceipt, replayed bool) SubmissionResult {
	if r == nil {
		return SubmissionResult{Status: SubmissionUnknown, Replayed: replayed}
	}
	return SubmissionResult{
		ID:       r.id,
		Status:   r.status,
		Sequence: r.sequence,
		Replayed: replayed,
		Refusal:  cloneSubmissionRefusal(r.refusal),
	}
}

func (s *Session) acceptSubmissionLocked(id string, sequence uint64) {
	r := s.submissions[id]
	if r == nil {
		return
	}
	if r.status == SubmissionPending || r.status == SubmissionUnknown {
		r.status = SubmissionAccepted
		r.sequence = sequence
		s.closeSubmissionDoneLocked(r)
	}
}

func (s *Session) refuseGuardBlockedLocked(id string, sequence uint64) {
	r := s.submissions[id]
	if r == nil || (r.status != SubmissionPending && r.status != SubmissionUnknown) {
		return
	}
	r.status = SubmissionRefused
	r.sequence = sequence
	if r.refusal == nil {
		r.refusal = &SubmissionRefusal{Status: 422, Message: GuardrailBlockedReply}
	}
	s.closeSubmissionDoneLocked(r)
	if s.activeSubmission == id {
		s.activeSubmission = ""
	}
}

func (s *Session) settleSubmissionLocked(r *submissionReceipt, status string, sequence uint64) {
	if r == nil {
		return
	}
	switch r.status {
	case SubmissionDone, SubmissionStopped, SubmissionFailed, SubmissionRefused:
		// First terminal outcome is kept.
	default:
		r.status = status
		r.sequence = sequence
		s.closeSubmissionDoneLocked(r)
	}
	if s.activeSubmission == r.id {
		s.activeSubmission = ""
	}
}

func (s *Session) takeSettlementSubmissionLocked() (*submissionReceipt, string) {
	id := s.activeSubmission
	if id == "" {
		return nil, ""
	}
	s.activeSubmission = ""
	r := s.submissions[id]
	if r == nil {
		return nil, ""
	}
	status := SubmissionDone
	if r.stopRequested {
		status = SubmissionStopped
	} else if r.providerFailed {
		status = SubmissionFailed
	}
	return r, status
}

func (s *Session) noteActiveSubmissionProviderError() {
	s.mu.Lock()
	if r := s.submissions[s.activeSubmission]; r != nil {
		r.providerFailed = true
	}
	s.mu.Unlock()
}

func (s *Session) markActiveSubmissionStoppedLocked() {
	r := s.submissions[s.activeSubmission]
	if r == nil {
		return
	}
	if r.status == SubmissionPending || r.status == SubmissionAccepted || r.status == SubmissionUnknown {
		r.stopRequested = true
	}
}

func (s *Session) finishActiveSubmissionOnExitLocked() {
	r := s.submissions[s.activeSubmission]
	if r == nil {
		return
	}
	status := SubmissionFailed
	if r.stopRequested {
		status = SubmissionStopped
	}
	if r.status == SubmissionPending || r.status == SubmissionAccepted || r.status == SubmissionUnknown {
		r.status = status
		r.sequence = s.eventSequence
		s.closeSubmissionDoneLocked(r)
	}
	s.activeSubmission = ""
}

// TicketState reads the stream snapshot and one optional receipt under one
// session lock, so a ticket cannot pair a receipt with another cursor.
func (s *Session) TicketState(submissionID string) (AttachmentState, SubmissionTicket) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.attachmentStateLocked()
	if submissionID == "" {
		return state, SubmissionTicket{}
	}
	pending := s.pendingInteractionEventsLocked()
	if r := s.submissions[submissionID]; r != nil {
		return state, SubmissionTicket{ID: submissionID, Status: r.status, Sequence: r.sequence, PendingInteractions: pending}
	}
	return state, SubmissionTicket{ID: submissionID, Status: SubmissionUnknown, PendingInteractions: pending}
}

func stampSubmissionID(line []byte, id string) []byte {
	var fields map[string]json.RawMessage
	if json.Unmarshal(line, &fields) != nil || fields == nil {
		return line
	}
	encoded, err := json.Marshal(id)
	if err != nil {
		return line
	}
	fields["submission_id"] = encoded
	out, err := json.Marshal(fields)
	if err != nil {
		return line
	}
	return out
}

func (s *Session) publishEvent(line []byte, meta eventMeta) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(line) > maxEventLineBytes {
		return 0
	}
	id := meta.submission
	if id == "" && meta.settle != nil {
		id = meta.settle.id
	}
	if id == "" && (meta.attribute || meta.accept || meta.guardBlocked) {
		id = s.activeSubmission
	}
	if meta.attribute && id != "" {
		line = stampSubmissionID(line, id)
		if len(line) > maxEventLineBytes {
			return 0
		}
	}
	s.eventSequence++
	sequence := s.eventSequence
	if meta.accept && id != "" {
		s.acceptSubmissionLocked(id, sequence)
	}
	if meta.guardBlocked {
		s.refuseGuardBlockedLocked(id, sequence)
	}
	if meta.settle != nil {
		s.settleSubmissionLocked(meta.settle, meta.settleStatus, sequence)
	}
	if s.mobile != nil {
		s.mobile.observe(line)
	}
	event := StreamEvent{Sequence: sequence, Data: bytes.Clone(line)}
	s.backlog = append(s.backlog, event)
	s.backlogBytes += len(line)
	for len(s.backlog) > maxBacklog || s.backlogBytes > maxEventQueueBytes {
		s.backlogBytes -= len(s.backlog[0].Data)
		s.backlog[0] = StreamEvent{}
		s.backlog = s.backlog[1:]
	}
	for sub := range s.subs {
		sub.enqueue(event)
	}
	return sequence
}

// RefuseSubmission records a definitive pre-dispatch refusal for a submission
// id, or returns the existing disposition on an exact retry.
func (s *Session) RefuseSubmission(id string, fingerprint [32]byte, refusal SubmissionRefusal) (SubmissionResult, error) {
	if !ValidSubmissionID(id) {
		return SubmissionResult{}, ErrInvalidSubmissionID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.submissions == nil {
		s.submissions = map[string]*submissionReceipt{}
	}
	r := s.submissions[id]
	if r == nil {
		if len(s.submissions) >= maxSubmissionsPerSession {
			return SubmissionResult{}, ErrSubmissionCapacity
		}
		r = newSubmissionReceipt(id, fingerprint, s.eventSequence)
		r.status = SubmissionRefused
		r.refusal = cloneSubmissionRefusal(&refusal)
		s.closeSubmissionDoneLocked(r)
		s.submissions[id] = r
		return s.submissionResultLocked(r, false), nil
	}
	if r.hasFingerprint && r.fingerprint != fingerprint {
		return SubmissionResult{}, ErrSubmissionConflict
	}
	if !r.hasFingerprint {
		r.fingerprint = fingerprint
		r.hasFingerprint = true
		if r.fromFence {
			r.fromFence = false
			return s.submissionResultLocked(r, false), nil
		}
	}
	return s.submissionResultLocked(r, true), nil
}

// PromptSubmission admits one idle-only prompt with a submission id. Exact
// retries join or replay the existing receipt; changed payloads conflict; and
// Stop fences an id before dispatch. The ordinary prompt path remains the one
// that writes Pi and tracks its settlement.
func (s *Session) PromptSubmission(ctx context.Context, id string, fingerprint [32]byte, idleOnly bool, heldTo func() error, message string, images []ImageContent, selection []string, timeZone string, refuse func(error) SubmissionRefusal) (SubmissionResult, error) {
	return s.promptSubmissionWithReferences(ctx, id, fingerprint, idleOnly, heldTo, message, images, selection, timeZone, refuse, nil)
}

// PromptWithReferences is PromptSubmission with the complete attachment
// selection for this prompt. A nil refs is a legacy prompt (refusing while a
// live set exists); an explicit empty selection clears the active set. The
// active set and its revision advance only on Pi's accepted user echo.
func (s *Session) PromptWithReferences(ctx context.Context, id string, fingerprint [32]byte, idleOnly bool, heldTo func() error, message string, images []ImageContent, selection []string, timeZone string, refuse func(error) SubmissionRefusal, refs *ReferenceSet) (SubmissionResult, error) {
	return s.promptSubmissionWithReferences(ctx, id, fingerprint, idleOnly, heldTo, message, images, selection, timeZone, refuse, refs)
}

func (s *Session) promptSubmissionWithReferences(ctx context.Context, id string, fingerprint [32]byte, idleOnly bool, heldTo func() error, message string, images []ImageContent, selection []string, timeZone string, refuse func(error) SubmissionRefusal, refs *ReferenceSet) (SubmissionResult, error) {
	if !ValidSubmissionID(id) {
		return SubmissionResult{}, ErrInvalidSubmissionID
	}
	s.mu.Lock()
	if s.submissions == nil {
		s.submissions = map[string]*submissionReceipt{}
	}
	r := s.submissions[id]
	if r == nil {
		if len(s.submissions) >= maxSubmissionsPerSession {
			s.mu.Unlock()
			return SubmissionResult{}, ErrSubmissionCapacity
		}
		r = newSubmissionReceipt(id, fingerprint, s.eventSequence)
		s.submissions[id] = r
		s.mu.Unlock()
		run := &submissionRun{id: id, receipt: r}
		var staged *stagedReferences
		var err error
		if refs != nil {
			staged, err = s.stageReferences(id, refs)
		}
		if err == nil {
			err = s.prompt(ctx, message, images, selection, timeZone, idleOnly, heldTo, run,
				&referenceAdmission{staged: staged, legacy: refs == nil})
		}
		if err == nil && staged != nil {
			if failure := s.stagedFailure(staged); failure != "" {
				if failure == "stopped" {
					err = ErrSubmissionStopped
				} else {
					err = ErrReferenceFailed
				}
			}
		}
		result, promptErr := s.finishPromptSubmission(r, run, err, refuse)
		s.afterReferencePrompt(staged, run, err, result)
		return result, promptErr
	}
	if r.hasFingerprint && r.fingerprint != fingerprint {
		s.mu.Unlock()
		return SubmissionResult{}, ErrSubmissionConflict
	}
	if !r.hasFingerprint {
		r.fingerprint = fingerprint
		r.hasFingerprint = true
		if r.fromFence {
			r.fromFence = false
			res := s.submissionResultLocked(r, false)
			s.mu.Unlock()
			return res, nil
		}
	}
	if r.status == SubmissionPending {
		done := r.done
		s.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return SubmissionResult{}, ctx.Err()
		}
		s.mu.Lock()
		res := s.submissionResultLocked(r, true)
		s.mu.Unlock()
		return res, nil
	}
	res := s.submissionResultLocked(r, true)
	s.mu.Unlock()
	return res, nil
}

func (s *Session) finishPromptSubmission(r *submissionReceipt, run *submissionRun, err error, refuse func(error) SubmissionRefusal) (SubmissionResult, error) {
	var refusal *SubmissionRefusal
	if err != nil && refuse != nil {
		v := refuse(err)
		refusal = &v
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		switch r.status {
		case SubmissionRefused:
			if r.refusal == nil && refusal != nil {
				r.refusal = refusal
			}
		case SubmissionAccepted, SubmissionDone, SubmissionStopped, SubmissionFailed:
			// Stream evidence already established the outcome; a late HTTP
			// error must not reopen or downgrade it.
		default:
			if run.rejected || !run.dispatched || errors.Is(err, errInteractionDeliveryFailed) {
				if refusal == nil {
					refusal = &SubmissionRefusal{Status: 502, Message: ErrPromptBlocked.Error()}
				}
				r.status = SubmissionRefused
				r.sequence = s.eventSequence
				r.refusal = refusal
				s.closeSubmissionDoneLocked(r)
				if s.activeSubmission == r.id {
					s.activeSubmission = ""
				}
			} else if r.status == SubmissionPending {
				r.status = SubmissionUnknown
				r.sequence = s.eventSequence
				s.closeSubmissionDoneLocked(r)
				// Keep the active id so a late echo or settlement can still
				// prove which outcome this dispatched prompt had.
			}
		}
	} else if r.status == SubmissionPending || r.status == SubmissionUnknown {
		r.status = SubmissionAccepted
		r.sequence = s.eventSequence
		s.closeSubmissionDoneLocked(r)
	}
	return s.submissionResultLocked(r, false), err
}

// AbortSubmission stops exactly one submission id. Before dispatch it fences
// the id as refused; after dispatch it asks Pi to stop only when that id is
// still the active turn at the abort/admission gate. A turn that settled or
// was replaced while Stop waited is left untouched.
func (s *Session) AbortSubmission(ctx context.Context, id string) error {
	if !ValidSubmissionID(id) {
		return ErrInvalidSubmissionID
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	stopKill := context.AfterFunc(ctx, s.kill)
	defer stopKill()
	s.abortMu.Lock()
	defer s.abortMu.Unlock()
	release, err := s.acquireDecision(ctx)
	if err != nil {
		return err
	}
	if release != nil {
		defer func() {
			if release != nil {
				release()
			}
		}()
	}
	needAbort := false
	s.writeMu.Lock()
	s.mu.Lock()
	if s.submissions == nil {
		s.submissions = map[string]*submissionReceipt{}
	}
	r := s.submissions[id]
	if r == nil {
		if len(s.submissions) >= maxSubmissionsPerSession {
			s.mu.Unlock()
			s.writeMu.Unlock()
			return ErrSubmissionCapacity
		}
		r = newSubmissionReceipt(id, [32]byte{}, s.eventSequence)
		r.hasFingerprint = false
		r.status = SubmissionRefused
		r.fromFence = true
		r.stopRequested = true
		r.refusal = &SubmissionRefusal{Status: 409, Message: ErrSubmissionStopped.Error()}
		s.closeSubmissionDoneLocked(r)
		s.submissions[id] = r
	} else {
		switch r.status {
		case SubmissionPending:
			if !r.dispatched {
				r.stopRequested = true
				r.status = SubmissionRefused
				r.sequence = s.eventSequence
				if r.refusal == nil {
					r.refusal = &SubmissionRefusal{Status: 409, Message: ErrSubmissionStopped.Error()}
				}
				s.closeSubmissionDoneLocked(r)
				if s.activeSubmission == id {
					s.activeSubmission = ""
				}
			} else if s.activeSubmission == id {
				r.stopRequested = true
				needAbort = true
			}
		case SubmissionAccepted, SubmissionUnknown:
			if s.activeSubmission == id {
				r.stopRequested = true
				needAbort = true
			}
		}
	}
	if needAbort {
		s.aborting = true
		s.markActiveSubmissionStoppedLocked()
		s.finishDiagnosticsLocked(nil)
		s.interactionsStopped = true
		s.interactionEpoch++
	}
	s.mu.Unlock()
	s.writeMu.Unlock()
	s.cancelReferencesForSubmission(id)
	if !needAbort {
		return nil
	}
	s.expireInteractions("")
	if release != nil {
		release()
		release = nil
	}
	defer func() {
		s.mu.Lock()
		s.aborting = false
		s.mu.Unlock()
	}()
	_, err = s.roundTrip(ctx, map[string]any{"type": "abort"})
	return err
}
