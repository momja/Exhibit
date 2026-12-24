package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func referenceTinyPNG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

// referenceMockProvider serves both the agent's mock provider and, when a
// guardrail is configured, the screening model. Agent requests and guard
// screens are recorded separately so a refused screen can never be mistaken
// for a provider turn.
type referenceMockProvider struct {
	mu            sync.Mutex
	agentRequests []string
	agentMessages [][]map[string]any
	guardRequests []string
	blockMarker   string
	guardEntered  chan struct{}
	guardRelease  chan struct{}
}

func (p *referenceMockProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var request struct {
		Stream   bool             `json:"stream"`
		Messages []map[string]any `json:"messages"`
	}
	_ = json.Unmarshal(raw, &request)
	content := "A concise response and compaction summary."
	if strings.Contains(string(raw), "You are a usage-policy screen") {
		p.mu.Lock()
		p.guardRequests = append(p.guardRequests, string(raw))
		blockMarker, entered, release := p.blockMarker, p.guardEntered, p.guardRelease
		p.mu.Unlock()
		if entered != nil {
			select {
			case entered <- struct{}{}:
			default:
			}
		}
		if release != nil {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		content = "ALLOW"
		if blockMarker != "" && strings.Contains(string(raw), blockMarker) {
			content = "BLOCK"
		}
	} else {
		p.mu.Lock()
		p.agentRequests = append(p.agentRequests, string(raw))
		p.agentMessages = append(p.agentMessages, request.Messages)
		p.mu.Unlock()
	}
	if request.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"id\":\"reply\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q},\"finish_reason\":null}]}\n\n", content)
		fmt.Fprint(w, "data: {\"id\":\"reply\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": "reply", "object": "chat.completion",
		"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": content}, "finish_reason": "stop"}},
		"usage":   map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
	})
}

func (p *referenceMockProvider) agentRequestAt(t *testing.T, index int) (string, []map[string]any) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	require.Greater(t, len(p.agentRequests), index)
	return p.agentRequests[index], p.agentMessages[index]
}

func (p *referenceMockProvider) agentCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.agentRequests)
}

func (p *referenceMockProvider) guardCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.guardRequests)
}

func (p *referenceMockProvider) guardRequestsCopy() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.guardRequests...)
}

func newReferenceRealPiHarness(t *testing.T, guardrail *Guardrail) (*Manager, *store.SQLiteStore, *referenceMockProvider) {
	t.Helper()
	pi, err := exec.LookPath("pi")
	if err != nil {
		t.Skip("pi is not installed")
	}
	m := newLimitedManager(t)
	m.cfg.PiBin = pi
	m.cfg.Guardrail = guardrail
	provider := &referenceMockProvider{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		grant := m.cfg.Credentials.Resolve(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if grant == nil || grant.Scope().OwnerID != 7 || grant.Scope().ArtifactID != "artifact" || grant.Scope().Library || !strings.HasPrefix(r.URL.Path, "/api/artifacts/artifact") {
			http.Error(w, "forbidden", 403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/assets") {
			fmt.Fprint(w, `{"assets":[]}`)
			return
		}
		data := map[string]any{"id": "artifact", "title": "Title", "source_revision": "r1"}
		if r.URL.Query().Get("body") == "true" {
			data["body"] = "<h1>Source</h1>"
		}
		_ = json.NewEncoder(w).Encode(data)
	}))
	t.Cleanup(api.Close)
	llm := httptest.NewServer(provider)
	t.Cleanup(llm.Close)
	m.cfg.APIBaseURL, m.cfg.MockLLMURL = api.URL, llm.URL
	sqlite := m.st.(*store.SQLiteStore)
	require.NoError(t, sqlite.PutArtifact(context.Background(), &store.Artifact{
		ID: "artifact", OwnerID: 7, Title: "T", SourceBlobID: "body", Tier: 1,
	}))
	return m, sqlite, provider
}

func createReferenceSession(t *testing.T, m *Manager, resume string) *Session {
	t.Helper()
	s, err := m.Create(context.Background(), CreateOpts{
		OwnerID: 7, ArtifactID: "artifact", Provider: "jigsmith-mock", Model: "jigsmith-mock-1",
		APIKey: "test", ResumeSessionID: resume,
	})
	require.NoError(t, err)
	t.Cleanup(func() { closeReferenceSession(t, m, s) })
	return s
}

func closeReferenceSession(t *testing.T, m *Manager, s *Session) {
	t.Helper()
	m.Close(7, s.ID)
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("agent process did not exit")
	}
	waitForConversationRelease(t, m, s.ID)
}

func stageReferenceAttachment(t *testing.T, sqlite *store.SQLiteStore, sessionID, id, name, mimeType string, data []byte) {
	t.Helper()
	require.NoError(t, sqlite.StageAttachments(context.Background(), 7, "artifact", sessionID, []store.NewAttachment{{
		ID: id, Name: name, MIMEType: mimeType, Size: int64(len(data)), BlobID: "blob-" + id,
	}}, time.Now().Add(time.Hour)))
}

func referenceMessageRoleFor(messages []map[string]any, marker string) (string, int) {
	role, count := "", 0
	for _, message := range messages {
		raw, _ := json.Marshal(message)
		if strings.Contains(string(raw), marker) {
			role, _ = message["role"].(string)
			count++
		}
	}
	return role, count
}

func referenceEchoAttachments(t *testing.T, echo map[string]any) []string {
	t.Helper()
	require.NotNil(t, echo)
	raw, ok := echo["attachments"].([]any)
	require.True(t, ok, "echo carries attachments")
	ids := make([]string, 0, len(raw))
	for _, item := range raw {
		ids = append(ids, item.(map[string]any)["id"].(string))
	}
	return ids
}

func referenceSubmissionFingerprint(id string) [32]byte {
	return [32]byte{id[0], id[len(id)-1]}
}

func referenceSubmissionRefusal(err error) SubmissionRefusal {
	if errors.Is(err, ErrSubmissionStopped) {
		return SubmissionRefusal{Status: 409, Message: err.Error()}
	}
	if errors.Is(err, ErrPromptBlocked) {
		return SubmissionRefusal{Status: 422, Message: GuardrailBlockedReply}
	}
	return SubmissionRefusal{Status: 500, Message: "failed"}
}

type referencePromptResult struct {
	result SubmissionResult
	events []map[string]any
	echo   map[string]any
}

// sendReferencePrompt runs one ordinary reference-aware prompt to settlement
// while collecting its published events and accepted user echo.
func sendReferencePrompt(t *testing.T, sess *Session, submissionID, message string, images []ImageContent, refs *ReferenceSet) referencePromptResult {
	t.Helper()
	sess.mu.Lock()
	replayCount := len(sess.backlog)
	sess.mu.Unlock()
	eventsCh, unsubscribe, _ := sess.Subscribe()
	defer unsubscribe()
	deadline := time.After(5 * time.Second)
	for i := 0; i < replayCount; i++ {
		select {
		case <-eventsCh:
		case <-deadline:
			t.Fatal("replay did not drain")
		}
	}
	result, err := sess.PromptWithReferences(context.Background(), submissionID, referenceSubmissionFingerprint(submissionID), true, nil,
		message, images, nil, "", referenceSubmissionRefusal, refs)
	require.NoError(t, err)
	require.NotEqual(t, SubmissionRefused, result.Status, result.Refusal)
	out := referencePromptResult{result: result}
	settleDeadline := time.After(20 * time.Second)
	for {
		select {
		case event := <-eventsCh:
			var ev map[string]any
			require.NoError(t, json.Unmarshal(event.Data, &ev))
			out.events = append(out.events, ev)
			if msg, ok := ev["message"].(map[string]any); ok && ev["type"] == "message_end" && msg["role"] == "user" {
				out.echo = ev
			}
			if ev["type"] == "agent_settled" {
				return out
			}
		case <-settleDeadline:
			t.Fatal("Pi never settled")
		}
	}
}

func TestRealPiReferencesLifecycle(t *testing.T) {
	m, sqlite, provider := newReferenceRealPiHarness(t, nil)
	s := createReferenceSession(t, m, "")
	imageA := referenceTinyPNG(t, color.RGBA{255, 0, 0, 255})
	imageB := referenceTinyPNG(t, color.RGBA{0, 255, 0, 255})
	baseA, baseB := base64.StdEncoding.EncodeToString(imageA), base64.StdEncoding.EncodeToString(imageB)
	csvA := []byte("name,value\nfirst,1\nCSV_FIRST_MARKER\n")
	csvB := []byte("name,value\nsecond,2\nCSV_SECOND_MARKER\n")
	stageReferenceAttachment(t, sqlite, s.ID, "att-png-a", "red.png", "image/png", imageA)
	stageReferenceAttachment(t, sqlite, s.ID, "att-png-b", "green.png", "image/png", imageB)
	stageReferenceAttachment(t, sqlite, s.ID, "att-csv-a", "first.csv", "text/csv", csvA)
	stageReferenceAttachment(t, sqlite, s.ID, "att-csv-b", "second.csv", "text/csv", csvB)

	refsA := func(revision uint64) *ReferenceSet {
		return &ReferenceSet{Revision: revision, Files: []ReferenceFile{
			{Summary: store.AttachmentSummary{ID: "att-png-a", Name: "red.png", MIMEType: "image/png", Size: int64(len(imageA))}, Data: imageA},
			{Summary: store.AttachmentSummary{ID: "att-csv-a", Name: "first.csv", MIMEType: "text/csv", Size: int64(len(csvA))}, Data: csvA},
		}}
	}
	refsB := func(revision uint64) *ReferenceSet {
		return &ReferenceSet{Revision: revision, Files: []ReferenceFile{
			{Summary: store.AttachmentSummary{ID: "att-png-b", Name: "green.png", MIMEType: "image/png", Size: int64(len(imageB))}, Data: imageB},
			{Summary: store.AttachmentSummary{ID: "att-csv-b", Name: "second.csv", MIMEType: "text/csv", Size: int64(len(csvB))}, Data: csvB},
		}}
	}
	send := func(sess *Session, submissionID string, message string, images []ImageContent, refs *ReferenceSet) referencePromptResult {
		return sendReferencePrompt(t, sess, submissionID, message, images, refs)
	}
	requestAt := func(i int) (string, []map[string]any) {
		return provider.agentRequestAt(t, i)
	}
	waitSaved := func(submissionID string) {
		require.Eventually(t, func() bool {
			kept, err := sqlite.GetTranscript(context.Background(), 7, "artifact", s.ID)
			return err == nil && kept != nil && strings.Contains(kept.SessionFile, `"submission_id":"`+submissionID+`"`)
		}, 10*time.Second, 20*time.Millisecond, "transcript save did not include %s", submissionID)
	}

	first := send(s, "sub-1", "same prompt", nil, refsA(0))
	rawFirst, messagesFirst := requestAt(0)
	assert.Equal(t, 1, strings.Count(rawFirst, baseA), "first image reaches provider exactly once")
	assert.Equal(t, 1, strings.Count(rawFirst, "CSV_FIRST_MARKER"), "first CSV reaches provider exactly once")
	assert.NotContains(t, rawFirst, "CSV_SECOND_MARKER")
	role, count := referenceMessageRoleFor(messagesFirst, "CSV_FIRST_MARKER")
	assert.Equal(t, "tool", role)
	assert.Equal(t, 1, count)
	assert.Equal(t, []string{"att-png-a", "att-csv-a"}, referenceEchoAttachments(t, first.echo))
	assert.Equal(t, "sub-1", first.echo["submission_id"])
	assert.Equal(t, float64(1), first.echo["attachment_revision"])
	assert.Equal(t, false, first.echo["attachments_inherited"])
	for _, ev := range first.events {
		encoded, _ := json.Marshal(ev)
		assert.NotContains(t, string(encoded), "CSV_FIRST_MARKER")
		assert.NotContains(t, string(encoded), baseA)
	}
	state := s.AttachmentState()
	require.Len(t, state.Attachments, 2)
	assert.Equal(t, "att-png-a", state.Attachments[0].ID)
	assert.Equal(t, uint64(1), state.AttachmentRevision)
	waitSaved("sub-1")
	file, err := os.ReadFile(s.sessionFile)
	require.NoError(t, err)
	assert.Contains(t, string(file), `"customType":"jigsmith_attachments"`)
	assert.Contains(t, string(file), `"attachments":["att-png-a","att-csv-a"]`)
	assert.NotContains(t, string(file), baseA)
	assert.NotContains(t, string(file), "CSV_FIRST_MARKER")

	second := send(s, "sub-2", "same prompt", nil, refsB(1))
	rawSecond, messagesSecond := requestAt(1)
	assert.Equal(t, 1, strings.Count(rawSecond, baseB), "second image reaches provider exactly once")
	assert.Equal(t, 1, strings.Count(rawSecond, "CSV_SECOND_MARKER"))
	assert.NotContains(t, rawSecond, baseA, "old turn's files are not projected into the next turn")
	assert.NotContains(t, rawSecond, "CSV_FIRST_MARKER")
	role, count = referenceMessageRoleFor(messagesSecond, "CSV_SECOND_MARKER")
	assert.Equal(t, "tool", role)
	assert.Equal(t, 1, count)
	assert.Equal(t, []string{"att-png-b", "att-csv-b"}, referenceEchoAttachments(t, second.echo))
	assert.Equal(t, float64(2), second.echo["attachment_revision"])
	assert.Equal(t, false, second.echo["attachments_inherited"])
	waitSaved("sub-2")
	file, err = os.ReadFile(s.sessionFile)
	require.NoError(t, err)
	assert.Contains(t, string(file), `"attachments":["att-png-a","att-csv-a"]`)
	assert.Contains(t, string(file), `"attachments":["att-png-b","att-csv-b"]`)
	assert.NotContains(t, string(file), baseB)
	assert.NotContains(t, string(file), "CSV_SECOND_MARKER")

	// Reuse the active set with a large prompt, then compact and verify both
	// the custom entries and the current-turn projection survive.
	background := strings.Repeat("Background for the task. ", 3200)
	third := send(s, "sub-3", background, nil, refsB(2))
	rawThird, _ := requestAt(2)
	assert.Equal(t, 1, strings.Count(rawThird, "CSV_SECOND_MARKER"))
	assert.Equal(t, []string{"att-png-b", "att-csv-b"}, referenceEchoAttachments(t, third.echo))
	assert.Equal(t, float64(2), third.echo["attachment_revision"], "identical selection keeps revision")
	assert.Equal(t, true, third.echo["attachments_inherited"])
	waitSaved("sub-3")
	compactResp, err := s.roundTrip(context.Background(), map[string]any{"type": "compact"})
	require.NoError(t, err)
	var compactResult struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(compactResp, &compactResult))
	require.True(t, compactResult.Success, compactResult.Error)
	s.persistTranscript("artifact", 0, 0)
	kept, err := sqlite.GetTranscript(context.Background(), 7, "artifact", s.ID)
	require.NoError(t, err)
	require.NotNil(t, kept)
	assert.Contains(t, kept.SessionFile, `"submission_id":"sub-1"`)
	assert.Contains(t, kept.SessionFile, `"submission_id":"sub-2"`)
	assert.Contains(t, kept.SessionFile, `"submission_id":"sub-3"`)
	rows := ProjectSessionFile(kept.SessionFile)
	bySubmission := map[string]TranscriptMessage{}
	for _, row := range rows {
		if row.Role == "user" && row.SubmissionID != "" {
			bySubmission[row.SubmissionID] = row
		}
	}
	require.Len(t, bySubmission["sub-1"].Attachments, 2)
	assert.Equal(t, "att-png-a", bySubmission["sub-1"].Attachments[0].ID)
	assert.Equal(t, "att-csv-b", bySubmission["sub-2"].Attachments[1].ID)
	assert.True(t, bySubmission["sub-3"].AttachmentsInherited)
	require.Len(t, bySubmission["sub-3"].Attachments, 2)
	assert.Equal(t, "att-csv-b", bySubmission["sub-3"].Attachments[1].ID)

	// A fresh process starts empty and never reuses earlier History by itself.
	closeReferenceSession(t, m, s)
	resumed := createReferenceSession(t, m, s.ID)
	state = resumed.AttachmentState()
	assert.Empty(t, state.Attachments)
	assert.Zero(t, state.AttachmentRevision)
	requestsBefore := provider.agentCount()
	cold := send(resumed, "sub-cold", "follow up without files", nil, nil)
	require.Eventually(t, func() bool {
		return provider.agentCount() > requestsBefore
	}, 10*time.Second, 10*time.Millisecond)
	rawCold, _ := requestAt(requestsBefore)
	for _, forbidden := range []string{baseA, baseB, "CSV_FIRST_MARKER", "CSV_SECOND_MARKER"} {
		assert.NotContains(t, rawCold, forbidden)
	}
	_, hasAttachments := cold.echo["attachments"]
	assert.False(t, hasAttachments, "legacy follow-up has no attachment echo")
	assert.Empty(t, resumed.AttachmentState().Attachments)

	// Closing the resumed process waits for its final save before releasing
	// the conversation; History keeps earlier bindings and the cold turn no
	// longer projects or claims any files.
	closeReferenceSession(t, m, resumed)
	final, err := sqlite.GetTranscript(context.Background(), 7, "artifact", s.ID)
	require.NoError(t, err)
	require.NotNil(t, final)
	assert.Contains(t, final.SessionFile, "follow up without files")
	for _, forbidden := range []string{baseA, baseB, "CSV_FIRST_MARKER", "CSV_SECOND_MARKER"} {
		assert.NotContains(t, final.SessionFile, forbidden)
	}
	history := ProjectSessionFile(final.SessionFile)
	bySubmission = map[string]TranscriptMessage{}
	var lastUser TranscriptMessage
	for _, row := range history {
		if row.Role != "user" {
			continue
		}
		lastUser = row
		if row.SubmissionID != "" {
			bySubmission[row.SubmissionID] = row
		}
	}
	require.Len(t, bySubmission["sub-1"].Attachments, 2)
	require.Len(t, bySubmission["sub-2"].Attachments, 2)
	assert.Contains(t, lastUser.Text, "follow up without files")
	assert.Empty(t, lastUser.Attachments)
	assert.False(t, lastUser.AttachmentsInherited)
}
