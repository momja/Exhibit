package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func referenceTestFiles() *ReferenceSet {
	return &ReferenceSet{Revision: 0, Files: []ReferenceFile{
		{Summary: store.AttachmentSummary{ID: "att-png", Name: "shot.png", MIMEType: "image/png", Size: 4}, Data: []byte{1, 2, 3, 4}},
		{Summary: store.AttachmentSummary{ID: "att-csv", Name: "data.csv", MIMEType: "text/csv", Size: 11}, Data: []byte("a,b\nCSV_OK\n")},
	}}
}

func TestReferenceLifecycleRevisionEchoAndInUse(t *testing.T) {
	s := newDetachedSession(t, "artifact")
	s.workDir = t.TempDir()
	s.mgr = &Manager{}
	files := referenceTestFiles()
	st, err := s.stageReferences("sub-1", files)
	require.NoError(t, err)
	require.NotNil(t, st)
	assert.True(t, s.AttachmentInUse("att-png"))
	state := s.AttachmentState()
	assert.Empty(t, state.Attachments)
	assert.Zero(t, state.AttachmentRevision)
	require.NoError(t, s.writeReferenceManifest(st, "make it match"))
	manifest, err := os.ReadFile(s.referenceManifestPath(st.ref))
	require.NoError(t, err)
	assert.Contains(t, string(manifest), `"version":1`)
	assert.NotContains(t, string(manifest), "make it match")
	raw, _ := json.Marshal(st.summaries)
	assert.NotContains(t, string(manifest), string(raw), "manifest stores only IDs and display metadata, never data")
	require.NoError(t, s.admitReferences(st))

	// An HTTP-style success before the trusted user echo does not advance the set.
	state = s.AttachmentState()
	assert.Empty(t, state.Attachments)
	assert.Equal(t, uint64(0), state.AttachmentRevision)

	start := backlogLen(s)
	s.handleLine([]byte(`{"type":"message_end","message":{"role":"user","content":[{"type":"text","text":"make it match"}]}}`))
	events := eventsSince(t, s, start)
	require.Len(t, events, 1)
	echo := events[0]
	assert.Equal(t, "sub-1", echo["submission_id"])
	assert.Equal(t, float64(1), echo["attachment_revision"])
	assert.Equal(t, false, echo["attachments_inherited"])
	attachments, ok := echo["attachments"].([]any)
	require.True(t, ok)
	require.Len(t, attachments, 2)
	assert.Equal(t, "att-png", attachments[0].(map[string]any)["id"])
	assert.Equal(t, "att-csv", attachments[1].(map[string]any)["id"])
	state = s.AttachmentState()
	require.Len(t, state.Attachments, 2)
	assert.Equal(t, uint64(1), state.AttachmentRevision)
	assert.True(t, s.AttachmentInUse("att-csv"), "accepted IDs stay protected until persisted")

	// Saved IDs release pending-save protection; idle active files are removable.
	s.markReferencesPersisted([]string{"att-png", "att-csv"})
	s.cleanupReferenceScratch()
	assert.False(t, s.AttachmentInUse("att-csv"))
	s.mu.Lock()
	s.streaming = true
	s.mu.Unlock()
	assert.True(t, s.AttachmentInUse("att-csv"), "active set is protected while a run is live")
	s.mu.Lock()
	s.streaming = false
	s.mu.Unlock()

	// Stale revision is rejected before any scratch is written.
	stale := referenceTestFiles()
	stale.Revision = 0
	_, err = s.stageReferences("sub-stale", stale)
	assert.ErrorIs(t, err, ErrAttachmentsChanged)
	assert.Empty(t, mustReadDir(t, filepath.Join(s.attachmentsDir(), referenceFilesDir)), "stale send writes no scratch")

	// Reusing the same selection marks inherited; clearing is explicit and bumps revision.
	reuse := referenceTestFiles()
	reuse.Revision = 1
	st, err = s.stageReferences("sub-reuse", reuse)
	require.NoError(t, err)
	assert.True(t, st.inherited)
	require.NoError(t, s.writeReferenceManifest(st, "again"))
	require.NoError(t, s.admitReferences(st))
	s.handleLine([]byte(`{"type":"message_end","message":{"role":"user","content":"again"}}`))
	state = s.AttachmentState()
	assert.Equal(t, uint64(1), state.AttachmentRevision, "identical selection keeps revision")
	assert.True(t, eventsSince(t, s, backlogLen(s)-1)[0]["attachments_inherited"].(bool))

	clear := &ReferenceSet{Revision: 1, Files: []ReferenceFile{}}
	st, err = s.stageReferences("sub-clear", clear)
	require.NoError(t, err)
	assert.False(t, st.inherited)
	require.NoError(t, s.writeReferenceManifest(st, "clear"))
	require.NoError(t, s.admitReferences(st))
	start = backlogLen(s)
	s.handleLine([]byte(`{"type":"message_end","message":{"role":"user","content":"clear"}}`))
	echo = eventsSince(t, s, start)[0]
	assert.Equal(t, float64(2), echo["attachment_revision"])
	assert.Equal(t, false, echo["attachments_inherited"])
	assert.Empty(t, echo["attachments"].([]any))
	state = s.AttachmentState()
	assert.Empty(t, state.Attachments)
	assert.Equal(t, uint64(2), state.AttachmentRevision)

	assert.NoError(t, s.rejectLegacyReferences())
	active := referenceTestFiles()
	active.Revision = 2
	st, err = s.stageReferences("sub-active", active)
	require.NoError(t, err)
	require.NoError(t, s.admitReferences(st))
	s.handleLine([]byte(`{"type":"message_end","message":{"role":"user","content":"active"}}`))
	assert.ErrorIs(t, s.rejectLegacyReferences(), ErrAttachmentsChanged, "legacy prompt is rejected while a live set exists")

	rev := s.MarkAttachmentsUnavailable([]string{"att-png"})
	assert.Equal(t, uint64(4), rev)
	state = s.AttachmentState()
	require.Len(t, state.Attachments, 2)
	assert.True(t, state.Attachments[0].Unavailable)
	assert.Equal(t, rev, s.MarkAttachmentsUnavailable([]string{"att-png"}), "repeat tombstone keeps revision")
}

func TestReferenceStopDuringPreparationReleasesScratch(t *testing.T) {
	s := newDetachedSession(t, "artifact")
	s.workDir = t.TempDir()
	s.mgr = &Manager{}
	req := referenceTestFiles()
	st, err := s.stageReferences("sub-stop", req)
	require.NoError(t, err)
	require.NoError(t, s.writeReferenceManifest(st, "stop me"))
	require.True(t, s.AttachmentInUse("att-png"))
	s.cancelReferencesForSubmission("sub-stop")
	assert.False(t, s.AttachmentInUse("att-png"))
	assert.Equal(t, "stopped", s.stagedFailure(st))
	assert.NoFileExists(t, s.referenceManifestPath(st.ref))
	assert.Empty(t, mustReadDir(t, filepath.Join(s.attachmentsDir(), referenceFilesDir)))
	assert.Empty(t, s.AttachmentState().Attachments, "a stopped admission never becomes active")
}

func TestParseSessionFileReferenceEntriesOnlyIDs(t *testing.T) {
	file := `{"type":"message","id":"u1","message":{"role":"user","content":"first"}}` + "\n" +
		`{"type":"custom","id":"c1","parentId":"u1","customType":"jigsmith_attachments","data":{"anchor":"u1","submission_id":"sub-1","attachments":["att-a","att-b"],"inherited":false}}` + "\n" +
		`{"type":"message","id":"u2","message":{"role":"user","content":"second"}}` + "\n" +
		`{"type":"custom","id":"c2","parentId":"u2","customType":"jigsmith_attachments","data":{"anchor":"u2","submission_id":"sub-2","attachments":["att-b"],"inherited":true}}` + "\n" +
		`{"type":"custom","id":"c3","parentId":"u2","customType":"jigsmith_attachments","data":{"anchor":"u2","submission_id":"sub-2","attachments":[],"inherited":true,"attachment_failure":"context"}}` + "\n"
	rows, ids := parseSessionFile(file, nil)
	require.Len(t, rows, 2)
	require.Len(t, rows[0].Attachments, 2)
	assert.Equal(t, "att-a", rows[0].Attachments[0].ID)
	assert.Equal(t, "sub-1", rows[0].SubmissionID)
	assert.False(t, rows[0].AttachmentsInherited)
	require.Len(t, rows[1].Attachments, 1, "failure entry must not erase accepted IDs")
	assert.Equal(t, "att-b", rows[1].Attachments[0].ID)
	assert.Equal(t, "sub-2", rows[1].SubmissionID)
	assert.True(t, rows[1].AttachmentsInherited)
	assert.Equal(t, "context", rows[1].AttachmentFailure)
	assert.Equal(t, []string{"att-a", "att-b"}, ids)
	encoded, err := json.Marshal(rows[0])
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"attachments"`)
	assert.Contains(t, string(encoded), `"submission_id":"sub-1"`)
	assert.Contains(t, string(encoded), `"id":"att-a"`)
}

func mustReadDir(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	return entries
}

func TestPromptWithReferencesRejectsStaleAndLegacyMissingSelection(t *testing.T) {
	s := newDetachedSession(t, "artifact")
	s.workDir = t.TempDir()
	s.mgr = &Manager{}
	active := referenceTestFiles()
	st, err := s.stageReferences("sub-active", active)
	require.NoError(t, err)
	require.NoError(t, s.writeReferenceManifest(st, "active"))
	require.NoError(t, s.admitReferences(st))
	s.handleLine([]byte(`{"type":"message_end","message":{"role":"user","content":"active"}}`))

	// Stale revision is a recorded refusal and writes no scratch.
	beforeScratch := mustReadDir(t, filepath.Join(s.attachmentsDir(), referenceFilesDir))
	refusal := func(err error) SubmissionRefusal {
		return SubmissionRefusal{Status: 409, Message: err.Error()}
	}
	stale := referenceTestFiles()
	stale.Revision = 0
	result, err := s.PromptWithReferences(context.Background(), "sub-stale", [32]byte{1}, true, nil,
		"stale", nil, nil, "", refusal, stale)
	assert.ErrorIs(t, err, ErrAttachmentsChanged)
	assert.Equal(t, SubmissionRefused, result.Status)
	require.NotNil(t, result.Refusal)
	assert.Contains(t, result.Refusal.Message, ErrAttachmentsChanged.Error())
	assert.Equal(t, len(beforeScratch), len(mustReadDir(t, filepath.Join(s.attachmentsDir(), referenceFilesDir))))

	// A legacy nil selection is rejected while a live set exists and is
	// recorded as a refusal too.
	result, err = s.PromptWithReferences(context.Background(), "sub-legacy", [32]byte{2}, true, nil,
		"legacy", nil, nil, "", refusal, nil)
	assert.ErrorIs(t, err, ErrAttachmentsChanged)
	assert.Equal(t, SubmissionRefused, result.Status)
	require.NotNil(t, result.Refusal)
	assert.Contains(t, result.Refusal.Message, ErrAttachmentsChanged.Error())

	// Exact retries return the same receipt without restaging.
	replay, err := s.PromptWithReferences(context.Background(), "sub-stale", [32]byte{1}, true, nil,
		"stale", nil, nil, "", refusal, stale)
	require.NoError(t, err)
	assert.True(t, replay.Replayed)
	assert.Equal(t, SubmissionRefused, replay.Status)
}

type transcriptPersistenceStore struct {
	agentStore
	fail  error
	saves int
}

func (s *transcriptPersistenceStore) SaveTranscript(context.Context, int64, store.Transcript) error {
	if s.fail != nil {
		return s.fail
	}
	s.saves++
	return nil
}

func acceptedReferenceSession(t *testing.T, st *transcriptPersistenceStore) (*Session, string) {
	t.Helper()
	s := newDetachedSession(t, "artifact")
	s.workDir = t.TempDir()
	s.sessionFile = filepath.Join(s.workDir, "session.jsonl")
	s.mgr = &Manager{st: st}
	staged, err := s.stageReferences("sub-1", referenceTestFiles())
	require.NoError(t, err)
	require.NoError(t, s.writeReferenceManifest(staged, "first"))
	require.NoError(t, s.admitReferences(staged))
	s.handleLine([]byte(`{"type":"message_end","message":{"role":"user","content":"first"}}`))
	require.True(t, s.AttachmentInUse("att-csv"))
	first := `{"type":"message","id":"u1","message":{"role":"user","content":"first"}}` + "\n" +
		`{"type":"custom","id":"c1","parentId":"u1","customType":"jigsmith_attachments","data":{"anchor":"u1","submission_id":"sub-1","attachments":["att-png","att-csv"],"inherited":false}}` + "\n"
	require.NoError(t, os.WriteFile(s.sessionFile, []byte(first), 0o600))
	s.persistTranscript("artifact", 5, int64(len(first)))
	require.Equal(t, 1, st.saves)
	return s, first
}

func TestReferenceTranscriptPersistenceFailureReportsUnsavedAndKeepsProtection(t *testing.T) {
	st := &transcriptPersistenceStore{}
	s, first := acceptedReferenceSession(t, st)
	lastGood := s.settledTranscript
	require.Equal(t, uint64(5), lastGood.Since)
	require.False(t, s.AttachmentInUse("att-csv"), "a saved reference is released")

	second := &ReferenceSet{Revision: 1, Files: []ReferenceFile{{
		Summary: store.AttachmentSummary{ID: "att-new", Name: "new.csv", MIMEType: "text/csv", Size: 4},
		Data:    []byte("a,b\n"),
	}}}
	staged, err := s.stageReferences("sub-2", second)
	require.NoError(t, err)
	require.NoError(t, s.writeReferenceManifest(staged, "second"))
	require.NoError(t, s.admitReferences(staged))
	s.handleLine([]byte(`{"type":"message_end","message":{"role":"user","content":"second"}}`))
	require.True(t, s.AttachmentInUse("att-new"))
	file := first +
		`{"type":"message","id":"u2","message":{"role":"user","content":"second"}}` + "\n" +
		`{"type":"custom","id":"c2","parentId":"u2","customType":"jigsmith_attachments","data":{"anchor":"u2","submission_id":"sub-2","attachments":["att-new"],"inherited":false}}` + "\n"
	require.NoError(t, os.WriteFile(s.sessionFile, []byte(file), 0o600))

	st.fail = errors.New("disk full: secret-session-file")
	start := backlogLen(s)
	s.persistTranscript("artifact", 9, int64(len(file)))
	events := eventsSince(t, s, start)
	require.Len(t, events, 1)
	assert.Equal(t, map[string]any{"type": "jigsmith_transcript_unsaved"}, events[0])
	s.mu.Lock()
	for _, raw := range s.backlog[start:] {
		assert.NotContains(t, string(raw.Data), "disk full")
		assert.NotContains(t, string(raw.Data), "secret-session-file")
		assert.NotContains(t, string(raw.Data), "att-new")
	}
	s.mu.Unlock()
	assert.Equal(t, 1, st.saves, "the failed save wrote nothing")
	assert.Equal(t, uint64(5), s.persistedSequence, "the last good boundary is preserved")
	assert.Equal(t, lastGood, s.settledTranscript, "the last good snapshot is preserved")
	assert.True(t, s.AttachmentInUse("att-new"), "unsaved reference IDs stay protected")

	// An unreadable/oversized prefix reports unsaved History for a
	// reference-bearing conversation without releasing protected IDs.
	start = backlogLen(s)
	s.persistTranscript("artifact", 10, maxSessionFileBytes+1)
	events = eventsSince(t, s, start)
	require.Equal(t, []map[string]any{{"type": "jigsmith_transcript_unsaved"}}, events)
	assert.Equal(t, lastGood, s.settledTranscript)
	assert.True(t, s.AttachmentInUse("att-new"))

	st.fail = nil
	start = backlogLen(s)
	s.persistTranscript("artifact", 10, int64(len(file)))
	assert.Empty(t, eventsSince(t, s, start), "a successful save announces nothing")
	assert.Equal(t, uint64(10), s.persistedSequence)
	assert.Equal(t, uint64(10), s.settledTranscript.Since)
	assert.False(t, s.AttachmentInUse("att-new"))

	// Once saved, the prefix still carries references, so a later oversized
	// prefix still reports the unsaved History failure.
	lastGood = s.settledTranscript
	start = backlogLen(s)
	s.persistTranscript("artifact", 11, maxSessionFileBytes+1)
	require.Equal(t, []map[string]any{{"type": "jigsmith_transcript_unsaved"}}, eventsSince(t, s, start))
	assert.Equal(t, lastGood, s.settledTranscript)
}

func TestLegacyTranscriptPersistenceFailureDoesNotReportUnsaved(t *testing.T) {
	st := &transcriptPersistenceStore{fail: errors.New("disk full")}
	s := newDetachedSession(t, "artifact")
	s.workDir = t.TempDir()
	s.sessionFile = filepath.Join(s.workDir, "session.jsonl")
	s.mgr = &Manager{st: st}
	file := `{"type":"message","id":"u1","message":{"role":"user","content":"plain"}}` + "\n"
	require.NoError(t, os.WriteFile(s.sessionFile, []byte(file), 0o600))
	start := backlogLen(s)
	s.persistTranscript("artifact", 1, int64(len(file)))
	s.persistTranscript("artifact", 2, maxSessionFileBytes+1)
	assert.Empty(t, eventsSince(t, s, start), "legacy conversations keep their existing behavior")
}

func TestReferenceFailureAttachesToSubmissionWithoutAccepting(t *testing.T) {
	t.Run("before echo", func(t *testing.T) {
		s := newDetachedSession(t, "artifact")
		s.workDir = t.TempDir()
		s.mgr = &Manager{}
		st, err := s.stageReferences("sub-before", referenceTestFiles())
		require.NoError(t, err)
		require.NoError(t, s.writeReferenceManifest(st, "before echo"))
		require.NoError(t, s.admitReferences(st))
		pendingSubmission(t, s, "sub-before", SubmissionPending)

		start := backlogLen(s)
		s.handleLine([]byte(`{"type":"extension_ui_request","method":"notify","message":"jigsmith_attachments:failed ` + st.ref + ` manifest"}`))
		events := eventsSince(t, s, start)
		failure := find(events, "extension_error")
		require.NotNil(t, failure)
		assert.Equal(t, "sub-before", failure["submission_id"])
		assert.Equal(t, "manifest", failure["attachment_failure"])
		_, ticket := s.TicketState("sub-before")
		assert.Equal(t, SubmissionPending, ticket.Status, "attribution alone must not accept the submission")
		assert.Empty(t, referenceScratchManifests(t, s))
		assert.Empty(t, mustReadDir(t, filepath.Join(s.attachmentsDir(), referenceFilesDir)))

		s.mu.Lock()
		r := s.submissions["sub-before"]
		s.mu.Unlock()
		result, finishErr := s.finishPromptSubmission(r, &submissionRun{id: "sub-before", receipt: r, dispatched: true, rejected: true},
			ErrReferenceFailed, referenceSubmissionRefusal)
		require.ErrorIs(t, finishErr, ErrReferenceFailed)
		assert.Equal(t, SubmissionRefused, result.Status)
	})

	t.Run("after echo", func(t *testing.T) {
		s := newDetachedSession(t, "artifact")
		s.workDir = t.TempDir()
		s.mgr = &Manager{}
		st, err := s.stageReferences("sub-after", referenceTestFiles())
		require.NoError(t, err)
		require.NoError(t, s.writeReferenceManifest(st, "after echo"))
		require.NoError(t, s.admitReferences(st))
		pendingSubmission(t, s, "sub-after", SubmissionPending)

		start := backlogLen(s)
		s.handleLine([]byte(`{"type":"message_end","message":{"role":"user","content":"after echo"}}`))
		echo := find(eventsSince(t, s, start), "message_end")
		require.NotNil(t, echo)
		assert.Equal(t, "sub-after", echo["submission_id"])
		_, ticket := s.TicketState("sub-after")
		assert.Equal(t, SubmissionAccepted, ticket.Status)

		start = backlogLen(s)
		s.handleLine([]byte(`{"type":"extension_ui_request","method":"notify","message":"jigsmith_attachments:failed ` + st.ref + ` projection"}`))
		failure := find(eventsSince(t, s, start), "extension_error")
		require.NotNil(t, failure)
		assert.Equal(t, "sub-after", failure["submission_id"])
		assert.Equal(t, "projection", failure["attachment_failure"])
		_, ticket = s.TicketState("sub-after")
		assert.Equal(t, SubmissionAccepted, ticket.Status, "a recorded user turn keeps its History acceptance")

		s.mu.Lock()
		r := s.submissions["sub-after"]
		s.mu.Unlock()
		result, finishErr := s.finishPromptSubmission(r, &submissionRun{id: "sub-after", receipt: r, dispatched: true, rejected: true},
			ErrReferenceFailed, referenceSubmissionRefusal)
		require.ErrorIs(t, finishErr, ErrReferenceFailed)
		assert.Equal(t, SubmissionAccepted, result.Status)
		assert.Nil(t, result.Refusal)
	})
}

func TestPromptLegacySelectionCheckedAtFinalAdmission(t *testing.T) {
	s := newDetachedSession(t, "artifact")
	s.mgr = &Manager{}
	s.workDir = t.TempDir()
	input := &interactionCommandStdin{commands: make(chan []byte, 8)}
	s.stdin = input

	s.writeMu.Lock()
	done := make(chan error, 1)
	go func() { done <- s.PromptIdle(context.Background(), "legacy missing selection", nil, nil, "") }()
	require.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.promptInFlight
	}, time.Second, 5*time.Millisecond)

	active := referenceTestFiles()
	st, err := s.stageReferences("sub-active", active)
	require.NoError(t, err)
	require.NoError(t, s.writeReferenceManifest(st, "active"))
	require.NoError(t, s.admitReferences(st))
	s.handleLine([]byte(`{"type":"message_end","message":{"role":"user","content":"active"}}`))
	s.writeMu.Unlock()

	select {
	case err := <-done:
		require.ErrorIs(t, err, ErrAttachmentsChanged)
	case <-time.After(2 * time.Second):
		t.Fatal("legacy prompt did not reach final admission")
	}
	select {
	case line := <-input.commands:
		t.Fatalf("legacy prompt was written to Pi despite the live selection: %s", line)
	default:
	}
	assert.Equal(t, uint64(1), s.AttachmentState().AttachmentRevision)
}

func TestReferencePersistenceRequiresVerifiedBoundary(t *testing.T) {
	st := &transcriptPersistenceStore{}
	s, first := acceptedReferenceSession(t, st)
	second := &ReferenceSet{Revision: 1, Files: []ReferenceFile{{
		Summary: store.AttachmentSummary{ID: "att-new", Name: "new.csv", MIMEType: "text/csv", Size: 4},
		Data:    []byte("a,b\n"),
	}}}
	staged, err := s.stageReferences("sub-2", second)
	require.NoError(t, err)
	require.NoError(t, s.writeReferenceManifest(staged, "second"))
	require.NoError(t, s.admitReferences(staged))
	s.handleLine([]byte(`{"type":"message_end","message":{"role":"user","content":"second"}}`))
	require.True(t, s.AttachmentInUse("att-new"))

	file := first +
		`{"type":"message","id":"u2","message":{"role":"user","content":"second"}}` + "\n" +
		`{"type":"custom","id":"c2","parentId":"u2","customType":"jigsmith_attachments","data":{"anchor":"u2","submission_id":"sub-2","attachments":["att-new"],"inherited":false}}` + "\n" +
		`{"type":"message","id":"u3","message":{"role":"user","content":"later in-flight turn"}}` + "\n"
	require.NoError(t, os.WriteFile(s.sessionFile, []byte(file), 0o600))

	lastGood := s.settledTranscript
	savesBefore := st.saves
	start := backlogLen(s)
	s.persistTranscript("artifact", 9, 0)
	assert.Equal(t, []map[string]any{{"type": "jigsmith_transcript_unsaved"}}, eventsSince(t, s, start))
	assert.Equal(t, savesBefore, st.saves, "unverified EOF must not be saved or promote attachments")
	assert.Equal(t, uint64(5), s.persistedSequence)
	assert.Equal(t, lastGood, s.settledTranscript)
	assert.True(t, s.AttachmentInUse("att-new"), "unsaved reference IDs stay protected")
}
