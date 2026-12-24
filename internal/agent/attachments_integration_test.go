package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func tinyPNG(t *testing.T, c color.RGBA) []byte {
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

// TestRealPiAttachmentLifecycle exercises the shipping Pi runtime with a
// loopback mock provider: staging, one-use manifest, accepted-prompt anchor,
// source-context coexistence, echo metadata, active state, compaction, resume
// and explicit reuse. No raw uploaded bytes may appear in the session file or
// SSE event stream.
func TestRealPiAttachmentLifecycle(t *testing.T) {
	pi, err := exec.LookPath("pi")
	if err != nil {
		t.Skip("pi is not installed")
	}
	m := newLimitedManager(t)
	m.cfg.PiBin = pi

	var mu sync.Mutex
	source, revision := "PRIVATE-SOURCE-r1", "r1"
	var requests []string
	var requestMessages [][]map[string]any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		grant := m.cfg.Credentials.Resolve(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if grant == nil || grant.Scope().OwnerID != 7 || grant.Scope().ArtifactID != "artifact" || grant.Scope().Library || !strings.HasPrefix(r.URL.Path, "/api/artifacts/artifact") {
			http.Error(w, "forbidden", 403)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/assets") {
			fmt.Fprint(w, `{"assets":[]}`)
			return
		}
		data := map[string]any{"id": "artifact", "title": "Title", "source_revision": revision}
		if r.URL.Query().Get("body") == "true" {
			data["body"] = source
		}
		json.NewEncoder(w).Encode(data)
	}))
	defer api.Close()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		_, _ = body.ReadFrom(r.Body)
		mu.Lock()
		requests = append(requests, body.String())
		var request struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.Unmarshal(body.Bytes(), &request)
		requestMessages = append(requestMessages, request.Messages)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"reply\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"Mock response.\"},\"finish_reason\":null}]}\n\n")
		fmt.Fprint(w, "data: {\"id\":\"reply\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer provider.Close()
	m.cfg.APIBaseURL, m.cfg.MockLLMURL = api.URL, provider.URL
	require.NoError(t, m.st.(*store.SQLiteStore).PutArtifact(context.Background(), &store.Artifact{ID: "artifact", OwnerID: 7, Title: "T", SourceBlobID: "body", Tier: 1}))

	create := func(resume string) *Session {
		s, err := m.Create(context.Background(), CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test", ResumeSessionID: resume})
		require.NoError(t, err)
		return s
	}
	type sendResult struct {
		events []map[string]any
	}
	drainReplay := func(s *Session, events <-chan StreamEvent, count int) {
		deadline := time.After(5 * time.Second)
		for i := 0; i < count; i++ {
			select {
			case <-events:
			case <-deadline:
				t.Fatal("replay did not drain")
			}
		}
	}
	send := func(s *Session, text string, admission ResolvedAttachmentSet) sendResult {
		s.mu.Lock()
		replayCount := len(s.backlog)
		s.mu.Unlock()
		events, unsubscribe, _ := s.Subscribe()
		defer unsubscribe()
		drainReplay(s, events, replayCount)
		require.NoError(t, s.PromptHeldToAttachments(context.Background(), false, func() (bool, error) { return false, nil },
			true, text, nil, nil, "", admission))
		var result sendResult
		deadline := time.After(20 * time.Second)
		for {
			select {
			case event := <-events:
				var ev map[string]any
				require.NoError(t, json.Unmarshal(event.Data, &ev))
				result.events = append(result.events, ev)
				if ev["type"] == "agent_settled" {
					return result
				}
			case <-deadline:
				t.Fatal("Pi never settled")
			}
		}
	}
	requestAt := func(i int) (string, []map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		require.Greater(t, len(requests), i)
		return requests[i], requestMessages[i]
	}
	eventOf := func(events []map[string]any, tell func(map[string]any) bool) map[string]any {
		for _, ev := range events {
			if tell(ev) {
				return ev
			}
		}
		return nil
	}
	userEcho := func(events []map[string]any) map[string]any {
		ev := eventOf(events, func(ev map[string]any) bool {
			msg, _ := ev["message"].(map[string]any)
			return ev["type"] == "message_end" && msg != nil && msg["role"] == "user"
		})
		require.NotNil(t, ev)
		return ev["message"].(map[string]any)
	}
	attachmentEvent := func(events []map[string]any) map[string]any {
		return eventOf(events, func(ev map[string]any) bool { return ev["type"] == "exhibit_attachments" })
	}
	messageRoleFor := func(messages []map[string]any, marker string) (string, int) {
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
	imageA := tinyPNG(t, color.RGBA{255, 0, 0, 255})
	imageB := tinyPNG(t, color.RGBA{0, 255, 0, 255})
	baseA, baseB := base64.StdEncoding.EncodeToString(imageA), base64.StdEncoding.EncodeToString(imageB)
	csvFirst := []byte("name,value\nfirst,1\nCSV_FIRST_MARKER\n")
	csvThird := []byte("name,value\nthird,3\nCSV_THIRD_MARKER\n")
	attachA := ResolvedAttachment{ID: "att-a", Name: "red screen.png", MimeType: "image/png", Size: int64(len(imageA)), Data: imageA}
	attachCSV := ResolvedAttachment{ID: "att-csv", Name: "first.csv", MimeType: "text/csv", Size: int64(len(csvFirst)), Data: csvFirst}
	attachB := ResolvedAttachment{ID: "att-b", Name: "green screen.png", MimeType: "image/png", Size: int64(len(imageB)), Data: imageB}
	attachCSV3 := ResolvedAttachment{ID: "att-csv3", Name: "third.csv", MimeType: "text/csv", Size: int64(len(csvThird)), Data: csvThird}

	s := create("")
	first := send(s, "first prompt", AttachmentAdmission{Attachments: []ResolvedAttachment{attachA, attachCSV}})
	rawFirst, messagesFirst := requestAt(0)
	assert.Equal(t, 1, strings.Count(rawFirst, baseA), "the image reaches the provider exactly once")
	assert.Equal(t, 1, strings.Count(rawFirst, "CSV_FIRST_MARKER"))
	role, count := messageRoleFor(messagesFirst, "CSV_FIRST_MARKER")
	assert.Equal(t, "tool", role)
	assert.Equal(t, 1, count)
	role, count = messageRoleFor(messagesFirst, "PRIVATE-SOURCE-")
	assert.Equal(t, "tool", role)
	assert.Equal(t, 1, count)
	foundUser := false
	for _, message := range messagesFirst {
		if message["role"] == "user" {
			raw, _ := json.Marshal(message)
			if strings.Contains(string(raw), "first prompt") {
				foundUser = true
				assert.NotContains(t, string(raw), "CSV_FIRST_MARKER")
				assert.NotContains(t, string(raw), "first.csv")
			}
		}
	}
	assert.True(t, foundUser)
	echo := userEcho(first.events)
	assert.Equal(t, "first prompt", echo["content"].([]any)[0].(map[string]any)["text"])
	require.NotNil(t, echo["attachments"])
	assert.NotEmpty(t, echo["turn_id"])
	assert.Equal(t, false, echo["inherited"])
	firstTurnID := echo["turn_id"].(string)
	attachmentsEcho, _ := json.Marshal(echo["attachments"])
	assert.Contains(t, string(attachmentsEcho), `"id":"att-a"`)
	assert.Contains(t, string(attachmentsEcho), `"name":"red screen.png"`)
	ev := attachmentEvent(first.events)
	require.NotNil(t, ev)
	assert.Equal(t, float64(1), ev["attachment_revision"])
	active := s.ActiveAttachments()
	assert.Equal(t, uint64(1), active.AttachmentRevision)
	require.Len(t, active.Attachments, 2)
	assert.Equal(t, "att-a", active.Attachments[0].ID)
	file, err := os.ReadFile(s.sessionFile)
	require.NoError(t, err)
	assert.Contains(t, string(file), `"customType":"exhibit_attachments"`)
	assert.NotContains(t, string(file), baseA)
	assert.NotContains(t, string(file), "CSV_FIRST_MARKER")
	for _, raw := range first.events {
		encoded, _ := json.Marshal(raw)
		assert.NotContains(t, string(encoded), baseA)
		assert.NotContains(t, string(encoded), "CSV_FIRST_MARKER")
	}

	secondAttachment := attachCSV
	secondAttachment.ID = "att-csv"
	second := send(s, "second prompt", AttachmentAdmission{Attachments: []ResolvedAttachment{attachA, secondAttachment}, Inherited: true})
	rawSecond, messagesSecond := requestAt(1)
	assert.Equal(t, 1, strings.Count(rawSecond, baseA))
	assert.Equal(t, 1, strings.Count(rawSecond, "CSV_FIRST_MARKER"))
	role, count = messageRoleFor(messagesSecond, "CSV_FIRST_MARKER")
	assert.Equal(t, "tool", role)
	assert.Equal(t, 1, count)
	echo = userEcho(second.events)
	assert.Equal(t, true, echo["inherited"])
	assert.NotEqual(t, firstTurnID, echo["turn_id"])
	assert.Nil(t, attachmentEvent(second.events), "an unchanged active set is not republished")
	assert.Equal(t, uint64(1), s.ActiveAttachments().AttachmentRevision)

	third := send(s, "second prompt", AttachmentAdmission{Attachments: []ResolvedAttachment{attachB, attachCSV3}})
	rawThird, messagesThird := requestAt(2)
	assert.Equal(t, 1, strings.Count(rawThird, baseB))
	assert.Equal(t, 0, strings.Count(rawThird, baseA))
	assert.Equal(t, 1, strings.Count(rawThird, "CSV_THIRD_MARKER"))
	assert.Equal(t, 0, strings.Count(rawThird, "CSV_FIRST_MARKER"))
	role, _ = messageRoleFor(messagesThird, "CSV_THIRD_MARKER")
	assert.Equal(t, "tool", role)
	assert.Equal(t, uint64(2), s.ActiveAttachments().AttachmentRevision)
	ev = attachmentEvent(third.events)
	require.NotNil(t, ev)
	assert.Equal(t, float64(2), ev["attachment_revision"])

	// Give Pi enough user-authored history to exceed the retained tail, then
	// compact explicitly and ensure the next attachment set still projects.
	require.NoError(t, s.PromptIdle(context.Background(), strings.Repeat("User-authored background for compaction. ", 3500), nil, nil, ""))
	waitSettle := func() {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			s.mu.Lock()
			streaming := s.streaming
			s.mu.Unlock()
			if !streaming {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("long prompt did not settle")
	}
	waitSettle()
	response, err := s.roundTrip(context.Background(), map[string]any{"type": "compact"})
	require.NoError(t, err)
	var compactResult struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(response, &compactResult))
	require.True(t, compactResult.Success, compactResult.Error)
	beforeCompactReq := len(requests)
	csvCompact := []byte("name,value\ncompact,4\nCSV_COMPACT_MARKER\n")
	attachCompact := ResolvedAttachment{ID: "att-csv-compact", Name: "compact.csv", MimeType: "text/csv", Size: int64(len(csvCompact)), Data: csvCompact}
	fourth := send(s, "after compaction", AttachmentAdmission{Attachments: []ResolvedAttachment{attachA, attachCompact}})
	rawFourth, messagesFourth := requestAt(beforeCompactReq)
	assert.Equal(t, 1, strings.Count(rawFourth, baseA))
	assert.Equal(t, 1, strings.Count(rawFourth, "CSV_COMPACT_MARKER"))
	role, _ = messageRoleFor(messagesFourth, "CSV_COMPACT_MARKER")
	assert.Equal(t, "tool", role)
	role, _ = messageRoleFor(messagesFourth, "PRIVATE-SOURCE-")
	assert.Equal(t, "tool", role)
	echo = userEcho(fourth.events)
	require.NotNil(t, echo["attachments"])
	assert.Len(t, echo["attachments"].([]any), 2)

	// Persist, close and resume. Old custom entries are not auto-projected;
	// explicit reuse supplies the chosen file again.
	s.persistTranscript("artifact", 0, 0)
	id := s.ID
	m.Close(7, id)
	<-s.Done()
	waitForConversationRelease(t, m, id)
	kept, err := m.st.GetTranscript(context.Background(), 7, "artifact", id)
	require.NoError(t, err)
	projected := ProjectSessionFile(kept.SessionFile)
	userRows := 0
	for _, row := range projected {
		if row.Role == "user" {
			userRows++
		}
	}
	assert.GreaterOrEqual(t, userRows, 4)
	assert.NotContains(t, kept.SessionFile, baseA)
	assert.NotContains(t, kept.SessionFile, "CSV_COMPACT_MARKER")
	assert.Contains(t, kept.SessionFile, `"customType":"exhibit_attachments"`)

	resumed := create(id)
	assert.Zero(t, resumed.ActiveAttachments().AttachmentRevision)
	before := len(requests)
	noReuse := send(resumed, "after resume without reuse", AttachmentAdmission{Attachments: []ResolvedAttachment{}})
	rawNoReuse, messagesNoReuse := requestAt(before)
	for _, marker := range []string{"CSV_FIRST_MARKER", "CSV_THIRD_MARKER", "CSV_COMPACT_MARKER"} {
		assert.Equal(t, 0, strings.Count(rawNoReuse, marker), marker)
	}
	assert.Equal(t, 0, strings.Count(rawNoReuse, baseA))
	assert.Equal(t, 0, strings.Count(rawNoReuse, baseB))
	assert.NotNil(t, userEcho(noReuse.events)["attachments"])
	_ = messagesNoReuse

	// Explicit reuse after resume: CSV_FIRST only, no old image.
	reuse := send(resumed, "reuse first csv", AttachmentAdmission{Attachments: []ResolvedAttachment{attachCSV}})
	rawReuse, messagesReuse := requestAt(before + 1)
	assert.Equal(t, 1, strings.Count(rawReuse, "CSV_FIRST_MARKER"))
	assert.Equal(t, 0, strings.Count(rawReuse, "CSV_THIRD_MARKER"))
	assert.Equal(t, 0, strings.Count(rawReuse, baseA))
	role, count = messageRoleFor(messagesReuse, "CSV_FIRST_MARKER")
	assert.Equal(t, "tool", role)
	assert.Equal(t, 1, count)
	assert.Equal(t, uint64(1), resumed.ActiveAttachments().AttachmentRevision)
	ev = attachmentEvent(reuse.events)
	require.NotNil(t, ev)
	echo = userEcho(reuse.events)
	assert.Equal(t, false, echo["inherited"])
	assert.NotEqual(t, firstTurnID, echo["turn_id"])
	resumed.persistTranscript("artifact", 0, 0)
	m.Close(7, resumed.ID)
	<-resumed.Done()
	waitForConversationRelease(t, m, resumed.ID)
	require.Eventually(t, func() bool {
		_, err := os.Stat(resumed.workDir)
		return os.IsNotExist(err)
	}, 3*time.Second, 10*time.Millisecond, "session scratch, including staged attachments, is removed")
}
