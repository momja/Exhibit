package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/momja/Exhibit/internal/agentscope"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newAttachmentSession(t *testing.T) *Session {
	t.Helper()
	grant, err := agentscope.NewRegistry().IssueSession(7, "artifact", "session", "", "")
	require.NoError(t, err)
	s := &Session{
		ID: "session", OwnerID: 7, grant: grant, workDir: t.TempDir(),
		subs: map[*eventSubscriber]struct{}{}, pending: map[string]chan rpcResponse{},
		done: make(chan struct{}), mgr: &Manager{},
	}
	return s
}

func readAttachmentManifest(t *testing.T, s *Session) attachmentManifestFile {
	t.Helper()
	data, err := os.ReadFile(s.attachmentManifestPath())
	require.NoError(t, err)
	var manifest attachmentManifestFile
	require.NoError(t, json.Unmarshal(data, &manifest))
	return manifest
}

func attachmentFiles(t *testing.T, s *Session) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(s.attachmentsDir(), attachmentsFilesDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestAttachmentsStageManifestBindReplaceFailureAndCleanup(t *testing.T) {
	s := newAttachmentSession(t)
	admission := AttachmentAdmission{Attachments: []ResolvedAttachment{
		{ID: "one", Name: "secret-name.png", MimeType: "image/png", Size: 4, Data: []byte{1, 2, 3, 4}},
		{ID: "two", Name: "notes.csv", MimeType: "text/csv", Size: 6, Data: []byte("MARKER")},
	}}
	staged, err := s.stageAttachments(admission)
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(staged, nil))
	files := attachmentFiles(t, s)
	require.Len(t, files, 2)
	for _, name := range files {
		assert.NotContains(t, name, "secret-name")
		assert.NotContains(t, name, "notes")
	}
	manifest := readAttachmentManifest(t, s)
	require.NotNil(t, manifest.Pending)
	assert.Equal(t, 1, manifest.Version)
	assert.Equal(t, staged.ref, manifest.Pending.Ref)
	assert.Equal(t, staged.turnID, manifest.Pending.TurnID)
	assert.False(t, manifest.Pending.Inherited)
	require.Len(t, manifest.Pending.Attachments, 2)
	assert.Equal(t, "image", manifest.Pending.Attachments[0].Kind)
	assert.Equal(t, "text", manifest.Pending.Attachments[1].Kind)
	rawManifest, err := os.ReadFile(s.attachmentManifestPath())
	require.NoError(t, err)
	assert.NotContains(t, string(rawManifest), "MARKER", "bytes never enter the manifest")
	assert.Contains(t, manifest.Pending.Attachments[0].File, attachmentsFilesDir+"/")
	stagedBytes, err := os.ReadFile(filepath.Join(s.attachmentsDir(), filepath.FromSlash(manifest.Pending.Attachments[1].File)))
	require.NoError(t, err)
	assert.Equal(t, "MARKER", string(stagedBytes))

	s.handleAttachmentSignal("bound " + staged.ref)
	active := s.ActiveAttachments()
	assert.Equal(t, uint64(1), active.AttachmentRevision)
	require.Len(t, active.Attachments, 2)
	assert.Equal(t, AttachmentSummary{ID: "one", Name: "secret-name.png", MimeType: "image/png", Size: 4}, active.Attachments[0])
	assert.Equal(t, "two", active.Attachments[1].ID)
	manifest = readAttachmentManifest(t, s)
	assert.Nil(t, manifest.Pending, "the one-use reference is consumed")
	var attachmentEvent map[string]any
	for _, event := range s.backlog {
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(event.Data, &decoded))
		if decoded["type"] == "exhibit_attachments" {
			attachmentEvent = decoded
		}
	}
	require.NotNil(t, attachmentEvent)
	assert.Equal(t, float64(1), attachmentEvent["attachment_revision"])
	assert.Len(t, attachmentEvent["attachments"], 2)
	firstFiles := attachmentFiles(t, s)

	// Replacing the set deletes the old scratch files and bumps the revision.
	next := &stagedAttachments{
		ref: "second-ref", turnID: "second-turn", inherited: true,
		entries:   []attachmentManifestEntry{{ID: "two", Name: "notes.csv", MimeType: "text/csv", Size: 6, Kind: "text", File: "files/next.bin"}},
		summaries: []AttachmentSummary{{ID: "two", Name: "notes.csv", MimeType: "text/csv", Size: 6}},
	}
	writeFileStaged(t, s, "files/next.bin", "MARKER")
	require.NoError(t, s.armPendingAttachments(next, nil))
	s.handleAttachmentSignal("bound second-ref")
	assert.Equal(t, uint64(2), s.ActiveAttachments().AttachmentRevision)
	for _, old := range firstFiles {
		_, err := os.Stat(filepath.Join(s.attachmentsDir(), attachmentsFilesDir, old))
		assert.True(t, os.IsNotExist(err), old)
	}
	require.Len(t, attachmentFiles(t, s), 1)

	// Unavailable markers update state and revision, and removal deletes the
	// active scratch copy without dropping the row.
	require.Equal(t, uint64(3), s.MarkAttachmentsUnavailable([]string{"two"}))
	assert.True(t, s.ActiveAttachments().Attachments[0].Unavailable)
	assert.Empty(t, attachmentFiles(t, s), "removal deletes the active scratch copy")
	assert.Equal(t, uint64(3), s.MarkAttachmentsUnavailable([]string{"two"}), "unchanged unavailable set keeps its revision")

	// A failed projection after bind is reported and leaves the accepted set.
	s.handleAttachmentSignal("failed second-ref projection")
	var failure map[string]any
	for _, event := range s.backlog {
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(event.Data, &decoded))
		if decoded["type"] == "extension_error" {
			failure = decoded
		}
	}
	require.NotNil(t, failure)
	assert.Equal(t, "attachment projection failed", failure["error"])
	assert.Equal(t, uint64(3), s.ActiveAttachments().AttachmentRevision)

	// Discarding an unbound set removes only its files and restores the manifest.
	discard, err := s.stageAttachments(AttachmentAdmission{Attachments: []ResolvedAttachment{{ID: "three", Name: "x.txt", MimeType: "text/plain", Data: []byte("x")}}})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(discard, nil))
	require.Len(t, attachmentFiles(t, s), 1)
	s.handleAttachmentSignal("failed " + discard.ref + " projection")
	require.Empty(t, attachmentFiles(t, s))
	assert.Equal(t, uint64(3), s.ActiveAttachments().AttachmentRevision)
	assert.Nil(t, readAttachmentManifest(t, s).Pending)

	// An unbound pending set is cleaned up when the turn settles.
	pending, err := s.stageAttachments(AttachmentAdmission{Attachments: []ResolvedAttachment{{ID: "four", Name: "y.txt", MimeType: "text/plain", Data: []byte("y")}}})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(pending, nil))
	s.cleanupPendingAttachmentsOnSettle()
	require.Empty(t, attachmentFiles(t, s))
	assert.Nil(t, readAttachmentManifest(t, s).Pending)
}

func writeFileStaged(t *testing.T, s *Session, relative, content string) {
	t.Helper()
	path := filepath.Join(s.attachmentsDir(), filepath.FromSlash(relative))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func TestAttachmentAdmissionChecksExpectedRevisionAndCleansRefusedScratch(t *testing.T) {
	s := newAttachmentSession(t)
	input := &questionStdin{}
	s.stdin = input
	s.streaming = false
	s.activeAttachmentSummaries = []AttachmentSummary{{ID: "old", Name: "old.txt", MimeType: "text/plain", Size: 1}}
	s.attachmentRevision = 4
	expected := uint64(3)
	err := s.PromptIdleAttachments(context.Background(), "hello", nil, nil, "", AttachmentAdmission{
		Attachments:      []ResolvedAttachment{{ID: "new", Name: "new.txt", MimeType: "text/plain", Data: []byte("x")}},
		ExpectedRevision: &expected,
	})
	assert.ErrorIs(t, err, ErrAttachmentsChanged)
	assert.Empty(t, input.String())
	assert.Empty(t, attachmentFiles(t, s), "a stale send writes no scratch")

	// A later privacy refusal cleans the staged set and its manifest.
	expected = 4
	err = s.PromptHeldToAttachments(context.Background(), false, func() (bool, error) { return true, nil },
		true, "hello", nil, nil, "", AttachmentAdmission{
			Attachments:      []ResolvedAttachment{{ID: "new", Name: "new.txt", MimeType: "text/plain", Data: []byte("x")}},
			ExpectedRevision: &expected,
		})
	assert.ErrorIs(t, err, ErrPrivacyChanged)
	assert.Empty(t, input.String())
	assert.Empty(t, attachmentFiles(t, s))
	assert.Nil(t, readAttachmentManifestIfAny(t, s))
	assert.Equal(t, uint64(4), s.ActiveAttachments().AttachmentRevision)
}

func readAttachmentManifestIfAny(t *testing.T, s *Session) *attachmentManifestFile {
	t.Helper()
	data, err := os.ReadFile(s.attachmentManifestPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	var manifest attachmentManifestFile
	require.NoError(t, json.Unmarshal(data, &manifest))
	return &manifest
}

func TestAttachmentEchoMetadataAndStoredTranscriptProjection(t *testing.T) {
	s := newAttachmentSession(t)
	s.mgr = &Manager{st: noopAgentStore{}}
	staged, err := s.stageAttachments(AttachmentAdmission{Attachments: []ResolvedAttachment{
		{ID: "att-1", Name: "shot.png", MimeType: "image/png", Data: []byte("PNGDATA")},
		{ID: "att-2", Name: "data.csv", MimeType: "text/csv", Data: []byte("CSV")},
	}})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(staged, nil))

	// Pi emits the user message_end before the context hook binds it.
	s.handleLine([]byte(`{"type":"message_end","message":{"role":"user","content":[{"type":"text","text":"look"}],"timestamp":10}}`))
	var echo map[string]any
	for _, event := range s.backlog {
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(event.Data, &decoded))
		if decoded["type"] == "message_end" {
			echo = decoded["message"].(map[string]any)
		}
	}
	require.NotNil(t, echo)
	assert.Equal(t, "look", echo["content"].([]any)[0].(map[string]any)["text"])
	assert.Equal(t, false, echo["inherited"])
	assert.Equal(t, staged.turnID, echo["turn_id"])
	attachments, ok := echo["attachments"].([]any)
	require.True(t, ok)
	require.Len(t, attachments, 2)
	assert.Equal(t, map[string]any{"id": "att-1", "name": "shot.png", "mime_type": "image/png", "size": float64(7)}, attachments[0])

	s.handleAttachmentSignal("bound " + staged.ref)
	assert.Equal(t, uint64(1), s.ActiveAttachments().AttachmentRevision)
	assert.Nil(t, s.pendingAttachment, "once echoed and bound the pending turn is cleared")
	// A second message_end is not annotated from the completed set.
	before := len(s.backlog)
	s.handleLine([]byte(`{"type":"message_end","message":{"role":"user","content":"another","timestamp":20}}`))
	require.Greater(t, len(s.backlog), before)
	var second map[string]any
	require.NoError(t, json.Unmarshal(s.backlog[len(s.backlog)-1].Data, &second))
	message := second["message"].(map[string]any)
	assert.Nil(t, message["attachments"])
	assert.Nil(t, message["turn_id"])

	// Stored metadata projects onto the anchored user row only, with safe fields.
	file := strings.Join([]string{
		`{"type":"message","id":"u1","message":{"role":"user","content":[{"type":"text","text":"look"}]}}`,
		`{"type":"custom","id":"a1","parentId":"u1","customType":"exhibit_attachments","data":{"anchor":"u1","turn_id":"turn-1","inherited":false,"attachments":[{"id":"att-1","name":"shot.png","mime_type":"image/png","size":7}],"bytes":"SECRET","path":"/private/file"}}`,
		`{"type":"message","id":"u2","message":{"role":"user","content":[{"type":"text","text":"plain"}]}}`,
		`{"type":"custom","id":"a2","parentId":"u2","customType":"exhibit_attachments","data":{"anchor":"missing","turn_id":"bad","attachments":[{"id":"x"}]}}`,
	}, "\n")
	rows := ProjectSessionFile(file)
	require.Len(t, rows, 2)
	assert.Equal(t, []AttachmentSummary{{ID: "att-1", Name: "shot.png", MimeType: "image/png", Size: 7}}, rows[0].Attachments)
	assert.Equal(t, "turn-1", rows[0].TurnID)
	assert.Nil(t, rows[1].Attachments)
	encoded, _ := json.Marshal(rows)
	assert.NotContains(t, string(encoded), "SECRET")
	assert.NotContains(t, string(encoded), "/private")
	assert.NotContains(t, string(encoded), `"bytes"`)

	// Live echo fields also project through the shared projection.
	live := project([]piMessage{{Role: "user", Content: json.RawMessage(`"hi"`),
		Attachments: []AttachmentSummary{{ID: "live", Name: "live.txt", MimeType: "text/plain", Size: 3}}, TurnID: "t-live", Inherited: true}}, nil)
	require.Len(t, live, 1)
	assert.Equal(t, "t-live", live[0].TurnID)
	assert.True(t, live[0].Inherited)
	require.Len(t, live[0].Attachments, 1)
}

type failingTranscriptStore struct{ agentStore }

func (failingTranscriptStore) SaveTranscript(context.Context, int64, store.Transcript) error {
	return errors.New("disk full")
}

func TestTranscriptPersistenceFailureBroadcastsUnsavedAndKeepsLastSnapshot(t *testing.T) {
	s := newDetachedSession(t, "artifact")
	s.ID = "test-session"
	s.sessionFile = filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(s.sessionFile, []byte("{\"turn\":1}\n"), 0o600))
	s.mgr = &Manager{st: failingTranscriptStore{}}
	s.persistTranscript("artifact", 0, 0)
	var unsaved map[string]any
	for _, event := range s.backlog {
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(event.Data, &decoded))
		if decoded["type"] == "exhibit_transcript_unsaved" {
			unsaved = decoded
		}
	}
	require.NotNil(t, unsaved)
	for _, event := range s.backlog {
		assert.NotContains(t, string(event.Data), "disk full")
		assert.NotContains(t, string(event.Data), "{\"turn\":1}")
	}
}

type noopAgentStore struct{ agentStore }

func (noopAgentStore) SaveTranscript(context.Context, int64, store.Transcript) error { return nil }

func TestAttachmentPendingRefMustMatchAndExpiresOnSettle(t *testing.T) {
	s := newAttachmentSession(t)
	staged, err := s.stageAttachments(AttachmentAdmission{Attachments: []ResolvedAttachment{
		{ID: "one", Name: "one.txt", MimeType: "text/plain", Data: []byte("x")},
	}})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(staged, nil))
	s.handleAttachmentSignal("bound wrong-ref")
	assert.Empty(t, s.ActiveAttachments().Attachments)
	require.Len(t, attachmentFiles(t, s), 1)
	s.cleanupPendingAttachmentsOnSettle()
	assert.Empty(t, attachmentFiles(t, s))
	assert.Nil(t, readAttachmentManifest(t, s).Pending)
}

func TestPlainPromptManifestAndGuardRefusalCleanup(t *testing.T) {
	s := newAttachmentSession(t)
	require.NoError(t, s.ensureAttachmentManifest())
	manifest := readAttachmentManifest(t, s)
	assert.Equal(t, 1, manifest.Version)
	assert.Nil(t, manifest.Pending)

	oldSet, err := s.stageAttachments(AttachmentAdmission{Attachments: []ResolvedAttachment{
		{ID: "old", Name: "old.txt", MimeType: "text/plain", Data: []byte("old")},
	}})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(oldSet, nil))
	s.handleAttachmentSignal("bound " + oldSet.ref)
	oldFiles := attachmentFiles(t, s)
	require.Len(t, oldFiles, 1)
	oldActive := s.ActiveAttachments()
	require.Equal(t, uint64(1), oldActive.AttachmentRevision)

	newSet, err := s.stageAttachments(AttachmentAdmission{Attachments: []ResolvedAttachment{
		{ID: "refused", Name: "refused.txt", MimeType: "text/plain", Data: []byte("refused")},
	}})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(newSet, nil))
	require.Len(t, attachmentFiles(t, s), 2)
	s.noteGuardBlocked("blocked")

	s.attachmentMu.Lock()
	pending := s.pendingAttachment
	s.attachmentMu.Unlock()
	assert.Nil(t, pending)
	assert.Nil(t, readAttachmentManifest(t, s).Pending)
	assert.Equal(t, oldFiles, attachmentFiles(t, s), "only the refused staged file is removed")
	assert.Equal(t, oldActive, s.ActiveAttachments(), "the accepted active set survives refusal")
}

type abortResponderStdin struct{ session *Session }

func (w abortResponderStdin) Write(data []byte) (int, error) {
	var cmd struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(data, &cmd) == nil && cmd.ID != "" {
		go w.session.handleLine([]byte(`{"type":"response","id":"` + cmd.ID + `","success":true}`))
	}
	return len(data), nil
}

func (abortResponderStdin) Close() error { return nil }

func TestInterruptedPromptDiscardsUnboundSetAndKeepsActiveSet(t *testing.T) {
	s := newAttachmentSession(t)
	s.stdin = abortResponderStdin{session: s}
	oldSet, err := s.stageAttachments(AttachmentAdmission{Attachments: []ResolvedAttachment{
		{ID: "old", Name: "old.txt", MimeType: "text/plain", Data: []byte("old")},
	}})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(oldSet, nil))
	s.handleAttachmentSignal("bound " + oldSet.ref)
	oldActive := s.ActiveAttachments()
	oldFiles := attachmentFiles(t, s)
	require.Len(t, oldFiles, 1)

	interrupted, err := s.stageAttachments(AttachmentAdmission{Attachments: []ResolvedAttachment{
		{ID: "interrupted", Name: "interrupted.txt", MimeType: "text/plain", Data: []byte("new")},
	}})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(interrupted, nil))
	require.Len(t, attachmentFiles(t, s), 2)
	require.NoError(t, s.Abort(context.Background()))

	s.attachmentMu.Lock()
	pending := s.pendingAttachment
	s.attachmentMu.Unlock()
	assert.Nil(t, pending)
	assert.Nil(t, readAttachmentManifest(t, s).Pending)
	assert.Equal(t, oldFiles, attachmentFiles(t, s))
	assert.Equal(t, oldActive, s.ActiveAttachments())
}

type recordingStdin struct {
	writes chan []byte
}

func (w *recordingStdin) Write(p []byte) (int, error) {
	copy := append([]byte(nil), p...)
	w.writes <- copy
	return len(p), nil
}
func (w *recordingStdin) Close() error { return nil }

// A guard refusal is a distinct outcome for attachment-aware calls so the API
// can reject without treating the request as accepted and discard the draft.
// Legacy prompts keep their existing accepted response.
func TestAttachmentGuardRefusalReturnsSentinelOnlyForAttachmentAwarePrompts(t *testing.T) {
	for _, attachmentAware := range []bool{true, false} {
		t.Run(map[bool]string{true: "attachment-aware", false: "legacy"}[attachmentAware], func(t *testing.T) {
			s := newAttachmentSession(t)
			input := &guardResponderStdin{session: s}
			s.stdin = input
			var admission ResolvedAttachmentSet
			if attachmentAware {
				admission = AttachmentAdmission{Attachments: []ResolvedAttachment{
					{ID: "one", Name: "one.txt", MimeType: "text/plain", Size: 1, Data: []byte("x")},
				}}
			}
			var err error
			if attachmentAware {
				err = s.PromptIdleAttachments(context.Background(), "blocked", nil, nil, "", admission)
			} else {
				err = s.PromptIdle(context.Background(), "blocked", nil, nil, "")
			}
			if attachmentAware {
				assert.ErrorIs(t, err, ErrAttachmentGuardRefused)
			} else {
				assert.NoError(t, err)
			}
			assert.True(t, s.PromptBlockedByGuardrail())
			s.attachmentMu.Lock()
			assert.Nil(t, s.pendingAttachment)
			s.attachmentMu.Unlock()
			assert.Empty(t, attachmentFiles(t, s))
			assert.Nil(t, readAttachmentManifest(t, s).Pending)
		})
	}
}

type guardResponderStdin struct {
	session *Session
}

func (w *guardResponderStdin) Write(data []byte) (int, error) {
	var cmd struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(data, &cmd) == nil && cmd.ID != "" {
		w.session.handleGuardSignal("blocked", "p(violates)=0.99")
		go w.session.handleLine([]byte(`{"type":"response","id":"` + cmd.ID + `","success":true}`))
	}
	return len(data), nil
}
func (w *guardResponderStdin) Close() error { return nil }

// A dropped HTTP request after stdin delivery must not remove the pending
// attachment manifest. The extension still owns the admission until it binds,
// refuses, settles or the process exits.
func TestDeliveredAttachmentAdmissionSurvivesRequestCancellation(t *testing.T) {
	s := newAttachmentSession(t)
	input := &recordingStdin{writes: make(chan []byte, 4)}
	s.stdin = input
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- s.PromptIdleAttachments(ctx, "with file", nil, nil, "", AttachmentAdmission{
			Attachments: []ResolvedAttachment{{ID: "one", Name: "one.txt", MimeType: "text/plain", Size: 1, Data: []byte("x")}},
		})
	}()
	var written []byte
	select {
	case written = <-input.writes:
	case <-time.After(time.Second):
		t.Fatal("prompt was not written")
	}
	cancel()
	select {
	case err := <-done:
		t.Fatalf("prompt returned before Pi acknowledged: %v", err)
	case <-time.After(40 * time.Millisecond):
	}
	// The pending manifest and scratch files are still there.
	manifest := readAttachmentManifest(t, s)
	require.NotNil(t, manifest.Pending)
	require.Len(t, attachmentFiles(t, s), 1)
	var cmd struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(written), &cmd))
	s.handleLine([]byte(`{"type":"response","id":"` + cmd.ID + `","success":true}`))
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("prompt did not finish after Pi acknowledged")
	}
	manifest = readAttachmentManifest(t, s)
	require.NotNil(t, manifest.Pending, "the extension still owns the delivered admission")
	require.Len(t, attachmentFiles(t, s), 1)
	s.cleanupPendingAttachmentsOnSettle()
	assert.Empty(t, attachmentFiles(t, s))
}

type controllableTranscriptStore struct {
	agentStore
	err error
}

func (c *controllableTranscriptStore) SaveTranscript(context.Context, int64, store.Transcript) error {
	return c.err
}

func TestAcceptedAttachmentsStayProtectedThroughSupersessionUntilSuccessfulPersistence(t *testing.T) {
	s := newAttachmentSession(t)
	s.sessionFile = filepath.Join(t.TempDir(), "session.jsonl")
	storeImpl := &controllableTranscriptStore{err: errors.New("disk full")}
	s.mgr = &Manager{st: storeImpl, sessions: map[string]*Session{s.ID: s}}

	oldSet, err := s.stageAttachments(AttachmentAdmission{Attachments: []ResolvedAttachment{
		{ID: "old", Name: "old.txt", MimeType: "text/plain", Size: 1, Data: []byte("a")},
	}})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(oldSet, nil))
	s.handleAttachmentSignal("bound " + oldSet.ref)

	// Replace the active set before any transcript save succeeded.
	newSet, err := s.stageAttachments(AttachmentAdmission{Attachments: []ResolvedAttachment{
		{ID: "new", Name: "new.txt", MimeType: "text/plain", Size: 1, Data: []byte("b")},
	}})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(newSet, nil))
	s.handleAttachmentSignal("bound " + newSet.ref)
	assert.ElementsMatch(t, []string{"new", "old"}, s.mgr.ProtectedAttachmentIDs(7))
	assert.True(t, s.attachmentInUse("old"), "an accepted unpromoted file cannot be removed before persistence")
	assert.True(t, s.attachmentInUse("new"))

	require.NoError(t, os.WriteFile(s.sessionFile, []byte(`{"type":"custom","customType":"exhibit_attachments","data":{"anchor":"u1","turn_id":"t1","attachments":[{"id":"old"}]}}`+"\n"), 0o600))
	s.persistTranscript("artifact", 0, 0)
	assert.ElementsMatch(t, []string{"new", "old"}, s.mgr.ProtectedAttachmentIDs(7), "a failed save keeps every accepted file protected")

	require.NoError(t, os.WriteFile(s.sessionFile, []byte(
		`{"type":"custom","customType":"exhibit_attachments","data":{"anchor":"u1","turn_id":"t1","attachments":[{"id":"old"}]}}`+"\n"+
			`{"type":"custom","customType":"exhibit_attachments","data":{"anchor":"u2","turn_id":"t2","attachments":[{"id":"new"}]}}`+"\n"), 0o600))
	storeImpl.err = nil
	s.persistTranscript("artifact", 0, 0)
	assert.Equal(t, []string{"new"}, s.mgr.ProtectedAttachmentIDs(7), "only the still-active set remains after successful persistence")
	assert.False(t, s.attachmentInUse("old"), "a promoted file may be removed once persistence succeeded")
}

func TestAttachmentTurnIDAdmissionAndExactOutcomes(t *testing.T) {
	s := newAttachmentSession(t)
	explicit, err := s.stageAttachments(AttachmentAdmission{
		TurnID:      "explicit-turn",
		Attachments: []ResolvedAttachment{{ID: "one", Name: "one.txt", MimeType: "text/plain", Size: 1, Data: []byte("a")}},
	})
	require.NoError(t, err)
	assert.Equal(t, "explicit-turn", explicit.turnID)
	fallback, err := s.stageAttachments(AttachmentAdmission{
		Attachments: []ResolvedAttachment{{ID: "two", Name: "two.txt", MimeType: "text/plain", Size: 1, Data: []byte("b")}},
	})
	require.NoError(t, err)
	assert.NotEmpty(t, fallback.turnID)
	assert.NotEqual(t, "explicit-turn", fallback.turnID)
	s.removeStagedFiles(fallback.entries)
	assert.Equal(t, "unknown", s.AttachmentTurnOutcome("explicit-turn"))
	assert.Equal(t, "unknown", s.AttachmentTurnOutcome(""))
	assert.Equal(t, "unknown", s.AttachmentTurnOutcome("never-seen"))

	require.NoError(t, s.armPendingAttachments(explicit, nil))
	s.handleAttachmentSignal("bound " + explicit.ref)
	assert.Equal(t, "running", s.AttachmentTurnOutcome("explicit-turn"))
	s.handleAttachmentSignal("failed " + explicit.ref + " image")
	assert.Equal(t, "failed", s.AttachmentTurnOutcome("explicit-turn"))
	var failure map[string]any
	for _, event := range s.backlog {
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(event.Data, &decoded))
		if decoded["type"] == "extension_error" {
			failure = decoded
		}
	}
	require.NotNil(t, failure)
	assert.Equal(t, "attachment projection failed", failure["error"])
	assert.Equal(t, "image", failure["attachment_failure"])
	assert.Equal(t, "explicit-turn", failure["turn_id"])
	// Settling must never overwrite an observed failure with done.
	s.finishAttachmentTurnOnSettle()
	assert.Equal(t, "failed", s.AttachmentTurnOutcome("explicit-turn"))

	done, err := s.stageAttachments(AttachmentAdmission{
		TurnID:      "done-turn",
		Attachments: []ResolvedAttachment{{ID: "three", Name: "three.txt", MimeType: "text/plain", Size: 1, Data: []byte("c")}},
	})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(done, nil))
	s.handleAttachmentSignal("bound " + done.ref)
	s.finishAttachmentTurnOnSettle()
	assert.Equal(t, "done", s.AttachmentTurnOutcome("done-turn"))
	assert.Equal(t, "failed", s.AttachmentTurnOutcome("explicit-turn"))

	stopped, err := s.stageAttachments(AttachmentAdmission{
		TurnID:      "stopped-turn",
		Attachments: []ResolvedAttachment{{ID: "four", Name: "four.txt", MimeType: "text/plain", Size: 1, Data: []byte("d")}},
	})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(stopped, nil))
	s.handleAttachmentSignal("bound " + stopped.ref)
	s.stopCurrentAttachmentTurn()
	s.finishAttachmentTurnOnSettle()
	assert.Equal(t, "stopped", s.AttachmentTurnOutcome("stopped-turn"))

	beforePending := attachmentFiles(t, s)
	pending, err := s.stageAttachments(AttachmentAdmission{
		TurnID:      "stopped-before-acceptance",
		Attachments: []ResolvedAttachment{{ID: "five", Name: "five.txt", MimeType: "text/plain", Size: 1, Data: []byte("e")}},
	})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(pending, nil))
	stop := pending.stop
	s.stopUnboundPendingAttachments()
	select {
	case <-stop:
	default:
		t.Fatal("stopping the pending admission did not wake its waiter")
	}
	assert.True(t, pending.stopped)
	assert.Equal(t, "stopped", s.AttachmentTurnOutcome("stopped-before-acceptance"))
	assert.Nil(t, readAttachmentManifest(t, s).Pending)
	assert.Equal(t, beforePending, attachmentFiles(t, s), "only the stopped pending set leaves scratch")
}

func TestMarkAttachmentsUnavailablePublishesRetainedRemovalTombstones(t *testing.T) {
	s := newAttachmentSession(t)
	staged, err := s.stageAttachments(AttachmentAdmission{
		Attachments: []ResolvedAttachment{
			{ID: "active", Name: "active.txt", MimeType: "text/plain", Size: 1, Data: []byte("a")},
			{ID: "keep", Name: "keep.txt", MimeType: "text/plain", Size: 1, Data: []byte("b")},
		},
	})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(staged, nil))
	s.handleAttachmentSignal("bound " + staged.ref)
	require.Len(t, attachmentFiles(t, s), 2)

	removed := func() []string {
		s.mu.Lock()
		defer s.mu.Unlock()
		var ids []string
		for _, event := range s.backlog {
			var decoded map[string]any
			require.NoError(t, json.Unmarshal(event.Data, &decoded))
			if decoded["type"] == "exhibit_attachment_removed" {
				ids = append(ids, decoded["attachment_id"].(string))
			}
		}
		return ids
	}

	revision := s.MarkAttachmentsUnavailable([]string{"inactive", "active", "active"})
	assert.Equal(t, uint64(2), revision)
	assert.Equal(t, []string{"inactive", "active"}, removed(), "every removed ID is tombstoned once, even an inactive one")
	active := s.ActiveAttachments()
	require.Len(t, active.Attachments, 2)
	assert.True(t, active.Attachments[0].Unavailable)
	assert.False(t, active.Attachments[1].Unavailable)
	assert.Len(t, attachmentFiles(t, s), 1, "only the unavailable active file leaves scratch")

	// Repeating an inactive tombstone keeps the active revision but still
	// publishes the event to retained replay and other tabs.
	assert.Equal(t, revision, s.MarkAttachmentsUnavailable([]string{"inactive"}))
	assert.Equal(t, []string{"inactive", "active", "inactive"}, removed())
}

func TestProjectSessionFileProjectsAttachmentFailureBesideAcceptedRow(t *testing.T) {
	file := strings.Join([]string{
		`{"type":"message","id":"u1","message":{"role":"user","content":[{"type":"text","text":"look"}]}}`,
		`{"type":"custom","id":"a1","parentId":"u1","customType":"exhibit_attachments","data":{"anchor":"u1","turn_id":"turn-1","inherited":false,"attachments":[{"id":"att-1","name":"shot.png","mime_type":"image/png","size":7}]}}`,
		`{"type":"custom","id":"a2","parentId":"u1","customType":"exhibit_attachments","data":{"anchor":"u1","turn_id":"turn-1","inherited":false,"attachments":[],"attachment_failure":"image","bytes":"SECRET"}}`,
		`{"type":"message","id":"u2","message":{"role":"user","content":[{"type":"text","text":"second"}]}}`,
		`{"type":"custom","id":"a3","parentId":"u2","customType":"exhibit_attachments","data":{"anchor":"u2","turn_id":"turn-2","inherited":false,"attachments":[{"id":"att-2","name":"data.csv","mime_type":"text/csv","size":5}]}}`,
		`{"type":"custom","id":"a4","parentId":"u2","customType":"exhibit_attachments","data":{"anchor":"u2","turn_id":"turn-2","inherited":false,"attachments":[],"attachment_failure":"unknown-code"}}`,
	}, "\n")
	rows := ProjectSessionFile(file)
	require.Len(t, rows, 2)
	assert.Equal(t, "turn-1", rows[0].TurnID)
	assert.Len(t, rows[0].Attachments, 1)
	assert.Equal(t, "image", rows[0].AttachmentFailure)
	assert.Equal(t, "turn-2", rows[1].TurnID)
	assert.Len(t, rows[1].Attachments, 1)
	assert.Equal(t, "projection", rows[1].AttachmentFailure, "only safe failure codes leave the runtime")
	encoded, err := json.Marshal(rows)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"attachment_failure":"image"`)
	assert.NotContains(t, string(encoded), "SECRET")
	assert.NotContains(t, string(encoded), "unknown-code")
}

type recordingAbortStdin struct {
	mu    sync.Mutex
	lines []string
}

func (w *recordingAbortStdin) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.lines = append(w.lines, string(p))
	w.mu.Unlock()
	return len(p), nil
}

func (w *recordingAbortStdin) Close() error { return nil }

func (w *recordingAbortStdin) recorded() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.lines...)
}

func TestAttachmentTurnSnapshotAndSettleEventsCarryExactTurnID(t *testing.T) {
	s := newAttachmentSession(t)
	s.sessionFile = filepath.Join(t.TempDir(), "session.jsonl")
	s.mgr = &Manager{st: noopAgentStore{}}
	s.stdin = deadPipe{}
	staged, err := s.stageAttachments(AttachmentAdmission{
		TurnID: "snap-turn", SubmissionID: "snap-sub",
		Attachments: []ResolvedAttachment{{ID: "snap-file", Name: "a.txt", MimeType: "text/plain", Size: 1, Data: []byte("a")}},
	})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(staged, nil))
	s.noteAttachmentPromptAccepted(staged)
	s.handleAttachmentSignal("bound " + staged.ref)

	outcome, running := s.AttachmentTurnSnapshot("snap-turn")
	assert.Equal(t, "running", outcome)
	assert.Equal(t, "snap-turn", running)
	otherOutcome, sameRunning := s.AttachmentTurnSnapshot("another-turn")
	assert.Equal(t, "unknown", otherOutcome)
	assert.Equal(t, "snap-turn", sameRunning, "snapshot returns outcome and running ID from one lock")

	s.handleLine([]byte(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"hi"}],"stopReason":"stop"}}`))
	s.mu.Lock()
	var assistantTurnID string
	for _, event := range s.backlog {
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(event.Data, &decoded))
		if decoded["type"] == "message_end" {
			if msg, ok := decoded["message"].(map[string]any); ok && msg["role"] == "assistant" {
				assistantTurnID, _ = msg["turn_id"].(string)
			}
		}
	}
	s.mu.Unlock()
	assert.Equal(t, "snap-turn", assistantTurnID)

	s.handleLine([]byte(`{"type":"agent_settled"}`))
	s.mu.Lock()
	var settled map[string]any
	for _, event := range s.backlog {
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(event.Data, &decoded))
		if decoded["type"] == "agent_settled" {
			settled = decoded
		}
	}
	s.mu.Unlock()
	require.NotNil(t, settled)
	assert.Equal(t, "snap-turn", settled["turn_id"])
	assert.Equal(t, "done", settled["turn_outcome"])
	outcome, running = s.AttachmentTurnSnapshot("snap-turn")
	assert.Equal(t, "done", outcome)
	assert.Empty(t, running, "a settled turn is no longer the running turn")
}

func TestAttachmentSettledEventCarriesExactTerminalOutcome(t *testing.T) {
	for _, tc := range []struct {
		name    string
		settle  func(s *Session, staged *stagedAttachments)
		outcome string
	}{
		{name: "failed", settle: func(s *Session, staged *stagedAttachments) {
			s.handleAttachmentSignal("bound " + staged.ref)
			s.handleAttachmentSignal("failed " + staged.ref + " projection")
		}, outcome: "failed"},
		{name: "stopped", settle: func(s *Session, staged *stagedAttachments) {
			s.handleAttachmentSignal("bound " + staged.ref)
			s.stopCurrentAttachmentTurn()
		}, outcome: "stopped"},
		{name: "unsettled", settle: func(s *Session, staged *stagedAttachments) {
			// Accepted without binding has no proof of a completed turn.
		}, outcome: "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newAttachmentSession(t)
			s.sessionFile = filepath.Join(t.TempDir(), "session.jsonl")
			s.mgr = &Manager{st: noopAgentStore{}}
			s.stdin = deadPipe{}
			turnID := "settled-" + tc.name
			staged, err := s.stageAttachments(AttachmentAdmission{
				TurnID: turnID, SubmissionID: "sub-" + tc.name,
				Attachments: []ResolvedAttachment{{ID: "file-" + tc.name, Name: "a.txt", MimeType: "text/plain", Size: 1, Data: []byte("a")}},
			})
			require.NoError(t, err)
			require.NoError(t, s.armPendingAttachments(staged, nil))
			s.noteAttachmentPromptAccepted(staged)
			tc.settle(s, staged)
			s.handleLine([]byte(`{"type":"agent_settled"}`))
			var settled map[string]any
			for _, event := range s.backlog {
				var decoded map[string]any
				require.NoError(t, json.Unmarshal(event.Data, &decoded))
				if decoded["type"] == "agent_settled" {
					settled = decoded
				}
			}
			require.NotNil(t, settled)
			assert.Equal(t, turnID, settled["turn_id"])
			assert.Equal(t, tc.outcome, settled["turn_outcome"])
		})
	}
}

func TestAttachmentStopAfterEchoKeepsAcceptedBindingAndFiles(t *testing.T) {
	s := newAttachmentSession(t)
	staged, err := s.stageAttachments(AttachmentAdmission{
		TurnID: "echoed-turn", SubmissionID: "echoed-sub",
		Attachments: []ResolvedAttachment{{ID: "echo-file", Name: "a.txt", MimeType: "text/plain", Size: 1, Data: []byte("a")}},
	})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(staged, nil))
	before := attachmentFiles(t, s)
	require.Len(t, before, 1)
	s.handleLine([]byte(`{"type":"message_end","message":{"role":"user","content":[{"type":"text","text":"look"}],"timestamp":10}}`))
	assert.Equal(t, "running", s.AttachmentTurnOutcome("echoed-turn"))
	s.stopUnboundPendingAttachments()
	s.attachmentMu.Lock()
	pending := s.pendingAttachment
	s.attachmentMu.Unlock()
	require.NotNil(t, pending, "an echoed accepted row keeps its unbound metadata")
	assert.NotNil(t, readAttachmentManifest(t, s).Pending)
	assert.Equal(t, before, attachmentFiles(t, s), "accepted files stay until projection/persistence")
	assert.Equal(t, "stopped", s.AttachmentTurnOutcome("echoed-turn"))
	s.handleAttachmentSignal("bound " + staged.ref)
	require.Len(t, s.ActiveAttachments().Attachments, 1)
	assert.Equal(t, "echoed-turn", s.finishAttachmentTurnOnSettle(), "settle reports its exact turn identity")
	assert.Equal(t, "stopped", s.AttachmentTurnOutcome("echoed-turn"), "a stop is never overwritten by done")
}

func TestAbortAttachmentSubmissionScopesCancellationAndNeverAbortsAnotherTurn(t *testing.T) {
	ctx := context.Background()
	t.Run("before admission tombstones and never writes", func(t *testing.T) {
		s := newAttachmentSession(t)
		writer := &recordingAbortStdin{}
		s.stdin = writer
		require.NoError(t, s.AbortAttachmentSubmission(ctx, "early-sub"))
		err := s.PromptIdleAttachments(ctx, "never send", nil, nil, "", AttachmentAdmission{
			TurnID: "early-turn", SubmissionID: "early-sub",
			Attachments: []ResolvedAttachment{{ID: "early", Name: "a.txt", MimeType: "text/plain", Size: 1, Data: []byte("a")}},
		})
		require.ErrorIs(t, err, ErrAttachmentStoppedBeforeAcceptance)
		assert.Equal(t, "stopped", s.AttachmentTurnOutcome("early-turn"))
		assert.Empty(t, writer.recorded())
		assert.Empty(t, attachmentFiles(t, s))
		if manifest := readAttachmentManifestIfAny(t, s); manifest != nil {
			assert.Nil(t, manifest.Pending)
		}
	})

	t.Run("pending unaccepted releases and wakes waiter", func(t *testing.T) {
		s := newAttachmentSession(t)
		writer := &recordingAbortStdin{}
		s.stdin = writer
		staged, err := s.stageAttachments(AttachmentAdmission{
			TurnID: "pending-turn", SubmissionID: "pending-sub",
			Attachments: []ResolvedAttachment{{ID: "pending", Name: "a.txt", MimeType: "text/plain", Size: 1, Data: []byte("a")}},
		})
		require.NoError(t, err)
		require.NoError(t, s.armPendingAttachments(staged, nil))
		stop := staged.stop
		require.NoError(t, s.AbortAttachmentSubmission(ctx, "pending-sub"))
		select {
		case <-stop:
		default:
			t.Fatal("unaccepted cancellation did not wake its prompt waiter")
		}
		assert.Equal(t, "stopped", s.AttachmentTurnOutcome("pending-turn"))
		assert.Empty(t, attachmentFiles(t, s))
		assert.Nil(t, readAttachmentManifest(t, s).Pending)
		assert.Empty(t, writer.recorded(), "unaccepted pending never aborts Pi")
	})

	t.Run("active turn ignores another submission and stops exact owner", func(t *testing.T) {
		s := newAttachmentSession(t)
		writer := &recordingAbortStdin{}
		s.stdin = writer
		staged, err := s.stageAttachments(AttachmentAdmission{
			TurnID: "active-turn", SubmissionID: "active-sub",
			Attachments: []ResolvedAttachment{{ID: "active", Name: "a.txt", MimeType: "text/plain", Size: 1, Data: []byte("a")}},
		})
		require.NoError(t, err)
		require.NoError(t, s.armPendingAttachments(staged, nil))
		s.handleAttachmentSignal("bound " + staged.ref)
		s.handleLine([]byte(`{"type":"message_end","message":{"role":"user","content":[{"type":"text","text":"look"}],"timestamp":10}}`))

		err = s.AbortAttachmentSubmission(ctx, "other-sub")
		require.ErrorIs(t, err, ErrAttachmentSubmissionMismatch)
		assert.Equal(t, "running", s.AttachmentTurnOutcome("active-turn"))
		assert.Empty(t, writer.recorded(), "a different submission never aborts the running turn")
		assert.True(t, s.attachmentSubmissionCancelled("other-sub"), "the named submission is still tombstoned")

		require.NoError(t, s.AbortAttachmentSubmission(ctx, "active-sub"))
		lines := writer.recorded()
		require.Len(t, lines, 1)
		assert.Contains(t, lines[0], `"type":"abort"`)
		assert.Equal(t, "stopped", s.AttachmentTurnOutcome("active-turn"))
		require.Len(t, s.ActiveAttachments().Attachments, 1, "accepted active files stay for persistence")
	})
}

// A ticket's outcome, running flag, cursor and transcript baseline describe
// one moment: a settled turn's sequence includes its saves and the baseline
// matches the boundary the page is handed.
func TestStreamSnapshotPairsOutcomeCursorAndBaseline(t *testing.T) {
	s := newAttachmentSession(t)
	s.sessionFile = filepath.Join(t.TempDir(), "session.jsonl")
	s.mgr = &Manager{st: noopAgentStore{}}
	s.stdin = deadPipe{}
	s.mu.Lock()
	s.transcriptBaseline = []TranscriptMessage{{Role: "user", Text: "baseline row"}}
	s.mu.Unlock()

	staged, err := s.stageAttachments(AttachmentAdmission{
		TurnID: "stream-turn", SubmissionID: "stream-sub",
		Attachments: []ResolvedAttachment{{ID: "stream-file", Name: "a.txt", MimeType: "text/plain", Size: 1, Data: []byte("a")}},
	})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(staged, nil))
	s.noteAttachmentPromptAccepted(staged)
	s.handleAttachmentSignal("bound " + staged.ref)
	s.handleLine([]byte(`{"type":"agent_start"}`))

	running := s.StreamSnapshot("stream-turn")
	assert.Equal(t, "running", running.TurnOutcome)
	assert.Equal(t, "stream-turn", running.RunningTurnID)
	assert.True(t, running.State.Running)
	assert.Equal(t, []AttachmentSummary{{ID: "stream-file", Name: "a.txt", MimeType: "text/plain", Size: 1}}, running.ActiveAttachments.Attachments)
	require.Len(t, running.State.Transcript.Messages, 1)
	assert.Equal(t, "baseline row", running.State.Transcript.Messages[0].Text)

	s.handleLine([]byte(`{"type":"tool_execution_end","toolName":"write_artifact","toolCallId":"save-1","isError":false,"result":{"details":{"exhibit":"artifact_saved","action":"updated","title":"Saved"}}}`))
	saveSequence := s.AttachmentState().Sequence
	s.handleLine([]byte(`{"type":"agent_settled"}`))

	settled := s.StreamSnapshot("stream-turn")
	assert.Equal(t, "done", settled.TurnOutcome)
	assert.Empty(t, settled.RunningTurnID)
	assert.False(t, settled.State.Running)
	assert.GreaterOrEqual(t, settled.State.Sequence, saveSequence, "the ticket cursor covers the turn's save")
	require.Len(t, settled.State.Transcript.Messages, 1)
	assert.Equal(t, "baseline row", settled.State.Transcript.Messages[0].Text)
}
