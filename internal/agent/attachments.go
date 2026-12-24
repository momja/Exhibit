package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

// Conversation attachments (Exh-b81t) are admitted separately from Pi's
// inline images. The API validates and authorizes their bytes; this package
// stages only the effective set in the session's private scratch directory,
// lets the Pi extension project that set into provider requests, and records
// display metadata beside each accepted user entry. Bytes never enter Pi's
// session file, RPC events or custom entries.
const (
	attachmentCustomType = "exhibit_attachments"
	attachmentsDirName   = "attachments"
	attachmentsFilesDir  = "files"
	attachmentManifest   = "manifest.json"
	// Each prompt gets an immutable manifest bound by a leading host marker in
	// Pi's input event. The marker is removed by the input transform before
	// screening, persistence or provider dispatch; the exact reference keeps a
	// late hook from an older admission from reading a newer manifest.
	attachmentPromptManifestPrefix = "prompt-"
	attachmentPromptMarkerPrefix   = "<!--exhibit-attachment-binding:"
	attachmentPromptMarkerSuffix   = "-->"
	maxAttachments                 = 8
)

// AttachmentSummary is the only attachment shape that leaves this package:
// an opaque ID and display metadata, never bytes, paths or blob references.
type AttachmentSummary struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	MimeType    string `json:"mime_type"`
	Size        int64  `json:"size"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

// ResolvedAttachment is one server-validated attachment supplied by the API
// for one prompt. Data is copied into private session scratch before dispatch.
type ResolvedAttachment struct {
	ID       string
	Name     string
	MimeType string
	Size     int64
	Data     []byte
}

// ResolvedAttachmentSet is the narrow seam between the API's validation/
// storage layer and the live runtime. The API resolves and authorizes bytes;
// the runtime never queries storage. AttachmentAdmission is the ordinary
// implementation.
type ResolvedAttachmentSet interface {
	ResolvedAttachments() []ResolvedAttachment
	InheritedAttachments() bool
	ExpectedAttachmentRevision() *uint64
	AttachmentTurnID() string
	AttachmentSubmissionID() string
}

// AttachmentAdmission is the complete effective attachment set for one prompt.
// A zero/empty Attachments slice means the active set is explicitly cleared.
// Inherited marks follow-ups that carry the previous live active set rather
// than a new selection. ExpectedRevision, when set, makes admission fail with
// ErrAttachmentsChanged if another tab changed the active set in the meantime.
type AttachmentAdmission struct {
	Attachments      []ResolvedAttachment
	Inherited        bool
	ExpectedRevision *uint64
	// TurnID identifies this delivery in the conversation. The API sets a
	// fresh ID per unique send so replay can reconcile the exact turn; zero
	// falls back to a server-generated ID for older callers and tests.
	TurnID string
	// SubmissionID is the stable client send identity used by scoped Stop.
	// A cancellation arriving before multipart processing still tombstones
	// this exact send for the session lifetime.
	SubmissionID string
}

func (a AttachmentAdmission) ResolvedAttachments() []ResolvedAttachment { return a.Attachments }
func (a AttachmentAdmission) InheritedAttachments() bool                { return a.Inherited }
func (a AttachmentAdmission) ExpectedAttachmentRevision() *uint64       { return a.ExpectedRevision }
func (a AttachmentAdmission) AttachmentTurnID() string                  { return a.TurnID }
func (a AttachmentAdmission) AttachmentSubmissionID() string            { return a.SubmissionID }

// ActiveAttachmentState is the live active set and its revision, for pages,
// History reuse and follow-up resolution.
type ActiveAttachmentState struct {
	Attachments        []AttachmentSummary `json:"attachments"`
	AttachmentRevision uint64              `json:"attachment_revision"`
}

// ErrAttachmentsChanged means the caller prepared a send against an active
// set that another request changed before admission.
var ErrAttachmentsChanged = errors.New("the conversation's active attachments changed before the request was sent")

// ErrAttachmentGuardRefused means an attachment-aware prompt was definitively
// refused by the usage-policy guard before the model saw it. The staged files
// are already released; legacy prompts keep their existing accepted response.
var ErrAttachmentGuardRefused = errors.New("the attachment request was refused by the usage-policy guard")

// ErrPromptInputUnavailable means Pi handled a prompt without starting a turn
// because its input could not be read (for example an unreadable prompt
// manifest). No user row was accepted and no model request was made.
var ErrPromptInputUnavailable = errors.New("the prompt input was unavailable before the turn started")

// ErrAttachmentInputUnavailable is the attachment-aware form of
// ErrPromptInputUnavailable. Staged files and the pending manifest are
// released, and the caller can preserve and retry the draft.
var ErrAttachmentInputUnavailable = fmt.Errorf("%w: attachment input", ErrPromptInputUnavailable)

// ErrAttachmentStoppedBeforeAcceptance means Stop cancelled an attachment-aware
// prompt while Pi was still screening it, before the extension bound the
// accepted user row. The staged files are released and the caller can restore
// the draft without waiting for a turn that never started.
var ErrAttachmentStoppedBeforeAcceptance = errors.New("the attachment request was stopped before it was accepted")

// ErrAttachmentSubmissionMismatch means a scoped Stop named a submission
// while a different submission's turn owns the live agent. The target is
// still tombstoned, but the unrelated turn is never aborted.
var ErrAttachmentSubmissionMismatch = errors.New("a different attachment submission owns the running turn")

// attachmentProjectionFailedError is the fixed live error for a failed
// attachment projection; attachment_failure carries the catalogue code.
const attachmentProjectionFailedError = "attachment projection failed"

// closedOrStopping reports whether this process can no longer accept or settle
// a delivered prompt, so its pending admission may be discarded locally.
func (s *Session) closedOrStopping() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed || s.stopping
}

type manifestSet struct {
	Ref         string                    `json:"ref,omitempty"`
	TurnID      string                    `json:"turn_id"`
	Inherited   bool                      `json:"inherited"`
	Attachments []attachmentManifestEntry `json:"attachments"`
}

type attachmentManifestEntry struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	MimeType string `json:"mime_type"`
	Size     int64  `json:"size"`
	Kind     string `json:"kind"`
	File     string `json:"file"`
}

type attachmentManifestFile struct {
	Version      int          `json:"version"`
	PromptRef    string       `json:"prompt_ref,omitempty"`
	PromptDigest string       `json:"prompt_digest,omitempty"`
	Pending      *manifestSet `json:"pending,omitempty"`
}

type stagedAttachments struct {
	ref          string
	turnID       string
	submissionID string
	promptDigest string
	inherited    bool
	entries      []attachmentManifestEntry
	summaries    []AttachmentSummary
	// accepted marks Pi's preflight acceptance (or a user echo/bind) so a
	// later Stop preserves the metadata binding and files for the accepted
	// user row instead of discarding them as unaccepted staging.
	accepted bool
	// screening marks that this admission passed the prompt write's fence and
	// is being handed to Pi, so scoped Stop must interrupt exactly this
	// screened prompt when it is still unaccepted.
	screening bool
	// stop is closed when Stop cancels this exact pending admission before
	// Pi accepts it. stopped stays readable after the pending set is cleared.
	stop    chan struct{}
	stopped bool
	// cancelAck is closed by scoped Stop after it has finished deciding and
	// writing any Pi abort for this exact screened admission. Holding promptMu
	// until then keeps a racing fresh send from reaching Pi before the abort.
	cancelAck chan struct{}
}

type pendingAttachment struct {
	staged *stagedAttachments
	bound  bool
	echoed bool
}

func attachmentKind(mimeType string) string {
	if strings.HasPrefix(strings.ToLower(mimeType), "image/") {
		return "image"
	}
	return "text"
}

func (e attachmentManifestEntry) summary() AttachmentSummary {
	return AttachmentSummary{ID: e.ID, Name: e.Name, MimeType: e.MimeType, Size: e.Size}
}

func cloneAttachmentSummaries(in []AttachmentSummary) []AttachmentSummary {
	out := make([]AttachmentSummary, len(in))
	copy(out, in)
	return out
}

func summariesEqual(a, b []AttachmentSummary) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (s *Session) attachmentsDir() string {
	return filepath.Join(s.workDir, attachmentsDirName)
}

func (s *Session) attachmentManifestPath() string {
	return filepath.Join(s.attachmentsDir(), attachmentManifest)
}

func (s *Session) promptManifestPath(ref string) string {
	return filepath.Join(s.attachmentsDir(), attachmentPromptManifestPrefix+ref+".json")
}

func attachmentPromptMarker(ref string) string {
	return attachmentPromptMarkerPrefix + ref + attachmentPromptMarkerSuffix
}

func (s *Session) stageAttachments(admission ResolvedAttachmentSet) (*stagedAttachments, error) {
	if admission == nil {
		return nil, nil
	}
	resolved := admission.ResolvedAttachments()
	if len(resolved) > maxAttachments {
		return nil, fmt.Errorf("at most %d attachments may be sent", maxAttachments)
	}
	if submissionID := admission.AttachmentSubmissionID(); submissionID != "" && s.attachmentSubmissionCancelled(submissionID) {
		s.noteAttachmentAdmissionStopped(admission)
		return nil, ErrAttachmentStoppedBeforeAcceptance
	}
	turnID := admission.AttachmentTurnID()
	if turnID == "" {
		turnID = uuid.NewString()
	}
	staged := &stagedAttachments{
		ref:          uuid.NewString(),
		turnID:       turnID,
		submissionID: admission.AttachmentSubmissionID(),
		inherited:    admission.InheritedAttachments(),
		entries:      make([]attachmentManifestEntry, 0, len(resolved)),
		summaries:    make([]AttachmentSummary, 0, len(resolved)),
		stop:         make(chan struct{}),
	}
	if len(resolved) == 0 {
		return staged, nil
	}
	if s.workDir == "" {
		return nil, errors.New("session scratch directory is unavailable")
	}
	dir := s.attachmentsDir()
	filesDir := filepath.Join(dir, attachmentsFilesDir)
	if err := os.MkdirAll(filesDir, 0o700); err != nil {
		return nil, fmt.Errorf("create attachment scratch: %w", err)
	}
	for _, attachment := range resolved {
		if attachment.ID == "" || attachment.Name == "" || attachment.MimeType == "" {
			s.removeStagedFiles(staged.entries)
			return nil, errors.New("attachment requires an id, name and content type")
		}
		name := uuid.NewString() + ".bin"
		relative := filepath.ToSlash(filepath.Join(attachmentsFilesDir, name))
		full := filepath.Join(dir, filepath.FromSlash(relative))
		if err := os.WriteFile(full, attachment.Data, 0o600); err != nil {
			s.removeStagedFiles(staged.entries)
			return nil, fmt.Errorf("stage attachment: %w", err)
		}
		entry := attachmentManifestEntry{
			ID:       attachment.ID,
			Name:     attachment.Name,
			MimeType: attachment.MimeType,
			Size:     int64(len(attachment.Data)),
			Kind:     attachmentKind(attachment.MimeType),
			File:     relative,
		}
		staged.entries = append(staged.entries, entry)
		staged.summaries = append(staged.summaries, entry.summary())
	}
	return staged, nil
}

func (s *Session) removeStagedFiles(entries []attachmentManifestEntry) {
	for _, entry := range entries {
		s.removeAttachmentFile(entry.File)
	}
}

// writeAttachmentManifestLocked updates the legacy single manifest beside
// the scratch files. Production prompts bind their own immutable manifest;
// this alias keeps older callers and tests able to inspect the current pending
// state without ever being consulted by a marked prompt.
func (s *Session) writeAttachmentManifestLocked() error {
	if s.workDir == "" {
		return nil
	}
	dir := s.attachmentsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create attachment scratch: %w", err)
	}
	var manifest attachmentManifestFile
	manifest.Version = 1
	if pending := s.pendingAttachment; pending != nil && !pending.bound && pending.staged != nil {
		manifest.Pending = &manifestSet{
			Ref:         pending.staged.ref,
			TurnID:      pending.staged.turnID,
			Inherited:   pending.staged.inherited,
			Attachments: pending.staged.entries,
		}
	}
	return s.writeManifestFileLocked(s.attachmentManifestPath(), manifest)
}

// writePromptManifestLocked writes one immutable manifest dedicated to the
// exact prompt reference carried in its host marker. The file is removed when
// the admission retires, so a late hook can neither read a later prompt's
// manifest nor treat a cancelled admission as current.
func (s *Session) writePromptManifestLocked(ref, digest string, manifest attachmentManifestFile) error {
	if s.workDir == "" {
		return nil
	}
	if err := os.MkdirAll(s.attachmentsDir(), 0o700); err != nil {
		return fmt.Errorf("create attachment scratch: %w", err)
	}
	manifest.Version = 1
	manifest.PromptRef = ref
	manifest.PromptDigest = digest
	return s.writeManifestFileLocked(s.promptManifestPath(ref), manifest)
}

func (s *Session) writeManifestFileLocked(path string, manifest attachmentManifestFile) error {
	data, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write attachment manifest: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("publish attachment manifest: %w", err)
	}
	return nil
}

func (s *Session) removePromptManifestLocked(ref string) {
	if s.workDir == "" || ref == "" {
		return
	}
	if err := os.Remove(s.promptManifestPath(ref)); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("remove prompt manifest", slog.String("session_id", s.ID), slog.String("err", err.Error()))
	}
}

func (s *Session) armPendingAttachments(staged *stagedAttachments, expected *uint64) error {
	if staged == nil {
		return nil
	}
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	if expected != nil && s.attachmentRevision != *expected {
		return ErrAttachmentsChanged
	}
	if s.pendingAttachment != nil && !s.pendingAttachment.bound {
		return errors.New("another attachment set is already pending")
	}
	if staged.submissionID != "" && s.cancelledSubmissions[staged.submissionID] {
		s.recordAttachmentTurnOutcomeLocked(staged.turnID, attachmentOutcomeStopped)
		return ErrAttachmentStoppedBeforeAcceptance
	}
	s.pendingAttachment = &pendingAttachment{staged: staged}
	s.rememberAttachmentRefLocked(staged.ref, staged.turnID)
	promptManifest := attachmentManifestFile{
		Pending: &manifestSet{
			Ref:         staged.ref,
			TurnID:      staged.turnID,
			Inherited:   staged.inherited,
			Attachments: staged.entries,
		},
	}
	if err := s.writePromptManifestLocked(staged.ref, staged.promptDigest, promptManifest); err != nil {
		s.pendingAttachment = nil
		return err
	}
	if err := s.writeAttachmentManifestLocked(); err != nil {
		s.pendingAttachment = nil
		s.removePromptManifestLocked(staged.ref)
		return err
	}
	return nil
}

// ensureAttachmentManifest writes the current manifest, including the empty
// version-1 manifest for a prompt with no attachment admission. The guard and
// projector require that file on every prompt: a missing or malformed manifest
// is a failure, never an ordinary un-attached prompt.
func (s *Session) ensureAttachmentManifest() error {
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	return s.writeAttachmentManifestLocked()
}

// ensurePromptAttachmentManifest binds an ordinary prompt without an
// attachment admission to its own empty manifest as well, so its guard hook
// can never read the next prompt's pending files.
func (s *Session) ensurePromptAttachmentManifest(ref, digest string) error {
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	if err := s.writePromptManifestLocked(ref, digest, attachmentManifestFile{}); err != nil {
		return err
	}
	if err := s.writeAttachmentManifestLocked(); err != nil {
		s.removePromptManifestLocked(ref)
		return err
	}
	return nil
}

// discardUnboundPendingAttachments releases a staged set whose prompt was
// refused or interrupted before the extension bound it. Active attachments
// from earlier accepted turns stay untouched.
func (s *Session) discardUnboundPendingAttachments() {
	s.discardUnboundPendingAttachmentsMatching("")
}

// discardUnboundPendingAttachmentsMatching releases the pending set only when
// expectedRef is empty (legacy plain prompts) or names that exact still-unbound
// admission. A late refusal from a stopped screen therefore never clears the
// next admission.
func (s *Session) discardUnboundPendingAttachmentsMatching(expectedRef string) bool {
	s.attachmentMu.Lock()
	pending := s.pendingAttachment
	if pending == nil || pending.bound {
		s.attachmentMu.Unlock()
		return expectedRef == ""
	}
	if expectedRef != "" && (pending.staged == nil || pending.staged.ref != expectedRef) {
		s.attachmentMu.Unlock()
		return false
	}
	staged := pending.staged
	s.pendingAttachment = nil
	if staged != nil {
		s.removePromptManifestLocked(staged.ref)
	}
	_ = s.writeAttachmentManifestLocked()
	s.attachmentMu.Unlock()
	if staged != nil {
		s.removeStagedFiles(staged.entries)
	}
	return true
}

// checkAttachmentRevision compares the active revision before any scratch
// bytes are written, and again under the manifest writer at admission.
func (s *Session) checkAttachmentRevision(admission ResolvedAttachmentSet) error {
	if admission == nil {
		return nil
	}
	expected := admission.ExpectedAttachmentRevision()
	if expected == nil {
		return nil
	}
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	if s.attachmentRevision != *expected {
		return ErrAttachmentsChanged
	}
	return nil
}

func (s *Session) discardStagedAttachments(staged *stagedAttachments) {
	if staged == nil {
		return
	}
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	if pending := s.pendingAttachment; pending != nil && pending.staged != nil && pending.staged.ref == staged.ref {
		if pending.bound {
			return
		}
		s.pendingAttachment = nil
		s.removePromptManifestLocked(staged.ref)
		_ = s.writeAttachmentManifestLocked()
		s.removeStagedFiles(staged.entries)
		return
	}
	// Staged before admission (or after a bind already moved it to active):
	// delete only files that are not part of the live active set.
	for _, entry := range staged.entries {
		if s.activeAttachmentHasFileLocked(entry.File) {
			return
		}
	}
	s.removeStagedFiles(staged.entries)
}

func (s *Session) activeAttachmentHasFileLocked(file string) bool {
	for _, entry := range s.activeAttachmentEntries {
		if entry.File == file {
			return true
		}
	}
	return false
}

func (s *Session) removeAttachmentFile(relative string) {
	if s.workDir == "" || relative == "" {
		return
	}
	dir := s.attachmentsDir()
	clean := filepath.Clean(filepath.Join(dir, filepath.FromSlash(relative)))
	if clean == dir || !strings.HasPrefix(clean, dir+string(filepath.Separator)) {
		return
	}
	if err := os.Remove(clean); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("remove attachment scratch file", slog.String("session_id", s.ID), slog.String("err", err.Error()))
	}
}

// attachmentIDsInSessionFile reads only the attachment IDs of custom entries
// in an exact saved session-file prefix. A successful SaveTranscript has
// promoted every non-tombstoned upload named there, so those IDs no longer
// need staging protection.
func attachmentIDsInSessionFile(file string) map[string]bool {
	ids := map[string]bool{}
	for _, line := range strings.Split(file, "\n") {
		if !strings.Contains(line, attachmentCustomType) {
			continue
		}
		var entry struct {
			Type       string `json:"type"`
			CustomType string `json:"customType"`
			Data       struct {
				Attachments []struct {
					ID string `json:"id"`
				} `json:"attachments"`
			} `json:"data"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil || entry.Type != "custom" || entry.CustomType != attachmentCustomType {
			continue
		}
		for _, attachment := range entry.Data.Attachments {
			if attachment.ID != "" {
				ids[attachment.ID] = true
			}
		}
	}
	return ids
}

func (s *Session) markAttachmentsPersisted(file string) {
	ids := attachmentIDsInSessionFile(file)
	if len(ids) == 0 {
		return
	}
	s.attachmentMu.Lock()
	for id := range ids {
		delete(s.acceptedAttachmentIDs, id)
	}
	s.attachmentMu.Unlock()
}

func (s *Session) bindPendingAttachments(ref string) {
	s.attachmentMu.Lock()
	pending := s.pendingAttachment
	if pending == nil || pending.staged == nil || pending.staged.ref != ref || pending.bound {
		s.attachmentMu.Unlock()
		return
	}
	pending.staged.accepted = true
	oldEntries := s.activeAttachmentEntries
	newEntries := pending.staged.entries
	newSummaries := cloneAttachmentSummaries(pending.staged.summaries)
	changed := !summariesEqual(s.activeAttachmentSummaries, newSummaries)
	s.activeAttachmentEntries = newEntries
	s.activeAttachmentSummaries = newSummaries
	// Accepted files stay protected until a transcript save confirms them,
	// even after a later selection replaces the active set. Otherwise a failed
	// save followed by replacement lets the staging lease expire and every
	// later save referencing this turn rolls back.
	if s.acceptedAttachmentIDs == nil {
		s.acceptedAttachmentIDs = map[string]bool{}
	}
	for _, entry := range newEntries {
		if entry.ID != "" {
			s.acceptedAttachmentIDs[entry.ID] = true
		}
	}
	if changed {
		s.attachmentRevision++
	}
	revision := s.attachmentRevision
	pending.bound = true
	if pending.echoed {
		s.pendingAttachment = nil
	}
	s.recordAttachmentTurnOutcomeLocked(pending.staged.turnID, attachmentOutcomeRunning)
	s.currentTurnID = pending.staged.turnID
	s.currentTurnRef = pending.staged.ref
	s.currentSubmissionID = pending.staged.submissionID
	s.currentTurnBound = true
	s.currentTurnHasAttachments = len(newEntries) > 0
	s.currentTurnProviderFailed = false
	s.removePromptManifestLocked(pending.staged.ref)
	_ = s.writeAttachmentManifestLocked() // pending is consumed once bound
	s.attachmentMu.Unlock()

	s.removeStagedFiles(oldEntries)
	if changed {
		s.broadcastAttachmentState(newSummaries, revision)
	}
}

func (s *Session) failPendingAttachments(ref, code string) {
	safeCode := safeAttachmentFailureCode(code)
	if safeCode == "" {
		safeCode = attachmentFailureProjection
	}
	s.attachmentMu.Lock()
	pending := s.pendingAttachment
	matched := pending != nil && pending.staged != nil && (ref == "-" || pending.staged.ref == ref)
	turnID := ""
	if matched {
		turnID = pending.staged.turnID
		if !pending.bound {
			staged := pending.staged
			s.pendingAttachment = nil
			s.removePromptManifestLocked(staged.ref)
			_ = s.writeAttachmentManifestLocked()
			s.recordAttachmentTurnOutcomeLocked(turnID, attachmentOutcomeFailed)
			s.attachmentMu.Unlock()
			s.removeStagedFiles(staged.entries)
			s.broadcastAttachmentFailure(safeCode, turnID)
			return
		}
		if pending.echoed {
			s.pendingAttachment = nil
		}
	} else if ref != "" && ref != "-" {
		turnID = s.attachmentTurnIDForRefLocked(ref)
	}
	if turnID == "" && ref == "-" {
		turnID = s.currentTurnID
	}
	if turnID != "" {
		s.recordAttachmentTurnOutcomeLocked(turnID, attachmentOutcomeFailed)
	}
	s.attachmentMu.Unlock()
	// A failure after bind has already cleared the pending object (the bind
	// signal and echo are both complete), yet the accepted turn still needs a
	// visible failure notice.
	s.broadcastAttachmentFailure(safeCode, turnID)
}

func (s *Session) broadcastAttachmentFailure(code, turnID string) {
	if code = safeAttachmentFailureCode(code); code == "" {
		code = attachmentFailureProjection
	}
	ev, _ := json.Marshal(map[string]any{
		"type":               "extension_error",
		"error":              attachmentProjectionFailedError,
		"attachment_failure": code,
		"turn_id":            turnID,
	})
	s.broadcast(ev)
}

func (s *Session) broadcastAttachmentState(summaries []AttachmentSummary, revision uint64) {
	if summaries == nil {
		summaries = []AttachmentSummary{}
	}
	ev, _ := json.Marshal(map[string]any{
		"type":                "exhibit_attachments",
		"attachments":         summaries,
		"attachment_revision": revision,
	})
	s.broadcast(ev)
}

// takePendingEchoMetadata returns the metadata for the next accepted user
// message_end. It also consumes the pending turn once both echo and bind are
// complete. The returned summaries are a private copy.
func (s *Session) takePendingEchoMetadata() ([]AttachmentSummary, string, bool, bool) {
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	pending := s.pendingAttachment
	if pending == nil || pending.staged == nil || pending.echoed {
		return nil, "", false, false
	}
	summaries := cloneAttachmentSummaries(pending.staged.summaries)
	turnID := pending.staged.turnID
	inherited := pending.staged.inherited
	pending.echoed = true
	if pending.staged != nil {
		pending.staged.accepted = true
	}
	s.recordAttachmentTurnOutcomeLocked(turnID, attachmentOutcomeRunning)
	if pending.bound {
		s.pendingAttachment = nil
	}
	return summaries, turnID, inherited, true
}

// ActiveAttachments reports the live active set and its revision.
func (s *Session) ActiveAttachments() ActiveAttachmentState {
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	return ActiveAttachmentState{
		Attachments:        cloneAttachmentSummaries(s.activeAttachmentSummaries),
		AttachmentRevision: s.attachmentRevision,
	}
}

// MarkAttachmentsUnavailable updates active summaries whose stored blob was
// removed. The active set stays visible to every tab with the unavailable
// marker and a new revision.
func (s *Session) MarkAttachmentsUnavailable(ids []string) uint64 {
	if len(ids) == 0 {
		return s.ActiveAttachments().AttachmentRevision
	}
	wanted := make(map[string]bool, len(ids))
	ordered := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" && !wanted[id] {
			wanted[id] = true
			ordered = append(ordered, id)
		}
	}
	if len(ordered) == 0 {
		return s.ActiveAttachments().AttachmentRevision
	}
	s.attachmentMu.Lock()
	changed := false
	var files []string
	for i := range s.activeAttachmentSummaries {
		if wanted[s.activeAttachmentSummaries[i].ID] && !s.activeAttachmentSummaries[i].Unavailable {
			s.activeAttachmentSummaries[i].Unavailable = true
			changed = true
		}
	}
	for i := range s.activeAttachmentEntries {
		if wanted[s.activeAttachmentEntries[i].ID] && s.activeAttachmentEntries[i].File != "" {
			files = append(files, s.activeAttachmentEntries[i].File)
			s.activeAttachmentEntries[i].File = ""
		}
	}
	if changed {
		s.attachmentRevision++
	}
	revision := s.attachmentRevision
	summaries := cloneAttachmentSummaries(s.activeAttachmentSummaries)
	s.attachmentMu.Unlock()
	for _, file := range files {
		s.removeAttachmentFile(file)
	}
	if changed {
		s.broadcastAttachmentState(summaries, revision)
	}
	// Conversation-scoped tombstones reach every tab even when the removed file
	// is no longer in the active set: retained replay and History chips still
	// name it. The event is retained in the session backlog like any other.
	for _, id := range ordered {
		ev, _ := json.Marshal(map[string]any{
			"type":          "exhibit_attachment_removed",
			"attachment_id": id,
		})
		s.broadcast(ev)
	}
	return revision
}

// attachmentEchoMetadata adds the accepted metadata to Pi's user message_end
// on its way to subscribers. Existing messages without an attachment turn are
// returned byte-for-byte unchanged.
func (s *Session) attachmentEchoMetadata(line []byte, probeType string, message json.RawMessage) []byte {
	if probeType != "message_end" {
		return line
	}
	var role struct {
		Role string `json:"role"`
	}
	if json.Unmarshal(message, &role) != nil || role.Role != "user" {
		return line
	}
	summaries, turnID, inherited, ok := s.takePendingEchoMetadata()
	if !ok {
		return line
	}
	if summaries == nil {
		summaries = []AttachmentSummary{}
	}
	var event map[string]json.RawMessage
	if json.Unmarshal(line, &event) != nil {
		return line
	}
	var msg map[string]json.RawMessage
	if json.Unmarshal(message, &msg) != nil {
		return line
	}
	encodedSummaries, err := json.Marshal(summaries)
	if err != nil {
		return line
	}
	encodedTurn, _ := json.Marshal(turnID)
	encodedInherited, _ := json.Marshal(inherited)
	msg["attachments"] = encodedSummaries
	msg["turn_id"] = encodedTurn
	msg["inherited"] = encodedInherited
	encodedMessage, err := json.Marshal(msg)
	if err != nil {
		return line
	}
	event["message"] = encodedMessage
	encodedEvent, err := json.Marshal(event)
	if err != nil {
		return line
	}
	return encodedEvent
}

// attachmentEventMetadata adds the live attachment turn identity to terminal
// events where the runtime knows it exactly: agent_settled carries the settled
// turn ID and its exact terminal outcome (done, failed, stopped or unknown),
// and message_end carries the active attachment turn ID. Events with no
// attachment turn are returned byte-for-byte unchanged.
func (s *Session) attachmentEventMetadata(line []byte, probeType, settledTurnID, settledOutcome string) []byte {
	switch probeType {
	case "agent_settled":
		if settledTurnID == "" {
			return line
		}
		var event map[string]json.RawMessage
		if json.Unmarshal(line, &event) != nil {
			return line
		}
		encoded, err := json.Marshal(settledTurnID)
		if err != nil {
			return line
		}
		if settledOutcome == "" {
			settledOutcome = attachmentOutcomeUnknown
		}
		encodedOutcome, err := json.Marshal(settledOutcome)
		if err != nil {
			return line
		}
		event["turn_id"] = encoded
		event["turn_outcome"] = encodedOutcome
		out, err := json.Marshal(event)
		if err != nil {
			return line
		}
		return out
	case "message_end":
		var event map[string]json.RawMessage
		if json.Unmarshal(line, &event) != nil {
			return line
		}
		var msg map[string]json.RawMessage
		if json.Unmarshal(event["message"], &msg) != nil {
			return line
		}
		if _, exists := msg["turn_id"]; exists {
			return line
		}
		var role string
		if json.Unmarshal(msg["role"], &role) != nil || role == "user" || role == "" {
			return line
		}
		s.attachmentMu.Lock()
		turnID := s.currentTurnID
		s.attachmentMu.Unlock()
		if turnID == "" {
			return line
		}
		encoded, err := json.Marshal(turnID)
		if err != nil {
			return line
		}
		msg["turn_id"] = encoded
		encodedMessage, err := json.Marshal(msg)
		if err != nil {
			return line
		}
		event["message"] = encodedMessage
		out, err := json.Marshal(event)
		if err != nil {
			return line
		}
		return out
	default:
		return line
	}
}

// Cleanup for sessions that end with an unbound pending set. The active files
// live under workDir, which removeScratch deletes on shutdown, and the
// extension deletes them once projection has loaded them.
func (s *Session) cleanupPendingAttachmentsOnSettle() {
	s.attachmentMu.Lock()
	pending := s.pendingAttachment
	if pending == nil {
		s.attachmentMu.Unlock()
		return
	}
	if pending.bound {
		s.pendingAttachment = nil
		s.attachmentMu.Unlock()
		return
	}
	staged := pending.staged
	recorded := pending.echoed
	s.pendingAttachment = nil
	if staged != nil {
		s.removePromptManifestLocked(staged.ref)
	}
	_ = s.writeAttachmentManifestLocked()
	turnID := ""
	if staged != nil {
		turnID = staged.turnID
	}
	if recorded && turnID != "" {
		s.recordAttachmentTurnOutcomeLocked(turnID, attachmentOutcomeFailed)
	}
	s.attachmentMu.Unlock()
	if staged != nil {
		s.removeStagedFiles(staged.entries)
	}
	if recorded {
		s.broadcastAttachmentFailure(attachmentFailureProjection, turnID)
	}
}

// PromptAttachments is Prompt with a server-validated attachment admission.
func (s *Session) PromptAttachments(ctx context.Context, message string, images []ImageContent, selection []string, timeZone string, admission ResolvedAttachmentSet) error {
	return s.promptWithAttachments(ctx, message, images, selection, timeZone, false, nil, admission)
}

// PromptIdleAttachments is PromptIdle with a server-validated attachment admission.
func (s *Session) PromptIdleAttachments(ctx context.Context, message string, images []ImageContent, selection []string, timeZone string, admission ResolvedAttachmentSet) error {
	return s.promptWithAttachments(ctx, message, images, selection, timeZone, true, nil, admission)
}

// PromptHeldToAttachments is PromptHeldTo with a server-validated attachment
// admission. Admission and privacy are checked together at the moment the
// prompt is written to Pi.
func (s *Session) PromptHeldToAttachments(ctx context.Context, expectPrivate bool, artifactDefault func() (bool, error), idleOnly bool, message string, images []ImageContent, selection []string, timeZone string, admission ResolvedAttachmentSet) error {
	return s.promptWithAttachments(ctx, message, images, selection, timeZone, idleOnly, func() error {
		private, _, err := s.StatePrivate(artifactDefault)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrPrivacyUnknown, err)
		}
		if private != expectPrivate {
			return ErrPrivacyChanged
		}
		return nil
	}, admission)
}

func (s *Session) handleAttachmentSignal(detail string) {
	verb, rest, _ := strings.Cut(detail, " ")
	switch verb {
	case "bound":
		s.bindPendingAttachments(strings.TrimSpace(rest))
	case "failed":
		fields := strings.Fields(rest)
		ref, code := "-", attachmentFailureProjection
		if len(fields) > 0 && fields[0] != "" {
			ref = fields[0]
		}
		if len(fields) > 1 {
			code = fields[1]
		}
		s.failPendingAttachments(ref, code)
	}
}

func (s *Session) broadcastTranscriptUnsaved() {
	s.broadcast([]byte(`{"type":"exhibit_transcript_unsaved"}`))
}
