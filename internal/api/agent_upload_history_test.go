package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func waitAttachmentHistoryTurns(t *testing.T, r *Router, artifactID, sessionID string, want int) []store.AttachmentTurn {
	t.Helper()
	var turns []store.AttachmentTurn
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		got, err := r.cfg.Store.ListAttachmentTurns(context.Background(), defaultOwnerID, artifactID, sessionID)
		if !assert.NoError(c, err) {
			return
		}
		if !assert.Len(c, got, want) {
			return
		}
		turns = got
	}, 30*time.Second, 50*time.Millisecond)
	return turns
}

// attachmentHistoryTurnChunk returns the rendered modify-attachments element
// for one turn. The element has no nested div, so its first closing div ends
// exactly the controls belonging to that message.
func attachmentHistoryTurnChunk(t *testing.T, fragment, turnID string) string {
	t.Helper()
	marker := `data-turn-id="` + turnID + `"`
	markerAt := strings.Index(fragment, marker)
	require.NotEqual(t, -1, markerAt, "History rendered no attachment row for %s", turnID)
	start := strings.LastIndex(fragment[:markerAt], `<div class="modify-attachments`)
	require.NotEqual(t, -1, start, "History row for %s has no attachment element", turnID)
	end := strings.Index(fragment[start:], "</div>")
	require.NotEqual(t, -1, end, "History row for %s has no closing element", turnID)
	return fragment[start : start+end]
}

func TestAgentPromptMixedInheritedNewUploadIsExplicitInHistory(t *testing.T) {
	h := newPiHarness(t)
	r := h.router
	r.cfg.ModifyAttachmentsEnabled = true
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Attachment history", "body": counterBody})

	created := doJSON(t, r, "POST", "/api/agent/sessions", map[string]string{"artifact_id": id})
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var sessionInfo struct {
		ID       string `json:"id"`
		StreamID string `json:"stream_id"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &sessionInfo))
	require.NotEmpty(t, sessionInfo.ID)
	require.NotEmpty(t, sessionInfo.StreamID)
	t.Cleanup(func() { r.cfg.Agent.Close(defaultOwnerID, sessionInfo.ID) })
	session := r.cfg.Agent.Get(defaultOwnerID, sessionInfo.ID)
	require.NotNil(t, session)
	events, unsubscribe, _ := session.Subscribe()
	defer unsubscribe()
	path := "/api/agent/sessions/" + sessionInfo.ID + "/prompt?idle_only=1&stream_id=" + sessionInfo.StreamID

	send := func(request map[string]any, files []agentUploadTestFile) (string, *httptest.ResponseRecorder) {
		t.Helper()
		w := doAgentUploadMultipart(t, r, path, request, files)
		require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
		var accepted struct {
			Accepted bool   `json:"accepted"`
			TurnID   string `json:"turn_id"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &accepted))
		require.True(t, accepted.Accepted)
		require.NotEmpty(t, accepted.TurnID)
		return accepted.TurnID, w
	}

	turn1, firstResponse := send(map[string]any{
		"message": "first upload", "submission_id": "history-first-1", "attachment_revision": 0,
	}, []agentUploadTestFile{{name: "first.txt", contentType: "text/plain", data: []byte("FIRST_FILE")}})
	assert.Empty(t, firstResponse.Header().Get("X-Exhibit-Submission-Replayed"))
	settles(t, events, 1)
	waitAttachmentHistoryTurns(t, r, id, sessionInfo.ID, 1)
	active := session.ActiveAttachments()
	require.Equal(t, uint64(1), active.AttachmentRevision)
	require.Len(t, active.Attachments, 1)
	assert.Equal(t, "first.txt", active.Attachments[0].Name)
	firstID := active.Attachments[0].ID

	// Omitted attachment_ids inherits first.txt and appends the newly uploaded
	// second.txt. The resulting turn is mixed, so it must be explicit in
	// History instead of inheriting the compact rendering.
	mixedRequest := map[string]any{
		"message": "mixed inherited and new", "submission_id": "history-mixed-1", "attachment_revision": 1,
	}
	mixedFiles := []agentUploadTestFile{{name: "second.txt", contentType: "text/plain", data: []byte("SECOND_FILE")}}
	turn2, mixedResponse := send(mixedRequest, mixedFiles)
	assert.Empty(t, mixedResponse.Header().Get("X-Exhibit-Submission-Replayed"))
	settles(t, events, 1)
	waitAttachmentHistoryTurns(t, r, id, sessionInfo.ID, 2)
	active = session.ActiveAttachments()
	require.Equal(t, uint64(2), active.AttachmentRevision, "appending a new file advances the active revision")
	require.Len(t, active.Attachments, 2)
	assert.Equal(t, []string{"first.txt", "second.txt"}, []string{active.Attachments[0].Name, active.Attachments[1].Name})
	assert.Equal(t, firstID, active.Attachments[0].ID)
	secondID := active.Attachments[1].ID

	// An exact retry of the mixed upload replays its accepted turn without
	// staging or dispatching again.
	providerTurns := h.recordedTurnCount()
	replayedTurn2, mixedReplay := send(mixedRequest, mixedFiles)
	assert.Equal(t, "true", mixedReplay.Header().Get("X-Exhibit-Submission-Replayed"))
	assert.Equal(t, turn2, replayedTurn2)
	assert.Equal(t, providerTurns, h.recordedTurnCount(), "an exact mixed retry makes no second model request")
	rows, err := r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, sessionInfo.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 2, "an exact mixed retry stages no duplicate upload")
	assert.Equal(t, uint64(2), session.ActiveAttachments().AttachmentRevision)

	// A fresh submission against the old revision is refused before staging.
	stale := doAgentUploadMultipart(t, r, path, map[string]any{
		"message": "stale mixed upload", "submission_id": "history-stale-1", "attachment_revision": 1,
	}, []agentUploadTestFile{{name: "stale.txt", contentType: "text/plain", data: []byte("STALE")}})
	require.Equal(t, http.StatusConflict, stale.Code, stale.Body.String())
	assert.Contains(t, stale.Body.String(), `"code":"attachment_changed"`)
	assert.Contains(t, stale.Body.String(), `"attachment_revision":2`)
	assert.Equal(t, providerTurns, h.recordedTurnCount())
	rows, err = r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, sessionInfo.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 2)

	// A follow-up with no new files stays purely inherited and compact.
	inheritedRequest := map[string]any{
		"message": "pure inherited follow-up", "submission_id": "history-inherited-1", "attachment_revision": 2,
	}
	turn3, inheritedResponse := send(inheritedRequest, nil)
	assert.Empty(t, inheritedResponse.Header().Get("X-Exhibit-Submission-Replayed"))
	settles(t, events, 1)
	waitAttachmentHistoryTurns(t, r, id, sessionInfo.ID, 3)
	active = session.ActiveAttachments()
	assert.Equal(t, uint64(2), active.AttachmentRevision, "a pure inherited follow-up keeps the revision unchanged")
	require.Len(t, active.Attachments, 2)
	assert.Equal(t, []string{"first.txt", "second.txt"}, []string{active.Attachments[0].Name, active.Attachments[1].Name})

	providerTurnsInherited := h.recordedTurnCount()
	replayedTurn3, inheritedReplay := send(inheritedRequest, nil)
	assert.Equal(t, "true", inheritedReplay.Header().Get("X-Exhibit-Submission-Replayed"))
	assert.Equal(t, turn3, replayedTurn3)
	assert.Equal(t, providerTurnsInherited, h.recordedTurnCount(), "an exact inherited retry makes no second model request")

	turns := waitAttachmentHistoryTurns(t, r, id, sessionInfo.ID, 3)
	require.Len(t, turns, 3)
	assert.Equal(t, turn1, turns[0].TurnID)
	assert.False(t, turns[0].Inherited)
	require.Len(t, turns[0].Attachments, 1)
	assert.Equal(t, firstID, turns[0].Attachments[0].ID)
	assert.Equal(t, turn2, turns[1].TurnID)
	assert.False(t, turns[1].Inherited, "a mixed inherited-plus-new upload is stored as explicit")
	require.Len(t, turns[1].Attachments, 2)
	assert.Equal(t, []string{firstID, secondID}, []string{turns[1].Attachments[0].ID, turns[1].Attachments[1].ID})
	assert.Equal(t, turn3, turns[2].TurnID)
	assert.True(t, turns[2].Inherited, "a pure inherited follow-up keeps compact History rendering")
	require.Len(t, turns[2].Attachments, 2)
	assert.Equal(t, []string{firstID, secondID}, []string{turns[2].Attachments[0].ID, turns[2].Attachments[1].ID})

	// The transcript JSON exposes the same stored flags and ordered summaries.
	transcriptResponse := doJSON(t, r, "GET", "/api/artifacts/"+id+"/transcripts/"+sessionInfo.ID, nil)
	require.Equal(t, http.StatusOK, transcriptResponse.Code, transcriptResponse.Body.String())
	var transcript struct {
		Messages []agent.TranscriptMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(transcriptResponse.Body.Bytes(), &transcript))
	byTurn := map[string]agent.TranscriptMessage{}
	for _, message := range transcript.Messages {
		if message.TurnID != "" {
			byTurn[message.TurnID] = message
		}
	}
	require.Contains(t, byTurn, turn2)
	assert.False(t, byTurn[turn2].Inherited)
	require.Len(t, byTurn[turn2].Attachments, 2)
	assert.Equal(t, []string{"first.txt", "second.txt"}, []string{byTurn[turn2].Attachments[0].Name, byTurn[turn2].Attachments[1].Name})
	require.Contains(t, byTurn, turn3)
	assert.True(t, byTurn[turn3].Inherited)
	require.Len(t, byTurn[turn3].Attachments, 2)
	assert.Equal(t, []string{"first.txt", "second.txt"}, []string{byTurn[turn3].Attachments[0].Name, byTurn[turn3].Attachments[1].Name})

	// History's rendered rows keep all owner controls on the mixed message:
	// preview, download, reuse and removal for both ordered files.
	fragment := getPage(t, r, "/partials/agent-transcript?artifact="+id+"&session="+sessionInfo.ID)
	mixedRow := attachmentHistoryTurnChunk(t, fragment, turn2)
	assert.Contains(t, mixedRow, `data-inherited="false"`)
	assert.NotContains(t, mixedRow, "is-inherited")
	assert.Equal(t, 2, strings.Count(mixedRow, "data-attachment-item"))
	assert.Equal(t, 2, strings.Count(mixedRow, "data-attachment-open"))
	assert.Equal(t, 2, strings.Count(mixedRow, "data-attachment-use"))
	assert.Equal(t, 2, strings.Count(mixedRow, "data-attachment-remove"))
	assert.Less(t, strings.Index(mixedRow, "first.txt"), strings.Index(mixedRow, "second.txt"))

	// The pure inherited follow-up stays compact while preserving the order.
	inheritedRow := attachmentHistoryTurnChunk(t, fragment, turn3)
	assert.Contains(t, inheritedRow, `data-inherited="true"`)
	assert.Contains(t, inheritedRow, `class="modify-attachments is-inherited"`)
	assert.Equal(t, 2, strings.Count(inheritedRow, "data-attachment-item"))
	assert.NotContains(t, inheritedRow, "data-attachment-open")
	assert.NotContains(t, inheritedRow, "data-attachment-use")
	assert.NotContains(t, inheritedRow, "data-attachment-remove")
	assert.Less(t, strings.Index(inheritedRow, "first.txt"), strings.Index(inheritedRow, "second.txt"))
}
