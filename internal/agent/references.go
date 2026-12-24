package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/momja/Jigsmith/internal/store"
)

// Private conversation references (Exh-b81t).
//
// The API validates and authorizes attachment bytes. The live session owns the
// active set, its revision and the private scratch copy for the one prompt
// being admitted; it never stores file bytes in JSONL, RPC or logs. Pi's
// saved session carries only a custom entry with ordered attachment IDs tied
// to the accepted user entry, so History resolves metadata from the store.

const (
	referenceCustomType         = "jigsmith_attachments"
	referenceSignalPrefix       = "jigsmith_attachments:"
	referenceDirName            = "attachments"
	referenceFilesDir           = "files"
	referencePromptPrefix       = "prompt-"
	referencePromptMarkerPrefix = "<!--jigsmith-attachment-binding:"
	referencePromptMarkerSuffix = "-->"

	maxReferenceFiles            = 8
	maxReferenceTextBytes        = 64 << 10
	maxReferenceImageBytes       = 5 << 20
	maxReferenceTotalImageBytes  = 16 << 20
	maxReferenceTotalBytes       = 32 << 20
	maxReferenceFailureCodeRunes = 32
)

// ReferenceFile is one validated file supplied for one prompt.
type ReferenceFile struct {
	Summary store.AttachmentSummary
	Data    []byte
}

// ReferenceSet is the complete ordered attachment selection for a prompt.
// Revision is the active-set revision the sender selected against. A nil
// *ReferenceSet is a legacy prompt; a non-nil empty Files clears the active
// set.
type ReferenceSet struct {
	Revision uint64
	Files    []ReferenceFile
}

var (
	// ErrAttachmentsChanged means the prompt was selected against a different
	// active set (or a legacy prompt omitted a selection while one was live).
	ErrAttachmentsChanged = errors.New("the conversation's active attachments changed before the request was sent")
	// ErrInvalidReference means one supplied reference failed runtime bounds.
	ErrInvalidReference = errors.New("invalid conversation attachment reference")
	// ErrReferencePending means another reference prompt owns admission.
	ErrReferencePending = errors.New("another attachment prompt is already being admitted")
	// ErrReferenceFailed means the extension could not bind or project a
	// staged attachment set before the prompt completed.
	ErrReferenceFailed = errors.New("the attachment request could not be prepared")
)

type referenceManifestEntry struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	MIMEType string `json:"mime_type"`
	Size     int64  `json:"size"`
	Kind     string `json:"kind"`
	File     string `json:"file"`
}

type referencePending struct {
	SubmissionID string                   `json:"submission_id"`
	Inherited    bool                     `json:"inherited"`
	Attachments  []referenceManifestEntry `json:"attachments"`
}

type referenceManifestFile struct {
	Version      int               `json:"version"`
	PromptRef    string            `json:"prompt_ref"`
	PromptDigest string            `json:"prompt_digest"`
	Pending      *referencePending `json:"pending,omitempty"`
}

type stagedReferences struct {
	ref          string
	submissionID string
	revision     uint64
	inherited    bool
	summaries    []store.AttachmentSummary
	entries      []referenceManifestEntry
	admitted     bool
	echoed       bool
	cleaned      bool
	failedCode   string
}

type referenceAdmission struct {
	staged *stagedReferences
	legacy bool
}

type referenceEcho struct {
	summaries    []store.AttachmentSummary
	revision     uint64
	inherited    bool
	submissionID string
}

func referenceKind(mimeType string) (string, bool) {
	switch strings.ToLower(mimeType) {
	case "image/png", "image/jpeg", "image/webp":
		return "image", true
	case "text/plain", "text/markdown", "text/csv", "application/json":
		return "text", true
	}
	return "", false
}

func cloneAttachmentSummaries(in []store.AttachmentSummary) []store.AttachmentSummary {
	out := make([]store.AttachmentSummary, len(in))
	copy(out, in)
	return out
}

func summariesEqual(a, b []store.AttachmentSummary) bool {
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

func validateReferences(refs *ReferenceSet) ([]store.AttachmentSummary, []referenceManifestEntry, error) {
	if len(refs.Files) > maxReferenceFiles {
		return nil, nil, fmt.Errorf("%w: at most %d files may be sent", ErrInvalidReference, maxReferenceFiles)
	}
	seen := make(map[string]bool, len(refs.Files))
	summaries := make([]store.AttachmentSummary, 0, len(refs.Files))
	entries := make([]referenceManifestEntry, 0, len(refs.Files))
	var imageTotal, textTotal, total int64
	for _, file := range refs.Files {
		summary := file.Summary
		if summary.ID == "" || len(summary.ID) > 255 || strings.TrimSpace(summary.ID) != summary.ID || seen[summary.ID] {
			return nil, nil, fmt.Errorf("%w: invalid or duplicate id", ErrInvalidReference)
		}
		seen[summary.ID] = true
		if summary.Name == "" || len(summary.Name) > 255 || strings.ContainsAny(summary.Name, "/\\\x00") {
			return nil, nil, fmt.Errorf("%w: invalid name", ErrInvalidReference)
		}
		kind, ok := referenceKind(summary.MIMEType)
		if !ok || summary.Unavailable {
			return nil, nil, fmt.Errorf("%w: unsupported or unavailable file", ErrInvalidReference)
		}
		size := int64(len(file.Data))
		if size == 0 || summary.Size < 0 || (summary.Size != 0 && summary.Size != size) {
			return nil, nil, fmt.Errorf("%w: invalid size", ErrInvalidReference)
		}
		summary.Size = size
		total += size
		if total > maxReferenceTotalBytes {
			return nil, nil, fmt.Errorf("%w: total size too large", ErrInvalidReference)
		}
		switch kind {
		case "image":
			if size > maxReferenceImageBytes {
				return nil, nil, fmt.Errorf("%w: image too large", ErrInvalidReference)
			}
			imageTotal += size
			if imageTotal > maxReferenceTotalImageBytes {
				return nil, nil, fmt.Errorf("%w: images too large", ErrInvalidReference)
			}
		case "text":
			if size > maxReferenceTextBytes || !utf8.Valid(file.Data) {
				return nil, nil, fmt.Errorf("%w: text is not bounded UTF-8", ErrInvalidReference)
			}
			if strings.IndexByte(string(file.Data), 0) >= 0 {
				return nil, nil, fmt.Errorf("%w: text contains NUL", ErrInvalidReference)
			}
			textTotal += size
			if textTotal > maxReferenceTextBytes {
				return nil, nil, fmt.Errorf("%w: text total too large", ErrInvalidReference)
			}
		}
		summaries = append(summaries, summary)
		entries = append(entries, referenceManifestEntry{
			ID:       summary.ID,
			Name:     summary.Name,
			MIMEType: summary.MIMEType,
			Size:     size,
			Kind:     kind,
			File:     filepath.ToSlash(filepath.Join(referenceFilesDir, uuid.NewString()+".bin")),
		})
	}
	return summaries, entries, nil
}

func (s *Session) attachmentsDir() string {
	if s.workDir == "" {
		return ""
	}
	return filepath.Join(s.workDir, referenceDirName)
}

func (s *Session) referenceManifestPath(ref string) string {
	return filepath.Join(s.attachmentsDir(), referencePromptPrefix+ref+".json")
}

func referencePromptMarker(ref string) string {
	return referencePromptMarkerPrefix + ref + referencePromptMarkerSuffix
}

func (s *Session) stageReferences(submissionID string, refs *ReferenceSet) (*stagedReferences, error) {
	if refs == nil {
		return nil, nil
	}
	summaries, entries, err := validateReferences(refs)
	if err != nil {
		return nil, err
	}
	if s.attachmentsDir() == "" {
		return nil, errors.New("session scratch directory is unavailable")
	}
	ref := uuid.NewString()
	s.attachmentMu.Lock()
	if s.attachmentRevision != refs.Revision {
		s.attachmentMu.Unlock()
		return nil, ErrAttachmentsChanged
	}
	inherited := len(summaries) > 0 && summariesEqual(s.activeReferences, summaries)
	st := &stagedReferences{
		ref:          ref,
		submissionID: submissionID,
		revision:     refs.Revision,
		inherited:    inherited,
		summaries:    summaries,
		entries:      entries,
	}
	if s.stagedReferences == nil {
		s.stagedReferences = map[string]*stagedReferences{}
	}
	s.stagedReferences[ref] = st
	s.attachmentMu.Unlock()

	filesDir := filepath.Join(s.attachmentsDir(), referenceFilesDir)
	if err := os.MkdirAll(filesDir, 0o700); err != nil {
		s.discardStagedReferences(st)
		return nil, fmt.Errorf("create attachment scratch: %w", err)
	}
	for i, file := range refs.Files {
		full := filepath.Join(s.attachmentsDir(), filepath.FromSlash(entries[i].File))
		if err := os.WriteFile(full, file.Data, 0o600); err != nil {
			s.discardStagedReferences(st)
			return nil, fmt.Errorf("stage attachment: %w", err)
		}
	}
	s.attachmentMu.Lock()
	cancelled := st.cleaned || st.failedCode != ""
	s.attachmentMu.Unlock()
	if cancelled {
		s.removeStagedReferenceFiles(st)
		return nil, ErrSubmissionStopped
	}
	return st, nil
}

func (s *Session) removeReferenceFiles(st *stagedReferences) {
	if st == nil {
		return
	}
	removeReferenceFile(s.referenceManifestPath(st.ref))
	for _, entry := range st.entries {
		removeReferenceFile(filepath.Join(s.attachmentsDir(), filepath.FromSlash(entry.File)))
	}
}

// removeStagedReferenceFiles is the late-write fence: a stage that finished
// writing after its submission was stopped removes the files again.
func (s *Session) removeStagedReferenceFiles(st *stagedReferences) {
	if st == nil {
		return
	}
	s.attachmentMu.Lock()
	st.cleaned = true
	if s.pendingReferences == st {
		s.pendingReferences = nil
	}
	if s.stagedReferences != nil {
		delete(s.stagedReferences, st.ref)
	}
	s.attachmentMu.Unlock()
	s.removeReferenceFiles(st)
}

// cancelReferencesForSubmission releases any staged prompt for submissionID
// that Pi has not yet accepted. A stopped admission never leaves files behind.
func (s *Session) cancelReferencesForSubmission(submissionID string) {
	if submissionID == "" {
		return
	}
	s.attachmentMu.Lock()
	var matches []*stagedReferences
	for _, st := range s.stagedReferences {
		if st.submissionID == submissionID && !st.echoed && !st.cleaned {
			st.failedCode = "stopped"
			st.cleaned = true
			matches = append(matches, st)
			if s.pendingReferences == st {
				s.pendingReferences = nil
			}
			delete(s.stagedReferences, st.ref)
		}
	}
	s.attachmentMu.Unlock()
	for _, st := range matches {
		s.removeReferenceFiles(st)
	}
}

func (s *Session) writeReferenceManifest(st *stagedReferences, promptText string) error {
	if st == nil {
		return nil
	}
	sum := sha256.Sum256([]byte(promptText))
	digest := hex.EncodeToString(sum[:])
	attachments := st.entries
	if attachments == nil {
		attachments = []referenceManifestEntry{}
	}
	manifest := referenceManifestFile{
		Version:      1,
		PromptRef:    st.ref,
		PromptDigest: digest,
		Pending: &referencePending{
			SubmissionID: st.submissionID,
			Inherited:    st.inherited,
			Attachments:  attachments,
		},
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	if st.cleaned || st.failedCode != "" {
		return ErrSubmissionStopped
	}
	dir := s.attachmentsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create attachment manifest dir: %w", err)
	}
	path := s.referenceManifestPath(st.ref)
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

// admitReferences reserves the session's single pending binding immediately
// before Pi receives the prompt. The caller may hold s.mu; attachmentMu is
// never taken outside this order.
func (s *Session) admitReferences(st *stagedReferences) error {
	if st == nil {
		return nil
	}
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	if st.cleaned || st.failedCode != "" {
		if st.failedCode == "stopped" {
			return ErrSubmissionStopped
		}
		return ErrReferenceFailed
	}
	if st.revision != s.attachmentRevision {
		return ErrAttachmentsChanged
	}
	if s.pendingReferences != nil && s.pendingReferences != st {
		return ErrReferencePending
	}
	st.admitted = true
	s.pendingReferences = st
	return nil
}

func (s *Session) rejectLegacyReferences() error {
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	if len(s.activeReferences) > 0 {
		return ErrAttachmentsChanged
	}
	return nil
}

func removeReferenceFile(path string) {
	if path != "" {
		_ = os.Remove(path)
	}
}

func (s *Session) discardStagedReferences(st *stagedReferences) {
	if st == nil {
		return
	}
	s.attachmentMu.Lock()
	already := st.cleaned
	st.cleaned = true
	if s.pendingReferences == st {
		s.pendingReferences = nil
	}
	if s.stagedReferences != nil {
		delete(s.stagedReferences, st.ref)
	}
	s.attachmentMu.Unlock()
	if already {
		return
	}
	s.removeReferenceFiles(st)
}

func (s *Session) cleanupReferenceScratch() {
	dir := s.attachmentsDir()
	if dir == "" {
		return
	}
	keepFiles := map[string]bool{}
	keepRefs := map[string]bool{}
	var discard []*stagedReferences
	s.attachmentMu.Lock()
	for ref, st := range s.stagedReferences {
		if st.admitted && !st.echoed {
			st.cleaned = true
			if s.pendingReferences == st {
				s.pendingReferences = nil
			}
			delete(s.stagedReferences, ref)
			discard = append(discard, st)
			continue
		}
		if st.cleaned {
			continue
		}
		keepRefs[st.ref] = true
		for _, entry := range st.entries {
			keepFiles[filepath.Join(dir, filepath.FromSlash(entry.File))] = true
		}
	}
	s.attachmentMu.Unlock()
	for _, st := range discard {
		s.removeReferenceFiles(st)
	}
	// Remove leftover scratch and one-use manifests from turns that already
	// echoed, without disturbing a newer prompt that is still staging.
	escapedDir := filepath.Clean(dir)
	if entries, err := os.ReadDir(dir); err == nil {
		for _, entry := range entries {
			name := entry.Name()
			path := filepath.Join(dir, name)
			if entry.IsDir() {
				if name != referenceFilesDir {
					_ = os.RemoveAll(path)
				}
				continue
			}
			if strings.HasPrefix(name, referencePromptPrefix) && strings.HasSuffix(name, ".json") {
				ref := strings.TrimSuffix(strings.TrimPrefix(name, referencePromptPrefix), ".json")
				if !keepRefs[ref] {
					removeReferenceFile(path)
				}
			} else if !strings.HasPrefix(name, referencePromptPrefix) {
				_ = os.Remove(path)
			}
		}
	}
	filesDir := filepath.Join(dir, referenceFilesDir)
	if entries, err := os.ReadDir(filesDir); err == nil {
		for _, entry := range entries {
			path := filepath.Clean(filepath.Join(filesDir, entry.Name()))
			if !strings.HasPrefix(path, escapedDir+string(filepath.Separator)) {
				continue
			}
			if entry.IsDir() || !keepFiles[path] {
				_ = os.RemoveAll(path)
			}
		}
	}
}

func (s *Session) acceptReferenceEcho() *referenceEcho {
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	st := s.pendingReferences
	if st == nil || st.echoed || st.cleaned || st.failedCode != "" {
		return nil
	}
	st.echoed = true
	s.pendingReferences = nil
	if s.stagedReferences != nil {
		delete(s.stagedReferences, st.ref)
	}
	changed := !summariesEqual(s.activeReferences, st.summaries)
	if changed {
		s.activeReferences = cloneAttachmentSummaries(st.summaries)
		s.attachmentRevision++
	}
	if s.acceptedReferenceIDs == nil {
		s.acceptedReferenceIDs = map[string]bool{}
	}
	for _, summary := range st.summaries {
		if summary.ID != "" {
			s.acceptedReferenceIDs[summary.ID] = true
		}
	}
	return &referenceEcho{
		summaries:    cloneAttachmentSummaries(st.summaries),
		revision:     s.attachmentRevision,
		inherited:    st.inherited,
		submissionID: st.submissionID,
	}
}

func stampReferenceEcho(line []byte, echo *referenceEcho) []byte {
	if echo == nil {
		return line
	}
	var event map[string]json.RawMessage
	if json.Unmarshal(line, &event) != nil || event == nil {
		return line
	}
	summaries := echo.summaries
	if summaries == nil {
		summaries = []store.AttachmentSummary{}
	}
	attachments, err := json.Marshal(summaries)
	if err != nil {
		return line
	}
	revision, _ := json.Marshal(echo.revision)
	inherited, _ := json.Marshal(echo.inherited)
	event["attachments"] = attachments
	event["attachment_revision"] = revision
	event["attachments_inherited"] = inherited
	if echo.submissionID != "" {
		submission, _ := json.Marshal(echo.submissionID)
		event["submission_id"] = submission
	}
	out, err := json.Marshal(event)
	if err != nil {
		return line
	}
	return out
}

func safeReferenceFailureCode(code string) string {
	switch code {
	case "image", "context", "projection", "manifest", "persist":
		return code
	}
	if len(code) > maxReferenceFailureCodeRunes {
		code = code[:maxReferenceFailureCodeRunes]
	}
	return "projection"
}

func (s *Session) handleReferenceSignal(message string) bool {
	rest, ok := strings.CutPrefix(message, referenceSignalPrefix)
	if !ok {
		return false
	}
	verb, detail, _ := strings.Cut(rest, " ")
	if verb != "failed" {
		return true
	}
	fields := strings.Fields(detail)
	ref, code := "-", "projection"
	if len(fields) > 0 {
		ref = fields[0]
	}
	if len(fields) > 1 {
		code = safeReferenceFailureCode(fields[1])
	}
	var remove *stagedReferences
	targetID := ""
	s.attachmentMu.Lock()
	if ref != "" && ref != "-" && s.stagedReferences != nil {
		if st := s.stagedReferences[ref]; st != nil && !st.echoed && !st.cleaned {
			st.failedCode = code
			st.cleaned = true
			remove = st
			targetID = st.submissionID
			if s.pendingReferences == st {
				s.pendingReferences = nil
			}
			delete(s.stagedReferences, ref)
		}
	}
	s.attachmentMu.Unlock()
	if remove != nil {
		s.removeReferenceFiles(remove)
	}
	ev, _ := json.Marshal(map[string]any{
		"type":               "extension_error",
		"error":              "attachment processing failed",
		"attachment_failure": code,
	})
	s.publishEvent(ev, eventMeta{attribute: true, submission: targetID})
	return true
}

func (s *Session) stagedFailure(st *stagedReferences) string {
	if st == nil {
		return ""
	}
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	return st.failedCode
}

func (s *Session) afterReferencePrompt(st *stagedReferences, run *submissionRun, err error, result SubmissionResult) {
	if st == nil {
		return
	}
	s.attachmentMu.Lock()
	echoed, cleaned, failed := st.echoed, st.cleaned, st.failedCode != ""
	s.attachmentMu.Unlock()
	if echoed {
		return
	}
	// Only a dispatched HTTP caller losing its own context keeps the staged
	// files for Pi's accepted echo; every refused, stopped, failed or
	// definitely-undelivered prompt releases them now.
	if err == nil {
		if cleaned || failed || result.Status == SubmissionRefused || result.Status == SubmissionStopped || result.Status == SubmissionFailed {
			s.discardStagedReferences(st)
		}
		return
	}
	callerLostContext := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
	if failed || !callerLostContext || !run.dispatched || result.Status == SubmissionRefused || result.Status == SubmissionStopped {
		s.discardStagedReferences(st)
	}
}

func (s *Session) attachmentStateSnapshotLocked() ([]store.AttachmentSummary, uint64) {
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	return cloneAttachmentSummaries(s.activeReferences), s.attachmentRevision
}

func (s *Session) markReferencesPersisted(ids []string) {
	if len(ids) == 0 {
		return
	}
	s.attachmentMu.Lock()
	for _, id := range ids {
		delete(s.acceptedReferenceIDs, id)
	}
	s.attachmentMu.Unlock()
}

// MarkAttachmentsUnavailable replaces removed active summaries with their
// unavailable marker and advances the revision only if the set changed. Every
// removed ID also tombstones retained echoes and publishes a live removal
// signal, even when that ID is no longer in the active selection.
func (s *Session) MarkAttachmentsUnavailable(ids []string) uint64 {
	wanted := make(map[string]bool, len(ids))
	ordered := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" && !wanted[id] {
			wanted[id] = true
			ordered = append(ordered, id)
		}
	}
	s.attachmentMu.Lock()
	changed := false
	for i := range s.activeReferences {
		if wanted[s.activeReferences[i].ID] && !s.activeReferences[i].Unavailable {
			s.activeReferences[i].Unavailable = true
			changed = true
		}
	}
	if changed {
		s.attachmentRevision++
	}
	revision := s.attachmentRevision
	summaries := cloneAttachmentSummaries(s.activeReferences)
	s.attachmentMu.Unlock()
	if len(ordered) == 0 {
		return revision
	}
	s.tombstoneRetainedReferences(wanted)
	if changed {
		ev, _ := json.Marshal(map[string]any{
			"type":                "jigsmith_attachments",
			"attachments":         summaries,
			"attachment_revision": revision,
		})
		s.broadcast(ev)
	}
	for _, id := range ordered {
		ev, _ := json.Marshal(map[string]any{
			"type":          "jigsmith_attachment_removed",
			"attachment_id": id,
		})
		s.broadcast(ev)
	}
	return revision
}

// tombstoneRetainedReferences replaces affected retained replay records with
// fresh immutable bytes, preserving each record's sequence. Unaffected records
// keep their original bytes, and subscribers already holding an old echo still
// receive the live removal signal that follows.
func (s *Session) tombstoneRetainedReferences(wanted map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.backlog {
		replaced, changed := markRetainedReferenceRecord(s.backlog[i].Data, wanted)
		if !changed {
			continue
		}
		s.backlogBytes += len(replaced) - len(s.backlog[i].Data)
		s.backlog[i].Data = replaced
	}
}

func markRetainedReferenceRecord(line []byte, wanted map[string]bool) ([]byte, bool) {
	var record map[string]json.RawMessage
	if json.Unmarshal(line, &record) != nil || record == nil {
		return line, false
	}
	raw, ok := record["attachments"]
	if !ok {
		return line, false
	}
	var summaries []map[string]json.RawMessage
	if json.Unmarshal(raw, &summaries) != nil || len(summaries) == 0 {
		return line, false
	}
	changed := false
	for _, summary := range summaries {
		var id string
		if summary == nil || json.Unmarshal(summary["id"], &id) != nil || !wanted[id] {
			continue
		}
		var unavailable bool
		if json.Unmarshal(summary["unavailable"], &unavailable) == nil && unavailable {
			continue
		}
		summary["unavailable"] = json.RawMessage("true")
		changed = true
	}
	if !changed {
		return line, false
	}
	encodedSummaries, err := json.Marshal(summaries)
	if err != nil {
		return line, false
	}
	record["attachments"] = encodedSummaries
	replaced, err := json.Marshal(record)
	if err != nil {
		return line, false
	}
	return replaced, true
}

// AttachmentInUse reports whether the live session still needs attachmentID:
// it is staged for admission, accepted but not yet saved, active while a run
// or prompt is in flight, or a persistence write is currently holding the
// conversation's save gate.
func (s *Session) attachmentInUse(attachmentID string) bool {
	if s == nil || attachmentID == "" {
		return false
	}
	s.mu.Lock()
	running := s.streaming || s.promptInFlight || s.aborting
	var persistGate chan struct{}
	if s.persistGate == nil {
		s.persistGate = make(chan struct{}, 1)
	}
	persistGate = s.persistGate
	s.mu.Unlock()
	busyPersist := false
	select {
	case persistGate <- struct{}{}:
		<-persistGate
	default:
		busyPersist = true
	}
	if busyPersist {
		return true
	}
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	if s.acceptedReferenceIDs[attachmentID] {
		return true
	}
	for _, st := range s.stagedReferences {
		if st.cleaned {
			continue
		}
		for _, entry := range st.entries {
			if entry.ID == attachmentID {
				return true
			}
		}
	}
	if running {
		for _, summary := range s.activeReferences {
			if summary.ID == attachmentID {
				return true
			}
		}
	}
	return false
}

// AttachmentInUse reports whether this live session still depends on
// attachmentID.
func (s *Session) AttachmentInUse(attachmentID string) bool {
	return s.attachmentInUse(attachmentID)
}

// AttachmentInUse is the API's synchronized removal check for one live
// conversation.
func (m *Manager) AttachmentInUse(ownerID int64, artifactID, sessionID, attachmentID string) bool {
	if m == nil || attachmentID == "" || sessionID == "" {
		return false
	}
	m.mu.Lock()
	s := m.sessions[sessionID]
	m.mu.Unlock()
	if s == nil || s.OwnerID != ownerID || (artifactID != "" && s.ArtifactID() != artifactID) {
		return false
	}
	return s.attachmentInUse(attachmentID)
}
