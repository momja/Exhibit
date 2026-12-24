package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func transcriptFileWithSubmission(submissionID string) string {
	quoted, _ := json.Marshal(submissionID)
	return `{"type":"message","id":"u1","message":{"role":"user","content":"hello"}}` + "\n" +
		`{"type":"custom","id":"c1","parentId":"u1","customType":"jigsmith_attachments","data":{"anchor":"u1","submission_id":` + string(quoted) + `,"attachments":[],"inherited":false}}` + "\n"
}

func TestSubmissionTicketProcessLostDurableLookup(t *testing.T) {
	r := newTestRouter(t)
	artifactA := createArtifact(t, r, map[string]any{"title": "A", "body": counterBody})
	artifactB := createArtifact(t, r, map[string]any{"title": "B", "body": counterBody})
	script := `#!/bin/sh
while IFS= read -r line; do
  id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
  if [ -n "$id" ]; then printf '{"type":"response","id":"%s","success":true}\n' "$id"; fi
done
`
	session, _ := scriptedSubmissionSession(t, r, artifactA, script)

	require.NoError(t, r.cfg.Store.SaveTranscript(context.Background(), defaultOwnerID, store.Transcript{
		ArtifactID: artifactA, SessionID: session.ID, Title: "hello",
		SessionFile: transcriptFileWithSubmission("sub-durable"),
	}))
	require.NoError(t, r.cfg.Store.SaveTranscript(context.Background(), defaultOwnerID, store.Transcript{
		ArtifactID: artifactB, SessionID: session.ID, Title: "hello",
		SessionFile: transcriptFileWithSubmission("sub-other-artifact"),
	}))

	// A live process with the matching stream still exposes the receipt and
	// the pending-interaction snapshot (empty when nothing is waiting).
	matching := doJSON(t, r, http.MethodPost,
		"/api/agent/sessions/"+session.ID+"/ticket?stream_id="+session.StreamID+"&submission_id=sub-unknown-live", nil)
	require.Equal(t, http.StatusCreated, matching.Code, matching.Body.String())
	var ticket struct {
		Submission struct {
			ID                  string           `json:"id"`
			Status              string           `json:"status"`
			PendingInteractions []map[string]any `json:"pending_interactions"`
		} `json:"submission"`
	}
	require.NoError(t, json.Unmarshal(matching.Body.Bytes(), &ticket))
	assert.Equal(t, "sub-unknown-live", ticket.Submission.ID)
	assert.Equal(t, agent.SubmissionUnknown, ticket.Submission.Status)
	require.NotNil(t, ticket.Submission.PendingInteractions)
	assert.Empty(t, ticket.Submission.PendingInteractions)

	// Both identifiers are required for the process-lost lookup.
	missingStream := doJSON(t, r, http.MethodPost,
		"/api/agent/sessions/"+session.ID+"/ticket?submission_id=sub-durable", nil)
	assert.Equal(t, http.StatusBadRequest, missingStream.Code)
	invalidID := doJSON(t, r, http.MethodPost,
		"/api/agent/sessions/"+session.ID+"/ticket?stream_id="+session.StreamID+"&submission_id=bad+id", nil)
	assert.Equal(t, http.StatusBadRequest, invalidID.Code)

	processLost := func(path string) (int, bool, bool) {
		t.Helper()
		w := doJSON(t, r, http.MethodPost, path, nil)
		if w.Code != http.StatusConflict {
			return w.Code, false, false
		}
		var body struct {
			ProcessLost *bool `json:"process_lost"`
			Durable     *bool `json:"durable"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
		require.NotNil(t, body.ProcessLost)
		require.NotNil(t, body.Durable)
		return w.Code, *body.ProcessLost, *body.Durable
	}

	// A replaced process (old stream id) still answers only within the
	// artifact the live process belongs to. The reconnect's artifact must be
	// supplied and must agree with that process; another artifact fails closed.
	stale := "/api/agent/sessions/" + session.ID + "/ticket?stream_id=stale-process&submission_id="
	code, lost, durable := processLost(stale + "sub-durable")
	assert.Equal(t, http.StatusConflict, code)
	assert.True(t, lost)
	assert.False(t, durable, "no artifact provided never scans other conversations")
	_, lost, durable = processLost(stale + "sub-durable&artifact_id=" + artifactA)
	assert.True(t, lost)
	assert.True(t, durable)
	_, lost, durable = processLost(stale + "sub-other-artifact&artifact_id=" + artifactA)
	assert.True(t, lost)
	assert.False(t, durable, "the artifact's own transcript does not contain that submission")
	_, lost, durable = processLost(stale + "sub-other-artifact&artifact_id=" + artifactB)
	assert.True(t, lost)
	assert.False(t, durable, "a mismatched artifact fails closed")
	_, lost, durable = processLost(stale + "sub-durable&artifact_id=" + artifactB)
	assert.True(t, lost)
	assert.False(t, durable, "a mismatched artifact fails closed")
	_, lost, durable = processLost(stale + "sub-unknown&artifact_id=" + artifactA)
	assert.True(t, lost)
	assert.False(t, durable)

	closeAndWait(t, r, session.ID)

	// With the process gone, only a direct owner/artifact/conversation lookup
	// can prove durable acceptance; no artifact means durable false.
	gone := "/api/agent/sessions/" + session.ID + "/ticket?stream_id=" + session.StreamID + "&submission_id="
	code, lost, durable = processLost(gone + "sub-durable")
	assert.Equal(t, http.StatusConflict, code)
	assert.True(t, lost)
	assert.False(t, durable, "no artifact provided returns durable false")
	_, lost, durable = processLost(gone + "sub-durable&artifact_id=" + artifactA)
	assert.True(t, lost)
	assert.True(t, durable)
	_, lost, durable = processLost(gone + "sub-other-artifact&artifact_id=" + artifactA)
	assert.True(t, lost)
	assert.False(t, durable)
	_, lost, durable = processLost(gone + "sub-durable&artifact_id=" + artifactB)
	assert.True(t, lost)
	assert.False(t, durable, "explicit artifact scope rejects another artifact")
	_, lost, durable = processLost(gone + "sub-other-artifact&artifact_id=" + artifactB)
	assert.True(t, lost)
	assert.True(t, durable, "the supplied artifact's own conversation is honored")
	_, lost, durable = processLost(gone + "sub-never-saved&artifact_id=" + artifactA)
	assert.True(t, lost)
	assert.False(t, durable, "an unknown submission is not durable")
	_, lost, durable = processLost("/api/agent/sessions/other-conversation/ticket?stream_id=" + session.StreamID +
		"&submission_id=sub-durable&artifact_id=" + artifactA)
	assert.True(t, lost)
	assert.False(t, durable, "another conversation id is out of scope")

	// Without a submission id the old missing-session answer is unchanged.
	missing := doJSON(t, r, http.MethodPost,
		"/api/agent/sessions/"+session.ID+"/ticket?stream_id="+session.StreamID, nil)
	assert.Equal(t, http.StatusNotFound, missing.Code)
}

func TestModifyMultipartValidationRecordsDefiniteRefusal(t *testing.T) {
	r := newTestRouter(t)
	r.cfg.ModifyAttachmentsEnabled = true
	artifactID := createArtifact(t, r, map[string]any{"title": "Validation", "body": counterBody})
	script := `#!/bin/sh
while IFS= read -r line; do
  id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
  if [ -n "$id" ]; then printf '{"type":"response","id":"%s","success":true}\n' "$id"; fi
done
`
	session, _ := scriptedSubmissionSession(t, r, artifactID, script)
	request := map[string]any{
		"message": "use this invalid file", "attachment_revision": 0,
		"attachments": []any{map[string]any{"file": 0}},
	}
	files := []modifyTestFile{{name: "notes.txt", contentType: "text/plain", data: []byte{0xff, 0xfe}}}
	const id = "sub-invalid-file-1"

	response := modifyPromptMultipart(t, r, session.ID, session.StreamID, id, request, files)
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	assert.Equal(t, agent.SubmissionRefused, response.Header().Get(agentSubmissionStatusHeader))
	assert.Empty(t, response.Header().Get(agentSubmissionReplayedHeader))
	var body struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	assert.Equal(t, "invalid_attachment", body.Code)
	assert.NotEmpty(t, body.Error, "the actionable validation error stays in the refusal body")

	retry := modifyPromptMultipart(t, r, session.ID, session.StreamID, id, request, files)
	require.Equal(t, http.StatusBadRequest, retry.Code, retry.Body.String())
	assert.Equal(t, agent.SubmissionRefused, retry.Header().Get(agentSubmissionStatusHeader))
	assert.Equal(t, "true", retry.Header().Get(agentSubmissionReplayedHeader))

	ticket := doJSON(t, r, http.MethodPost,
		"/api/agent/sessions/"+session.ID+"/ticket?stream_id="+session.StreamID+"&submission_id="+id, nil)
	require.Equal(t, http.StatusCreated, ticket.Code, ticket.Body.String())
	var ticketBody struct {
		Submission agent.SubmissionTicket `json:"submission"`
	}
	require.NoError(t, json.Unmarshal(ticket.Body.Bytes(), &ticketBody))
	assert.Equal(t, agent.SubmissionRefused, ticketBody.Submission.Status)

	changed := []modifyTestFile{{name: "notes.txt", contentType: "text/plain", data: []byte{0xff, 0xfd}}}
	conflict := modifyPromptMultipart(t, r, session.ID, session.StreamID, id, request, changed)
	require.Equal(t, http.StatusConflict, conflict.Code, conflict.Body.String())
	assert.Equal(t, agent.SubmissionRefused, conflict.Header().Get(agentSubmissionStatusHeader))
	assert.Contains(t, conflict.Body.String(), "submission_conflict")
	rows, err := r.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, artifactID, session.ID)
	require.NoError(t, err)
	assert.Empty(t, rows, "validation refusals stage nothing")
}
