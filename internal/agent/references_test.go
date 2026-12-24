package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/momja/Exhibit/internal/store"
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
		`{"type":"custom","id":"c1","parentId":"u1","customType":"exhibit_attachments","data":{"anchor":"u1","submission_id":"sub-1","attachments":["att-a","att-b"],"inherited":false}}` + "\n" +
		`{"type":"message","id":"u2","message":{"role":"user","content":"second"}}` + "\n" +
		`{"type":"custom","id":"c2","parentId":"u2","customType":"exhibit_attachments","data":{"anchor":"u2","submission_id":"sub-2","attachments":["att-b"],"inherited":true}}` + "\n" +
		`{"type":"custom","id":"c3","parentId":"u2","customType":"exhibit_attachments","data":{"anchor":"u2","submission_id":"sub-2","attachments":[],"inherited":true,"attachment_failure":"context"}}` + "\n"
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
