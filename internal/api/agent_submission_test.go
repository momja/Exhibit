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
	"sync"
	"testing"
	"time"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/agentscope"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func submissionPromptRequest(r *Router, path, id, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("Content-Type", "application/json")
	if id != "" {
		req.Header.Set(agentSubmissionIDHeader, id)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func parseSubmissionEvent(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var ev map[string]any
	require.NoError(t, json.Unmarshal(raw, &ev))
	return ev
}

func TestRealPiSubmissionLifecycleTicketAndReplay(t *testing.T) {
	h := newPiHarness(t)
	r := h.router
	artifactID := createArtifact(t, r, map[string]any{"title": "Counter", "body": counterBody})
	sessionID := startSessionFor(t, r, artifactID)
	s := r.cfg.Agent.Get(defaultOwnerID, sessionID)
	require.NotNil(t, s)
	events, unsubscribe, _ := s.Subscribe()
	defer unsubscribe()

	const id = "sub-real-lifecycle-1"
	const body = `{"message":"make the button purple"}`
	path := "/api/agent/sessions/" + sessionID + "/prompt?idle_only=1&stream_id=" + s.StreamID
	initial := submissionPromptRequest(r, path, id, body)
	require.Equal(t, http.StatusAccepted, initial.Code, initial.Body.String())
	assert.NotEmpty(t, initial.Header().Get(agentSubmissionStatusHeader))
	assert.Empty(t, initial.Header().Get(agentSubmissionReplayedHeader))

	var echo, effect, settlement map[string]any
	var settleSequence uint64
	deadline := time.After(30 * time.Second)
	for settlement == nil {
		select {
		case event := <-events:
			parsed := parseSubmissionEvent(t, event.Data)
			switch parsed["type"] {
			case "message_end":
				if message, ok := parsed["message"].(map[string]any); ok && message["role"] == "user" {
					echo = parsed
				}
			case "jigsmith_artifact_saved":
				effect = parsed
			case "agent_settled":
				settlement = parsed
				settleSequence = event.Sequence
			}
		case <-deadline:
			t.Fatal("real Pi turn did not settle")
		}
	}
	require.NotNil(t, echo, "the accepted prompt echo reached the stream")
	assert.Equal(t, id, echo["submission_id"], "echo is stamped with the submission id")
	require.NotNil(t, effect, "the artifact save effect reached the stream")
	assert.Equal(t, id, effect["submission_id"], "effects are stamped with the submission id")
	require.NotNil(t, settlement, "the settlement reached the stream")
	assert.Equal(t, id, settlement["submission_id"], "settlement is stamped with the submission id")

	ticketPath := "/api/agent/sessions/" + sessionID + "/ticket?stream_id=" + s.StreamID + "&submission_id=" + id
	ticketResponse := doJSON(t, r, http.MethodPost, ticketPath, nil)
	require.Equal(t, http.StatusCreated, ticketResponse.Code, ticketResponse.Body.String())
	assert.NotContains(t, ticketResponse.Body.String(), "make the button purple", "ticket never carries prompt content")
	var ticket struct {
		StreamSequence uint64                 `json:"stream_sequence"`
		Submission     agent.SubmissionTicket `json:"submission"`
	}
	require.NoError(t, json.Unmarshal(ticketResponse.Body.Bytes(), &ticket))
	assert.Equal(t, id, ticket.Submission.ID)
	assert.Equal(t, agent.SubmissionDone, ticket.Submission.Status)
	assert.Equal(t, settleSequence, ticket.Submission.Sequence)
	assert.GreaterOrEqual(t, ticket.StreamSequence, ticket.Submission.Sequence)

	providerCalls := len(h.llm.systemPrompts())
	replay := submissionPromptRequest(r, path, id, body)
	require.Equal(t, http.StatusAccepted, replay.Code, replay.Body.String())
	assert.Equal(t, agent.SubmissionDone, replay.Header().Get(agentSubmissionStatusHeader))
	assert.Equal(t, "true", replay.Header().Get(agentSubmissionReplayedHeader))
	assert.Len(t, h.llm.systemPrompts(), providerCalls, "an exact retry dispatches nothing")

	malformed := submissionPromptRequest(r, path, id, `{"message":`)
	require.Equal(t, http.StatusBadRequest, malformed.Code, malformed.Body.String())
	assert.Empty(t, malformed.Header().Get(agentSubmissionStatusHeader), "a parse failure is not proof about an earlier attempt")
	stillDone := submissionPromptRequest(r, path, id, body)
	require.Equal(t, http.StatusAccepted, stillDone.Code)
	assert.Equal(t, agent.SubmissionDone, stillDone.Header().Get(agentSubmissionStatusHeader))
	assert.Equal(t, "true", stillDone.Header().Get(agentSubmissionReplayedHeader))
	assert.Len(t, h.llm.systemPrompts(), providerCalls, "neither parse failure nor replay dispatches")

	conflict := submissionPromptRequest(r, path, id, `{"message":"make the button green"}`)
	require.Equal(t, http.StatusConflict, conflict.Code, conflict.Body.String())
	assert.Equal(t, agent.SubmissionRefused, conflict.Header().Get(agentSubmissionStatusHeader))
	assert.Empty(t, conflict.Header().Get(agentSubmissionReplayedHeader))
	assert.NotContains(t, conflict.Body.String(), "make the button")
	assert.Len(t, h.llm.systemPrompts(), providerCalls, "a conflicting reuse dispatches nothing")

	unknownResponse := doJSON(t, r, http.MethodPost,
		"/api/agent/sessions/"+sessionID+"/ticket?stream_id="+s.StreamID+"&submission_id=sub-unknown-1", nil)
	require.Equal(t, http.StatusCreated, unknownResponse.Code, unknownResponse.Body.String())
	var unknown struct {
		StreamSequence uint64                 `json:"stream_sequence"`
		Submission     agent.SubmissionTicket `json:"submission"`
	}
	require.NoError(t, json.Unmarshal(unknownResponse.Body.Bytes(), &unknown))
	assert.Equal(t, agent.SubmissionUnknown, unknown.Submission.Status)
	assert.Zero(t, unknown.Submission.Sequence)
	assert.GreaterOrEqual(t, unknown.StreamSequence, ticket.StreamSequence)

	// Ordinary JSON without the header remains unchanged.
	normalPath := "/api/agent/sessions/" + sessionID + "/prompt"
	normal := doJSON(t, r, http.MethodPost, normalPath, map[string]string{"message": "make the button purple again"})
	require.Equal(t, http.StatusAccepted, normal.Code, normal.Body.String())
	assert.Empty(t, normal.Header().Get(agentSubmissionStatusHeader))
	assert.Empty(t, normal.Header().Get(agentSubmissionReplayedHeader))
	deadline = time.After(30 * time.Second)
	foundNormalSettle := false
	for !foundNormalSettle {
		select {
		case event := <-events:
			parsed := parseSubmissionEvent(t, event.Data)
			if parsed["type"] == "agent_settled" {
				foundNormalSettle = true
				_, hasID := parsed["submission_id"]
				assert.False(t, hasID, "a normal prompt has no submission attribution")
			}
		case <-deadline:
			t.Fatal("normal turn did not settle")
		}
	}
}

func TestRealPiSubmissionInteractionAndExactStop(t *testing.T) {
	h := newPiHarness(t)
	r := h.router
	artifactID := createArtifact(t, r, map[string]any{"title": "Planner", "body": counterBody})
	sessionID := startSessionFor(t, r, artifactID)
	s := r.cfg.Agent.Get(defaultOwnerID, sessionID)
	require.NotNil(t, s)
	events, unsubscribe, _ := s.Subscribe()
	defer unsubscribe()

	const id = "sub-real-question-1"
	path := "/api/agent/sessions/" + sessionID + "/prompt?idle_only=1&stream_id=" + s.StreamID
	response := submissionPromptRequest(r, path, id, `{"message":"mock-ask-questions"}`)
	require.Equal(t, http.StatusAccepted, response.Code, response.Body.String())

	var interaction map[string]any
	deadline := time.After(30 * time.Second)
	for interaction == nil {
		select {
		case event := <-events:
			parsed := parseSubmissionEvent(t, event.Data)
			if parsed["type"] == "jigsmith_interaction" && parsed["pending"] == true {
				interaction = parsed
			}
		case <-deadline:
			t.Fatal("question interaction did not arrive")
		}
	}
	assert.Equal(t, id, interaction["submission_id"], "pending interactions are stamped")

	abort := doJSON(t, r, http.MethodPost,
		"/api/agent/sessions/"+sessionID+"/abort?stream_id="+s.StreamID+"&submission_id="+id, nil)
	require.Equal(t, http.StatusNoContent, abort.Code, abort.Body.String())

	var settlement map[string]any
	var settleSequence uint64
	deadline = time.After(30 * time.Second)
	for settlement == nil {
		select {
		case event := <-events:
			parsed := parseSubmissionEvent(t, event.Data)
			if parsed["type"] == "agent_settled" {
				settlement = parsed
				settleSequence = event.Sequence
			}
		case <-deadline:
			t.Fatal("stopped turn did not settle")
		}
	}
	assert.Equal(t, id, settlement["submission_id"], "the settlement after Stop is stamped")

	ticketResponse := doJSON(t, r, http.MethodPost,
		"/api/agent/sessions/"+sessionID+"/ticket?stream_id="+s.StreamID+"&submission_id="+id, nil)
	require.Equal(t, http.StatusCreated, ticketResponse.Code, ticketResponse.Body.String())
	var ticket struct {
		Submission agent.SubmissionTicket `json:"submission"`
	}
	require.NoError(t, json.Unmarshal(ticketResponse.Body.Bytes(), &ticket))
	assert.Equal(t, agent.SubmissionStopped, ticket.Submission.Status)
	assert.Equal(t, settleSequence, ticket.Submission.Sequence)
}

type pausedPromptBody struct {
	reader  *bytes.Reader
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func newPausedPromptBody(data []byte) *pausedPromptBody {
	return &pausedPromptBody{
		reader:  bytes.NewReader(data),
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (b *pausedPromptBody) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.started) })
	<-b.release
	return b.reader.Read(p)
}

func scriptedSubmissionSession(t *testing.T, r *Router, artifactID, script string) (*agent.Session, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pi")
	require.NoError(t, os.WriteFile(path, []byte(script), 0o700))
	creds := agentscope.NewRegistry()
	mgr, err := agent.New(agent.Config{PiBin: path, WorkRoot: t.TempDir(), Credentials: creds}, r.cfg.Store)
	require.NoError(t, err)
	session, err := mgr.Create(context.Background(), agent.CreateOpts{
		OwnerID: defaultOwnerID, ArtifactID: artifactID, Provider: "anthropic", APIKey: "test",
	})
	require.NoError(t, err)
	r.cfg.Agent = mgr
	r.cfg.AgentCredentials = creds
	t.Cleanup(func() { mgr.Close(defaultOwnerID, session.ID) })
	return session, path
}

func readPromptLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	text := strings.TrimSpace(string(data))
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func TestSubmissionAbortBeforePromptBodyFencesLateAdmission(t *testing.T) {
	r := newTestRouter(t)
	artifactID := createArtifact(t, r, map[string]any{"title": "Counter", "body": counterBody})
	writes := filepath.Join(t.TempDir(), "prompts")
	script := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"type":"prompt"'*) printf '%s\n' "$line" >> '` + writes + `' ;;
  esac
  id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
  if [ -n "$id" ]; then printf '{"type":"response","id":"%s","success":true}\n' "$id"; fi
done
`
	session, _ := scriptedSubmissionSession(t, r, artifactID, script)
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID
	const id = "sub-stop-before-body-1"
	const body = `{"message":"stop before the body reaches the server"}`
	paused := newPausedPromptBody([]byte(body))
	req := httptest.NewRequest(http.MethodPost, path, paused)
	req.ContentLength = int64(len(body))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(agentSubmissionIDHeader, id)
	promptResult := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		promptResult <- w
	}()
	select {
	case <-paused.started:
	case <-time.After(5 * time.Second):
		t.Fatal("prompt body was never read")
	}

	wrongStream := doJSON(t, r, http.MethodPost,
		"/api/agent/sessions/"+session.ID+"/abort?stream_id=another-process&submission_id="+id, nil)
	require.Equal(t, http.StatusNotFound, wrongStream.Code)
	abort := doJSON(t, r, http.MethodPost,
		"/api/agent/sessions/"+session.ID+"/abort?stream_id="+session.StreamID+"&submission_id="+id, nil)
	require.Equal(t, http.StatusNoContent, abort.Code, abort.Body.String())
	close(paused.release)

	var response *httptest.ResponseRecorder
	select {
	case response = <-promptResult:
	case <-time.After(10 * time.Second):
		t.Fatal("paused prompt did not finish")
	}
	require.Equal(t, http.StatusConflict, response.Code, response.Body.String())
	assert.Equal(t, agent.SubmissionRefused, response.Header().Get(agentSubmissionStatusHeader))
	assert.Empty(t, response.Header().Get(agentSubmissionReplayedHeader))
	assert.NotContains(t, response.Body.String(), "stop before the body")

	retry := submissionPromptRequest(r, path, id, body)
	require.Equal(t, http.StatusConflict, retry.Code, retry.Body.String())
	assert.Equal(t, agent.SubmissionRefused, retry.Header().Get(agentSubmissionStatusHeader))
	assert.Equal(t, "true", retry.Header().Get(agentSubmissionReplayedHeader))
	assert.Empty(t, readPromptLines(t, writes), "a fenced submission never reaches Pi")

	ticketResponse := doJSON(t, r, http.MethodPost,
		"/api/agent/sessions/"+session.ID+"/ticket?stream_id="+session.StreamID+"&submission_id="+id, nil)
	require.Equal(t, http.StatusCreated, ticketResponse.Code, ticketResponse.Body.String())
	var ticket struct {
		Submission agent.SubmissionTicket `json:"submission"`
	}
	require.NoError(t, json.Unmarshal(ticketResponse.Body.Bytes(), &ticket))
	assert.Equal(t, agent.SubmissionRefused, ticket.Submission.Status)

	invalid := submissionPromptRequest(r, path, "sub-invalid-1", `{"message":"  "}`)
	require.Equal(t, http.StatusBadRequest, invalid.Code, invalid.Body.String())
	assert.Equal(t, agent.SubmissionRefused, invalid.Header().Get(agentSubmissionStatusHeader))
	assert.Empty(t, invalid.Header().Get(agentSubmissionReplayedHeader))
	invalidRetry := submissionPromptRequest(r, path, "sub-invalid-1", `{"message":"  "}`)
	require.Equal(t, http.StatusBadRequest, invalidRetry.Code, invalidRetry.Body.String())
	assert.Equal(t, agent.SubmissionRefused, invalidRetry.Header().Get(agentSubmissionStatusHeader))
	assert.Equal(t, "true", invalidRetry.Header().Get(agentSubmissionReplayedHeader))
	assert.Empty(t, readPromptLines(t, writes), "validation refusals never reach Pi")
}

func TestSubmissionSSEPresentationCarriesEchoEffectsAndSettlement(t *testing.T) {
	r := newTestRouter(t)
	artifactID := createArtifact(t, r, map[string]any{"title": "Counter", "body": counterBody})
	script := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"type":"prompt"'*)
      id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
      printf '{"type":"agent_start"}\n'
      printf '{"type":"message_end","message":{"role":"user","content":"SSE submission echo"}}\n'
      printf '{"type":"tool_execution_end","toolName":"write_artifact","isError":false,"result":{"details":{"jigsmith":"artifact_saved","action":"updated","title":"x"}}}\n'
      printf '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"**partial**"}}\n'
      printf '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":" reply**"}}\n'
      printf '{"type":"agent_settled"}\n'
      printf '{"type":"response","id":"%s","success":true}\n' "$id"
      ;;
    *)
      id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
      if [ -n "$id" ]; then printf '{"type":"response","id":"%s","success":true}\n' "$id"; fi
      ;;
  esac
done
`
	session, _ := scriptedSubmissionSession(t, r, artifactID, script)
	ticketResponse := doJSON(t, r, http.MethodPost,
		"/api/agent/sessions/"+session.ID+"/ticket?stream_id="+session.StreamID, nil)
	require.Equal(t, http.StatusCreated, ticketResponse.Code, ticketResponse.Body.String())
	var issued struct {
		SSETicket string `json:"sse_ticket"`
	}
	require.NoError(t, json.Unmarshal(ticketResponse.Body.Bytes(), &issued))
	server := httptest.NewServer(r)
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	eventReq, err := http.NewRequestWithContext(ctx, http.MethodGet,
		server.URL+"/api/agent/sessions/"+session.ID+"/events?ticket="+url.QueryEscape(issued.SSETicket)+
			"&since=0&stream_id="+session.StreamID, nil)
	require.NoError(t, err)
	eventResp, err := http.DefaultClient.Do(eventReq)
	require.NoError(t, err)
	defer eventResp.Body.Close()
	require.Equal(t, http.StatusOK, eventResp.StatusCode)

	lines := make(chan string, 128)
	go func() {
		scanner := bufio.NewScanner(eventResp.Body)
		scanner.Buffer(make([]byte, 64*1024), 1<<20)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
	}()

	const id = "sub-sse-presentation-1"
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID
	response := submissionPromptRequest(r, path, id, `{"message":"SSE submission echo"}`)
	require.Equal(t, http.StatusAccepted, response.Code, response.Body.String())

	var echo, effect, settlement map[string]any
	for settlement == nil {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatal("event stream closed before settlement")
			}
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var event map[string]any
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event) != nil {
				continue
			}
			switch event["type"] {
			case "message_end":
				if message, ok := event["message"].(map[string]any); ok && message["role"] == "user" {
					echo = event
				}
			case "jigsmith_artifact_saved":
				effect = event
			case "agent_settled":
				settlement = event
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for SSE submission events")
		}
	}
	require.NotNil(t, echo)
	assert.Equal(t, id, echo["submission_id"], "echo survives markdown presentation")
	require.NotNil(t, effect)
	assert.Equal(t, id, effect["submission_id"], "effect survives presentation")
	require.NotNil(t, settlement)
	assert.Equal(t, id, settlement["submission_id"], "decorated settlement keeps its submission id")
	assert.Contains(t, settlement, "jigsmithMessageHTML", "the settlement took the rendered snapshot path")
}

func TestSubmissionConcurrentExactRetryDispatchesOnce(t *testing.T) {
	r := newTestRouter(t)
	artifactID := createArtifact(t, r, map[string]any{"title": "Counter", "body": counterBody})
	writes := filepath.Join(t.TempDir(), "prompts")
	gate := filepath.Join(t.TempDir(), "gate")
	script := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"type":"prompt"'*)
      printf '%s\n' "$line" >> '` + writes + `'
      while [ ! -f '` + gate + `' ]; do sleep 0.02; done
      id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
      printf '{"type":"response","id":"%s","success":true}\n' "$id"
      printf '{"type":"agent_start"}\n'
      printf '{"type":"message_end","message":{"role":"user","content":"one logical send"}}\n'
      printf '{"type":"agent_settled"}\n'
      ;;
    *)
      id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
      if [ -n "$id" ]; then printf '{"type":"response","id":"%s","success":true}\n' "$id"; fi
      ;;
  esac
done
`
	session, _ := scriptedSubmissionSession(t, r, artifactID, script)
	path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID
	const id = "sub-concurrent-retry-1"
	const body = `{"message":"one logical send"}`
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- submissionPromptRequest(r, path, id, body) }()
	require.Eventually(t, func() bool { return len(readPromptLines(t, writes)) == 1 }, 5*time.Second, 10*time.Millisecond)
	second := make(chan *httptest.ResponseRecorder, 1)
	go func() { second <- submissionPromptRequest(r, path, id, body) }()
	select {
	case w := <-second:
		t.Fatalf("duplicate retry finished before the original outcome: %d %s", w.Code, w.Body.String())
	case <-time.After(150 * time.Millisecond):
	}
	require.NoError(t, os.WriteFile(gate, nil, 0o600))

	var firstResponse, secondResponse *httptest.ResponseRecorder
	select {
	case firstResponse = <-first:
	case <-time.After(10 * time.Second):
		t.Fatal("original prompt did not finish")
	}
	select {
	case secondResponse = <-second:
	case <-time.After(10 * time.Second):
		t.Fatal("duplicate retry did not finish")
	}
	require.Equal(t, http.StatusAccepted, firstResponse.Code, firstResponse.Body.String())
	assert.Empty(t, firstResponse.Header().Get(agentSubmissionReplayedHeader))
	assert.Contains(t, []string{agent.SubmissionAccepted, agent.SubmissionDone}, firstResponse.Header().Get(agentSubmissionStatusHeader))
	require.Equal(t, http.StatusAccepted, secondResponse.Code, secondResponse.Body.String())
	assert.Equal(t, "true", secondResponse.Header().Get(agentSubmissionReplayedHeader))
	assert.Contains(t, []string{agent.SubmissionAccepted, agent.SubmissionDone}, secondResponse.Header().Get(agentSubmissionStatusHeader))
	assert.Len(t, readPromptLines(t, writes), 1, "concurrent exact retry dispatches one prompt")

	require.Eventually(t, func() bool {
		ticketResponse := doJSON(t, r, http.MethodPost,
			"/api/agent/sessions/"+session.ID+"/ticket?stream_id="+session.StreamID+"&submission_id="+id, nil)
		if ticketResponse.Code != http.StatusCreated {
			return false
		}
		var ticket struct {
			StreamSequence uint64                 `json:"stream_sequence"`
			Submission     agent.SubmissionTicket `json:"submission"`
		}
		if json.Unmarshal(ticketResponse.Body.Bytes(), &ticket) != nil {
			return false
		}
		return ticket.Submission.Status == agent.SubmissionDone && ticket.Submission.Sequence > 0 &&
			ticket.Submission.Sequence <= ticket.StreamSequence
	}, 5*time.Second, 20*time.Millisecond, "the settlement advances the receipt and ticket snapshot")
}
