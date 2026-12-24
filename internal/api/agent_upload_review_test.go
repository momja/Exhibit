package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/agentscope"
	"github.com/momja/Exhibit/internal/blob"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentSubmissionReplayHeaderAndDefinitiveRefusalRetirement(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Retire", "body": "<html><body>x</body></html>"})
	_, session, writes := newScriptedAttachmentSession(t, r, id, false)
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID
	request := map[string]any{"message": "retry after refusal", "submission_id": "retire-1", "attachment_revision": 0}
	files := []agentUploadTestFile{{name: "retire.txt", contentType: "text/plain", data: []byte("retire me")}}

	// A definitive 4xx refusal releases its staging and must not poison the same
	// exact submission ID once the condition clears.
	r.cfg.ModifyAttachmentsEnabled = false
	w := doAgentUploadMultipart(t, r, path, request, files)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "attachments_disabled")
	assert.Empty(t, w.Header().Get("X-Exhibit-Submission-Replayed"))
	rows, err := r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	assert.Empty(t, rows)

	r.cfg.ModifyAttachmentsEnabled = true
	w = doAgentUploadMultipart(t, r, path, request, files)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Empty(t, w.Header().Get("X-Exhibit-Submission-Replayed"), "the original accepted response is not a replay")
	assert.Len(t, promptLines(t, writes), 1)
	rows, err = r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)

	// The now-accepted outcome replays with the indicator and no extra work.
	w = doAgentUploadMultipart(t, r, path, request, files)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Equal(t, "true", w.Header().Get("X-Exhibit-Submission-Replayed"))
	assert.Len(t, promptLines(t, writes), 1)
	rows, err = r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
}

func blockingAttachmentPi(t *testing.T, writes, gate string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "pi")
	body := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"type":"prompt"'*)
      printf '%s\n' "$line" >> '` + writes + `'
      id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
      while [ ! -f '` + gate + `' ]; do sleep 0.01; done
      printf '{"type":"response","id":"%s","success":true}\n' "$id"
      ;;
  esac
done
`
	require.NoError(t, os.WriteFile(script, []byte(body), 0700))
	return script
}

func TestAgentSubmissionDuplicateWaiterGetsReplayHeader(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Waiters", "body": "<html><body>x</body></html>"})
	writes := filepath.Join(t.TempDir(), "prompts")
	gate := filepath.Join(t.TempDir(), "gate")
	script := blockingAttachmentPi(t, writes, gate)
	creds := agentscope.NewRegistry()
	mgr, err := agent.New(agent.Config{PiBin: script, WorkRoot: t.TempDir(), Credentials: creds}, r.cfg.Store)
	require.NoError(t, err)
	session, err := mgr.Create(ctx, agent.CreateOpts{
		OwnerID: defaultOwnerID, ArtifactID: id, Provider: "anthropic", APIKey: "test",
	})
	require.NoError(t, err)
	r.cfg.Agent = mgr
	r.cfg.AgentCredentials = creds
	t.Cleanup(func() { mgr.Close(defaultOwnerID, session.ID) })

	request := map[string]any{"message": "one logical send", "submission_id": "wait-1", "attachment_revision": 0}
	files := []agentUploadTestFile{{name: "wait.txt", contentType: "text/plain", data: []byte("wait")}}
	body, contentType := buildAgentUploadMultipart(t, request, files, true)
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID
	call := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		req.Header.Set("Authorization", authHeader())
		req.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- call() }()
	require.Eventually(t, func() bool {
		info, err := os.Stat(writes)
		return err == nil && info.Size() > 0
	}, 10*time.Second, 20*time.Millisecond, "first request reached Pi")

	second := make(chan *httptest.ResponseRecorder, 1)
	go func() { second <- call() }()
	select {
	case w := <-second:
		t.Fatalf("duplicate waiter completed before the original outcome: %d %s", w.Code, w.Body.String())
	case <-time.After(250 * time.Millisecond):
	}

	require.NoError(t, os.WriteFile(gate, []byte("go"), 0600))
	var firstAccepted, secondReplay replayedOutcomeBody
	select {
	case w := <-first:
		require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
		assert.Empty(t, w.Header().Get("X-Exhibit-Submission-Replayed"))
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &firstAccepted))
		assert.True(t, firstAccepted.Accepted)
		assert.NotEmpty(t, firstAccepted.TurnID)
	case <-time.After(10 * time.Second):
		t.Fatal("original request did not finish")
	}
	select {
	case w := <-second:
		require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
		assert.Equal(t, "true", w.Header().Get("X-Exhibit-Submission-Replayed"), "duplicate waiter replays the accepted outcome")
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &secondReplay))
		assert.True(t, secondReplay.Accepted)
		assert.Equal(t, firstAccepted.TurnID, secondReplay.TurnID, "the waiter reconciles the exact delivered turn")
		assert.Contains(t, []string{"running", "done", "failed", "stopped", "unknown"}, secondReplay.TurnOutcome)
		assert.NotEqual(t, "done", secondReplay.TurnOutcome, "no settle proof, so the waiter never claims completion")
	case <-time.After(10 * time.Second):
		t.Fatal("duplicate waiter did not finish")
	}
	assert.Len(t, promptLines(t, writes), 1)
	rows, err := r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
}

func TestAgentAttachmentReservationBlocksConcurrentRemoval(t *testing.T) {
	ro, blobDir := newTestRouterWithBlobDir(t)
	ctx := context.Background()
	id := createArtifact(t, ro, map[string]any{"title": "Reserve", "body": "<html><body>x</body></html>"})
	staged := stageTestUpload(t, ro, id, "s1", "reused.txt", "text/plain", []byte("reused bytes"))
	// Save the upload so removal would tombstone it rather than discard it.
	require.NoError(t, ro.cfg.Store.SaveTranscript(ctx, defaultOwnerID, store.Transcript{
		ArtifactID: id, SessionID: "s1", Title: "saved", SessionFile: agentUploadTranscriptFile(t, "turn-1", false, staged.Summary()),
	}))
	att, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, "s1", staged.ID)
	require.NoError(t, err)
	require.NotNil(t, att)
	blobPath := filepath.Join(blobDir, att.BlobID)
	require.FileExists(t, blobPath)

	input := resolveAgentAttachmentsInput{
		Locale: "en-US", OwnerID: defaultOwnerID, ArtifactID: id, SessionID: "s1",
		Selection: agentAttachmentSelection{IDs: []string{staged.ID}, Specified: true},
	}
	type resolved struct {
		files   []resolvedAgentAttachment
		release func()
		err     error
	}
	// Two simultaneous sends independently resolve and reserve the same file.
	results := make(chan resolved, 2)
	for i := 0; i < 2; i++ {
		go func() {
			files, release, err := ro.resolveAndReserveAgentAttachmentFiles(ctx, input)
			results <- resolved{files: files, release: release, err: err}
		}()
	}
	var releases []func()
	for i := 0; i < 2; i++ {
		got := <-results
		require.NoError(t, got.err)
		require.Len(t, got.files, 1)
		assert.Equal(t, []byte("reused bytes"), got.files[0].Data)
		releases = append(releases, got.release)
	}

	path := "/api/artifacts/" + id + "/transcripts/s1/attachments/" + staged.ID
	w := doJSON(t, ro, http.MethodDelete, path, nil)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "attachment_in_use")
	require.FileExists(t, blobPath, "reserved bytes survive a concurrent removal")

	releases[0]()
	w = doJSON(t, ro, http.MethodDelete, path, nil)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "attachment_in_use")
	require.FileExists(t, blobPath, "the second concurrent send still holds its reservation")

	releases[1]()
	w = doJSON(t, ro, http.MethodDelete, path, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.NoFileExists(t, blobPath)
}

func TestAgentPromptAttachmentGuardRefusalReturns422AndReleasesStaging(t *testing.T) {
	h := newPiHarnessWith(t, false, mockGuardrail)
	r := h.router
	r.cfg.ModifyAttachmentsEnabled = true
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Guard files", "body": "<html><body>x</body></html>"})

	w := doJSON(t, r, http.MethodPost, "/api/agent/sessions", map[string]any{"artifact_id": id})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var created struct {
		ID       string `json:"id"`
		StreamID string `json:"stream_id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	require.NotEmpty(t, created.ID)
	require.NotEmpty(t, created.StreamID)
	t.Cleanup(func() { r.cfg.Agent.Close(defaultOwnerID, created.ID) })

	request := map[string]any{
		"message": "mock-policy-violation use this attached file", "submission_id": "guard-1", "attachment_revision": 0,
	}
	files := []agentUploadTestFile{{name: "guard.txt", contentType: "text/plain", data: []byte("GUARD_PRIVATE_FILE_MARKER")}}
	path := "/api/agent/sessions/" + created.ID + "/prompt?idle_only=1&stream_id=" + created.StreamID
	w = doAgentUploadMultipart(t, r, path, request, files)
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"code":"attachment_guard_refused"`)
	var refusal struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &refusal))
	assert.Equal(t, "attachment_guard_refused", refusal.Code)
	assert.NotEmpty(t, refusal.Error)
	assert.NotContains(t, refusal.Error, "GUARD_PRIVATE_FILE_MARKER")
	assert.NotContains(t, w.Body.String(), "GUARD_PRIVATE_FILE_MARKER")
	assert.Empty(t, w.Header().Get("X-Exhibit-Submission-Replayed"))

	rows, err := r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, created.ID)
	require.NoError(t, err)
	assert.Empty(t, rows, "a guard refusal releases staged attachment rows")
	assert.Zero(t, agentTurns(h), "a guard refusal never dispatches to the agent model")

}

// A transient staging-store failure happens before any bytes can reach Pi, so
// its server error is retired instead of poisoning an exact retry.
func TestAgentSubmissionTransientStagingFailureRetiresForRetry(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Transient", "body": "<html><body>x</body></html>"})
	_, session, writes := newScriptedAttachmentSession(t, r, id, false)
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID
	request := map[string]any{"message": "try once", "submission_id": "transient-1", "attachment_revision": 0}
	files := []agentUploadTestFile{{name: "retry.txt", contentType: "text/plain", data: []byte("retry")}}

	realStore := r.cfg.Store
	transient := &transientStageAttachmentsStore{Store: realStore, failNext: true}
	r.cfg.Store = transient
	w := doAgentUploadMultipart(t, r, path, request, files)
	r.cfg.Store = realStore
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
	assert.Empty(t, w.Header().Get("X-Exhibit-Submission-Replayed"))
	assert.Empty(t, promptLines(t, writes), "the failed staging attempt never reaches Pi")
	assert.Len(t, transient.failed, 1)
	rows, err := realStore.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	assert.Empty(t, rows)

	// The exact same submission retries as a fresh delivery and gets its own
	// accepted turn identity.
	w = doAgentUploadMultipart(t, r, path, request, files)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Empty(t, w.Header().Get("X-Exhibit-Submission-Replayed"))
	var accepted struct {
		Accepted bool   `json:"accepted"`
		TurnID   string `json:"turn_id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &accepted))
	assert.True(t, accepted.Accepted)
	assert.NotEmpty(t, accepted.TurnID)
	require.Len(t, promptLines(t, writes), 1)
	rows, err = realStore.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)

	// A replay of that accepted outcome carries the same turn identity plus a
	// fresh exact-turn outcome from the runtime.
	w = doAgentUploadMultipart(t, r, path, request, files)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Equal(t, "true", w.Header().Get("X-Exhibit-Submission-Replayed"))
	var replayed struct {
		Accepted    bool   `json:"accepted"`
		TurnID      string `json:"turn_id"`
		TurnOutcome string `json:"turn_outcome"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &replayed))
	assert.True(t, replayed.Accepted)
	assert.Equal(t, accepted.TurnID, replayed.TurnID)
	assert.Contains(t, []string{"running", "done", "failed", "stopped", "unknown"}, replayed.TurnOutcome)
	require.Len(t, promptLines(t, writes), 1)
}

type transientStageAttachmentsStore struct {
	Store
	mu       sync.Mutex
	failNext bool
	failed   []string
}

func (s *transientStageAttachmentsStore) StageAttachments(ctx context.Context, ownerID int64, artifactID, sessionID string, rows []store.NewAttachment, expiresAt time.Time) error {
	s.mu.Lock()
	if s.failNext {
		s.failNext = false
		s.failed = append(s.failed, sessionID)
		s.mu.Unlock()
		return errors.New("transient staging store failure")
	}
	s.mu.Unlock()
	return s.Store.StageAttachments(ctx, ownerID, artifactID, sessionID, rows, expiresAt)
}

// Removing an inactive file from a live conversation still emits the runtime
// tombstone event so retained replay and other tabs cannot show it available.
func TestAgentAttachmentRemovalEmitsRuntimeTombstoneEvent(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Tombstone event", "body": "<html><body>x</body></html>"})
	_, session, _ := newScriptedAttachmentSession(t, r, id, false)
	staged := stageTestUpload(t, r, id, session.ID, "inactive.txt", "text/plain", []byte("inactive"))
	events, unsubscribe, _ := session.Subscribe()
	defer unsubscribe()

	w := doJSON(t, r, http.MethodDelete, "/api/artifacts/"+id+"/transcripts/"+session.ID+"/attachments/"+staged.ID, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	seen := awaitEvent(t, events, func(line string) bool {
		return strings.Contains(line, `"type":"exhibit_attachment_removed"`) &&
			strings.Contains(line, `"attachment_id":"`+staged.ID+`"`)
	}, "the runtime attachment removal event")
	assert.NotEmpty(t, seen)

	att, err := r.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, session.ID, staged.ID)
	require.NoError(t, err)
	assert.Nil(t, att)
}

// A prompt stopped while Pi is still screening it has no accepted turn. The
// API answers the distinct stopped outcome, releases this request's staged
// rows and does not replay/claim a turn.
func TestAgentPromptStopDuringScreeningReturns409AndReleasesStaging(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Stopped screen", "body": "<html><body>x</body></html>"})
	writes := filepath.Join(t.TempDir(), "prompts")
	entered := filepath.Join(t.TempDir(), "entered")
	script := filepath.Join(t.TempDir(), "pi")
	body := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"type":"prompt"'*)
      printf '%s\n' "$line" >> '` + writes + `'
      : > '` + entered + `'
      ;;
    *'"type":"abort"'*)
      id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
      printf '{"type":"response","id":"%s","success":true}\n' "$id"
      ;;
  esac
done
`
	require.NoError(t, os.WriteFile(script, []byte(body), 0700))
	creds := agentscope.NewRegistry()
	mgr, err := agent.New(agent.Config{PiBin: script, WorkRoot: t.TempDir(), Credentials: creds}, r.cfg.Store)
	require.NoError(t, err)
	session, err := mgr.Create(ctx, agent.CreateOpts{
		OwnerID: defaultOwnerID, ArtifactID: id, Provider: "anthropic", APIKey: "test",
	})
	require.NoError(t, err)
	r.cfg.Agent = mgr
	r.cfg.AgentCredentials = creds
	t.Cleanup(func() { mgr.Close(defaultOwnerID, session.ID) })

	request := map[string]any{"message": "STOP_SCREEN_MARKER", "submission_id": "stop-1", "attachment_revision": 0}
	files := []agentUploadTestFile{{name: "stopped.txt", contentType: "text/plain", data: []byte("STOP_SCREEN_MARKER")}}
	formBody, contentType := buildAgentUploadMultipart(t, request, files, true)
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID
	promptDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(formBody))
		req.Header.Set("Authorization", authHeader())
		req.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		promptDone <- w
	}()
	require.Eventually(t, func() bool {
		_, err := os.Stat(entered)
		return err == nil
	}, 10*time.Second, 20*time.Millisecond, "the prompt reached Pi's screening hook")

	abort := doJSON(t, r, http.MethodPost, "/api/agent/sessions/"+session.ID+"/abort", nil)
	require.Equal(t, http.StatusNoContent, abort.Code, abort.Body.String())

	var w *httptest.ResponseRecorder
	select {
	case w = <-promptDone:
	case <-time.After(10 * time.Second):
		t.Fatal("stopped screening prompt did not return without settlement")
	}
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	var stopped struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &stopped))
	assert.Equal(t, "attachment_stopped", stopped.Code)
	assert.NotEmpty(t, stopped.Error)
	assert.NotContains(t, stopped.Error, "STOP_SCREEN_MARKER")
	assert.Empty(t, w.Header().Get("X-Exhibit-Submission-Replayed"))
	rows, err := r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	assert.Empty(t, rows, "the stopped request releases its staged rows")
	require.Len(t, promptLines(t, writes), 1)
}

func outcomeAttachmentPi(t *testing.T, writes string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "pi")
	body := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"type":"prompt"'*)
      printf '%s\n' "$line" >> '` + writes + `'
      ref=""
      if [ -f "$EXHIBIT_ATTACHMENTS_FILE" ]; then
        ref=$(sed -n 's/.*"ref":"\([^"]*\)".*/\1/p' "$EXHIBIT_ATTACHMENTS_FILE" 2>/dev/null | head -n 1)
      fi
      if [ -n "$ref" ]; then
        printf '{"type":"extension_ui_request","method":"notify","message":"exhibit_attachments:bound %s"}\n' "$ref"
      fi
      id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
      printf '{"type":"response","id":"%s","success":true}\n' "$id"
      case "$line" in
        *FAIL_AFTER_ACCEPT*)
          if [ -n "$ref" ]; then
            printf '{"type":"extension_ui_request","method":"notify","message":"exhibit_attachments:failed %s projection"}\n' "$ref"
          fi
          printf '{"type":"agent_start"}\n'
          printf '{"type":"agent_settled"}\n'
          ;;
        *SECOND_TURN_RUNNING*)
          printf '{"type":"agent_start"}\n'
          ;;
        *)
          printf '{"type":"agent_start"}\n'
          printf '{"type":"agent_settled"}\n'
          ;;
      esac
      ;;
  esac
done
`
	require.NoError(t, os.WriteFile(script, []byte(body), 0700))
	return script
}

func newOutcomeAttachmentSession(t *testing.T, r *Router, artifactID string) (*agent.Manager, *agent.Session, string) {
	t.Helper()
	writes := filepath.Join(t.TempDir(), "prompts")
	script := outcomeAttachmentPi(t, writes)
	creds := agentscope.NewRegistry()
	mgr, err := agent.New(agent.Config{PiBin: script, WorkRoot: t.TempDir(), Credentials: creds}, r.cfg.Store)
	require.NoError(t, err)
	session, err := mgr.Create(context.Background(), agent.CreateOpts{
		OwnerID: defaultOwnerID, ArtifactID: artifactID, Provider: "anthropic", APIKey: "test",
	})
	require.NoError(t, err)
	r.cfg.Agent = mgr
	r.cfg.AgentCredentials = creds
	t.Cleanup(func() { mgr.Close(defaultOwnerID, session.ID) })
	return mgr, session, writes
}

type replayedOutcomeBody struct {
	Accepted    bool   `json:"accepted"`
	TurnID      string `json:"turn_id"`
	TurnOutcome string `json:"turn_outcome"`
}

func pollReplayedSubmissionOutcome(t *testing.T, r *Router, path string, request map[string]any, files []agentUploadTestFile) replayedOutcomeBody {
	t.Helper()
	var got replayedOutcomeBody
	require.Eventually(t, func() bool {
		w := doAgentUploadMultipart(t, r, path, request, files)
		if w.Code != http.StatusAccepted || w.Header().Get("X-Exhibit-Submission-Replayed") != "true" {
			return false
		}
		var body replayedOutcomeBody
		if json.Unmarshal(w.Body.Bytes(), &body) != nil {
			return false
		}
		got = body
		return body.TurnID != "" && body.TurnOutcome != "unknown" && body.TurnOutcome != "running"
	}, 10*time.Second, 20*time.Millisecond, "the exact turn to reach a terminal outcome")
	return got
}

// A lost accepted response retried after the turn failed must report that
// exact turn's failure, never successful completion.
func TestAgentSubmissionReplayReportsFailedExactTurn(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Failed turn", "body": "<html><body>x</body></html>"})
	_, session, writes := newOutcomeAttachmentSession(t, r, id)
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID
	request := map[string]any{"message": "FAIL_AFTER_ACCEPT this file", "submission_id": "failed-1", "attachment_revision": 0}
	files := []agentUploadTestFile{{name: "failed.txt", contentType: "text/plain", data: []byte("failed")}}

	w := doAgentUploadMultipart(t, r, path, request, files)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Empty(t, w.Header().Get("X-Exhibit-Submission-Replayed"))
	var accepted replayedOutcomeBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &accepted))
	require.NotEmpty(t, accepted.TurnID)

	replayed := pollReplayedSubmissionOutcome(t, r, path, request, files)
	assert.True(t, replayed.Accepted)
	assert.Equal(t, accepted.TurnID, replayed.TurnID)
	assert.Equal(t, "failed", replayed.TurnOutcome)
	assert.NotEqual(t, "done", replayed.TurnOutcome)
	require.Len(t, promptLines(t, writes), 1)
	rows, err := r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 1, "the accepted user row keeps its file")
}

// A later running turn must not be attributed to an earlier lost submission:
// replay reports only the earlier exact turn and its terminal outcome.
func TestAgentSubmissionReplayKeepsEarlierTurnAcrossSupersedingTurn(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, r, map[string]any{"title": "Superseded turn", "body": "<html><body>x</body></html>"})
	_, session, writes := newOutcomeAttachmentSession(t, r, id)
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID

	firstRequest := map[string]any{"message": "FIRST_TURN_DONE this file", "submission_id": "first-1", "attachment_revision": 0}
	firstFiles := []agentUploadTestFile{{name: "first.txt", contentType: "text/plain", data: []byte("first")}}
	w := doAgentUploadMultipart(t, r, path, firstRequest, firstFiles)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	var firstAccepted replayedOutcomeBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &firstAccepted))
	require.NotEmpty(t, firstAccepted.TurnID)
	firstReplay := pollReplayedSubmissionOutcome(t, r, path, firstRequest, firstFiles)
	assert.Equal(t, firstAccepted.TurnID, firstReplay.TurnID)
	assert.Equal(t, "done", firstReplay.TurnOutcome)

	secondRequest := map[string]any{
		"message": "SECOND_TURN_RUNNING this file", "submission_id": "second-1",
		"attachment_revision": 1, "attachment_ids": []string{},
	}
	secondFiles := []agentUploadTestFile{{name: "second.txt", contentType: "text/plain", data: []byte("second")}}
	w = doAgentUploadMultipart(t, r, path, secondRequest, secondFiles)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	var secondAccepted replayedOutcomeBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &secondAccepted))
	require.NotEmpty(t, secondAccepted.TurnID)
	assert.NotEqual(t, firstAccepted.TurnID, secondAccepted.TurnID)

	// The second turn stays running; replay of the first must still report the
	// first's exact done outcome, not the session's current running turn.
	w = doAgentUploadMultipart(t, r, path, secondRequest, secondFiles)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Equal(t, "true", w.Header().Get("X-Exhibit-Submission-Replayed"))
	var secondReplay replayedOutcomeBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &secondReplay))
	assert.Equal(t, secondAccepted.TurnID, secondReplay.TurnID)
	assert.Equal(t, "running", secondReplay.TurnOutcome)

	w = doAgentUploadMultipart(t, r, path, firstRequest, firstFiles)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Equal(t, "true", w.Header().Get("X-Exhibit-Submission-Replayed"))
	var firstAgain replayedOutcomeBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &firstAgain))
	assert.Equal(t, firstAccepted.TurnID, firstAgain.TurnID)
	assert.Equal(t, "done", firstAgain.TurnOutcome)
	require.Len(t, promptLines(t, writes), 2)
}

type failingDeleteBlob struct{ blob.Store }

func (b failingDeleteBlob) Delete(context.Context, string) error {
	return errors.New("blob delete failed")
}

// A committed removal still publishes its tombstones even when draining the
// released blob queue fails afterwards.
func TestAgentAttachmentRemovalEmitsEventDespiteDrainFailure(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Drain failure", "body": "<html><body>x</body></html>"})
	_, session, _ := newScriptedAttachmentSession(t, r, id, false)
	staged := stageTestUpload(t, r, id, session.ID, "drain.txt", "text/plain", []byte("drain"))
	events, unsubscribe, _ := session.Subscribe()
	defer unsubscribe()

	realBlob := r.cfg.Blob
	r.cfg.Blob = failingDeleteBlob{Store: realBlob}
	w := doJSON(t, r, http.MethodDelete, "/api/artifacts/"+id+"/transcripts/"+session.ID+"/attachments/"+staged.ID, nil)
	r.cfg.Blob = realBlob
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
	awaitEvent(t, events, func(line string) bool {
		return strings.Contains(line, `"type":"exhibit_attachment_removed"`) &&
			strings.Contains(line, `"attachment_id":"`+staged.ID+`"`)
	}, "the runtime removal event despite the blob drain failure")
	gone, err := r.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, session.ID, staged.ID)
	require.NoError(t, err)
	assert.Nil(t, gone, "the staged row removal itself committed")
}
