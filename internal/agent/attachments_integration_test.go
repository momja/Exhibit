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
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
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
	requestCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(requests)
	}
	sqlite := m.st.(*store.SQLiteStore)
	stage := func(sessionID string, attachments ...ResolvedAttachment) {
		uploads := make([]store.NewAttachment, 0, len(attachments))
		for _, attachment := range attachments {
			uploads = append(uploads, store.NewAttachment{
				ID: attachment.ID, Name: attachment.Name, MIMEType: attachment.MimeType,
				Size: attachment.Size, BlobID: "blob-" + attachment.ID,
			})
		}
		require.NoError(t, sqlite.StageAttachments(context.Background(), 7, "artifact", sessionID, uploads, time.Now().Add(time.Hour)))
	}
	persist := func(s *Session) {
		s.persistTranscript("artifact", 0, 0)
	}
	listTurns := func(sessionID string) []store.AttachmentTurn {
		turns, err := sqlite.ListAttachmentTurns(context.Background(), 7, "artifact", sessionID)
		require.NoError(t, err)
		return turns
	}
	summaryIDs := func(summaries []store.AttachmentSummary) []string {
		ids := make([]string, 0, len(summaries))
		for _, summary := range summaries {
			ids = append(ids, summary.ID)
		}
		return ids
	}
	checkTurn := func(turn store.AttachmentTurn, inherited bool, ids ...string) {
		assert.Equal(t, inherited, turn.Inherited)
		assert.Equal(t, append([]string{}, ids...), summaryIDs(turn.Attachments))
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
	stage(s.ID, attachA, attachCSV)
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
	for _, message := range messagesFirst {
		if message["role"] == "system" {
			raw, _ := json.Marshal(message)
			assert.NotContains(t, string(raw), "CSV_FIRST_MARKER")
			assert.NotContains(t, string(raw), "first.csv")
			assert.NotContains(t, string(raw), baseA)
		}
	}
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
	assert.Empty(t, attachmentFiles(t, s), "projection removes scratch copies once loaded")
	persist(s)
	turns := listTurns(s.ID)
	require.Len(t, turns, 1)
	assert.Equal(t, firstTurnID, turns[0].TurnID)
	assert.NotEmpty(t, turns[0].Anchor)
	checkTurn(turns[0], false, "att-a", "att-csv")
	require.Len(t, turns[0].Attachments, 2)
	assert.Equal(t, "red screen.png", turns[0].Attachments[0].Name)
	assert.Equal(t, "first.csv", turns[0].Attachments[1].Name)
	records, err := sqlite.ListAttachments(context.Background(), 7, "artifact", s.ID)
	require.NoError(t, err)
	require.Len(t, records, 2)
	for _, record := range records {
		assert.Equal(t, store.AttachmentSaved, record.Status)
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
	secondTurnID := echo["turn_id"].(string)
	assert.NotEqual(t, firstTurnID, secondTurnID)
	assert.Nil(t, attachmentEvent(second.events), "an unchanged active set is not republished")
	assert.Equal(t, uint64(1), s.ActiveAttachments().AttachmentRevision)
	persist(s)
	turns = listTurns(s.ID)
	require.Len(t, turns, 2)
	assert.Equal(t, secondTurnID, turns[1].TurnID)
	checkTurn(turns[1], true, "att-a", "att-csv")
	records, err = sqlite.ListAttachments(context.Background(), 7, "artifact", s.ID)
	require.NoError(t, err)
	assert.Len(t, records, 2, "inherited reuse creates no second upload record")

	stage(s.ID, attachB, attachCSV3)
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
	thirdTurnID := userEcho(third.events)["turn_id"].(string)
	persist(s)
	turns = listTurns(s.ID)
	require.Len(t, turns, 3)
	assert.Equal(t, thirdTurnID, turns[2].TurnID)
	checkTurn(turns[2], false, "att-b", "att-csv3")
	records, err = sqlite.ListAttachments(context.Background(), 7, "artifact", s.ID)
	require.NoError(t, err)
	assert.Len(t, records, 4)

	// An explicit empty admission clears the live set and leaves a turn entry.
	clear := send(s, "clear attachments", AttachmentAdmission{Attachments: []ResolvedAttachment{}})
	rawClear, _ := requestAt(3)
	for _, marker := range []string{"CSV_FIRST_MARKER", "CSV_THIRD_MARKER"} {
		assert.Zero(t, strings.Count(rawClear, marker), marker)
	}
	assert.Zero(t, strings.Count(rawClear, baseA))
	assert.Zero(t, strings.Count(rawClear, baseB))
	echo = userEcho(clear.events)
	require.NotNil(t, echo["attachments"])
	assert.Empty(t, echo["attachments"].([]any))
	assert.Equal(t, false, echo["inherited"])
	assert.Equal(t, uint64(3), s.ActiveAttachments().AttachmentRevision)
	assert.Empty(t, s.ActiveAttachments().Attachments)
	ev = attachmentEvent(clear.events)
	require.NotNil(t, ev)
	assert.Equal(t, float64(3), ev["attachment_revision"])
	assert.Empty(t, attachmentFiles(t, s), "replacing the set deletes the old scratch files")
	clearTurnID := echo["turn_id"].(string)
	persist(s)
	turns = listTurns(s.ID)
	require.Len(t, turns, 4)
	assert.Equal(t, clearTurnID, turns[3].TurnID)
	checkTurn(turns[3], false)

	// A stale expected revision fails admission without touching Pi or state.
	beforeFailed := requestCount()
	staleRevision := uint64(2)
	err = s.PromptIdleAttachments(context.Background(), "must not send", nil, nil, "", AttachmentAdmission{
		Attachments:      []ResolvedAttachment{{ID: "att-stale", Name: "stale.txt", MimeType: "text/plain", Size: 1, Data: []byte("x")}},
		ExpectedRevision: &staleRevision,
	})
	require.ErrorIs(t, err, ErrAttachmentsChanged)
	assert.Equal(t, beforeFailed, requestCount())
	assert.Equal(t, uint64(3), s.ActiveAttachments().AttachmentRevision)
	assert.Empty(t, attachmentFiles(t, s), "a refused admission leaves no scratch")

	// Give Pi enough user-authored history to exceed the retained tail, then
	// compact explicitly and ensure the next attachment set still projects.
	// Multiple user turns let compaction drop older history while the
	// conservative text budget still leaves room for the retained tail.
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
	for range 4 {
		require.NoError(t, s.PromptIdle(context.Background(), strings.Repeat("background", 2000), nil, nil, ""))
		waitSettle()
	}
	response, err := s.roundTrip(context.Background(), map[string]any{"type": "compact"})
	require.NoError(t, err)
	var compactResult struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(response, &compactResult))
	require.True(t, compactResult.Success, compactResult.Error)
	beforeCompactReq := requestCount()
	csvCompact := []byte("name,value\ncompact,4\nCSV_COMPACT_MARKER\n")
	attachCompact := ResolvedAttachment{ID: "att-csv-compact", Name: "compact.csv", MimeType: "text/csv", Size: int64(len(csvCompact)), Data: csvCompact}
	stage(s.ID, attachCompact)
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
	assert.Equal(t, uint64(4), s.ActiveAttachments().AttachmentRevision)
	fourthTurnID := echo["turn_id"].(string)
	persist(s)
	turns = listTurns(s.ID)
	require.Len(t, turns, 5)
	assert.Equal(t, fourthTurnID, turns[4].TurnID)
	checkTurn(turns[4], false, "att-a", "att-csv-compact")

	// Persist, close and resume. Old custom entries are not auto-projected;
	// explicit reuse supplies the chosen file again.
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
	before := requestCount()
	noReuse := send(resumed, "after resume without reuse", AttachmentAdmission{Attachments: []ResolvedAttachment{}})
	rawNoReuse, _ := requestAt(before)
	for _, marker := range []string{"CSV_FIRST_MARKER", "CSV_THIRD_MARKER", "CSV_COMPACT_MARKER"} {
		assert.Equal(t, 0, strings.Count(rawNoReuse, marker), marker)
	}
	assert.Equal(t, 0, strings.Count(rawNoReuse, baseA))
	assert.Equal(t, 0, strings.Count(rawNoReuse, baseB))
	echo = userEcho(noReuse.events)
	require.NotNil(t, echo["attachments"])
	assert.Empty(t, echo["attachments"].([]any))
	noReuseTurnID := echo["turn_id"].(string)
	persist(resumed)
	turns = listTurns(resumed.ID)
	require.Len(t, turns, 6)
	assert.Equal(t, noReuseTurnID, turns[5].TurnID)
	checkTurn(turns[5], false)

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
	reuseTurnID := echo["turn_id"].(string)
	assert.NotEqual(t, firstTurnID, reuseTurnID)
	persist(resumed)
	turns = listTurns(resumed.ID)
	require.Len(t, turns, 7)
	assert.Equal(t, reuseTurnID, turns[6].TurnID)
	checkTurn(turns[6], false, "att-csv")
	// Reuse bound the same saved upload record; no new upload or duplicate row.
	records, err = sqlite.ListAttachments(context.Background(), 7, "artifact", resumed.ID)
	require.NoError(t, err)
	assert.Len(t, records, 5)
	for _, record := range records {
		assert.Equal(t, store.AttachmentSaved, record.Status)
	}
	seenTurns := map[string]bool{}
	for _, turn := range turns {
		assert.NotEmpty(t, turn.TurnID)
		assert.False(t, seenTurns[turn.TurnID], "each accepted turn binds once")
		seenTurns[turn.TurnID] = true
		for _, summary := range turn.Attachments {
			assert.NotEmpty(t, summary.ID)
			assert.NotEmpty(t, summary.Name)
			assert.False(t, summary.Unavailable)
		}
	}
	m.Close(7, resumed.ID)
	<-resumed.Done()
	waitForConversationRelease(t, m, resumed.ID)
	require.Eventually(t, func() bool {
		_, err := os.Stat(resumed.workDir)
		return os.IsNotExist(err)
	}, 3*time.Second, 10*time.Millisecond, "session scratch, including staged attachments, is removed")
}

// attachmentMockProvider serves both the mock agent provider and, when a
// guardrail is configured, the guardrail's screening model. It records only
// agent requests separately so a blocked screen can never be mistaken for a
// provider turn.
type attachmentMockProvider struct {
	mu            sync.Mutex
	agentRequests []string
	guardRequests []string
	blockMarker   string
	guardReply    string

	// guardEntered receives one signal when a guard screen starts; the handler
	// then waits for guardRelease to close before answering.
	guardEntered  chan struct{}
	guardRelease  chan struct{}
	guardAnswered chan struct{}

	// rejectMarker makes an agent request containing it fail with HTTP 400
	// echoing the marker back in the provider error body.
	rejectMarker string

	// Source-read controls for the delayed source-preparation regression.
	sourceRevision string
	sourceReads    int
	sourceGate     chan struct{}
	sourceEntered  chan struct{}

	// agentHandler, when set, answers non-guard agent requests after the
	// request body has been recorded, letting a regression script a tool loop.
	agentHandler func(w http.ResponseWriter, r *http.Request, raw string)

	// artifactState backs the harness state API for tool-loop regressions.
	artifactState map[string]string
	stateWrites   []map[string]string
}

func (p *attachmentMockProvider) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		_, _ = body.ReadFrom(r.Body)
		raw := body.String()
		var request struct {
			Stream   bool             `json:"stream"`
			Messages []map[string]any `json:"messages"`
		}
		_ = json.Unmarshal(body.Bytes(), &request)
		isGuard := strings.Contains(raw, "usage-policy screen")
		content := "Mock response."
		status := http.StatusOK
		if isGuard {
			p.mu.Lock()
			p.guardRequests = append(p.guardRequests, raw)
			marker := p.blockMarker
			reply := p.guardReply
			entered := p.guardEntered
			release := p.guardRelease
			answered := p.guardAnswered
			p.mu.Unlock()
			if answered != nil {
				defer func() {
					select {
					case answered <- struct{}{}:
					default:
					}
				}()
			}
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
			if marker != "" && strings.Contains(raw, marker) {
				content = "BLOCK"
			}
			if strings.Contains(raw, "GUARD_FAIL_MARKER") {
				content = "NOT_A_VERDICT"
			}
			if reply != "" && strings.Contains(raw, reply) {
				content = reply
			}
		} else {
			p.mu.Lock()
			p.agentRequests = append(p.agentRequests, raw)
			reject := p.rejectMarker != "" && strings.Contains(raw, p.rejectMarker)
			marker := p.rejectMarker
			handler := p.agentHandler
			p.mu.Unlock()
			if reject {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprintf(w, `{"error":{"message":"provider rejected attachment: %s"}}`, marker)
				return
			}
			if handler != nil {
				handler(w, r, raw)
				return
			}
		}
		if request.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"id\":\"reply\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q},\"finish_reason\":null}]}\n\n", content)
			fmt.Fprint(w, "data: {\"id\":\"reply\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "reply", "object": "chat.completion",
			"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": content}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}
}

func newAttachmentRealPiHarness(t *testing.T) (*Manager, *attachmentMockProvider) {
	t.Helper()
	pi, err := exec.LookPath("pi")
	if err != nil {
		t.Skip("pi is not installed")
	}
	m := newLimitedManager(t)
	m.cfg.PiBin = pi
	provider := &attachmentMockProvider{}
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
		if strings.HasSuffix(r.URL.Path, "/state") {
			switch r.Method {
			case http.MethodPut:
				var body struct {
					Key   string `json:"key"`
					Value string `json:"value"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				provider.mu.Lock()
				if provider.artifactState == nil {
					provider.artifactState = map[string]string{}
				}
				provider.artifactState[body.Key] = body.Value
				provider.stateWrites = append(provider.stateWrites, map[string]string{"key": body.Key, "value": body.Value})
				provider.mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
				return
			default:
				provider.mu.Lock()
				state := make(map[string]string, len(provider.artifactState))
				for key, value := range provider.artifactState {
					state[key] = value
				}
				provider.mu.Unlock()
				_ = json.NewEncoder(w).Encode(state)
				return
			}
		}
		bodyRead := r.URL.Query().Get("body") == "true"
		provider.mu.Lock()
		revision := provider.sourceRevision
		if revision == "" {
			revision = "r1"
		}
		gate, entered := provider.sourceGate, provider.sourceEntered
		if bodyRead {
			provider.sourceReads++
		}
		provider.mu.Unlock()
		if bodyRead && gate != nil {
			if entered != nil {
				select {
				case entered <- struct{}{}:
				default:
				}
			}
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		data := map[string]any{"id": "artifact", "title": "Title", "source_revision": revision}
		if bodyRead {
			data["body"] = "PRIVATE-SOURCE"
		}
		_ = json.NewEncoder(w).Encode(data)
	}))
	t.Cleanup(api.Close)
	llm := httptest.NewServer(provider.handler(t))
	t.Cleanup(llm.Close)
	m.cfg.APIBaseURL, m.cfg.MockLLMURL = api.URL, llm.URL
	require.NoError(t, m.st.(*store.SQLiteStore).PutArtifact(context.Background(), &store.Artifact{ID: "artifact", OwnerID: 7, Title: "T", SourceBlobID: "body", Tier: 1}))
	return m, provider
}

func (p *attachmentMockProvider) seedArtifactState(key, value string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.artifactState == nil {
		p.artifactState = map[string]string{}
	}
	p.artifactState[key] = value
}

func (p *attachmentMockProvider) stateWriteRecords() []map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]map[string]string, len(p.stateWrites))
	for i, record := range p.stateWrites {
		out[i] = map[string]string{"key": record["key"], "value": record["value"]}
	}
	return out
}

func (p *attachmentMockProvider) agentCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.agentRequests)
}

func (p *attachmentMockProvider) agentRequest(t *testing.T, index int) string {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	require.Greater(t, len(p.agentRequests), index)
	return p.agentRequests[index]
}

func (p *attachmentMockProvider) guardCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.guardRequests)
}

func (p *attachmentMockProvider) sourceReadCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sourceReads
}

func (p *attachmentMockProvider) delayNextSourceRead() (entered chan struct{}, release func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sourceRevision = "r2"
	entered = make(chan struct{}, 1)
	gate := make(chan struct{})
	p.sourceGate, p.sourceEntered = gate, entered
	var once sync.Once
	return entered, func() { once.Do(func() { close(gate) }) }
}

func stageRealAttachmentUploads(t *testing.T, m *Manager, sessionID string, attachments ...ResolvedAttachment) {
	t.Helper()
	uploads := make([]store.NewAttachment, 0, len(attachments))
	for _, attachment := range attachments {
		uploads = append(uploads, store.NewAttachment{
			ID: attachment.ID, Name: attachment.Name, MIMEType: attachment.MimeType,
			Size: attachment.Size, BlobID: "blob-" + attachment.ID,
		})
	}
	require.NoError(t, m.st.(*store.SQLiteStore).StageAttachments(context.Background(), 7, "artifact", sessionID, uploads, time.Now().Add(time.Hour)))
}

// sendAttachmentPrompt waits for the accepted turn's settle and returns its
// event stream, draining replay first.
func sendAttachmentPrompt(t *testing.T, s *Session, text string, admission ResolvedAttachmentSet) []map[string]any {
	t.Helper()
	s.mu.Lock()
	replayCount := len(s.backlog)
	s.mu.Unlock()
	events, unsubscribe, _ := s.Subscribe()
	defer unsubscribe()
	deadline := time.After(5 * time.Second)
	for i := 0; i < replayCount; i++ {
		select {
		case <-events:
		case <-deadline:
			t.Fatal("replay did not drain")
		}
	}
	require.NoError(t, s.PromptHeldToAttachments(context.Background(), false, func() (bool, error) { return false, nil },
		true, text, nil, nil, "", admission))
	var out []map[string]any
	deadline = time.After(20 * time.Second)
	for {
		select {
		case event := <-events:
			var ev map[string]any
			require.NoError(t, json.Unmarshal(event.Data, &ev))
			out = append(out, ev)
			if ev["type"] == "agent_settled" {
				return out
			}
		case <-deadline:
			t.Fatal("Pi never settled")
		}
	}
}

func TestRealPiAttachmentProjectionFailureAbortsWithoutSendingOrLeaking(t *testing.T) {
	m, provider := newAttachmentRealPiHarness(t)
	ctx := context.Background()
	s, err := m.Create(ctx, CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"})
	require.NoError(t, err)
	bad := ResolvedAttachment{ID: "bad-text", Name: "bad.txt", MimeType: "text/plain", Size: 2, Data: []byte{0xff, 0xfe}}
	stageRealAttachmentUploads(t, m, s.ID, bad)

	s.mu.Lock()
	replayCount := len(s.backlog)
	s.mu.Unlock()
	events, unsubscribe, _ := s.Subscribe()
	defer unsubscribe()
	for i := 0; i < replayCount; i++ {
		<-events
	}
	const projectionTurnID = "projection-failure-turn"
	require.NoError(t, s.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
		true, "project bad text", nil, nil, "", AttachmentAdmission{TurnID: projectionTurnID, Attachments: []ResolvedAttachment{bad}}))

	var failure map[string]any
	var settled bool
	deadline := time.After(10 * time.Second)
	for failure == nil || !settled {
		select {
		case event := <-events:
			var ev map[string]any
			require.NoError(t, json.Unmarshal(event.Data, &ev))
			if ev["type"] == "extension_error" {
				failure = ev
			}
			if ev["type"] == "agent_settled" {
				settled = true
			}
		case <-deadline:
			t.Fatalf("projection failure did not settle visibly (error=%v settled=%v)", failure != nil, settled)
		}
	}
	assert.Equal(t, "attachment projection failed", failure["error"])
	assert.Equal(t, "projection", failure["attachment_failure"])
	assert.Equal(t, projectionTurnID, failure["turn_id"])
	assert.Equal(t, "failed", s.AttachmentTurnOutcome(projectionTurnID))
	assert.Zero(t, provider.agentCount(), "a failed projection must not reach the provider")

	s.persistTranscript("artifact", 0, 0)
	kept, err := m.st.GetTranscript(ctx, 7, "artifact", s.ID)
	require.NoError(t, err)
	require.NotNil(t, kept)
	failedRows := ProjectSessionFile(kept.SessionFile)
	var failedRow *TranscriptMessage
	for i := range failedRows {
		if failedRows[i].TurnID == projectionTurnID {
			failedRow = &failedRows[i]
			break
		}
	}
	require.NotNil(t, failedRow, "History keeps the accepted row with its failure marker")
	assert.Equal(t, "user", failedRow.Role)
	assert.Equal(t, "projection", failedRow.AttachmentFailure)
	assert.NotEmpty(t, failedRow.Attachments)

	// The failed turn's set must not be projected into a later plain prompt.
	plain := sendAttachmentPrompt(t, s, "plain prompt after failure", nil)
	require.Equal(t, 1, provider.agentCount())
	raw := provider.agentRequest(t, 0)
	assert.NotContains(t, raw, "bad.txt")
	assert.NotContains(t, raw, "//4=")
	assert.NotContains(t, raw, "project bad text\x00")
	foundUser := false
	for _, ev := range plain {
		if ev["type"] == "message_end" {
			if msg, ok := ev["message"].(map[string]any); ok && msg["role"] == "user" {
				foundUser = true
			}
		}
	}
	assert.True(t, foundUser)
}

func TestRealPiAttachmentGuardRefusalAndFailureDoNotSendOrLeak(t *testing.T) {
	m, provider := newAttachmentRealPiHarness(t)
	m.cfg.Guardrail = &Guardrail{Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"}
	provider.blockMarker = "BLOCKED_BY_POLICY"
	ctx := context.Background()
	s, err := m.Create(ctx, CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"})
	require.NoError(t, err)

	imageA := tinyPNG(t, color.RGBA{255, 0, 0, 255})
	baseA := base64.StdEncoding.EncodeToString(imageA)
	attachA := ResolvedAttachment{ID: "att-a", Name: "red.png", MimeType: "image/png", Size: int64(len(imageA)), Data: imageA}
	csv := []byte("name,value\nallowed,1\nALLOWED_CSV_MARKER\n")
	attachCSV := ResolvedAttachment{ID: "att-csv", Name: "allowed.csv", MimeType: "text/csv", Size: int64(len(csv)), Data: csv}
	stageRealAttachmentUploads(t, m, s.ID, attachA, attachCSV)
	_ = sendAttachmentPrompt(t, s, "first allowed prompt", AttachmentAdmission{Attachments: []ResolvedAttachment{attachA, attachCSV}})
	require.Equal(t, 1, provider.agentCount())
	firstRaw := provider.agentRequest(t, 0)
	assert.Equal(t, 1, strings.Count(firstRaw, baseA))
	assert.Equal(t, 1, strings.Count(firstRaw, "ALLOWED_CSV_MARKER"))
	require.GreaterOrEqual(t, provider.guardCount(), 1)
	activeBefore := s.ActiveAttachments()
	require.Len(t, activeBefore.Attachments, 2)

	blockedText := []byte("name,value\nblocked,1\nBLOCKED_BY_POLICY\n")
	attachBlocked := ResolvedAttachment{ID: "att-blocked", Name: "blocked.csv", MimeType: "text/csv", Size: int64(len(blockedText)), Data: blockedText}
	stageRealAttachmentUploads(t, m, s.ID, attachBlocked)
	guardBefore := provider.guardCount()
	require.ErrorIs(t, s.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
		true, "use blocked file", nil, nil, "", AttachmentAdmission{Attachments: []ResolvedAttachment{attachBlocked}}), ErrAttachmentGuardRefused)
	require.Greater(t, provider.guardCount(), guardBefore, "the guard screens the staged text")
	assert.Equal(t, 1, provider.agentCount(), "guard refusal never reaches the model")
	assert.Equal(t, activeBefore, s.ActiveAttachments(), "refused input leaves the accepted set alone")
	assert.Empty(t, attachmentFiles(t, s), "refused staging and already-projected scratch are both released")
	s.attachmentMu.Lock()
	assert.Nil(t, s.pendingAttachment)
	s.attachmentMu.Unlock()
	manifest := readAttachmentManifest(t, s)
	assert.Nil(t, manifest.Pending)

	// Guard screen failure (unparseable verdict) fails closed too.
	failText := []byte("name,value\nfail,1\nGUARD_FAIL_MARKER\n")
	attachFail := ResolvedAttachment{ID: "att-fail", Name: "fail.csv", MimeType: "text/csv", Size: int64(len(failText)), Data: failText}
	stageRealAttachmentUploads(t, m, s.ID, attachFail)
	require.ErrorIs(t, s.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
		true, "screen failure prompt", nil, nil, "", AttachmentAdmission{Attachments: []ResolvedAttachment{attachFail}}), ErrAttachmentGuardRefused)
	assert.Equal(t, 1, provider.agentCount(), "guard failure never reaches the model")
	assert.Equal(t, activeBefore, s.ActiveAttachments())
	assert.Empty(t, attachmentFiles(t, s))
	s.attachmentMu.Lock()
	assert.Nil(t, s.pendingAttachment)
	s.attachmentMu.Unlock()
	assert.Nil(t, readAttachmentManifest(t, s).Pending)

	// The next accepted plain prompt must not resurrect either refused set or
	// project the previous active set into its model request.
	_ = sendAttachmentPrompt(t, s, "plain allowed prompt", nil)
	require.Equal(t, 2, provider.agentCount())
	nextRaw := provider.agentRequest(t, 1)
	for _, forbidden := range []string{baseA, "ALLOWED_CSV_MARKER", "BLOCKED_BY_POLICY", "att-blocked", "GUARD_FAIL_MARKER", "att-fail"} {
		assert.NotContains(t, nextRaw, forbidden)
	}
	assert.Equal(t, activeBefore, s.ActiveAttachments(), "plain prompts do not change the active set")
}

type promptWriteSignal struct {
	io.WriteCloser
	once          sync.Once
	promptWritten chan struct{}
}

func (w *promptWriteSignal) Write(p []byte) (int, error) {
	n, err := w.WriteCloser.Write(p)
	if err == nil && bytes.Contains(p, []byte(`"type":"prompt"`)) {
		w.once.Do(func() { close(w.promptWritten) })
	}
	return n, err
}

// A dropped request after delivery must not discard the pending manifest and
// let Pi run a text-only prompt (Exh-b81t review #1).
func TestRealPiDisconnectedAttachmentPromptStillProjectsFiles(t *testing.T) {
	m, provider := newAttachmentRealPiHarness(t)
	ctx := context.Background()
	s, err := m.Create(ctx, CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"})
	require.NoError(t, err)
	imageData := tinyPNG(t, color.RGBA{10, 20, 30, 255})
	base := base64.StdEncoding.EncodeToString(imageData)
	csv := []byte("name,value\ndisconnected,1\nDISCONNECTED_MARKER\n")
	attachImage := ResolvedAttachment{ID: "att-image", Name: "shot.png", MimeType: "image/png", Size: int64(len(imageData)), Data: imageData}
	attachCSV := ResolvedAttachment{ID: "att-csv", Name: "data.csv", MimeType: "text/csv", Size: int64(len(csv)), Data: csv}
	stageRealAttachmentUploads(t, m, s.ID, attachImage, attachCSV)

	s.mu.Lock()
	replayCount := len(s.backlog)
	s.mu.Unlock()
	events, unsubscribe, _ := s.Subscribe()
	defer unsubscribe()
	for i := 0; i < replayCount; i++ {
		<-events
	}
	writer := &promptWriteSignal{WriteCloser: s.stdin, promptWritten: make(chan struct{})}
	s.stdin = writer
	requestCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- s.PromptHeldToAttachments(requestCtx, false, func() (bool, error) { return false, nil },
			true, "disconnected request", nil, nil, "", AttachmentAdmission{Attachments: []ResolvedAttachment{attachImage, attachCSV}})
	}()
	select {
	case <-writer.promptWritten:
	case <-time.After(10 * time.Second):
		t.Fatal("prompt was never written to Pi")
	}
	// Let writePi return and the RPC waiter begin before the HTTP context dies.
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("prompt admission did not finish")
	}
	deadline := time.After(20 * time.Second)
	for {
		select {
		case event := <-events:
			if strings.Contains(string(event.Data), `"type":"agent_settled"`) {
				goto settled
			}
		case <-deadline:
			t.Fatal("Pi never settled")
		}
	}
settled:
	require.Equal(t, 1, provider.agentCount())
	raw := provider.agentRequest(t, 0)
	assert.Equal(t, 1, strings.Count(raw, base), "the image still reaches the provider once")
	assert.Equal(t, 1, strings.Count(raw, "DISCONNECTED_MARKER"))
	assert.Empty(t, attachmentFiles(t, s), "projection loaded and removed the scratch copy")
	active := s.ActiveAttachments()
	require.Len(t, active.Attachments, 2)
	assert.Equal(t, attachImage.ID, active.Attachments[0].ID)
}

func newPiWithModels(t *testing.T, models string) string {
	t.Helper()
	pi, err := exec.LookPath("pi")
	if err != nil {
		t.Skip("pi is not installed")
	}
	script := filepath.Join(t.TempDir(), "pi-with-models.sh")
	body := "#!/bin/sh\n" +
		"mkdir -p \"$HOME/.pi/agent\"\n" +
		"cat > \"$HOME/.pi/agent/models.json\" <<'EXHIBIT_MODELS'\n" +
		models + "\n" +
		"EXHIBIT_MODELS\n" +
		"exec " + pi + " \"$@\"\n"
	require.NoError(t, os.WriteFile(script, []byte(body), 0o755))
	return script
}

// The small model leaves room for Pi's real system prompt, tool declarations
// and output reserve under the extension's conservative UTF-8 byte budget while
// still refusing oversized and token-dense documents.
func attachmentTestModels(mockURL, textID, smallID string) string {
	return fmt.Sprintf(`{
  "providers": {
    "openai": {
      "baseUrl": %q,
      "apiKey": "test",
      "api": "openai-completions",
      "models": [
        {
          "id": %q, "name": "Attachment text only", "reasoning": false,
          "input": ["text"],
          "cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0},
          "contextWindow": 128000, "maxTokens": 8192
        },
        {
          "id": %q, "name": "Attachment small context", "reasoning": false,
          "input": ["text", "image"],
          "cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0},
          "contextWindow": 64000, "maxTokens": 1000
        }
      ]
    }
  }
}`, mockURL, textID, smallID)
}

func waitForRealPiFailure(t *testing.T, events <-chan StreamEvent) {
	t.Helper()
	var failure bool
	deadline := time.After(20 * time.Second)
	for {
		select {
		case event := <-events:
			if bytes.Contains(event.Data, []byte(`"type":"extension_error"`)) {
				failure = true
			}
			if bytes.Contains(event.Data, []byte(`"type":"agent_settled"`)) {
				assert.True(t, failure, "the refusal must be visible before settling")
				return
			}
		case <-deadline:
			t.Fatal("Pi never settled after refusing the attachment request")
		}
	}
}

// The effective model can change on resume. A text-only model must refuse an
// attached image before dispatch, and an attachment that overflows the model's
// context must be refused visibly rather than sent (Exh-b81t review #7).
func TestRealPiAttachmentModelCapabilityAndContextAdmission(t *testing.T) {
	m, provider := newAttachmentRealPiHarness(t)
	// The harness mock server URL is only known after newAttachmentRealPiHarness
	// starts it; read it from MockLLMURL.
	models := attachmentTestModels(m.cfg.MockLLMURL, "attachment-text-only", "attachment-small-context")
	m.cfg.PiBin = newPiWithModels(t, models)
	ctx := context.Background()

	textOnly, err := m.Create(ctx, CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "openai", Model: "attachment-text-only", APIKey: "test"})
	require.NoError(t, err)
	imageData := tinyPNG(t, color.RGBA{1, 2, 3, 255})
	attachImage := ResolvedAttachment{ID: "att-image", Name: "shot.png", MimeType: "image/png", Size: int64(len(imageData)), Data: imageData}
	stageRealAttachmentUploads(t, m, textOnly.ID, attachImage)
	textOnly.mu.Lock()
	replay := len(textOnly.backlog)
	textOnly.mu.Unlock()
	events, unsubscribe, _ := textOnly.Subscribe()
	for i := 0; i < replay; i++ {
		<-events
	}
	const imageFailureTurn = "image-refusal-turn"
	require.NoError(t, textOnly.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
		true, "use an image", nil, nil, "", AttachmentAdmission{TurnID: imageFailureTurn, Attachments: []ResolvedAttachment{attachImage}}))
	waitForRealPiFailure(t, events)
	unsubscribe()
	assert.Zero(t, provider.agentCount(), "an unsupported image never reaches the provider")
	assert.Empty(t, attachmentFiles(t, textOnly))
	assert.Equal(t, "failed", textOnly.AttachmentTurnOutcome(imageFailureTurn))
	textOnly.persistTranscript("artifact", 0, 0)
	keptImage, err := m.st.GetTranscript(ctx, 7, "artifact", textOnly.ID)
	require.NoError(t, err)
	require.NotNil(t, keptImage)
	var imageRow *TranscriptMessage
	rows := ProjectSessionFile(keptImage.SessionFile)
	for i := range rows {
		if rows[i].TurnID == imageFailureTurn {
			imageRow = &rows[i]
		}
	}
	require.NotNil(t, imageRow)
	assert.Equal(t, "image", imageRow.AttachmentFailure)
	assert.NotEmpty(t, imageRow.Attachments)

	small, err := m.Create(ctx, CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "openai", Model: "attachment-small-context", APIKey: "test"})
	require.NoError(t, err)
	smallText := []byte("name,value\nsmall,1\nSMALL_MARKER\n")
	attachSmall := ResolvedAttachment{ID: "att-small", Name: "small.csv", MimeType: "text/csv", Size: int64(len(smallText)), Data: smallText}
	stageRealAttachmentUploads(t, m, small.ID, attachSmall)
	require.NoError(t, small.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
		true, "small attachment", nil, nil, "", AttachmentAdmission{Attachments: []ResolvedAttachment{attachSmall}}))
	// Wait for the allowed turn to settle and reach the provider.
	settle := func(s *Session) {
		require.Eventually(t, func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return !s.streaming && s.settled
		}, 20*time.Second, 20*time.Millisecond, "Pi did not settle")
	}
	settle(small)
	require.Equal(t, 1, provider.agentCount(), "a fitting attachment reaches the provider")
	assert.Contains(t, provider.agentRequest(t, 0), "SMALL_MARKER")

	rejectContext := func(attachment ResolvedAttachment, turnID, prompt string) {
		t.Helper()
		stageRealAttachmentUploads(t, m, small.ID, attachment)
		events, unsubscribe, _ := small.Subscribe()
		defer unsubscribe()
		// Drain replay so only this failed turn is checked.
		small.mu.Lock()
		replayCount := len(small.backlog)
		small.mu.Unlock()
		for i := 0; i < replayCount; i++ {
			<-events
		}
		require.NoError(t, small.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
			true, prompt, nil, nil, "", AttachmentAdmission{TurnID: turnID, Attachments: []ResolvedAttachment{attachment}}))
		waitForRealPiFailure(t, events)
		assert.Equal(t, 1, provider.agentCount(), "an oversized or token-dense attachment never reaches the provider")
		assert.Equal(t, "failed", small.AttachmentTurnOutcome(turnID))
	}
	oversized := bytes.Repeat([]byte("o"), 60<<10)
	rejectContext(ResolvedAttachment{ID: "att-big", Name: "big.csv", MimeType: "text/csv", Size: int64(len(oversized)), Data: oversized}, "context-refusal-turn", "too large")
	// Alternating letters and digits defeat length/4 estimates: byte-level
	// tokenizers can emit up to one token per UTF-8 byte.
	denseASCII := bytes.Repeat([]byte("a1"), 24000)
	rejectContext(ResolvedAttachment{ID: "att-dense-ascii", Name: "dense.txt", MimeType: "text/plain", Size: int64(len(denseASCII)), Data: denseASCII}, "dense-ascii-refusal-turn", "token-dense ascii")
	denseMultilingual := []byte(strings.Repeat("文本数据😀", 2800))
	rejectContext(ResolvedAttachment{ID: "att-dense-multilingual", Name: "multilingual.txt", MimeType: "text/plain", Size: int64(len(denseMultilingual)), Data: denseMultilingual}, "dense-multilingual-refusal-turn", "token-dense multilingual")
	small.persistTranscript("artifact", 0, 0)
	keptSmall, err := m.st.GetTranscript(ctx, 7, "artifact", small.ID)
	require.NoError(t, err)
	require.NotNil(t, keptSmall)
	failedRows := map[string]bool{
		"context-refusal-turn":            false,
		"dense-ascii-refusal-turn":        false,
		"dense-multilingual-refusal-turn": false,
	}
	for _, row := range ProjectSessionFile(keptSmall.SessionFile) {
		if _, ok := failedRows[row.TurnID]; ok {
			assert.Equal(t, "context", row.AttachmentFailure)
			failedRows[row.TurnID] = true
		}
	}
	for turnID, found := range failedRows {
		assert.True(t, found, turnID)
	}

	// A maximum-size ordinary text attachment still fits a shipping 128k model
	// with its actual Pi system prompt, tool declarations and output reserve.
	shipping, err := m.Create(ctx, CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "openai", Model: "attachment-text-only", APIKey: "test"})
	require.NoError(t, err)
	const maxMarker = "SHIPPING_MAX_MARKER\n"
	maxText := append([]byte(maxMarker), bytes.Repeat([]byte("a1"), (64<<10-len(maxMarker))/2)...)
	attachMax := ResolvedAttachment{ID: "att-max", Name: "max.txt", MimeType: "text/plain", Size: int64(len(maxText)), Data: maxText}
	stageRealAttachmentUploads(t, m, shipping.ID, attachMax)
	require.NoError(t, shipping.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
		true, "maximum ordinary attachment", nil, nil, "", AttachmentAdmission{Attachments: []ResolvedAttachment{attachMax}}))
	settle(shipping)
	require.Equal(t, 2, provider.agentCount(), "a max-size valid attachment still fits the shipping 128k model")
	assert.Contains(t, provider.agentRequest(t, 1), "SHIPPING_MAX_MARKER")
}

// A context refusal can happen after an earlier request in the same turn
// already reached the provider and executed a tool write. The persisted failure
// stays a safe code beside the accepted row and tool activity; the copy must
// advise checking saved changes instead of claiming the change did not run.
func TestRealPiAttachmentContextFailureAfterToolWrite(t *testing.T) {
	m, provider := newAttachmentRealPiHarness(t)
	models := attachmentTestModels(m.cfg.MockLLMURL, "attachment-text-only", "attachment-small-context")
	m.cfg.PiBin = newPiWithModels(t, models)
	ctx := context.Background()

	provider.seedArtifactState("oversized", strings.Repeat("x", 80<<10))
	provider.mu.Lock()
	provider.agentHandler = func(w http.ResponseWriter, _ *http.Request, _ string) {
		w.Header().Set("Content-Type", "text/event-stream")
		if provider.agentCount() > 1 {
			fmt.Fprint(w, `data: {"id":"reply","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"Unexpected second request."},"finish_reason":"stop"}]}

data: [DONE]

`)
			return
		}
		fmt.Fprint(w, `data: {"id":"call","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_write","type":"function","function":{"name":"set_state","arguments":"{\"key\":\"summary\",\"value\":\"WRITTEN_BY_TOOL\"}"}},{"index":1,"id":"call_read","type":"function","function":{"name":"get_state","arguments":"{}"}}]},"finish_reason":null}]}

data: {"id":"call","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}

data: [DONE]

`)
	}
	provider.mu.Unlock()

	s, err := m.Create(ctx, CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "openai", Model: "attachment-small-context", APIKey: "test"})
	require.NoError(t, err)
	csv := []byte("name,value\nmid,1\nMIDTURN_CONTEXT_MARKER\n")
	attach := ResolvedAttachment{ID: "att-mid", Name: "mid.csv", MimeType: "text/csv", Size: int64(len(csv)), Data: csv}
	stageRealAttachmentUploads(t, m, s.ID, attach)
	s.mu.Lock()
	replayCount := len(s.backlog)
	s.mu.Unlock()
	events, unsubscribe, _ := s.Subscribe()
	defer unsubscribe()
	for i := 0; i < replayCount; i++ {
		<-events
	}
	const turnID = "mid-turn-context-failure"
	require.NoError(t, s.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
		true, "write then overflow", nil, nil, "", AttachmentAdmission{TurnID: turnID, Attachments: []ResolvedAttachment{attach}}))
	waitForRealPiFailure(t, events)

	assert.Equal(t, 1, provider.agentCount(), "the oversized tool result must stop the next provider request")
	assert.Contains(t, provider.agentRequest(t, 0), "MIDTURN_CONTEXT_MARKER", "the first request reached the provider with the attachment")
	writes := provider.stateWriteRecords()
	require.Len(t, writes, 1, "the tool write ran before the context refusal")
	assert.Equal(t, "summary", writes[0]["key"])
	assert.Equal(t, "WRITTEN_BY_TOOL", writes[0]["value"])
	assert.Equal(t, "failed", s.AttachmentTurnOutcome(turnID))
	assert.Empty(t, attachmentFiles(t, s))

	s.persistTranscript("artifact", 0, 0)
	kept, err := m.st.GetTranscript(ctx, 7, "artifact", s.ID)
	require.NoError(t, err)
	require.NotNil(t, kept)
	rows := ProjectSessionFile(kept.SessionFile)
	var userRow *TranscriptMessage
	var toolTexts []string
	for i := range rows {
		if rows[i].Role == "user" && rows[i].TurnID == turnID {
			userRow = &rows[i]
		}
		if rows[i].Role == "tool" {
			toolTexts = append(toolTexts, rows[i].Text)
		}
	}
	require.NotNil(t, userRow, "the accepted row stays in History")
	assert.Equal(t, "context", userRow.AttachmentFailure)
	require.Len(t, userRow.Attachments, 1)
	assert.Equal(t, "att-mid", userRow.Attachments[0].ID)
	joinedTools := strings.Join(toolTexts, "\n")
	assert.Contains(t, joinedTools, `Setting saved data key "summary"`, "History keeps the executed write beside the failure")
	assert.Contains(t, joinedTools, "Reading saved data", "History keeps the oversized read beside the failure")
}

// Guard diagnostics must not log attachment content echoed by a broken screen
// response (Exh-b81t review #9).
func TestRealPiGuardFailureNeverLogsAttachmentContent(t *testing.T) {
	m, provider := newAttachmentRealPiHarness(t)
	m.cfg.Guardrail = &Guardrail{Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"}
	const marker = "PRIVATE_GUARD_ATTACHMENT_MARKER_9c1"
	provider.guardReply = marker
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(previous)

	ctx := context.Background()
	s, err := m.Create(ctx, CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"})
	require.NoError(t, err)
	data := []byte("name,value\n" + marker + ",1\n")
	attachment := ResolvedAttachment{ID: "att-guard", Name: "guard.csv", MimeType: "text/csv", Size: int64(len(data)), Data: data}
	stageRealAttachmentUploads(t, m, s.ID, attachment)
	require.ErrorIs(t, s.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
		true, "screen this file", nil, nil, "", AttachmentAdmission{Attachments: []ResolvedAttachment{attachment}}), ErrAttachmentGuardRefused)
	assert.NotContains(t, logged.String(), marker)
	assert.NotContains(t, logged.String(), "guard.csv")
	assert.Zero(t, provider.agentCount())
}

// Stop during the guardrail screen must cancel the exact pending admission
// without waiting for a settlement Pi will never produce.
func TestRealPiAttachmentStopDuringGuardScreeningReturnsStoppedBeforeAcceptance(t *testing.T) {
	m, provider := newAttachmentRealPiHarness(t)
	m.cfg.Guardrail = &Guardrail{Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"}
	provider.guardEntered = make(chan struct{}, 1)
	provider.guardRelease = make(chan struct{})
	ctx := context.Background()
	s, err := m.Create(ctx, CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"})
	require.NoError(t, err)
	data := []byte("name,value\nstop,1\nSTOP_SCREENING_MARKER\n")
	attachment := ResolvedAttachment{ID: "att-stop", Name: "stop.csv", MimeType: "text/csv", Size: int64(len(data)), Data: data}
	stageRealAttachmentUploads(t, m, s.ID, attachment)
	const turnID = "stop-during-screening-turn"
	promptDone := make(chan error, 1)
	go func() {
		promptDone <- s.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
			true, "stop during screening", nil, nil, "", AttachmentAdmission{TurnID: turnID, Attachments: []ResolvedAttachment{attachment}})
	}()
	select {
	case <-provider.guardEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("guard screen never started")
	}
	abortDone := make(chan error, 1)
	go func() { abortDone <- s.Abort(ctx) }()
	select {
	case err := <-promptDone:
		require.ErrorIs(t, err, ErrAttachmentStoppedBeforeAcceptance)
	case <-time.After(3 * time.Second):
		close(provider.guardRelease)
		t.Fatal("prompt did not return stopped-before-acceptance while screening was pending")
	}
	assert.Empty(t, attachmentFiles(t, s), "stopped screening releases its staged files immediately")
	assert.Nil(t, readAttachmentManifest(t, s).Pending)
	s.attachmentMu.Lock()
	assert.Nil(t, s.pendingAttachment)
	s.attachmentMu.Unlock()
	assert.Empty(t, s.ActiveAttachments().Attachments)
	assert.Equal(t, "stopped", s.AttachmentTurnOutcome(turnID))
	close(provider.guardRelease)
	select {
	case err := <-abortDone:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("Abort did not finish after the guard response was released")
	}
	require.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !s.streaming
	}, 10*time.Second, 20*time.Millisecond, "stopped turn did not settle/stop")
	assert.Zero(t, provider.agentCount(), "a stopped screening never reaches the model provider")
	s.mu.Lock()
	for _, event := range s.backlog {
		assert.NotContains(t, string(event.Data), "STOP_SCREENING_MARKER")
	}
	s.mu.Unlock()
}

// Scoped Stop during the guardrail screen must interrupt that exact admission
// even while the screen is delayed, without waiting for a settlement Pi will
// not produce and without letting a racing fresh send overtake the abort.
func TestRealPiAttachmentScopedStopDuringScreeningInterruptsAdmission(t *testing.T) {
	m, provider := newAttachmentRealPiHarness(t)
	m.cfg.Guardrail = &Guardrail{Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"}
	provider.guardEntered = make(chan struct{}, 2)
	provider.guardRelease = make(chan struct{})
	provider.guardAnswered = make(chan struct{}, 4)
	ctx := context.Background()
	s, err := m.Create(ctx, CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"})
	require.NoError(t, err)

	oldData := []byte("name,value\nstop,1\nSCREENED_STOP_MARKER\n")
	attachmentA := ResolvedAttachment{ID: "att-screen-stop", Name: "stop.csv", MimeType: "text/csv", Size: int64(len(oldData)), Data: oldData}
	stageRealAttachmentUploads(t, m, s.ID, attachmentA)
	const turnA = "scoped-screen-stop-turn"
	const subA = "scoped-screen-stop-sub"
	promptA := make(chan error, 1)
	go func() {
		promptA <- s.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
			true, "STOP_THIS_SCREEN", nil, nil, "", AttachmentAdmission{TurnID: turnA, SubmissionID: subA, Attachments: []ResolvedAttachment{attachmentA}})
	}()
	select {
	case <-provider.guardEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("the guard screen never started")
	}
	require.NoError(t, s.AbortAttachmentSubmission(ctx, subA))
	select {
	case err := <-promptA:
		require.ErrorIs(t, err, ErrAttachmentStoppedBeforeAcceptance)
	case <-time.After(3 * time.Second):
		t.Fatal("scoped Stop did not wake the screened prompt before the guard answer")
	}
	assert.Empty(t, attachmentFiles(t, s))
	assert.Nil(t, readAttachmentManifest(t, s).Pending)
	assert.Equal(t, "stopped", s.AttachmentTurnOutcome(turnA))

	// A fresh send may race in while the cancelled screen is still delayed.
	nextData := []byte("name,value\nnext,2\nNEXT_TURN_ATTACHMENT_MARKER\n")
	attachmentB := ResolvedAttachment{ID: "att-next-turn", Name: "next.csv", MimeType: "text/csv", Size: int64(len(nextData)), Data: nextData}
	stageRealAttachmentUploads(t, m, s.ID, attachmentB)
	const turnB = "racing-next-turn"
	const subB = "racing-next-sub"
	promptB := make(chan error, 1)
	go func() {
		promptB <- s.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
			true, "NEXT_TURN_MESSAGE", nil, nil, "", AttachmentAdmission{TurnID: turnB, SubmissionID: subB, Attachments: []ResolvedAttachment{attachmentB}})
	}()
	require.Eventually(t, func() bool { return provider.guardCount() >= 2 }, 10*time.Second, 10*time.Millisecond,
		"the fresh send reached its own screen while the cancelled screen was still held")
	s.attachmentMu.Lock()
	pendingTurn := ""
	if s.pendingAttachment != nil && s.pendingAttachment.staged != nil {
		pendingTurn = s.pendingAttachment.staged.turnID
	}
	s.attachmentMu.Unlock()
	assert.Equal(t, turnB, pendingTurn, "the new admission owns the pending manifest before the old screen resolves")

	close(provider.guardRelease)
	select {
	case err := <-promptB:
		require.NoError(t, err)
	case <-time.After(20 * time.Second):
		t.Fatal("the racing fresh send did not complete after the delayed screen released")
	}
	require.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !s.streaming && s.settled
	}, 15*time.Second, 20*time.Millisecond, "the fresh send did not settle")
	assert.Equal(t, "stopped", s.AttachmentTurnOutcome(turnA))
	assert.Equal(t, "done", s.AttachmentTurnOutcome(turnB))
	assert.Equal(t, 1, provider.agentCount(), "only the fresh send reaches the model")
	raw := provider.agentRequest(t, 0)
	assert.Contains(t, raw, "NEXT_TURN_MESSAGE")
	assert.Contains(t, raw, "NEXT_TURN_ATTACHMENT_MARKER")
	assert.NotContains(t, raw, "STOP_THIS_SCREEN")
	assert.NotContains(t, raw, "SCREENED_STOP_MARKER")
	active := s.ActiveAttachments()
	require.Len(t, active.Attachments, 1)
	assert.Equal(t, attachmentB.ID, active.Attachments[0].ID)
	s.mu.Lock()
	for _, event := range s.backlog {
		raw := string(event.Data)
		assert.NotContains(t, raw, "STOP_THIS_SCREEN")
		assert.NotContains(t, raw, "SCREENED_STOP_MARKER")
		assert.NotContains(t, raw, `"exhibit_guard_blocked"`)
	}
	s.mu.Unlock()
	assert.Equal(t, uint64(1), s.ActiveAttachments().AttachmentRevision)
}

// A late refusal or screen error from a stopped admission must not set the
// next prompt blocked, discard its pending files, or run the old prompt.
func TestRealPiAttachmentCancelledScreenRefusalCannotCancelNextAdmission(t *testing.T) {
	for _, tc := range []struct {
		name   string
		marker string
	}{
		{name: "blocked", marker: "BLOCKED_BY_POLICY"},
		{name: "error", marker: "GUARD_FAIL_MARKER"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, provider := newAttachmentRealPiHarness(t)
			m.cfg.Guardrail = &Guardrail{Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"}
			provider.blockMarker = "BLOCKED_BY_POLICY"
			provider.guardRelease = make(chan struct{})
			provider.guardAnswered = make(chan struct{}, 4)
			ctx := context.Background()
			s, err := m.Create(ctx, CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"})
			require.NoError(t, err)

			oldData := []byte("name,value\nold,1\nOLD_ATTACHMENT_MARKER\n" + tc.marker + "\n")
			attachmentA := ResolvedAttachment{ID: "att-old-refusal", Name: "old.csv", MimeType: "text/csv", Size: int64(len(oldData)), Data: oldData}
			stageRealAttachmentUploads(t, m, s.ID, attachmentA)
			const turnA = "old-refusal-turn"
			const subA = "old-refusal-sub"
			promptA := make(chan error, 1)
			go func() {
				promptA <- s.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
					true, "OLD_SCREEN_REFUSED", nil, nil, "", AttachmentAdmission{TurnID: turnA, SubmissionID: subA, Attachments: []ResolvedAttachment{attachmentA}})
			}()
			require.Eventually(t, func() bool { return provider.guardCount() >= 1 }, 10*time.Second, 10*time.Millisecond,
				"the old guard screen never started")
			require.NoError(t, s.AbortAttachmentSubmission(ctx, subA))
			select {
			case err := <-promptA:
				require.ErrorIs(t, err, ErrAttachmentStoppedBeforeAcceptance)
			case <-time.After(3 * time.Second):
				t.Fatal("scoped Stop did not wake the screened prompt")
			}

			nextData := []byte("name,value\nnext,2\nKEPT_NEXT_ATTACHMENT_MARKER\n")
			attachmentB := ResolvedAttachment{ID: "att-kept-next", Name: "next.csv", MimeType: "text/csv", Size: int64(len(nextData)), Data: nextData}
			stageRealAttachmentUploads(t, m, s.ID, attachmentB)
			const turnB = "kept-next-turn"
			const subB = "kept-next-sub"
			promptB := make(chan error, 1)
			go func() {
				promptB <- s.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
					true, "NEXT_ADMISSION_SURVIVES", nil, nil, "", AttachmentAdmission{TurnID: turnB, SubmissionID: subB, Attachments: []ResolvedAttachment{attachmentB}})
			}()
			require.Eventually(t, func() bool { return provider.guardCount() >= 2 }, 10*time.Second, 10*time.Millisecond,
				"the next admission never reached its screen")
			close(provider.guardRelease)

			select {
			case err := <-promptB:
				require.NoError(t, err, "the late old refusal must not refuse the next admission")
			case <-time.After(20 * time.Second):
				t.Fatal("the next admission did not complete")
			}
			require.Eventually(t, func() bool {
				s.mu.Lock()
				defer s.mu.Unlock()
				return !s.streaming && s.settled
			}, 15*time.Second, 20*time.Millisecond, "the next admission did not settle")
			assert.False(t, s.PromptBlockedByGuardrail())
			assert.Equal(t, "stopped", s.AttachmentTurnOutcome(turnA))
			assert.Equal(t, "done", s.AttachmentTurnOutcome(turnB))
			assert.Equal(t, 1, provider.agentCount(), "only the next admission reaches the model")
			raw := provider.agentRequest(t, 0)
			assert.Contains(t, raw, "NEXT_ADMISSION_SURVIVES")
			assert.Contains(t, raw, "KEPT_NEXT_ATTACHMENT_MARKER")
			assert.NotContains(t, raw, "OLD_SCREEN_REFUSED")
			assert.NotContains(t, raw, "OLD_ATTACHMENT_MARKER")
			active := s.ActiveAttachments()
			require.Len(t, active.Attachments, 1)
			assert.Equal(t, attachmentB.ID, active.Attachments[0].ID)
			s.mu.Lock()
			for _, event := range s.backlog {
				assert.NotContains(t, string(event.Data), `"exhibit_guard_blocked"`,
					"the late refusal of the stopped screen must not surface for the next admission")
			}
			s.mu.Unlock()
		})
	}
}

// A cold-started Pi may read the cancelled prompt and the fresh prompt from
// stdin after both manifests exist. The cancelled admission's exact manifest
// is retired, so its late input hook fails closed and can never consume the
// next prompt's private files or refusal signal.
func TestRealPiColdStartCancelledScreeningCannotConsumeNextPrompt(t *testing.T) {
	m, provider := newAttachmentRealPiHarness(t)
	m.cfg.Guardrail = &Guardrail{Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"}
	const blockedWords = "A_BLOCKED_POLICY_WORD"
	provider.blockMarker = blockedWords
	ctx := context.Background()
	// Do not wait for source warm or any prompt response: this is a cold
	// process, so the queued prompt lines can reach Pi after B is armed.
	s, err := m.Create(ctx, CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"})
	require.NoError(t, err)

	dataA := []byte("name,value\nold,1\nA_PRIVATE_FILE_MARKER\n")
	dataB := []byte("name,value\nnew,2\nB_PRIVATE_FILE_MARKER\n")
	attachmentA := ResolvedAttachment{ID: "att-cold-a", Name: "old.csv", MimeType: "text/csv", Size: int64(len(dataA)), Data: dataA}
	attachmentB := ResolvedAttachment{ID: "att-cold-b", Name: "new.csv", MimeType: "text/csv", Size: int64(len(dataB)), Data: dataB}
	stageRealAttachmentUploads(t, m, s.ID, attachmentA, attachmentB)

	const (
		turnA = "cold-cancelled-turn"
		subA  = "cold-cancelled-submission"
		turnB = "cold-next-turn"
		subB  = "cold-next-submission"
	)
	writer := &promptWriteSignal{WriteCloser: s.stdin, promptWritten: make(chan struct{})}
	s.stdin = writer
	promptA := make(chan error, 1)
	go func() {
		promptA <- s.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
			true, blockedWords, nil, nil, "", AttachmentAdmission{TurnID: turnA, SubmissionID: subA, Attachments: []ResolvedAttachment{attachmentA}})
	}()
	select {
	case <-writer.promptWritten:
	case <-time.After(10 * time.Second):
		t.Fatal("the cold prompt was never written")
	}
	// Stop deletes A's exact immutable manifest and queues the abort line; B is
	// written immediately after, before the cold Pi process need have read any
	// of them.
	require.NoError(t, s.AbortAttachmentSubmission(ctx, subA))
	select {
	case err := <-promptA:
		require.ErrorIs(t, err, ErrAttachmentStoppedBeforeAcceptance)
	case <-time.After(5 * time.Second):
		t.Fatal("the cancelled cold prompt did not return stopped-before-acceptance")
	}
	assert.Equal(t, "stopped", s.AttachmentTurnOutcome(turnA))

	s.mu.Lock()
	replayCount := len(s.backlog)
	s.mu.Unlock()
	events, unsubscribe, _ := s.Subscribe()
	defer unsubscribe()
	for i := 0; i < replayCount; i++ {
		<-events
	}
	promptB := make(chan error, 1)
	go func() {
		promptB <- s.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
			true, "B_ALLOWED_POLICY_WORD", nil, nil, "", AttachmentAdmission{TurnID: turnB, SubmissionID: subB, Attachments: []ResolvedAttachment{attachmentB}})
	}()
	select {
	case err := <-promptB:
		require.NoError(t, err, "the old cancelled screen must not refuse the fresh admission")
	case <-time.After(20 * time.Second):
		t.Fatal("the fresh cold prompt did not finish")
	}
	var settled map[string]any
	deadline := time.After(20 * time.Second)
	for settled == nil {
		select {
		case event := <-events:
			var ev map[string]any
			require.NoError(t, json.Unmarshal(event.Data, &ev))
			if ev["type"] == "agent_settled" {
				settled = ev
			}
		case <-deadline:
			t.Fatal("the fresh cold prompt did not settle")
		}
	}
	assert.Equal(t, turnB, settled["turn_id"])
	assert.Equal(t, "done", settled["turn_outcome"])
	assert.Equal(t, "stopped", s.AttachmentTurnOutcome(turnA))
	assert.Equal(t, "done", s.AttachmentTurnOutcome(turnB))
	assert.Equal(t, 1, provider.agentCount(), "only the fresh prompt reaches the main model")
	mainRaw := provider.agentRequest(t, 0)
	assert.Contains(t, mainRaw, "B_ALLOWED_POLICY_WORD")
	assert.Contains(t, mainRaw, "B_PRIVATE_FILE_MARKER")
	for _, forbidden := range []string{blockedWords, "A_PRIVATE_FILE_MARKER", "att-cold-a", "old.csv", "exhibit-attachment-binding"} {
		assert.NotContains(t, mainRaw, forbidden)
	}
	provider.mu.Lock()
	guardRequests := append([]string(nil), provider.guardRequests...)
	provider.mu.Unlock()
	require.NotEmpty(t, guardRequests, "the guard screened the fresh prompt")
	sawFreshScreen := false
	for _, raw := range guardRequests {
		assert.NotContains(t, raw, "A_PRIVATE_FILE_MARKER", "an old hook never reads another prompt's private file")
		if strings.Contains(raw, "B_PRIVATE_FILE_MARKER") {
			sawFreshScreen = true
			assert.Contains(t, raw, "B_ALLOWED_POLICY_WORD")
		}
	}
	assert.True(t, sawFreshScreen, "the guard screened B's exact private file")
	s.mu.Lock()
	for _, event := range s.backlog {
		raw := string(event.Data)
		assert.NotContains(t, raw, "exhibit-attachment-binding", "the technical host marker never enters events")
		assert.NotContains(t, raw, "A_PRIVATE_FILE_MARKER")
		assert.NotContains(t, raw, "B_PRIVATE_FILE_MARKER")
	}
	s.mu.Unlock()
	sessionRaw, err := os.ReadFile(s.sessionFile)
	if err == nil {
		assert.NotContains(t, string(sessionRaw), "exhibit-attachment-binding")
	}
}

// Stop after Pi echoed the accepted user row while source preparation is
// delayed must preserve the manifest and files so the row keeps its binding
// and settles as stopped instead of losing the files as unaccepted staging.
func TestRealPiAttachmentStopAfterEchoDuringDelayedSourcePreservesBinding(t *testing.T) {
	m, provider := newAttachmentRealPiHarness(t)
	ctx := context.Background()
	s, err := m.Create(ctx, CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return provider.sourceReadCount() >= 1 }, 10*time.Second, 10*time.Millisecond, "startup source warm completed")

	entered, release := provider.delayNextSourceRead()
	defer release()
	data := []byte("name,value\nstop-delayed,1\nDELAYED_SOURCE_MARKER\n")
	attachment := ResolvedAttachment{ID: "att-delayed", Name: "delayed.csv", MimeType: "text/csv", Size: int64(len(data)), Data: data}
	stageRealAttachmentUploads(t, m, s.ID, attachment)

	const turnID = "delayed-source-stop-turn"
	const submissionID = "delayed-source-submission"
	require.NoError(t, s.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
		true, "stop after echo with delayed source", nil, nil, "",
		AttachmentAdmission{TurnID: turnID, SubmissionID: submissionID, Attachments: []ResolvedAttachment{attachment}}))

	// The user echo is emitted before the context hook waits on source.
	require.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, event := range s.backlog {
			raw := string(event.Data)
			if strings.Contains(raw, `"type":"message_end"`) && strings.Contains(raw, `"role":"user"`) &&
				strings.Contains(raw, `"turn_id":"`+turnID+`"`) {
				return true
			}
		}
		return false
	}, 10*time.Second, 10*time.Millisecond, "Pi echoed the accepted user row")
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("source preparation never blocked after the user echo")
	}

	abortDone := make(chan error, 1)
	go func() { abortDone <- s.AbortAttachmentSubmission(ctx, submissionID) }()
	require.Eventually(t, func() bool {
		return s.AttachmentTurnOutcome(turnID) == "stopped"
	}, 5*time.Second, 10*time.Millisecond)
	// Binding is already secured before the slow source read resolves, and
	// the accepted turn keeps its files.
	assert.Len(t, s.ActiveAttachments().Attachments, 1)
	s.attachmentMu.Lock()
	acceptedID := s.acceptedAttachmentIDs["att-delayed"]
	s.attachmentMu.Unlock()
	assert.True(t, acceptedID, "accepted file stays protected while slow source work is in flight")
	require.NotNil(t, readAttachmentManifestIfAny(t, s))
	rawBeforeSettle, err := os.ReadFile(s.sessionFile)
	require.NoError(t, err)
	assert.Contains(t, string(rawBeforeSettle), `"customType":"exhibit_attachments"`)
	assert.Contains(t, string(rawBeforeSettle), `"turn_id":"`+turnID+`"`)

	release()
	select {
	case err := <-abortDone:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("scoped abort did not finish after source preparation resumed")
	}
	require.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !s.streaming && s.settled
	}, 15*time.Second, 20*time.Millisecond, "stopped turn did not settle")
	assert.Equal(t, "stopped", s.AttachmentTurnOutcome(turnID))
	assert.Zero(t, provider.agentCount(), "Stop before provider dispatch keeps the model request from starting")
	assert.Len(t, s.ActiveAttachments().Attachments, 1)
	var stoppedSettle map[string]any
	require.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		found := false
		for _, event := range s.backlog {
			var decoded map[string]any
			if json.Unmarshal(event.Data, &decoded) == nil && decoded["type"] == "agent_settled" {
				stoppedSettle = decoded
				found = true
			}
		}
		return found
	}, 15*time.Second, 20*time.Millisecond, "stopped turn did not publish its settle event")
	require.NotNil(t, stoppedSettle)
	assert.Equal(t, turnID, stoppedSettle["turn_id"])
	assert.Equal(t, "stopped", stoppedSettle["turn_outcome"])

	s.persistTranscript("artifact", 0, 0)
	kept, err := m.st.GetTranscript(ctx, 7, "artifact", s.ID)
	require.NoError(t, err)
	require.NotNil(t, kept)
	var row *TranscriptMessage
	rows := ProjectSessionFile(kept.SessionFile)
	for i := range rows {
		if rows[i].Role == "user" && rows[i].TurnID == turnID {
			copy := rows[i]
			row = &copy
			break
		}
	}
	require.NotNil(t, row, "the stopped accepted row keeps its attachment binding")
	require.Len(t, row.Attachments, 1)
	assert.Equal(t, "att-delayed", row.Attachments[0].ID)
	turns, err := m.st.(*store.SQLiteStore).ListAttachmentTurns(ctx, 7, "artifact", s.ID)
	require.NoError(t, err)
	require.Len(t, turns, 1)
	assert.Equal(t, turnID, turns[0].TurnID)
	require.Len(t, turns[0].Attachments, 1)
	assert.Equal(t, "att-delayed", turns[0].Attachments[0].ID)
}

// A scoped cancellation arriving before admission tombstones the exact
// submission and never writes a prompt or reaches the provider.
func TestRealPiAttachmentSubmissionCancelledBeforeAdmissionNeverDispatches(t *testing.T) {
	m, provider := newAttachmentRealPiHarness(t)
	ctx := context.Background()
	s, err := m.Create(ctx, CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"})
	require.NoError(t, err)
	data := []byte("name,value\ncancel,1\nCANCELLED_BEFORE_ADMISSION_MARKER\n")
	attachment := ResolvedAttachment{ID: "att-cancelled", Name: "cancelled.csv", MimeType: "text/csv", Size: int64(len(data)), Data: data}
	stageRealAttachmentUploads(t, m, s.ID, attachment)

	const submissionID = "cancelled-before-admission"
	const turnID = "cancelled-before-admission-turn"
	require.NoError(t, s.AbortAttachmentSubmission(ctx, submissionID))

	err = s.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
		true, "never dispatch this", nil, nil, "",
		AttachmentAdmission{TurnID: turnID, SubmissionID: submissionID, Attachments: []ResolvedAttachment{attachment}})
	require.ErrorIs(t, err, ErrAttachmentStoppedBeforeAcceptance)
	assert.Empty(t, attachmentFiles(t, s))
	if manifest := readAttachmentManifestIfAny(t, s); manifest != nil {
		assert.Nil(t, manifest.Pending)
	}
	assert.Equal(t, "stopped", s.AttachmentTurnOutcome(turnID))
	assert.Zero(t, provider.agentCount())
	assert.Equal(t, "unknown", s.AttachmentTurnOutcome("never-accepted"))
}

// Provider error bodies can echo private attachment bytes. They must not reach
// operator logs, the event stream or the stored session file.
func TestRealPiAttachmentProviderErrorSanitizedInLogsStreamAndPersistence(t *testing.T) {
	m, provider := newAttachmentRealPiHarness(t)
	const marker = "PRIVATE_PROVIDER_ATTACHMENT_MARKER_7e2"
	provider.rejectMarker = marker
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(previous)

	ctx := context.Background()
	s, err := m.Create(ctx, CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"})
	require.NoError(t, err)
	data := []byte("name,value\n" + marker + ",1\n")
	attachment := ResolvedAttachment{ID: "att-provider", Name: "provider.csv", MimeType: "text/csv", Size: int64(len(data)), Data: data}
	stageRealAttachmentUploads(t, m, s.ID, attachment)

	s.mu.Lock()
	replayCount := len(s.backlog)
	s.mu.Unlock()
	events, unsubscribe, _ := s.Subscribe()
	defer unsubscribe()
	for i := 0; i < replayCount; i++ {
		<-events
	}
	const turnID = "provider-error-turn"
	require.NoError(t, s.PromptHeldToAttachments(ctx, false, func() (bool, error) { return false, nil },
		true, "provider failure with file", nil, nil, "", AttachmentAdmission{TurnID: turnID, Attachments: []ResolvedAttachment{attachment}}))

	var streamed []string
	deadline := time.After(20 * time.Second)
	for {
		select {
		case event := <-events:
			raw := string(event.Data)
			streamed = append(streamed, raw)
			if strings.Contains(raw, `"type":"agent_settled"`) {
				goto settled
			}
		case <-deadline:
			t.Fatal("Pi never settled after the provider error")
		}
	}
settled:
	unsubscribe()
	var failedSettle map[string]any
	for _, raw := range streamed {
		var decoded map[string]any
		if json.Unmarshal([]byte(raw), &decoded) == nil && decoded["type"] == "agent_settled" {
			failedSettle = decoded
		}
	}
	require.NotNil(t, failedSettle)
	assert.Equal(t, turnID, failedSettle["turn_id"])
	assert.Equal(t, "failed", failedSettle["turn_outcome"])
	assert.Equal(t, 1, provider.agentCount())
	assert.NotContains(t, strings.Join(streamed, "\n"), marker, "the live event stream never carries attachment content")
	assert.NotContains(t, logged.String(), marker, "operator logs never carry attachment content")
	assert.Contains(t, logged.String(), "agent provider request failed")
	assert.Contains(t, logged.String(), platformAgentFailureMessage)
	assert.Equal(t, "failed", s.AttachmentTurnOutcome(turnID))

	// The live Pi session file lives in private scratch until the process
	// exits; the extension must sanitize the provider diagnostic before Pi
	// persists it, not merely when the durable transcript is stored later.
	rawSession, err := os.ReadFile(s.sessionFile)
	require.NoError(t, err)
	assert.NotContains(t, string(rawSession), marker, "the live scratch JSONL never retains attachment content")
	assert.Contains(t, string(rawSession), platformAgentFailureMessage)
	s.persistTranscript("artifact", 0, 0)
	kept, err := m.st.GetTranscript(ctx, 7, "artifact", s.ID)
	require.NoError(t, err)
	require.NotNil(t, kept)
	assert.NotContains(t, kept.SessionFile, marker, "the stored session file never carries attachment content")
	assert.Contains(t, kept.SessionFile, platformAgentFailureMessage)
}
