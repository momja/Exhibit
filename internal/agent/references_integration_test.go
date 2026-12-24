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

func TestRealPiReferencesLifecycle(t *testing.T) {
	pi, err := exec.LookPath("pi")
	if err != nil {
		t.Skip("pi is not installed")
	}
	m := newLimitedManager(t)
	m.cfg.PiBin = pi

	var mu sync.Mutex
	var requests []string
	var requestMessages [][]map[string]any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		grant := m.cfg.Credentials.Resolve(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if grant == nil || grant.Scope().OwnerID != 7 || grant.Scope().ArtifactID != "artifact" || !strings.HasPrefix(r.URL.Path, "/api/artifacts/artifact") {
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
	defer api.Close()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		_, _ = body.ReadFrom(r.Body)
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.Unmarshal(body.Bytes(), &req)
		mu.Lock()
		requests = append(requests, body.String())
		requestMessages = append(requestMessages, req.Messages)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"reply\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"A concise response and compaction summary.\"},\"finish_reason\":null}]}\n\n")
		fmt.Fprint(w, "data: {\"id\":\"reply\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer provider.Close()
	m.cfg.APIBaseURL, m.cfg.MockLLMURL = api.URL, provider.URL
	sqlite := m.st.(*store.SQLiteStore)
	require.NoError(t, sqlite.PutArtifact(context.Background(), &store.Artifact{ID: "artifact", OwnerID: 7, Title: "T", SourceBlobID: "body", Tier: 1}))

	create := func(resume string) *Session {
		s, err := m.Create(context.Background(), CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test", ResumeSessionID: resume})
		require.NoError(t, err)
		return s
	}
	s := create("")
	imageA := referenceTinyPNG(t, color.RGBA{255, 0, 0, 255})
	imageB := referenceTinyPNG(t, color.RGBA{0, 255, 0, 255})
	baseA, baseB := base64.StdEncoding.EncodeToString(imageA), base64.StdEncoding.EncodeToString(imageB)
	csvA := []byte("name,value\nfirst,1\nCSV_FIRST_MARKER\n")
	csvB := []byte("name,value\nsecond,2\nCSV_SECOND_MARKER\n")
	stage := func(id, name, mime string, data []byte) {
		require.NoError(t, sqlite.StageAttachments(context.Background(), 7, "artifact", s.ID, []store.NewAttachment{{
			ID: id, Name: name, MIMEType: mime, Size: int64(len(data)), BlobID: "blob-" + id,
		}}, time.Now().Add(time.Hour)))
	}
	stage("att-png-a", "red.png", "image/png", imageA)
	stage("att-png-b", "green.png", "image/png", imageB)
	stage("att-csv-a", "first.csv", "text/csv", csvA)
	stage("att-csv-b", "second.csv", "text/csv", csvB)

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
	type sendResult struct {
		events []map[string]any
		echo   map[string]any
	}
	send := func(sess *Session, submissionID string, message string, images []ImageContent, refs *ReferenceSet) sendResult {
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
		result, err := sess.PromptWithReferences(context.Background(), submissionID, [32]byte{submissionID[0], submissionID[len(submissionID)-1]}, true, nil,
			message, images, nil, "", func(error) SubmissionRefusal { return SubmissionRefusal{Status: 500, Message: "failed"} }, refs)
		require.NoError(t, err)
		assert.NotEqual(t, SubmissionRefused, result.Status, result.Refusal)
		var out sendResult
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
	requestAt := func(i int) (string, []map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		require.Greater(t, len(requests), i)
		return requests[i], requestMessages[i]
	}
	waitSaved := func(submissionID string) {
		require.Eventually(t, func() bool {
			kept, err := sqlite.GetTranscript(context.Background(), 7, "artifact", s.ID)
			return err == nil && kept != nil && strings.Contains(kept.SessionFile, `"submission_id":"`+submissionID+`"`)
		}, 10*time.Second, 20*time.Millisecond, "transcript save did not include %s", submissionID)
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
	echoAttachments := func(echo map[string]any) []string {
		require.NotNil(t, echo)
		raw, ok := echo["attachments"].([]any)
		require.True(t, ok, "echo carries attachments")
		ids := make([]string, 0, len(raw))
		for _, item := range raw {
			ids = append(ids, item.(map[string]any)["id"].(string))
		}
		return ids
	}

	first := send(s, "sub-1", "same prompt", nil, refsA(0))
	rawFirst, messagesFirst := requestAt(0)
	assert.Equal(t, 1, strings.Count(rawFirst, baseA), "first image reaches provider exactly once")
	assert.Equal(t, 1, strings.Count(rawFirst, "CSV_FIRST_MARKER"), "first CSV reaches provider exactly once")
	assert.NotContains(t, rawFirst, "CSV_SECOND_MARKER")
	role, count := messageRoleFor(messagesFirst, "CSV_FIRST_MARKER")
	assert.Equal(t, "tool", role)
	assert.Equal(t, 1, count)
	assert.Equal(t, []string{"att-png-a", "att-csv-a"}, echoAttachments(first.echo))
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
	assert.Contains(t, string(file), `"customType":"exhibit_attachments"`)
	assert.Contains(t, string(file), `"attachments":["att-png-a","att-csv-a"]`)
	assert.NotContains(t, string(file), baseA)
	assert.NotContains(t, string(file), "CSV_FIRST_MARKER")

	second := send(s, "sub-2", "same prompt", nil, refsB(1))
	rawSecond, messagesSecond := requestAt(1)
	assert.Equal(t, 1, strings.Count(rawSecond, baseB), "second image reaches provider exactly once")
	assert.Equal(t, 1, strings.Count(rawSecond, "CSV_SECOND_MARKER"))
	assert.NotContains(t, rawSecond, baseA, "old turn's files are not projected into the next turn")
	assert.NotContains(t, rawSecond, "CSV_FIRST_MARKER")
	role, count = messageRoleFor(messagesSecond, "CSV_SECOND_MARKER")
	assert.Equal(t, "tool", role)
	assert.Equal(t, 1, count)
	assert.Equal(t, []string{"att-png-b", "att-csv-b"}, echoAttachments(second.echo))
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
	assert.Equal(t, []string{"att-png-b", "att-csv-b"}, echoAttachments(third.echo))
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
	m.Close(7, s.ID)
	<-s.Done()
	waitForConversationRelease(t, m, s.ID)
	resumed := create(s.ID)
	state = resumed.AttachmentState()
	assert.Empty(t, state.Attachments)
	assert.Zero(t, state.AttachmentRevision)
	requestsBefore := len(requests)
	cold := send(resumed, "sub-cold", "follow up without files", nil, nil)
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(requests) > requestsBefore
	}, 10*time.Second, 10*time.Millisecond)
	rawCold, _ := requestAt(requestsBefore)
	for _, forbidden := range []string{baseA, baseB, "CSV_FIRST_MARKER", "CSV_SECOND_MARKER"} {
		assert.NotContains(t, rawCold, forbidden)
	}
	_, hasAttachments := cold.echo["attachments"]
	assert.False(t, hasAttachments, "legacy follow-up has no attachment echo")
	assert.Empty(t, resumed.AttachmentState().Attachments)
}
