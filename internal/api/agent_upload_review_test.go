package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/agentscope"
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
	select {
	case w := <-first:
		require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
		assert.Empty(t, w.Header().Get("X-Exhibit-Submission-Replayed"))
	case <-time.After(10 * time.Second):
		t.Fatal("original request did not finish")
	}
	select {
	case w := <-second:
		require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
		assert.Equal(t, "true", w.Header().Get("X-Exhibit-Submission-Replayed"), "duplicate waiter replays the accepted outcome")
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
