package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func modifyPromptMultipart(t *testing.T, r *Router, sessionID, streamID, submissionID string, request any, files []modifyTestFile) *httptest.ResponseRecorder {
	t.Helper()
	body, contentType := modifyTestMultipart(t, request, files, true)
	url := "/api/agent/sessions/" + sessionID + "/prompt?idle_only=1"
	if streamID != "" {
		url += "&stream_id=" + streamID
	}
	req := httptest.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if submissionID != "" {
		req.Header.Set(agentSubmissionIDHeader, submissionID)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", authHeader())
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func modifyPromptJSONRequest(r *Router, path, submissionID string, body any) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(mustJSONString(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", authHeader())
	if submissionID != "" {
		req.Header.Set(agentSubmissionIDHeader, submissionID)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func mustJSONString(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

type modifyPromptTurnEvents struct {
	echo     map[string]any
	settle   map[string]any
	received []map[string]any
}

func awaitModifyPromptSettlement(t *testing.T, events <-chan agent.StreamEvent) modifyPromptTurnEvents {
	t.Helper()
	var out modifyPromptTurnEvents
	deadline := time.After(45 * time.Second)
	for {
		select {
		case event := <-events:
			var parsed map[string]any
			require.NoError(t, json.Unmarshal(event.Data, &parsed))
			out.received = append(out.received, parsed)
			if parsed["type"] == "message_end" {
				if message, ok := parsed["message"].(map[string]any); ok && message["role"] == "user" {
					out.echo = parsed
				}
			}
			if parsed["type"] == "agent_settled" {
				out.settle = parsed
				return out
			}
		case <-deadline:
			t.Fatal("multipart Modify turn did not settle")
		}
	}
}

func modifyPromptEchoIDs(t *testing.T, echo map[string]any) []string {
	t.Helper()
	require.NotNil(t, echo, "the accepted user echo arrived")
	raw, ok := echo["attachments"].([]any)
	require.True(t, ok, "the user echo carries ordered attachment summaries: %#v", echo)
	ids := make([]string, 0, len(raw))
	for _, item := range raw {
		ids = append(ids, item.(map[string]any)["id"].(string))
	}
	return ids
}

func modifyPromptTicketState(t *testing.T, r *Router, sessionID, streamID, submissionID string) ([]store.AttachmentSummary, uint64, agent.SubmissionTicket) {
	t.Helper()
	path := "/api/agent/sessions/" + sessionID + "/ticket?stream_id=" + streamID
	if submissionID != "" {
		path += "&submission_id=" + submissionID
	}
	w := doJSON(t, r, http.MethodPost, path, nil)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var ticket struct {
		Attachments        []store.AttachmentSummary `json:"attachments"`
		AttachmentRevision uint64                    `json:"attachment_revision"`
		Submission         agent.SubmissionTicket    `json:"submission"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ticket))
	return ticket.Attachments, ticket.AttachmentRevision, ticket.Submission
}

func modifyPromptProviderRequests(h *piHarness) []string {
	h.llm.mu.Lock()
	defer h.llm.mu.Unlock()
	out := make([]string, len(h.llm.turns))
	for i, turn := range h.llm.turns {
		raw, _ := json.Marshal(turn)
		out[i] = string(raw)
	}
	return out
}

func modifyPromptStoredBytes(t *testing.T, r *Router, artifactID, sessionID, attachmentID string) []byte {
	t.Helper()
	att, err := r.cfg.Store.GetAttachment(context.Background(), defaultOwnerID, artifactID, sessionID, attachmentID)
	require.NoError(t, err)
	require.NotNil(t, att)
	rc, err := r.cfg.Blob.Get(context.Background(), att.BlobID)
	require.NoError(t, err)
	data, err := io.ReadAll(rc)
	require.NoError(t, rc.Close())
	require.NoError(t, err)
	return data
}

func waitModifyPromptSaved(t *testing.T, r *Router, artifactID, sessionID string, ids []string) {
	t.Helper()
	require.Eventually(t, func() bool {
		for _, id := range ids {
			att, err := r.cfg.Store.GetAttachment(context.Background(), defaultOwnerID, artifactID, sessionID, id)
			if err != nil || att == nil || att.Status != store.AttachmentSaved {
				return false
			}
		}
		return true
	}, 10*time.Second, 20*time.Millisecond, "staged Modify attachments were not promoted with settled History")
}

func waitModifyPromptSubmission(t *testing.T, r *Router, sessionID, streamID, submissionID, status string) {
	t.Helper()
	require.Eventually(t, func() bool {
		_, _, submission := modifyPromptTicketState(t, r, sessionID, streamID, submissionID)
		return submission.ID == submissionID && submission.Status == status
	}, 10*time.Second, 20*time.Millisecond, "submission %s did not reach %s", submissionID, status)
}

func TestModifyPromptMultipartRealPiAttachmentsLifecycle(t *testing.T) {
	h := newPiHarness(t)
	r := h.router
	r.cfg.ModifyAttachmentsEnabled = true
	artifactID := createArtifact(t, r, map[string]any{"title": "Attachments", "body": counterBody})

	open := doJSON(t, r, http.MethodPost, "/api/agent/sessions", map[string]string{"artifact_id": artifactID})
	require.Equal(t, http.StatusCreated, open.Code, open.Body.String())
	var started struct {
		ID                 string                    `json:"id"`
		StreamID           string                    `json:"stream_id"`
		Attachments        []store.AttachmentSummary `json:"attachments"`
		AttachmentRevision uint64                    `json:"attachment_revision"`
	}
	require.NoError(t, json.Unmarshal(open.Body.Bytes(), &started))
	sessionID, streamID := started.ID, started.StreamID
	t.Cleanup(func() { r.cfg.Agent.Close(defaultOwnerID, sessionID) })
	assert.Empty(t, started.Attachments, "a fresh conversation starts with no active files")
	assert.Zero(t, started.AttachmentRevision)
	live := r.cfg.Agent.Get(defaultOwnerID, sessionID)
	require.NotNil(t, live)
	events, unsubscribe, _ := live.Subscribe()
	defer unsubscribe()

	pngData := modifyTestPNG(t, 2, 2)
	csvData := []byte("name,value\nfirst,1\nCSV_API_MARKER\n")
	files := []modifyTestFile{
		{name: "shot.png", contentType: "image/png", data: pngData},
		{name: "data.csv", contentType: "text/csv", data: csvData},
	}
	firstRequest := map[string]any{
		"message":             "make the button purple",
		"attachment_revision": 0,
		"attachments":         []any{map[string]any{"file": 0}, map[string]any{"file": 1}},
	}
	first := modifyPromptMultipart(t, r, sessionID, streamID, "sub-api-png-csv", firstRequest, files)
	require.Equal(t, http.StatusAccepted, first.Code, first.Body.String())
	assert.NotEmpty(t, first.Header().Get(agentSubmissionStatusHeader))
	assert.Empty(t, first.Header().Get(agentSubmissionReplayedHeader))

	firstTurn := awaitModifyPromptSettlement(t, events)
	ids := modifyPromptEchoIDs(t, firstTurn.echo)
	require.Len(t, ids, 2)
	assert.Equal(t, "sub-api-png-csv", firstTurn.echo["submission_id"])
	assert.Equal(t, float64(1), firstTurn.echo["attachment_revision"])
	assert.Equal(t, false, firstTurn.echo["attachments_inherited"])
	assert.Equal(t, "sub-api-png-csv", firstTurn.settle["submission_id"])

	waitModifyPromptSaved(t, r, artifactID, sessionID, ids)
	rows, err := r.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, artifactID, sessionID)
	require.NoError(t, err)
	require.Len(t, rows, 2, "staging rows from the accepted send remain the conversation's files")

	// The provider request carries the image and CSV text once, with the CSV
	// framed as untrusted tool data and never in the system prompt.
	pngStored := modifyPromptStoredBytes(t, r, artifactID, sessionID, ids[0])
	pngBase64 := base64.StdEncoding.EncodeToString(pngStored)
	requests := modifyPromptProviderRequests(h)
	require.NotEmpty(t, requests)
	foundFile := false
	for _, request := range requests {
		if strings.Contains(request, "CSV_API_MARKER") {
			foundFile = true
			assert.Equal(t, 1, strings.Count(request, "CSV_API_MARKER"), "CSV text appears exactly once per provider request")
		}
		if strings.Contains(request, pngBase64) {
			foundFile = true
			assert.Equal(t, 1, strings.Count(request, pngBase64), "image bytes appear exactly once per provider request")
		}
	}
	assert.True(t, foundFile, "the provider saw the attached image and CSV")
	for _, system := range h.llm.systemPrompts() {
		assert.NotContains(t, system, "CSV_API_MARKER")
		assert.NotContains(t, system, pngBase64)
	}
	// The owner can read exactly the stored bytes through the private route.
	get := doJSON(t, r, http.MethodGet, "/api/artifacts/"+artifactID+"/transcripts/"+sessionID+"/attachments/"+ids[0], nil)
	require.Equal(t, http.StatusOK, get.Code, get.Body.String())
	assert.Equal(t, pngStored, get.Body.Bytes())

	// Open/ticket snapshots expose the active set and revision from one state.
	ticket, revision, submission := modifyPromptTicketState(t, r, sessionID, streamID, "sub-api-png-csv")
	require.Len(t, ticket, 2)
	assert.Equal(t, ids[0], ticket[0].ID)
	assert.Equal(t, ids[1], ticket[1].ID)
	assert.Equal(t, uint64(1), revision)
	assert.Equal(t, agent.SubmissionDone, submission.Status)

	// The stored Pi session file carries ordered IDs only, never file bytes.
	require.Eventually(t, func() bool {
		tr, err := r.cfg.Store.GetTranscript(context.Background(), defaultOwnerID, artifactID, sessionID)
		return err == nil && tr != nil && strings.Contains(tr.SessionFile, `"submission_id":"sub-api-png-csv"`)
	}, 10*time.Second, 20*time.Millisecond)
	tr, err := r.cfg.Store.GetTranscript(context.Background(), defaultOwnerID, artifactID, sessionID)
	require.NoError(t, err)
	require.NotNil(t, tr)
	assert.Contains(t, tr.SessionFile, `"customType":"exhibit_attachments"`)
	assert.Contains(t, tr.SessionFile, `"attachments":["`+ids[0]+`","`+ids[1]+`"]`)
	assert.NotContains(t, tr.SessionFile, pngBase64)
	assert.NotContains(t, tr.SessionFile, "CSV_API_MARKER")

	providerCalls := len(modifyPromptProviderRequests(h))

	// A legacy JSON prompt with no explicit selection is rejected while a
	// live set exists, returning the same active set and revision.
	legacy := modifyPromptJSONRequest(r, "/api/agent/sessions/"+sessionID+"/prompt", "", map[string]any{"message": "make it red"})
	require.Equal(t, http.StatusConflict, legacy.Code, legacy.Body.String())
	var changed struct {
		Code               string                    `json:"code"`
		Attachments        []store.AttachmentSummary `json:"attachments"`
		AttachmentRevision uint64                    `json:"attachment_revision"`
	}
	require.NoError(t, json.Unmarshal(legacy.Body.Bytes(), &changed))
	assert.Equal(t, "attachment_changed", changed.Code)
	assert.Len(t, changed.Attachments, 2)
	assert.Equal(t, uint64(1), changed.AttachmentRevision)
	assert.Len(t, modifyPromptProviderRequests(h), providerCalls, "a missing selection dispatches nothing")

	// A stale revision is a recorded refusal with the current snapshot.
	stale := modifyPromptMultipart(t, r, sessionID, streamID, "sub-api-stale-1", map[string]any{
		"message": "clear stale", "attachment_revision": 0, "attachments": []any{},
	}, nil)
	require.Equal(t, http.StatusConflict, stale.Code, stale.Body.String())
	assert.Equal(t, agent.SubmissionRefused, stale.Header().Get(agentSubmissionStatusHeader))
	require.NoError(t, json.Unmarshal(stale.Body.Bytes(), &changed))
	assert.Equal(t, "attachment_changed", changed.Code)
	assert.Len(t, changed.Attachments, 2)
	assert.Equal(t, uint64(1), changed.AttachmentRevision)
	assert.Len(t, modifyPromptProviderRequests(h), providerCalls)

	// Equal selection inherits the active set without bumping revision.
	inherit := modifyPromptMultipart(t, r, sessionID, streamID, "sub-api-inherit", map[string]any{
		"message":             "make the button purple again",
		"attachment_revision": 1,
		"attachments": []any{
			map[string]any{"id": ids[0]}, map[string]any{"id": ids[1]},
		},
	}, nil)
	require.Equal(t, http.StatusAccepted, inherit.Code, inherit.Body.String())
	inheritTurn := awaitModifyPromptSettlement(t, events)
	assert.Equal(t, []string{ids[0], ids[1]}, modifyPromptEchoIDs(t, inheritTurn.echo))
	assert.Equal(t, float64(1), inheritTurn.echo["attachment_revision"])
	assert.Equal(t, true, inheritTurn.echo["attachments_inherited"])
	waitModifyPromptSubmission(t, r, sessionID, streamID, "sub-api-inherit", agent.SubmissionDone)
	inheritRequests := modifyPromptProviderRequests(h)[providerCalls:]
	require.NotEmpty(t, inheritRequests)
	for _, request := range inheritRequests {
		assert.Equal(t, 1, strings.Count(request, "CSV_API_MARKER"), "inherited files appear once in the follow-up turn")
		assert.Equal(t, 1, strings.Count(request, pngBase64))
	}
	providerCalls = len(modifyPromptProviderRequests(h))

	// Replaying the immutable first send returns its receipt without staging
	// new rows, writing blobs or calling the provider again.
	replay := modifyPromptMultipart(t, r, sessionID, streamID, "sub-api-png-csv", firstRequest, files)
	require.Equal(t, http.StatusAccepted, replay.Code, replay.Body.String())
	assert.Equal(t, agent.SubmissionDone, replay.Header().Get(agentSubmissionStatusHeader))
	assert.Equal(t, "true", replay.Header().Get(agentSubmissionReplayedHeader))
	assert.Len(t, modifyPromptProviderRequests(h), providerCalls)
	rows, err = r.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, artifactID, sessionID)
	require.NoError(t, err)
	assert.Len(t, rows, 2, "an exact retry does not stage duplicate rows")

	// Reusing the ID for a different prompt conflicts and dispatches nothing.
	conflict := modifyPromptMultipart(t, r, sessionID, streamID, "sub-api-png-csv", map[string]any{
		"message":             "make the button green",
		"attachment_revision": 0,
		"attachments":         []any{map[string]any{"file": 0}, map[string]any{"file": 1}},
	}, files)
	require.Equal(t, http.StatusConflict, conflict.Code, conflict.Body.String())
	assert.Equal(t, agent.SubmissionRefused, conflict.Header().Get(agentSubmissionStatusHeader))
	assert.Contains(t, conflict.Body.String(), "submission_conflict")
	assert.NotContains(t, conflict.Body.String(), "make the button green")
	assert.Len(t, modifyPromptProviderRequests(h), providerCalls)
	rows, err = r.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, artifactID, sessionID)
	require.NoError(t, err)
	assert.Len(t, rows, 2, "a conflicting retry does not stage rows")

	// Explicit empty selection clears the active set and bumps revision.
	clear := modifyPromptMultipart(t, r, sessionID, streamID, "sub-api-clear", map[string]any{
		"message": "make it blue", "attachment_revision": 1, "attachments": []any{},
	}, nil)
	require.Equal(t, http.StatusAccepted, clear.Code, clear.Body.String())
	clearTurn := awaitModifyPromptSettlement(t, events)
	assert.Empty(t, modifyPromptEchoIDs(t, clearTurn.echo))
	assert.Equal(t, float64(2), clearTurn.echo["attachment_revision"])
	assert.Equal(t, false, clearTurn.echo["attachments_inherited"])
	waitModifyPromptSubmission(t, r, sessionID, streamID, "sub-api-clear", agent.SubmissionDone)
	clearRequests := modifyPromptProviderRequests(h)[providerCalls:]
	require.NotEmpty(t, clearRequests)
	for _, request := range clearRequests {
		assert.NotContains(t, request, "CSV_API_MARKER")
		assert.NotContains(t, request, pngBase64)
	}
	clearIDs, clearRevision, _ := modifyPromptTicketState(t, r, sessionID, streamID, "")
	assert.Empty(t, clearIDs)
	assert.Equal(t, uint64(2), clearRevision)
	rows, err = r.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, artifactID, sessionID)
	require.NoError(t, err)
	assert.Len(t, rows, 2, "clearing the active set keeps History files")

	staleAfterClear := modifyPromptMultipart(t, r, sessionID, streamID, "sub-api-stale-2", map[string]any{
		"message": "wrong revision", "attachment_revision": 1, "attachments": []any{},
	}, nil)
	require.Equal(t, http.StatusConflict, staleAfterClear.Code, staleAfterClear.Body.String())
	require.NoError(t, json.Unmarshal(staleAfterClear.Body.Bytes(), &changed))
	assert.Equal(t, "attachment_changed", changed.Code)
	assert.Empty(t, changed.Attachments)
	assert.Equal(t, uint64(2), changed.AttachmentRevision)

	closeAndWait(t, r, sessionID)
}

func TestModifyPromptRemoveAvailabilityAndUnsavedProtection(t *testing.T) {
	h := newPiHarness(t)
	r := h.router
	r.cfg.ModifyAttachmentsEnabled = true
	artifactID := createArtifact(t, r, map[string]any{"title": "Remove", "body": counterBody})
	sessionID := startSessionFor(t, r, artifactID)
	live := r.cfg.Agent.Get(defaultOwnerID, sessionID)
	require.NotNil(t, live)
	streamID := live.StreamID
	events, unsubscribe, _ := live.Subscribe()
	defer unsubscribe()

	release := h.llm.holdResponses()
	released := false
	defer func() {
		if !released {
			release()
		}
	}()
	pngData := modifyTestPNG(t, 2, 2)
	send := modifyPromptMultipart(t, r, sessionID, streamID, "sub-api-protect", map[string]any{
		"message": "make the button purple", "attachment_revision": 0,
		"attachments": []any{map[string]any{"file": 0}},
	}, []modifyTestFile{{name: "shot.png", contentType: "image/png", data: pngData}})
	require.Equal(t, http.StatusAccepted, send.Code, send.Body.String())
	require.Eventually(t, func() bool {
		rows, err := r.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, artifactID, sessionID)
		return err == nil && len(rows) == 1
	}, 5*time.Second, 10*time.Millisecond)
	rows, err := r.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, artifactID, sessionID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	id := rows[0].ID
	deleteWhileInUse := doJSON(t, r, http.MethodDelete, "/api/artifacts/"+artifactID+"/transcripts/"+sessionID+"/attachments/"+id, nil)
	require.Equal(t, http.StatusConflict, deleteWhileInUse.Code, deleteWhileInUse.Body.String())
	assert.Contains(t, deleteWhileInUse.Body.String(), "attachment_in_use")

	release()
	released = true
	turn := awaitModifyPromptSettlement(t, events)
	require.Equal(t, id, modifyPromptEchoIDs(t, turn.echo)[0])
	waitModifyPromptSaved(t, r, artifactID, sessionID, []string{id})

	deleted := doJSON(t, r, http.MethodDelete, "/api/artifacts/"+artifactID+"/transcripts/"+sessionID+"/attachments/"+id, nil)
	require.Equal(t, http.StatusOK, deleted.Code, deleted.Body.String())
	var result modifyAttachmentDeleteResult
	require.NoError(t, json.Unmarshal(deleted.Body.Bytes(), &result))
	assert.False(t, result.Deleted, "a saved file tombstones so History still shows it unavailable")
	assert.True(t, result.Attachment.Unavailable)

	active, revision, _ := modifyPromptTicketState(t, r, sessionID, streamID, "")
	require.Len(t, active, 1)
	assert.True(t, active[0].Unavailable, "live selection sees the removal")
	assert.Equal(t, uint64(2), revision, "removal invalidates the active selection revision")
	assert.Equal(t, http.StatusNotFound, doJSON(t, r, http.MethodGet,
		"/api/artifacts/"+artifactID+"/transcripts/"+sessionID+"/attachments/"+id, nil).Code)

	// A legacy prompt stays refused until the unavailable marker is replaced
	// or explicitly cleared.
	legacy := modifyPromptJSONRequest(r, "/api/agent/sessions/"+sessionID+"/prompt", "", map[string]any{"message": "make it red"})
	require.Equal(t, http.StatusConflict, legacy.Code, legacy.Body.String())
	assert.Contains(t, legacy.Body.String(), `"attachment_changed"`)

	closeAndWait(t, r, sessionID)
}

func TestModifyPromptRefusalCleanupGuardAndDisabledMode(t *testing.T) {
	t.Run("guard refusal releases staged upload and keeps bytes out of inference", func(t *testing.T) {
		h := newPiHarnessWith(t, false, mockGuardrail)
		r := h.router
		r.cfg.ModifyAttachmentsEnabled = true
		artifactID := createArtifact(t, r, map[string]any{"title": "Guard", "body": greenButtonArtifact})
		sessionID := startSessionFor(t, r, artifactID)
		live := r.cfg.Agent.Get(defaultOwnerID, sessionID)
		require.NotNil(t, live)
		streamID := live.StreamID
		before := storageUsed(t, r)

		response := modifyPromptMultipart(t, r, sessionID, streamID, "sub-api-guard", map[string]any{
			"message": "mock-policy-violation use this image", "attachment_revision": 0,
			"attachments": []any{map[string]any{"file": 0}},
		}, []modifyTestFile{{name: "shot.png", contentType: "image/png", data: modifyTestPNG(t, 2, 2)}})
		require.Equal(t, http.StatusUnprocessableEntity, response.Code, response.Body.String())
		assert.Equal(t, agent.SubmissionRefused, response.Header().Get(agentSubmissionStatusHeader))
		assert.Contains(t, response.Body.String(), agent.GuardrailBlockedReply)
		assert.Zero(t, agentTurns(h), "the blocked turn never reached the agent model")
		assert.Equal(t, before, storageUsed(t, r), "a refused upload releases its bytes")
		rows, err := r.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, artifactID, sessionID)
		require.NoError(t, err)
		assert.Empty(t, rows, "a refused upload leaves no staged row")
		pending, pendingErr := r.cfg.Store.PendingBlobDeletions(context.Background())
		require.NoError(t, pendingErr)
		assert.Empty(t, pending, "a refused upload leaves no pending blob cleanup")

		retry := modifyPromptMultipart(t, r, sessionID, streamID, "sub-api-guard", map[string]any{
			"message": "mock-policy-violation use this image", "attachment_revision": 0,
			"attachments": []any{map[string]any{"file": 0}},
		}, []modifyTestFile{{name: "shot.png", contentType: "image/png", data: modifyTestPNG(t, 2, 2)}})
		require.Equal(t, http.StatusUnprocessableEntity, retry.Code, retry.Body.String())
		assert.Equal(t, "true", retry.Header().Get(agentSubmissionReplayedHeader))
		assert.Equal(t, before, storageUsed(t, r))
		closeAndWait(t, r, sessionID)
	})

	t.Run("privacy refusal releases staged upload", func(t *testing.T) {
		h := newPiHarness(t)
		r := h.router
		r.cfg.ModifyAttachmentsEnabled = true
		artifactID := createArtifact(t, r, map[string]any{"title": "Privacy", "body": counterBody})
		sessionID := startSessionFor(t, r, artifactID)
		live := r.cfg.Agent.Get(defaultOwnerID, sessionID)
		require.NotNil(t, live)
		before := storageUsed(t, r)
		response := modifyPromptMultipart(t, r, sessionID, live.StreamID, "sub-api-privacy", map[string]any{
			"message": "use this image", "attachment_revision": 0,
			"attachments":          []any{map[string]any{"file": 0}},
			"expect_private_state": true,
		}, []modifyTestFile{{name: "shot.png", contentType: "image/png", data: modifyTestPNG(t, 2, 2)}})
		require.Equal(t, http.StatusConflict, response.Code, response.Body.String())
		assert.Equal(t, agent.SubmissionRefused, response.Header().Get(agentSubmissionStatusHeader))
		assert.Contains(t, response.Body.String(), `"privacy_changed"`)
		rows, err := r.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, artifactID, sessionID)
		require.NoError(t, err)
		assert.Empty(t, rows)
		assert.Equal(t, before, storageUsed(t, r))
		closeAndWait(t, r, sessionID)
	})

	t.Run("disabled mode blocks new files but keeps ordinary JSON and removal", func(t *testing.T) {
		h := newPiHarness(t)
		r := h.router
		artifactID := createArtifact(t, r, map[string]any{"title": "Disabled", "body": counterBody})
		sessionID := startSessionFor(t, r, artifactID)
		live := r.cfg.Agent.Get(defaultOwnerID, sessionID)
		require.NotNil(t, live)
		streamID := live.StreamID
		before := storageUsed(t, r)
		pngData := modifyTestPNG(t, 2, 2)
		blocked := modifyPromptMultipart(t, r, sessionID, streamID, "sub-api-disabled", map[string]any{
			"message": "use this image", "attachment_revision": 0,
			"attachments": []any{map[string]any{"file": 0}},
		}, []modifyTestFile{{name: "shot.png", contentType: "image/png", data: pngData}})
		require.Equal(t, http.StatusForbidden, blocked.Code, blocked.Body.String())
		assert.Equal(t, agent.SubmissionRefused, blocked.Header().Get(agentSubmissionStatusHeader))
		assert.Contains(t, blocked.Body.String(), "attachments_disabled")
		assert.Equal(t, before, storageUsed(t, r))
		assert.Empty(t, modifyPromptProviderRequests(h))

		// Ordinary JSON without files remains exactly as before.
		events, unsubscribe, _ := live.Subscribe()
		defer unsubscribe()
		normal := doJSON(t, r, http.MethodPost, "/api/agent/sessions/"+sessionID+"/prompt", map[string]any{"message": "make the button purple"})
		require.Equal(t, http.StatusAccepted, normal.Code, normal.Body.String())
		assert.Empty(t, normal.Header().Get(agentSubmissionStatusHeader))
		awaitModifyPromptSettlement(t, events)

		// Reading and removing an existing file still works with the switch off.
		upload := modifyTestUpload(t, map[string]any{
			"message": "existing", "attachment_revision": 0,
			"attachments": []any{map[string]any{"file": 0}},
		}, []modifyTestFile{{name: "existing.png", contentType: "image/png", data: pngData}})
		resolved, err := r.resolveModifyUploadReferences(context.Background(), messages.EnglishUS, defaultOwnerID, artifactID, sessionID, upload)
		require.NoError(t, err)
		resolved.Release()
		id := resolved.Files[0].Summary.ID
		get := doJSON(t, r, http.MethodGet, "/api/artifacts/"+artifactID+"/transcripts/"+sessionID+"/attachments/"+id, nil)
		require.Equal(t, http.StatusOK, get.Code, get.Body.String())
		assert.Equal(t, resolved.Files[0].Data, get.Body.Bytes())
		deleted := doJSON(t, r, http.MethodDelete, "/api/artifacts/"+artifactID+"/transcripts/"+sessionID+"/attachments/"+id, nil)
		require.Equal(t, http.StatusOK, deleted.Code, deleted.Body.String())
		closeAndWait(t, r, sessionID)
	})
}

func TestModifyPromptPresentationKeepsUserEchoMetadata(t *testing.T) {
	line := []byte(`{"type":"message_end","message":{"role":"user","content":"hello"},"submission_id":"sub-present","attachments":[{"id":"att-1","name":"a.png","mime_type":"image/png","size":4}],"attachment_revision":3,"attachments_inherited":true}`)
	out := (&agentMarkdownStream{}).renderEvent(line)
	var parsed map[string]any
	require.NoError(t, json.Unmarshal(out, &parsed))
	assert.Equal(t, "sub-present", parsed["submission_id"])
	assert.Equal(t, float64(3), parsed["attachment_revision"])
	assert.Equal(t, true, parsed["attachments_inherited"])
	attachments, ok := parsed["attachments"].([]any)
	require.True(t, ok)
	require.Len(t, attachments, 1)
	assert.Equal(t, "att-1", attachments[0].(map[string]any)["id"])
}
