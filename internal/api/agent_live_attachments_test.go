package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/agentscope"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type countingAttachmentListStore struct {
	Store
	listCalls atomic.Int64
}

func (s *countingAttachmentListStore) ListAttachments(ctx context.Context, ownerID int64, artifactID, sessionID string) ([]store.Attachment, error) {
	s.listCalls.Add(1)
	return s.Store.ListAttachments(ctx, ownerID, artifactID, sessionID)
}

func newScriptedAttachmentsRouter(t *testing.T, script string) *Router {
	t.Helper()
	r := newTestRouter(t)
	path := filepath.Join(t.TempDir(), "pi")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o700))
	creds := agentscope.NewRegistry()
	mgr, err := agent.New(agent.Config{PiBin: path, WorkRoot: t.TempDir(), Credentials: creds, MockLLMURL: "http://127.0.0.1:1"}, r.cfg.Store)
	require.NoError(t, err)
	r.cfg.Agent, r.cfg.AgentCredentials, r.cfg.MockEnabled = mgr, creds, true
	r.cfg.ModifyAttachmentsEnabled = true
	key := doJSON(t, r, http.MethodPut, "/api/agent/key", map[string]string{
		"provider": "jigsmith-mock", "model": "jigsmith-mock-1", "api_key": "k",
	})
	require.Equal(t, http.StatusOK, key.Code, key.Body.String())
	return r
}

func closeScriptedSession(t *testing.T, r *Router, sessionID string) {
	t.Helper()
	live := r.cfg.Agent.Get(defaultOwnerID, sessionID)
	if live == nil {
		return
	}
	r.cfg.Agent.Close(defaultOwnerID, sessionID)
	select {
	case <-live.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("scripted agent process did not exit")
	}
}

func stageLiveAttachment(t *testing.T, r *Router, artifactID, sessionID, id, name, mime string, size int64) {
	t.Helper()
	require.NoError(t, r.cfg.Store.StageAttachments(context.Background(), defaultOwnerID, artifactID, sessionID, []store.NewAttachment{{
		ID: id, Name: name, MIMEType: mime, Size: size, BlobID: "blob-" + id,
	}}, time.Now().UTC().Add(time.Hour)))
}

const scriptedResponder = `while IFS= read -r line; do
  id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
  if [ -n "$id" ]; then printf '{"type":"response","id":"%s","success":true}\n' "$id"; fi
done
`

const scriptedEcho = `count=0
while IFS= read -r line; do
  id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
  case "$line" in
    *'"type":"prompt"'*)
      count=$((count+1))
      printf '{"type":"message_end","message":{"role":"user","content":"turn %s","timestamp":%s}}\n' "$count" "$count"
      ;;
  esac
  if [ -n "$id" ]; then printf '{"type":"response","id":"%s","success":true}\n' "$id"; fi
done
`

const scriptedSettleAndTrim = `session=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "--session" ]; then session="$arg"; fi
  prev="$arg"
done
while IFS= read -r line; do
  id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
  case "$line" in
    *'"type":"prompt"'*)
      size=$(wc -c < "$session" | tr -d ' ')
      printf '{"type":"extension_ui_request","id":"size","message":"jigsmith_transcript_size:%s"}\n' "$size"
      printf '{"type":"agent_settled"}\n'
      i=0
      while [ "$i" -lt 4100 ]; do printf '{"type":"queue_update"}\n'; i=$((i+1)); done
      ;;
  esac
  if [ -n "$id" ]; then printf '{"type":"response","id":"%s","success":true}\n' "$id"; fi
done
`

func TestAgentTranscriptBaselineOverlayBatchOwnershipAndTombstone(t *testing.T) {
	r := newScriptedAttachmentsRouter(t, scriptedResponder)
	artifactID := createArtifact(t, r, map[string]any{"title": "Files", "body": "<html><body>base</body></html>"})
	stageLiveAttachment(t, r, artifactID, "sess-1", "att-image", "shot.png", "image/png", 12)
	stageLiveAttachment(t, r, artifactID, "sess-1", "att-doc", "notes.csv", "text/csv", 8)
	stageLiveAttachment(t, r, artifactID, "sess-1", "att-removed", "old.txt", "text/plain", 5)
	stageLiveAttachment(t, r, artifactID, "sess-other", "att-other", "other.png", "image/png", 7)
	file := strings.Join([]string{
		`{"type":"message","id":"u1","message":{"role":"user","content":"look"}}`,
		`{"type":"custom","id":"c1","parentId":"u1","customType":"jigsmith_attachments","data":{"anchor":"u1","submission_id":"sub-1","attachments":["att-image","att-doc","att-removed","att-other","att-missing"],"inherited":false}}`,
		`{"type":"message","id":"u2","message":{"role":"user","content":"again"}}`,
		`{"type":"custom","id":"c2","parentId":"u2","customType":"jigsmith_attachments","data":{"anchor":"u2","submission_id":"sub-2","attachments":["att-doc"],"inherited":true}}`,
	}, "\n") + "\n"
	require.NoError(t, r.cfg.Store.SaveTranscript(context.Background(), defaultOwnerID, store.Transcript{
		ArtifactID: artifactID, SessionID: "sess-1", Title: "files", SessionFile: file,
		AttachmentIDs: []string{"att-image", "att-doc", "att-removed"},
	}))
	_, err := r.cfg.Store.TombstoneAttachment(context.Background(), defaultOwnerID, artifactID, "sess-1", "att-removed")
	require.NoError(t, err)

	counter := &countingAttachmentListStore{Store: r.cfg.Store}
	r.cfg.Store = counter
	w := doJSON(t, r, http.MethodPost, "/api/agent/sessions", map[string]string{
		"artifact_id": artifactID, "resume_session_id": "sess-1",
	})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var started struct {
		ID             string `json:"id"`
		TranscriptHTML string `json:"transcript_html"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &started))
	t.Cleanup(func() { closeScriptedSession(t, r, started.ID) })
	assert.Equal(t, int64(1), counter.listCalls.Load(), "the baseline resolves all rows and IDs in one inventory lookup")
	assert.Contains(t, started.TranscriptHTML, "shot.png")
	assert.Contains(t, started.TranscriptHTML, "notes.csv")
	assert.Contains(t, started.TranscriptHTML, "old.txt")
	assert.NotContains(t, started.TranscriptHTML, "other.png", "another session's inventory is out of scope")
	assert.NotContains(t, started.TranscriptHTML, `data-attachment-name="att-other"`)
	assert.NotContains(t, started.TranscriptHTML, "blob-")
	assert.Equal(t, 6, strings.Count(started.TranscriptHTML, "data-attachment-id="))
	assert.Equal(t, 3, strings.Count(started.TranscriptHTML, `data-unavailable="true"`),
		"the removed, missing and another-session markers are unavailable")
}

func TestAgentTranscriptPrefixOverlayAfterTombstone(t *testing.T) {
	r := newScriptedAttachmentsRouter(t, scriptedSettleAndTrim)
	artifactID := createArtifact(t, r, map[string]any{"title": "Files", "body": "<html><body>base</body></html>"})
	stageLiveAttachment(t, r, artifactID, "sess-1", "att-image", "shot.png", "image/png", 12)
	stageLiveAttachment(t, r, artifactID, "sess-1", "att-doc", "notes.csv", "text/csv", 8)
	stageLiveAttachment(t, r, artifactID, "sess-1", "att-removed", "old.txt", "text/plain", 5)
	const file = `{"type":"message","id":"u1","message":{"role":"user","content":"look"}}` + "\n" +
		`{"type":"custom","id":"c1","parentId":"u1","customType":"jigsmith_attachments","data":{"anchor":"u1","submission_id":"sub-1","attachments":["att-image","att-doc","att-removed"],"inherited":false}}` + "\n"
	require.NoError(t, r.cfg.Store.SaveTranscript(context.Background(), defaultOwnerID, store.Transcript{
		ArtifactID: artifactID, SessionID: "sess-1", Title: "files", SessionFile: file,
		AttachmentIDs: []string{"att-image", "att-doc", "att-removed"},
	}))
	_, err := r.cfg.Store.TombstoneAttachment(context.Background(), defaultOwnerID, artifactID, "sess-1", "att-removed")
	require.NoError(t, err)

	counter := &countingAttachmentListStore{Store: r.cfg.Store}
	r.cfg.Store = counter
	resumed := doJSON(t, r, http.MethodPost, "/api/agent/sessions", map[string]string{
		"artifact_id": artifactID, "resume_session_id": "sess-1",
	})
	require.Equal(t, http.StatusCreated, resumed.Code, resumed.Body.String())
	var started struct {
		ID             string `json:"id"`
		StreamID       string `json:"stream_id"`
		TranscriptHTML string `json:"transcript_html"`
	}
	require.NoError(t, json.Unmarshal(resumed.Body.Bytes(), &started))
	t.Cleanup(func() { closeScriptedSession(t, r, started.ID) })
	assert.Equal(t, int64(1), counter.listCalls.Load(), "the resume baseline overlays once")
	assert.Contains(t, started.TranscriptHTML, "shot.png")
	assert.Contains(t, started.TranscriptHTML, `data-unavailable="true"`)

	live := r.cfg.Agent.Get(defaultOwnerID, started.ID)
	require.NotNil(t, live)
	prompted := doJSON(t, r, http.MethodPost, "/api/agent/sessions/"+started.ID+"/prompt?idle_only=1&stream_id="+started.StreamID,
		map[string]string{"message": "settle"})
	require.Equal(t, http.StatusAccepted, prompted.Code, prompted.Body.String())
	require.Eventually(t, func() bool {
		state := live.AttachmentState()
		return state.Transcript.Since > 0 && len(state.Transcript.Messages) == 1
	}, 5*time.Second, 10*time.Millisecond, "the scripted settlement was persisted with its transcript")

	ticketBody := doJSON(t, r, http.MethodPost, "/api/agent/sessions/"+started.ID+"/ticket?since=0&stream_id="+started.StreamID, nil)
	require.Equal(t, http.StatusCreated, ticketBody.Code, ticketBody.Body.String())
	var ticket struct {
		SSETicket string `json:"sse_ticket"`
	}
	require.NoError(t, json.Unmarshal(ticketBody.Body.Bytes(), &ticket))
	server := httptest.NewServer(r)
	defer server.Close()
	query := url.Values{"ticket": {ticket.SSETicket}, "since": {"0"}, "attach": {"1"}, "stream_id": {started.StreamID}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		server.URL+"/api/agent/sessions/"+started.ID+"/events?"+query.Encode(), nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	reader := bufio.NewReader(resp.Body)
	name, err := reader.ReadString('\n')
	require.NoError(t, err)
	assert.Equal(t, "event: jigsmith_attachment\n", name)
	idLine, err := reader.ReadString('\n')
	require.NoError(t, err)
	assert.Equal(t, "id: 1\n", idLine)
	dataLine, err := reader.ReadString('\n')
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(dataLine, "data: "))
	var html string
	require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(dataLine, "data: "))), &html))
	assert.Equal(t, int64(2), counter.listCalls.Load(), "prefix replacement overlays once")
	assert.Contains(t, html, "shot.png")
	assert.Contains(t, html, "notes.csv")
	assert.Contains(t, html, "old.txt")
	assert.Equal(t, 3, strings.Count(html, "data-attachment-id="))
	assert.Equal(t, 1, strings.Count(html, `data-unavailable="true"`), "the removed file is unavailable in the replacement prefix")
}

func nextAgentEvent(t *testing.T, events <-chan agent.StreamEvent) agent.StreamEvent {
	t.Helper()
	select {
	case event := <-events:
		return event
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for an agent event")
		return agent.StreamEvent{}
	}
}

func TestAgentRetainedReplayTombstonesInactiveRemovedAttachment(t *testing.T) {
	r := newScriptedAttachmentsRouter(t, scriptedEcho)
	artifactID := createArtifact(t, r, map[string]any{"title": "Files", "body": "<html><body>base</body></html>"})
	open := doJSON(t, r, http.MethodPost, "/api/agent/sessions", map[string]string{"artifact_id": artifactID})
	require.Equal(t, http.StatusCreated, open.Code, open.Body.String())
	var started struct {
		ID       string `json:"id"`
		StreamID string `json:"stream_id"`
	}
	require.NoError(t, json.Unmarshal(open.Body.Bytes(), &started))
	live := r.cfg.Agent.Get(defaultOwnerID, started.ID)
	require.NotNil(t, live)
	t.Cleanup(func() { closeScriptedSession(t, r, started.ID) })
	events, unsubscribe, _ := live.Subscribe()
	defer unsubscribe()

	files := []modifyTestFile{{name: "shot.png", contentType: "image/png", data: modifyTestPNG(t, 2, 2)}}
	first := modifyPromptMultipart(t, r, started.ID, started.StreamID, "sub-replay-1", map[string]any{
		"message": "first", "attachment_revision": 0, "attachments": []any{map[string]any{"file": 0}},
	}, files)
	require.Equal(t, http.StatusAccepted, first.Code, first.Body.String())
	echo := nextAgentEvent(t, events)
	var echoEvent map[string]any
	require.NoError(t, json.Unmarshal(echo.Data, &echoEvent))
	require.Equal(t, "message_end", echoEvent["type"])
	attachments, ok := echoEvent["attachments"].([]any)
	require.True(t, ok)
	require.Len(t, attachments, 1)
	removedID := attachments[0].(map[string]any)["id"].(string)
	original := append([]byte(nil), echo.Data...)

	clear := modifyPromptMultipart(t, r, started.ID, started.StreamID, "sub-replay-2", map[string]any{
		"message": "clear", "attachment_revision": 1, "attachments": []any{},
	}, nil)
	require.Equal(t, http.StatusAccepted, clear.Code, clear.Body.String())
	_ = nextAgentEvent(t, events)
	state := live.AttachmentState()
	assert.Empty(t, state.Attachments, "the removed file is no longer in the active selection")
	assert.Equal(t, uint64(2), state.AttachmentRevision)

	revision := live.MarkAttachmentsUnavailable([]string{removedID, removedID})
	assert.Equal(t, uint64(2), revision, "an inactive removal does not change the active revision")
	removal := nextAgentEvent(t, events)
	var removalEvent map[string]any
	require.NoError(t, json.Unmarshal(removal.Data, &removalEvent))
	assert.Equal(t, "jigsmith_attachment_removed", removalEvent["type"])
	assert.Equal(t, removedID, removalEvent["attachment_id"])
	assert.Greater(t, removal.Sequence, echo.Sequence)

	assert.NotContains(t, string(original), `"unavailable":true`, "the previously delivered bytes stay immutable")
	replay, unsubscribeReplay, _, _ := live.SubscribeFrom(0, false)
	defer unsubscribeReplay()
	firstReplay := nextAgentEvent(t, replay)
	secondReplay := nextAgentEvent(t, replay)
	thirdReplay := nextAgentEvent(t, replay)
	assert.Equal(t, echo.Sequence, firstReplay.Sequence, "retained replay preserves the echo's sequence")
	assert.Equal(t, removal.Sequence, thirdReplay.Sequence)
	var replayedEcho map[string]any
	require.NoError(t, json.Unmarshal(firstReplay.Data, &replayedEcho))
	replayedAttachments, ok := replayedEcho["attachments"].([]any)
	require.True(t, ok)
	require.Len(t, replayedAttachments, 1)
	summary := replayedAttachments[0].(map[string]any)
	assert.Equal(t, removedID, summary["id"])
	assert.Equal(t, true, summary["unavailable"])
	assert.Equal(t, "shot.png", summary["name"])
	var replayedRemoval map[string]any
	require.NoError(t, json.Unmarshal(thirdReplay.Data, &replayedRemoval))
	assert.Equal(t, "jigsmith_attachment_removed", replayedRemoval["type"])
	assert.Equal(t, removedID, replayedRemoval["attachment_id"])
	var replayedClear map[string]any
	require.NoError(t, json.Unmarshal(secondReplay.Data, &replayedClear))
	assert.Empty(t, replayedClear["attachments"])
	assert.True(t, bytes.Contains(firstReplay.Data, []byte(`"unavailable":true`)))
}
