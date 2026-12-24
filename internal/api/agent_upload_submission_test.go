package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func TestAgentPromptSubmissionHeaderMustMatchBody(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Header", "body": "<html><body>x</body></html>"})
	_, session, writes := newScriptedAttachmentSession(t, r, id, false)
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID
	request := map[string]any{"message": "header check", "submission_id": "header-1", "attachment_revision": 0}
	files := []agentUploadTestFile{{name: "header.txt", contentType: "text/plain", data: []byte("header")}}
	body, contentType := buildAgentUploadMultipart(t, request, files, true)

	mismatchReq := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	mismatchReq.Header.Set("Authorization", authHeader())
	mismatchReq.Header.Set("Content-Type", contentType)
	mismatchReq.Header.Set(agentSubmissionIDHeader, "different-submission")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, mismatchReq)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Empty(t, promptLines(t, writes), "a mismatched submission header reaches no runtime prompt")
	rows, err := r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	assert.Empty(t, rows, "a mismatched submission header stages no files")

	matchingReq := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	matchingReq.Header.Set("Authorization", authHeader())
	matchingReq.Header.Set("Content-Type", contentType)
	matchingReq.Header.Set(agentSubmissionIDHeader, "header-1")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, matchingReq)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	require.Len(t, promptLines(t, writes), 1)

	// A legacy multipart caller that omits the header still works because the
	// request body carries the same submission_id.
	legacy := map[string]any{"message": "legacy header", "submission_id": "header-2", "attachment_revision": 1}
	w = doAgentUploadMultipart(t, r, path, legacy, nil)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	require.Len(t, promptLines(t, writes), 2)
}

type blockingUploadBody struct {
	data    []byte
	started chan struct{}
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	pos     int
}

func newBlockingUploadBody(data []byte) *blockingUploadBody {
	return &blockingUploadBody{data: data, started: make(chan struct{}), release: make(chan struct{})}
}

func (b *blockingUploadBody) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.started) })
	<-b.release
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pos >= len(b.data) {
		return 0, io.EOF
	}
	n := copy(p, b.data[b.pos:])
	b.pos += n
	return n, nil
}

func (b *blockingUploadBody) Close() error { return nil }

func TestAgentPromptAbortWhileMultipartBodyPausedCannotDispatch(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Paused body", "body": "<html><body>x</body></html>"})
	_, session, writes := newScriptedAttachmentSession(t, r, id, false)
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID
	request := map[string]any{"message": "paused upload", "submission_id": "paused-1", "attachment_revision": 0}
	files := []agentUploadTestFile{{name: "paused.txt", contentType: "text/plain", data: []byte("paused")}}
	body, contentType := buildAgentUploadMultipart(t, request, files, true)
	blocking := newBlockingUploadBody(body)

	promptDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, path, blocking)
		req.ContentLength = int64(len(body))
		req.Header.Set("Authorization", authHeader())
		req.Header.Set("Content-Type", contentType)
		req.Header.Set(agentSubmissionIDHeader, "paused-1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		promptDone <- w
	}()
	select {
	case <-blocking.started:
	case <-time.After(5 * time.Second):
		t.Fatal("multipart upload did not start reading its paused body")
	}

	// Stop arrives before the server has read a single multipart byte. It
	// cancels this submission by header + matching stream, not the session.
	abortReq := httptest.NewRequest(http.MethodPost, "/api/agent/sessions/"+session.ID+"/abort?stream_id="+session.StreamID, nil)
	abortReq.Header.Set("Authorization", authHeader())
	abortReq.Header.Set(agentSubmissionIDHeader, "paused-1")
	abortW := httptest.NewRecorder()
	r.ServeHTTP(abortW, abortReq)
	require.Equal(t, http.StatusNoContent, abortW.Code, abortW.Body.String())

	close(blocking.release)
	var w *httptest.ResponseRecorder
	select {
	case w = <-promptDone:
	case <-time.After(10 * time.Second):
		t.Fatal("paused prompt did not finish after its body resumed")
	}
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"code":"attachment_stopped"`)
	assert.Empty(t, promptLines(t, writes), "a stopped upload never reaches Pi")
	rows, err := r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	assert.Empty(t, rows, "a stopped upload releases its staged rows")
}

type blockingPutBlob struct {
	blob.Store
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingPutBlob) Put(ctx context.Context, id string, r io.Reader) error {
	b.once.Do(func() { close(b.entered) })
	select {
	case <-b.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return b.Store.Put(ctx, id, r)
}

func TestAgentPromptAbortDuringDelayedStorageCannotDispatch(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Stalled storage", "body": "<html><body>x</body></html>"})
	_, session, writes := newScriptedAttachmentSession(t, r, id, false)

	blocker := &blockingPutBlob{Store: r.cfg.Blob, entered: make(chan struct{}), release: make(chan struct{})}
	r.cfg.Blob = blocker
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID
	request := map[string]any{"message": "stalled storage", "submission_id": "storage-1", "attachment_revision": 0}
	files := []agentUploadTestFile{{name: "storage.txt", contentType: "text/plain", data: []byte("storage")}}
	body, contentType := buildAgentUploadMultipart(t, request, files, true)

	promptDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		req.Header.Set("Authorization", authHeader())
		req.Header.Set("Content-Type", contentType)
		req.Header.Set(agentSubmissionIDHeader, "storage-1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		promptDone <- w
	}()
	select {
	case <-blocker.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("upload did not reach delayed storage preparation")
	}

	abortReq := httptest.NewRequest(http.MethodPost, "/api/agent/sessions/"+session.ID+"/abort?stream_id="+session.StreamID, nil)
	abortReq.Header.Set("Authorization", authHeader())
	abortReq.Header.Set(agentSubmissionIDHeader, "storage-1")
	abortW := httptest.NewRecorder()
	r.ServeHTTP(abortW, abortReq)
	require.Equal(t, http.StatusNoContent, abortW.Code, abortW.Body.String())

	close(blocker.release)
	var w *httptest.ResponseRecorder
	select {
	case w = <-promptDone:
	case <-time.After(10 * time.Second):
		t.Fatal("delayed storage prompt did not finish after storage released")
	}
	r.cfg.Blob = blocker.Store
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"code":"attachment_stopped"`)
	assert.Empty(t, promptLines(t, writes), "storage delayed past Stop never reaches Pi")
	rows, err := r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	assert.Empty(t, rows, "the stopped request releases staged attachment rows")
}

func TestAgentTicketAndReplayIncludeExactTurnSnapshot(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, r, map[string]any{"title": "Snapshot", "body": "<html><body>x</body></html>"})
	_, session, writes := newOutcomeAttachmentSession(t, r, id)
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID
	firstRequest := map[string]any{"message": "FIRST_TURN_DONE this file", "submission_id": "snap-first", "attachment_revision": 0}
	firstFiles := []agentUploadTestFile{{name: "first.txt", contentType: "text/plain", data: []byte("first")}}
	w := doAgentUploadMultipart(t, r, path, firstRequest, firstFiles)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	var firstAccepted replayedOutcomeBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &firstAccepted))
	require.NotEmpty(t, firstAccepted.TurnID)
	firstReplay := pollReplayedSubmissionOutcome(t, r, path, firstRequest, firstFiles)
	assert.Equal(t, "done", firstReplay.TurnOutcome)

	secondRequest := map[string]any{
		"message": "SECOND_TURN_RUNNING this file", "submission_id": "snap-second",
		"attachment_revision": 1, "attachment_ids": []string{},
	}
	w = doAgentUploadMultipart(t, r, path, secondRequest, nil)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	var secondAccepted replayedOutcomeBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &secondAccepted))
	require.NotEmpty(t, secondAccepted.TurnID)

	ticketPath := "/api/agent/sessions/" + session.ID + "/ticket?stream_id=" + session.StreamID + "&turn_id=" + firstAccepted.TurnID
	w = doJSON(t, r, "POST", ticketPath, nil)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var ticket struct {
		TurnOutcome string `json:"turn_outcome"`
		RunningTurn string `json:"running_turn_id"`
		TurnID      string `json:"turn_id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ticket))
	assert.Equal(t, "done", ticket.TurnOutcome)
	assert.Equal(t, secondAccepted.TurnID, ticket.RunningTurn)
	assert.Empty(t, ticket.TurnID)

	ticketPath = "/api/agent/sessions/" + session.ID + "/ticket?stream_id=" + session.StreamID + "&turn_id=" + secondAccepted.TurnID
	w = doJSON(t, r, "POST", ticketPath, nil)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ticket))
	assert.Equal(t, "running", ticket.TurnOutcome)
	assert.Equal(t, secondAccepted.TurnID, ticket.RunningTurn)

	// The detailed replay carries both the exact requested outcome and the
	// current running turn identity in the same snapshot.
	w = doAgentUploadMultipart(t, r, path, firstRequest, firstFiles)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Equal(t, "true", w.Header().Get("X-Exhibit-Submission-Replayed"))
	var replay struct {
		Accepted    bool   `json:"accepted"`
		TurnID      string `json:"turn_id"`
		TurnOutcome string `json:"turn_outcome"`
		RunningTurn string `json:"running_turn_id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &replay))
	assert.True(t, replay.Accepted)
	assert.Equal(t, firstAccepted.TurnID, replay.TurnID)
	assert.Equal(t, "done", replay.TurnOutcome)
	assert.Equal(t, secondAccepted.TurnID, replay.RunningTurn)
	assert.Len(t, promptLines(t, writes), 2)
}

func TestAgentSubmissionExpiredReplayAfterPerSessionEvictionIsUnverifiable(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, r, map[string]any{"title": "Per-session eviction", "body": "<html><body>x</body></html>"})
	_, session, writes := newScriptedAttachmentSession(t, r, id, false)
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID
	send := func(name string) *httptest.ResponseRecorder {
		request := map[string]any{"message": "turn " + name, "submission_id": name, "attachment_revision": 0, "attachment_ids": []string{}}
		return doJSON(t, r, "POST", path, request)
	}
	w := send("first")
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	var first struct {
		Accepted bool   `json:"accepted"`
		TurnID   string `json:"turn_id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &first))
	require.NotEmpty(t, first.TurnID)
	for i := 0; i < maxAgentSubmissionsPerSession; i++ {
		w = send(fmt.Sprintf("filler-%d", i))
		require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	}
	require.Len(t, promptLines(t, writes), 1+maxAgentSubmissionsPerSession)

	w = send("first")
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Equal(t, "true", w.Header().Get("X-Exhibit-Submission-Replayed"))
	var expired struct {
		Accepted    bool   `json:"accepted"`
		TurnID      string `json:"turn_id"`
		TurnOutcome string `json:"turn_outcome"`
		RunningTurn string `json:"running_turn_id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &expired))
	assert.True(t, expired.Accepted)
	assert.Equal(t, first.TurnID, expired.TurnID)
	assert.Equal(t, "unknown", expired.TurnOutcome, "an expired detailed outcome is unverifiable")
	assert.Len(t, promptLines(t, writes), 1+maxAgentSubmissionsPerSession, "an expired accepted replay never dispatches again")

	// The retained compact identity still rejects conflicting reuse of the id.
	conflict := map[string]any{"message": "changed message", "submission_id": "first", "attachment_revision": 0, "attachment_ids": []string{}}
	w = doJSON(t, r, "POST", path, conflict)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "submission_conflict")
	assert.Len(t, promptLines(t, writes), 1+maxAgentSubmissionsPerSession)
}

func TestAgentSubmissionGlobalEvictionPreservesLiveAcceptedIdentity(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, r, map[string]any{"title": "Global eviction", "body": "<html><body>x</body></html>"})
	_, session, writes := newScriptedAttachmentSession(t, r, id, false)
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID
	request := map[string]any{"message": "live first", "submission_id": "live-first", "attachment_revision": 0, "attachment_ids": []string{}}
	w := doJSON(t, r, "POST", path, request)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	var first struct {
		Accepted bool   `json:"accepted"`
		TurnID   string `json:"turn_id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &first))
	require.NotEmpty(t, first.TurnID)
	require.Len(t, promptLines(t, writes), 1)

	scope := agentSubmissionScope{ownerID: defaultOwnerID, sessionID: session.ID, streamID: session.StreamID}
	for i := 0; i < maxAgentSubmissionSessions; i++ {
		other := agentSubmissionScope{
			ownerID: defaultOwnerID, sessionID: fmt.Sprintf("other-conversation-%d", i), streamID: "other-stream",
		}
		rec, role := r.agentSubmissions.acquire(other, "filler", [32]byte{byte(i), byte(i >> 8), 1})
		require.Equal(t, agentSubmissionOwner, role)
		r.agentSubmissions.complete(other, "filler", rec, bufferedAgentResponse{
			header: http.Header{"Content-Type": []string{"application/json"}}, status: http.StatusAccepted,
		}, "", true)
	}

	// The global cap evicted this live conversation's detailed outcome while
	// keeping its compact accepted identity.
	r.agentSubmissions.mu.Lock()
	_, detailedStill := r.agentSubmissions.sessions[scope]
	r.agentSubmissions.mu.Unlock()
	assert.False(t, detailedStill, "the global session cap evicted the detailed outcome")
	identity, ok := r.agentSubmissions.acceptedSubmission(scope, "live-first")
	require.True(t, ok, "the live stream's accepted identity survives detailed eviction")
	assert.Equal(t, first.TurnID, identity.turnID)

	w = doJSON(t, r, "POST", path, request)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Equal(t, "true", w.Header().Get("X-Exhibit-Submission-Replayed"))
	var expired struct {
		Accepted    bool   `json:"accepted"`
		TurnID      string `json:"turn_id"`
		TurnOutcome string `json:"turn_outcome"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &expired))
	assert.True(t, expired.Accepted)
	assert.Equal(t, first.TurnID, expired.TurnID)
	assert.Equal(t, "unknown", expired.TurnOutcome)
	assert.Len(t, promptLines(t, writes), 1, "global eviction cannot turn an exact accepted retry into a second paid turn")

	// Pruning the dead synthetic streams left the live stream's compact
	// identity intact and did not retain dead stream records.
	r.agentSubmissions.mu.Lock()
	assert.LessOrEqual(t, len(r.agentSubmissions.sessions), 1)
	assert.Len(t, r.agentSubmissions.accepted, 1)
	_, deadDetailed := r.agentSubmissions.sessions[agentSubmissionScope{
		ownerID: defaultOwnerID, sessionID: "other-conversation-0", streamID: "other-stream",
	}]
	assert.False(t, deadDetailed)
	r.agentSubmissions.mu.Unlock()
}

func TestAgentSubmissionEvictionPreservesIncompleteRecords(t *testing.T) {
	var submissions agentSubmissionStore
	scope := agentSubmissionScope{ownerID: 1, sessionID: "s", streamID: "stream"}
	inflight, role := submissions.acquire(scope, "inflight", [32]byte{0})
	require.Equal(t, agentSubmissionOwner, role)
	require.NotNil(t, inflight)
	for i := 0; i < maxAgentSubmissionsPerSession-1; i++ {
		id := fmt.Sprintf("done-%d", i)
		rec, role := submissions.acquire(scope, id, [32]byte{byte(i + 1)})
		require.Equal(t, agentSubmissionOwner, role)
		submissions.complete(scope, id, rec, bufferedAgentResponse{status: http.StatusAccepted}, "", true)
	}
	_, role = submissions.acquire(scope, "overflow", [32]byte{99})
	require.Equal(t, agentSubmissionOwner, role)
	submissions.mu.Lock()
	session := submissions.sessions[scope]
	require.NotNil(t, session)
	_, inflightStill := session.records["inflight"]
	inOrder := false
	for _, id := range session.order {
		if id == "inflight" {
			inOrder = true
			break
		}
	}
	_, oldestDoneStill := session.records["done-0"]
	recordCount := len(session.records)
	submissions.mu.Unlock()
	assert.True(t, inflightStill, "an in-flight record is never evicted as if it were a completed outcome")
	assert.True(t, inOrder, "an in-flight record stays in eviction ordering")
	assert.False(t, oldestDoneStill, "the oldest completed outcome is evicted instead")
	assert.Equal(t, maxAgentSubmissionsPerSession, recordCount)

	_, role = submissions.acquire(scope, "inflight", [32]byte{0})
	assert.Equal(t, agentSubmissionWait, role, "a duplicate waiter still joins the in-flight record")

	// A burst of concurrent in-flight sends is allowed to exceed the soft cap
	// without losing any in-flight record from ordering. Once they complete,
	// later activity trims the details back to the bound.
	burst := agentSubmissionScope{ownerID: 1, sessionID: "burst", streamID: "stream"}
	var firstBurst *agentSubmissionRecord
	for i := 0; i < maxAgentSubmissionsPerSession+3; i++ {
		id := fmt.Sprintf("burst-%d", i)
		rec, role := submissions.acquire(burst, id, [32]byte{byte(i)})
		require.Equal(t, agentSubmissionOwner, role)
		if firstBurst == nil {
			firstBurst = rec
		}
	}
	submissions.complete(burst, "burst-0", firstBurst, bufferedAgentResponse{status: http.StatusAccepted}, "", true)
	rec, role := submissions.acquire(burst, "burst-new", [32]byte{200})
	require.Equal(t, agentSubmissionOwner, role)
	submissions.complete(burst, "burst-new", rec, bufferedAgentResponse{status: http.StatusAccepted}, "", true)
	for i := 1; i < maxAgentSubmissionsPerSession+3; i++ {
		id := fmt.Sprintf("burst-%d", i)
		rec, _ := submissions.acquire(burst, id, [32]byte{byte(i)})
		if rec != nil {
			submissions.complete(burst, id, rec, bufferedAgentResponse{status: http.StatusAccepted}, "", true)
		}
	}
	_, _ = submissions.acquire(burst, "burst-trim", [32]byte{201})
	submissions.mu.Lock()
	burstSession := submissions.sessions[burst]
	require.NotNil(t, burstSession)
	assert.LessOrEqual(t, len(burstSession.records), maxAgentSubmissionsPerSession,
		"completed burst details trim back to the bounded capacity")
	submissions.mu.Unlock()
}

func TestAgentSubmissionStreamScopeAfterRestartAndDeadStreamCleanup(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Restart", "body": "<html><body>x</body></html>"})
	require.NoError(t, r.cfg.Store.SaveTranscript(ctx, defaultOwnerID, store.Transcript{
		ArtifactID: id, SessionID: "reused-conversation", Title: "seed",
		SessionFile: `{"type":"message","id":"seed","message":{"role":"user","content":"seed"}}` + "\n",
	}))
	writes := filepath.Join(t.TempDir(), "prompts")
	script := scriptedAttachmentPi(t, writes, false)
	creds := agentscope.NewRegistry()
	mgr, err := agent.New(agent.Config{PiBin: script, WorkRoot: t.TempDir(), Credentials: creds}, r.cfg.Store)
	require.NoError(t, err)
	r.cfg.Agent = mgr
	r.cfg.AgentCredentials = creds
	create := func() (*agent.Session, error) {
		return mgr.Create(ctx, agent.CreateOpts{
			OwnerID: defaultOwnerID, ArtifactID: id, Provider: "anthropic", APIKey: "test",
			ResumeSessionID: "reused-conversation",
		})
	}
	first, err := create()
	require.NoError(t, err)
	firstScope := agentSubmissionScope{ownerID: defaultOwnerID, sessionID: first.ID, streamID: first.StreamID}
	path := "/api/agent/sessions/" + first.ID + "/prompt?idle_only=1&stream_id=" + first.StreamID
	request := map[string]any{"message": "same submission id", "submission_id": "restart-1", "attachment_revision": 0, "attachment_ids": []string{}}
	w := doJSON(t, r, "POST", path, request)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	var firstAccepted struct {
		TurnID string `json:"turn_id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &firstAccepted))
	require.NotEmpty(t, firstAccepted.TurnID)
	_, ok := r.agentSubmissions.acceptedSubmission(firstScope, "restart-1")
	require.True(t, ok)

	mgr.Close(defaultOwnerID, first.ID)
	var second *agent.Session
	require.Eventually(t, func() bool {
		created, err := create()
		if err == nil {
			second = created
			return true
		}
		return false
	}, 5*time.Second, 20*time.Millisecond, "the closed process did not release its conversation")
	t.Cleanup(func() { mgr.Close(defaultOwnerID, second.ID) })
	require.NotEqual(t, first.StreamID, second.StreamID)
	secondPath := "/api/agent/sessions/" + second.ID + "/prompt?idle_only=1&stream_id=" + second.StreamID
	w = doJSON(t, r, "POST", secondPath, request)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Empty(t, w.Header().Get("X-Exhibit-Submission-Replayed"), "a resumed stream is a fresh idempotency scope")
	var secondAccepted struct {
		TurnID string `json:"turn_id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &secondAccepted))
	require.NotEmpty(t, secondAccepted.TurnID)
	assert.NotEqual(t, firstAccepted.TurnID, secondAccepted.TurnID)
	require.Len(t, promptLines(t, writes), 2)
	_, oldLive := r.agentSubmissions.acceptedSubmission(firstScope, "restart-1")
	assert.False(t, oldLive, "the replaced stream's accepted identity is dropped")

	// Closing the live stream's route immediately drops its idempotency state.
	secondScope := agentSubmissionScope{ownerID: defaultOwnerID, sessionID: second.ID, streamID: second.StreamID}
	_, ok = r.agentSubmissions.acceptedSubmission(secondScope, "restart-1")
	require.True(t, ok)
	w = doJSON(t, r, "DELETE", "/api/agent/sessions/"+second.ID+"?stream_id="+second.StreamID, nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	_, ok = r.agentSubmissions.acceptedSubmission(secondScope, "restart-1")
	assert.False(t, ok, "closing the stream forgets its accepted identities")
}

func scopedAbortTrackingPi(t *testing.T, writes, aborts string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "pi")
	body := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"type":"prompt"'*)
      printf '%s\n' "$line" >> '` + writes + `'
      if [ -f "$EXHIBIT_ATTACHMENTS_FILE" ]; then
        ref=$(sed -n 's/.*"ref":"\([^"]*\)".*/\1/p' "$EXHIBIT_ATTACHMENTS_FILE" 2>/dev/null | head -n 1)
        if [ -n "$ref" ]; then
          printf '{"type":"extension_ui_request","method":"notify","message":"exhibit_attachments:bound %s"}\n' "$ref"
        fi
      fi
      id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
      printf '{"type":"response","id":"%s","success":true}\n' "$id"
      printf '{"type":"agent_start"}\n'
      ;;
    *'"type":"abort"'*)
      printf '%s\n' "$line" >> '` + aborts + `'
      id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
      printf '{"type":"response","id":"%s","success":true}\n' "$id"
      ;;
  esac
done
`
	require.NoError(t, os.WriteFile(script, []byte(body), 0700))
	return script
}

func TestAgentScopedAbortNeverAbortsDifferentSubmission(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Scoped abort", "body": "<html><body>x</body></html>"})
	writes := filepath.Join(t.TempDir(), "prompts")
	aborts := filepath.Join(t.TempDir(), "aborts")
	script := scopedAbortTrackingPi(t, writes, aborts)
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

	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID
	request := map[string]any{"message": "keep running", "submission_id": "run-a", "attachment_revision": 0, "attachment_ids": []string{}}
	w := doJSON(t, r, "POST", path, request)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	require.Len(t, promptLines(t, writes), 1)

	abort := func(streamID, submissionID string) *httptest.ResponseRecorder {
		target := "/api/agent/sessions/" + session.ID + "/abort?stream_id=" + streamID
		req := httptest.NewRequest(http.MethodPost, target, nil)
		req.Header.Set("Authorization", authHeader())
		req.Header.Set(agentSubmissionIDHeader, submissionID)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// A Stop naming another submission is a mismatch: it tombstones that id
	// but must never session-wide abort the running turn.
	w = abort(session.StreamID, "run-b")
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "submission_mismatch")
	assert.Empty(t, promptLines(t, aborts), "a mismatched submission never reaches Pi as an abort")

	// A Stop aimed at a different process stream is refused for the same
	// reason and also never reaches Pi.
	w = abort("other-process", "run-a")
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Empty(t, promptLines(t, aborts))

	// The exact owning submission still stops its own turn with the scoped abort.
	w = abort(session.StreamID, "run-a")
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	var abortsSent []string
	require.Eventually(t, func() bool {
		abortsSent = promptLines(t, aborts)
		return len(abortsSent) == 1
	}, 5*time.Second, 10*time.Millisecond, "the owning submission's scoped abort reached Pi")
	assert.Contains(t, abortsSent[0], `"type":"abort"`)
}

func TestAgentSubmissionUncertainEvictionReconcilesExactTurnProof(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, r, map[string]any{"title": "Uncertain proof", "body": "<html><body>x</body></html>"})
	_, session, writes := newOutcomeAttachmentSession(t, r, id)
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID

	seedRequest := map[string]any{"message": "seed proof turn", "submission_id": "proof-seed", "attachment_revision": 0, "attachment_ids": []string{}}
	w := doJSON(t, r, "POST", path, seedRequest)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	var seed struct {
		TurnID string `json:"turn_id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &seed))
	require.NotEmpty(t, seed.TurnID)
	require.Eventually(t, func() bool {
		outcome, _ := session.AttachmentTurnSnapshot(seed.TurnID)
		return outcome == "done"
	}, 5*time.Second, 10*time.Millisecond, "the seed turn did not settle")

	upload := &agentPromptUpload{
		SubmissionID: "uncertain-proof",
		Request:      agentPromptRequest{Message: "uncertain send"},
	}
	dispatches := 0
	deliver := func(out http.ResponseWriter) agentPromptDelivery {
		dispatches++
		if dispatches > 1 {
			writeJSON(out, http.StatusAccepted, map[string]any{"accepted": true, "turn_id": "duplicate-turn"})
			return agentPromptDelivery{turnID: "duplicate-turn", deliveryCouldHaveOccurred: true}
		}
		writeJSON(out, http.StatusBadGateway, map[string]string{"error": "timed out waiting for pi response"})
		return agentPromptDelivery{turnID: seed.TurnID, deliveryCouldHaveOccurred: true}
	}
	serve := func(body *agentPromptUpload) *httptest.ResponseRecorder {
		req := withOwnerResolved(r, httptest.NewRequest(http.MethodPost, path, nil))
		rec := httptest.NewRecorder()
		r.serveIdempotentAgentPrompt(rec, req, session, body, deliver)
		return rec
	}

	w = serve(upload)
	require.Equal(t, http.StatusBadGateway, w.Code, w.Body.String())
	require.Equal(t, 1, dispatches)

	scope := agentSubmissionScope{ownerID: defaultOwnerID, sessionID: session.ID, streamID: session.StreamID}
	identity, ok := r.agentSubmissions.acceptedSubmission(scope, upload.SubmissionID)
	require.True(t, ok, "a retained uncertain 5xx keeps its compact identity")
	assert.True(t, identity.uncertain)
	assert.Equal(t, seed.TurnID, identity.turnID)

	// Evict the detailed record through the per-stream cache bound while the
	// live stream keeps the compact uncertain identity.
	for i := 0; i < maxAgentSubmissionsPerSession; i++ {
		fillerID := fmt.Sprintf("evict-%d", i)
		rec, role := r.agentSubmissions.acquire(scope, fillerID, [32]byte{byte(i), 1, 2})
		require.Equal(t, agentSubmissionOwner, role)
		r.agentSubmissions.complete(scope, fillerID, rec, bufferedAgentResponse{status: http.StatusAccepted}, "", true)
	}
	r.agentSubmissions.mu.Lock()
	var detailedStill bool
	if stored := r.agentSubmissions.sessions[scope]; stored != nil {
		_, detailedStill = stored.records[upload.SubmissionID]
	}
	r.agentSubmissions.mu.Unlock()
	assert.False(t, detailedStill, "per-stream eviction removed the detailed uncertain outcome")
	identity, ok = r.agentSubmissions.acceptedSubmission(scope, upload.SubmissionID)
	require.True(t, ok, "the compact uncertain identity survives detailed eviction")
	assert.True(t, identity.uncertain)

	w = serve(upload)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Equal(t, "true", w.Header().Get("X-Exhibit-Submission-Replayed"))
	var replayed struct {
		Accepted    bool   `json:"accepted"`
		TurnID      string `json:"turn_id"`
		TurnOutcome string `json:"turn_outcome"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &replayed))
	assert.True(t, replayed.Accepted, "exact runtime turn proof reconciles the uncertain expired send")
	assert.Equal(t, seed.TurnID, replayed.TurnID)
	assert.Equal(t, "done", replayed.TurnOutcome)
	assert.Equal(t, 1, dispatches, "an expired uncertain exact retry never dispatches again")
	assert.Len(t, promptLines(t, writes), 1)

	conflict := &agentPromptUpload{
		SubmissionID: upload.SubmissionID,
		Request:      agentPromptRequest{Message: "changed request"},
	}
	w = serve(conflict)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "submission_conflict")
	assert.Equal(t, 1, dispatches, "a conflicting expired uncertain retry never dispatches")

	w = doJSON(t, r, "DELETE", "/api/agent/sessions/"+session.ID+"?stream_id="+session.StreamID, nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	_, ok = r.agentSubmissions.acceptedSubmission(scope, upload.SubmissionID)
	assert.False(t, ok, "closing the stream removes its uncertain compact identity")
}

func TestAgentSubmissionUncertainGlobalEvictionWithoutProofReturnsSafeUnknown(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, r, map[string]any{"title": "Uncertain unknown", "body": "<html><body>x</body></html>"})
	_, session, _ := newScriptedAttachmentSession(t, r, id, false)
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID

	upload := &agentPromptUpload{
		SubmissionID: "uncertain-unknown",
		Request:      agentPromptRequest{Message: "uncertain unknown send"},
	}
	dispatches := 0
	deliver := func(out http.ResponseWriter) agentPromptDelivery {
		dispatches++
		if dispatches > 1 {
			writeJSON(out, http.StatusAccepted, map[string]any{"accepted": true, "turn_id": "duplicate-turn"})
			return agentPromptDelivery{turnID: "duplicate-turn", deliveryCouldHaveOccurred: true}
		}
		writeJSON(out, http.StatusBadGateway, map[string]string{"error": "timed out waiting for pi response"})
		return agentPromptDelivery{turnID: "turn-unproven", deliveryCouldHaveOccurred: true}
	}
	serve := func(body *agentPromptUpload) *httptest.ResponseRecorder {
		req := withOwnerResolved(r, httptest.NewRequest(http.MethodPost, path, nil))
		rec := httptest.NewRecorder()
		r.serveIdempotentAgentPrompt(rec, req, session, body, deliver)
		return rec
	}

	w := serve(upload)
	require.Equal(t, http.StatusBadGateway, w.Code, w.Body.String())
	require.Equal(t, 1, dispatches)
	scope := agentSubmissionScope{ownerID: defaultOwnerID, sessionID: session.ID, streamID: session.StreamID}
	identity, ok := r.agentSubmissions.acceptedSubmission(scope, upload.SubmissionID)
	require.True(t, ok)
	assert.True(t, identity.uncertain)
	assert.Equal(t, "turn-unproven", identity.turnID)

	// Global session-cache pressure evicts the detailed record while keeping
	// the live stream's compact uncertain identity.
	for i := 0; i < maxAgentSubmissionSessions; i++ {
		other := agentSubmissionScope{
			ownerID: defaultOwnerID, sessionID: fmt.Sprintf("other-%d", i), streamID: "other-stream",
		}
		rec, role := r.agentSubmissions.acquire(other, "filler", [32]byte{byte(i), byte(i >> 8), 3})
		require.Equal(t, agentSubmissionOwner, role)
		r.agentSubmissions.complete(other, "filler", rec, bufferedAgentResponse{status: http.StatusAccepted}, "", true)
	}
	r.agentSubmissions.mu.Lock()
	_, detailedStill := r.agentSubmissions.sessions[scope]
	r.agentSubmissions.mu.Unlock()
	assert.False(t, detailedStill, "global eviction removed the detailed uncertain outcome")
	identity, ok = r.agentSubmissions.acceptedSubmission(scope, upload.SubmissionID)
	require.True(t, ok, "the compact uncertain identity survives global eviction")
	assert.True(t, identity.uncertain)

	w = serve(upload)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Equal(t, "true", w.Header().Get("X-Exhibit-Submission-Replayed"))
	var replayed struct {
		Accepted    bool   `json:"accepted"`
		TurnID      string `json:"turn_id"`
		TurnOutcome string `json:"turn_outcome"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &replayed))
	assert.False(t, replayed.Accepted, "unproven uncertain delivery never claims acceptance")
	assert.Equal(t, "turn-unproven", replayed.TurnID)
	assert.Equal(t, "unknown", replayed.TurnOutcome)
	assert.Equal(t, 1, dispatches, "an unproven expired uncertain retry never dispatches again")

	conflict := &agentPromptUpload{
		SubmissionID: upload.SubmissionID,
		Request:      agentPromptRequest{Message: "changed uncertain request"},
	}
	w = serve(conflict)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "submission_conflict")
	assert.Equal(t, 1, dispatches)

	r.forgetAgentSubmissions(session)
	_, ok = r.agentSubmissions.acceptedSubmission(scope, upload.SubmissionID)
	assert.False(t, ok, "forgetting the stream removes its uncertain compact identity")
}

func TestAgentSubmissionDefiniteNonDeliveryRetiresForRetry(t *testing.T) {
	var submissions agentSubmissionStore
	scope := agentSubmissionScope{ownerID: 1, sessionID: "s", streamID: "stream"}
	fingerprint := [32]byte{7, 1, 2}
	rec, role := submissions.acquire(scope, "definite-miss", fingerprint)
	require.Equal(t, agentSubmissionOwner, role)
	submissions.complete(scope, "definite-miss", rec, bufferedAgentResponse{status: http.StatusBadGateway}, "turn-miss", false)
	_, ok := submissions.acceptedSubmission(scope, "definite-miss")
	assert.False(t, ok, "a definite non-delivery retains no compact identity")

	rec, role = submissions.acquire(scope, "definite-miss", fingerprint)
	assert.Equal(t, agentSubmissionOwner, role, "a definite non-delivery can be retried")
	require.NotNil(t, rec)
}

type gatedAgentStatePrivateStore struct {
	Store
	entered chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (s *gatedAgentStatePrivateStore) AgentStatePrivate(ctx context.Context, ownerID int64, artifactID string) (bool, error) {
	s.once.Do(func() {
		close(s.entered)
		<-s.release
	})
	return s.Store.AgentStatePrivate(ctx, ownerID, artifactID)
}

func ticketRacePi(t *testing.T, writes, gate string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "pi")
	body := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"type":"prompt"'*)
      printf '%s\n' "$line" >> '` + writes + `'
      if [ -f "$EXHIBIT_ATTACHMENTS_FILE" ]; then
        ref=$(sed -n 's/.*"ref":"\([^"]*\)".*/\1/p' "$EXHIBIT_ATTACHMENTS_FILE" 2>/dev/null | head -n 1)
        if [ -n "$ref" ]; then
          printf '{"type":"extension_ui_request","method":"notify","message":"exhibit_attachments:bound %s"}\n' "$ref"
        fi
      fi
      id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
      printf '{"type":"response","id":"%s","success":true}\n' "$id"
      printf '{"type":"agent_start"}\n'
      while [ ! -f '` + gate + `' ]; do sleep 0.01; done
      printf '{"type":"tool_execution_end","toolName":"write_artifact","toolCallId":"race-save","isError":false,"result":{"details":{"exhibit":"artifact_saved","action":"updated","title":"Saved during ticket"}}}\n'
      printf '{"type":"agent_settled"}\n'
      ;;
  esac
done
`
	require.NoError(t, os.WriteFile(script, []byte(body), 0700))
	return script
}

// A settlement landing while a ticket request is reading privacy must never
// return the terminal outcome with a cursor from before the settlement's save.
func TestAgentTicketSnapshotCoversSettlementDuringTicketConstruction(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Ticket race", "body": "<html><body>x</body></html>"})
	writes := filepath.Join(t.TempDir(), "prompts")
	gate := filepath.Join(t.TempDir(), "settle-gate")
	creds := agentscope.NewRegistry()
	mgr, err := agent.New(agent.Config{PiBin: ticketRacePi(t, writes, gate), WorkRoot: t.TempDir(), Credentials: creds}, r.cfg.Store)
	require.NoError(t, err)
	session, err := mgr.Create(ctx, agent.CreateOpts{
		OwnerID: defaultOwnerID, ArtifactID: id, Provider: "anthropic", APIKey: "test",
	})
	require.NoError(t, err)
	r.cfg.Agent, r.cfg.AgentCredentials = mgr, creds
	t.Cleanup(func() { mgr.Close(defaultOwnerID, session.ID) })

	// Hold the stream open from before the save so settlement's broadcast
	// sequence is observed before the ticket response is allowed to finish.
	events, unsubscribe, _ := session.Subscribe()
	defer unsubscribe()
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID
	request := map[string]any{"message": "SAVE_AND_SETTLE this file", "submission_id": "ticket-race", "attachment_revision": 0}
	files := []agentUploadTestFile{{name: "race.txt", contentType: "text/plain", data: []byte("race")}}
	w := doAgentUploadMultipart(t, r, path, request, files)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	var accepted replayedOutcomeBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &accepted))
	require.NotEmpty(t, accepted.TurnID)

	realStore := r.cfg.Store
	entered := make(chan struct{})
	release := make(chan struct{})
	r.cfg.Store = &gatedAgentStatePrivateStore{Store: realStore, entered: entered, release: release}
	t.Cleanup(func() { r.cfg.Store = realStore })

	ticketPath := "/api/agent/sessions/" + session.ID + "/ticket?stream_id=" + session.StreamID + "&turn_id=" + accepted.TurnID
	ticketDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, ticketPath, nil)
		req.Header.Set("Authorization", authHeader())
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		ticketDone <- rec
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("ticket did not reach the privacy read")
	}

	require.NoError(t, os.WriteFile(gate, []byte("go"), 0600))
	var settledSequence uint64
	var sawSave bool
	require.Eventually(t, func() bool {
		for {
			select {
			case event := <-events:
				var decoded struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(event.Data, &decoded) != nil {
					continue
				}
				if decoded.Type == "exhibit_artifact_saved" {
					sawSave = true
				}
				if decoded.Type == "agent_settled" {
					settledSequence = event.Sequence
					return sawSave
				}
			default:
				return false
			}
		}
	}, 10*time.Second, 10*time.Millisecond, "settlement and its save must broadcast while the ticket waits")
	close(release)

	var ticket struct {
		StreamSequence uint64 `json:"stream_sequence"`
		TurnOutcome    string `json:"turn_outcome"`
		RunningTurn    string `json:"running_turn_id"`
	}
	select {
	case rec := <-ticketDone:
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &ticket))
	case <-time.After(10 * time.Second):
		t.Fatal("ticket request did not complete after privacy released")
	}
	assert.Equal(t, "done", ticket.TurnOutcome)
	assert.Empty(t, ticket.RunningTurn)
	assert.GreaterOrEqual(t, ticket.StreamSequence, settledSequence,
		"a terminal ticket cursor must cover the settlement and its save")
}
