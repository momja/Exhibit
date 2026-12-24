package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/agentscope"
	"github.com/momja/Exhibit/internal/auth"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestModifyAttachmentsFromEnv(t *testing.T) {
	for _, raw := range []string{"1", "true", "TRUE", "yes", "on", " yes "} {
		t.Run("enabled "+raw, func(t *testing.T) {
			t.Setenv("MODIFY_ATTACHMENTS_ENABLED", raw)
			assert.True(t, ModifyAttachmentsFromEnv())
		})
	}
	for _, raw := range []string{"", "0", "false", "no", "off", "treu"} {
		t.Run("disabled "+raw, func(t *testing.T) {
			t.Setenv("MODIFY_ATTACHMENTS_ENABLED", raw)
			assert.False(t, ModifyAttachmentsFromEnv())
		})
	}
}

func scriptedAttachmentPi(t *testing.T, writes string, emitStart bool) string {
	t.Helper()
	root := t.TempDir()
	script := filepath.Join(root, "pi")
	start := ""
	if emitStart {
		start = "      printf '%s\\n' '{\"type\":\"agent_start\"}'\n"
	}
	body := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"type":"prompt"'*)
      printf '%s\n' "$line" >> '` + writes + `'
` + start + `      if [ -f "$EXHIBIT_ATTACHMENTS_FILE" ]; then
        ref=$(sed -n 's/.*"ref":"\([^"]*\)".*/\1/p' "$EXHIBIT_ATTACHMENTS_FILE" 2>/dev/null | head -n 1)
        if [ -n "$ref" ]; then
          printf '{"type":"extension_ui_request","method":"notify","message":"exhibit_attachments:bound %s"}\n' "$ref"
        fi
      fi
      id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
      printf '{"type":"response","id":"%s","success":true}\n' "$id"
      ;;
  esac
done
`
	require.NoError(t, os.WriteFile(script, []byte(body), 0700))
	return script
}

func newScriptedAttachmentSession(t *testing.T, r *Router, artifactID string, emitStart bool) (*agent.Manager, *agent.Session, string) {
	t.Helper()
	return newScriptedAttachmentSessionResume(t, r, artifactID, emitStart, "")
}

func newScriptedAttachmentSessionResume(t *testing.T, r *Router, artifactID string, emitStart bool, resume string) (*agent.Manager, *agent.Session, string) {
	t.Helper()
	writes := filepath.Join(t.TempDir(), "prompts")
	script := scriptedAttachmentPi(t, writes, emitStart)
	creds := agentscope.NewRegistry()
	mgr, err := agent.New(agent.Config{PiBin: script, WorkRoot: t.TempDir(), Credentials: creds}, r.cfg.Store)
	require.NoError(t, err)
	session, err := mgr.Create(context.Background(), agent.CreateOpts{
		OwnerID: defaultOwnerID, ArtifactID: artifactID, Provider: "anthropic", APIKey: "test",
		ResumeSessionID: resume,
	})
	require.NoError(t, err)
	r.cfg.Agent = mgr
	r.cfg.AgentCredentials = creds
	t.Cleanup(func() { mgr.Close(defaultOwnerID, session.ID) })
	return mgr, session, writes
}

func doAgentUploadMultipart(t *testing.T, r *Router, path string, request map[string]any, files []agentUploadTestFile) *httptest.ResponseRecorder {
	t.Helper()
	body, contentType := buildAgentUploadMultipart(t, request, files, true)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func promptLines(t *testing.T, writes string) []string {
	t.Helper()
	data, err := os.ReadFile(writes)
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

func TestAgentPromptAttachmentRouteMixedReplayConflictAndUseCheck(t *testing.T) {
	r, blobDir := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Files", "body": "<html><body>x</body></html>"})
	_, session, writes := newScriptedAttachmentSession(t, r, id, true)
	promptPath := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID

	pngData := agentUploadTestPNG(t, 2, 2)
	mark := base64.StdEncoding.EncodeToString(agentUploadTestPNG(t, 1, 1))
	csvData := []byte("a,b\n1,2\n")
	request := map[string]any{
		"message":             "use these references",
		"submission_id":       "submission-1",
		"attachment_revision": 0,
		"time_zone":           "UTC",
		"snippets":            []string{`<button id="go">Go</button>`},
		"images":              []map[string]string{{"data": mark, "mime_type": "image/png"}},
	}
	files := []agentUploadTestFile{
		{name: "shot.png", contentType: "image/png", data: pngData},
		{name: "rows.csv", contentType: "text/csv", data: csvData},
	}

	// A stale explicit revision is refused before staging and includes the
	// current active state for the browser to review.
	stale := map[string]any{"message": "stale", "submission_id": "stale-sub", "attachment_revision": 1}
	w := doAgentUploadMultipart(t, r, promptPath, stale, []agentUploadTestFile{{name: "x.txt", contentType: "text/plain", data: []byte("x")}})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	var changed struct {
		Code        string                    `json:"code"`
		Attachments []agent.AttachmentSummary `json:"attachments"`
		Revision    uint64                    `json:"attachment_revision"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &changed))
	assert.Equal(t, "attachment_changed", changed.Code)
	assert.Empty(t, changed.Attachments)
	assert.Zero(t, changed.Revision)
	rows, err := r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	assert.Empty(t, rows, "stale revision writes no staged row")

	w = doAgentUploadMultipart(t, r, promptPath, request, files)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.JSONEq(t, `{"accepted":true}`, w.Body.String())
	lines := promptLines(t, writes)
	require.Len(t, lines, 1)
	assert.Contains(t, lines[0], `"type":"prompt"`)
	assert.Contains(t, lines[0], mark, "preserved mark images travel to the runtime")
	assert.Contains(t, lines[0], "use these references")

	rows, err = r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	byName := map[string]store.Attachment{}
	for _, row := range rows {
		byName[row.Name] = row
	}
	shot, rowsFile := byName["shot.png"], byName["rows.csv"]
	require.NotEmpty(t, shot.ID)
	require.NotEmpty(t, rowsFile.ID)
	active := session.ActiveAttachments()
	assert.Equal(t, uint64(1), active.AttachmentRevision)
	require.Len(t, active.Attachments, 2)
	assert.Equal(t, []string{"shot.png", "rows.csv"}, []string{active.Attachments[0].Name, active.Attachments[1].Name})

	// Ticket/session responses expose the live active set and revision.
	w = doJSON(t, r, "POST", "/api/agent/sessions/"+session.ID+"/ticket", nil)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var ticket struct {
		Attachments []agent.AttachmentSummary `json:"attachments"`
		Revision    uint64                    `json:"attachment_revision"`
		Running     bool                      `json:"running"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ticket))
	assert.True(t, ticket.Running)
	assert.Equal(t, uint64(1), ticket.Revision)
	require.Len(t, ticket.Attachments, 2)
	assert.Equal(t, "shot.png", ticket.Attachments[0].Name)

	// A plain JSON follow-up on a session with active files requires the
	// explicit expected revision; omitting it returns the current state.
	w = doJSON(t, r, "POST", promptPath, map[string]any{"message": "plain follow-up"})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &changed))
	assert.Equal(t, "attachment_changed", changed.Code)
	assert.Len(t, changed.Attachments, 2)
	assert.Equal(t, uint64(1), changed.Revision)

	// GET serves private bytes with hardening headers.
	attachmentPath := "/api/artifacts/" + id + "/transcripts/" + session.ID + "/attachments/" + shot.ID
	w = doJSON(t, r, "GET", attachmentPath, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, pngData, w.Body.Bytes())
	assert.Equal(t, "image/png", w.Header().Get("Content-Type"))
	assert.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.Contains(t, w.Header().Get("Content-Security-Policy"), "sandbox")
	assert.Contains(t, w.Header().Get("Content-Disposition"), "inline")

	// Exact retry replays the same outcome without a second prompt or staging.
	w = doAgentUploadMultipart(t, r, promptPath, request, files)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Len(t, promptLines(t, writes), 1)
	rows, err = r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 2)

	// Reusing the same submission_id for a different body is a conflict.
	conflict := map[string]any{"message": "changed", "submission_id": "submission-1", "attachment_revision": 1}
	w = doAgentUploadMultipart(t, r, promptPath, conflict, nil)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "submission_conflict")
	assert.Len(t, promptLines(t, writes), 1)

	// A new submission while the turn is active stages files, then a definite
	// refusal releases only those request-scoped rows and leaves earlier staged
	// files untouched.
	retry := map[string]any{"message": "another send", "submission_id": "submission-2", "attachment_revision": 1}
	w = doAgentUploadMultipart(t, r, promptPath, retry, []agentUploadTestFile{{name: "later.txt", contentType: "text/plain", data: []byte("later")}})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	rows, err = r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 2, "refusal removes only this request's newly staged file")

	// Removal is refused while the active turn still depends on a file.
	w = doJSON(t, r, "DELETE", attachmentPath, nil)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "attachment_in_use")
	att, err := r.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, session.ID, shot.ID)
	require.NoError(t, err)
	require.NotNil(t, att)
	require.FileExists(t, filepath.Join(blobDir, att.BlobID))

	// A missing blob is a clear 404, not a server fault.
	require.NoError(t, os.Remove(filepath.Join(blobDir, att.BlobID)))
	w = doJSON(t, r, "GET", attachmentPath, nil)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "attachment_not_found")
}

func TestColdResumeNeverAutomaticallyInheritsHistoryAttachments(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Resume", "body": "<html><body>x</body></html>"})
	oldFile := stageTestUpload(t, r, id, "cold-session", "history.txt", "text/plain", []byte("older"))
	file := `{"type":"message","id":"user-1","message":{"role":"user","content":"earlier turn"}}` + "\n" + agentUploadTranscriptFile(t, "turn-1", false, oldFile.Summary())
	require.NoError(t, r.cfg.Store.SaveTranscript(ctx, defaultOwnerID, store.Transcript{
		ArtifactID: id, SessionID: "cold-session", Title: "earlier", SessionFile: file,
	}))

	_, session, writes := newScriptedAttachmentSessionResume(t, r, id, false, "cold-session")
	require.Equal(t, "cold-session", session.ID)
	assert.Empty(t, session.ActiveAttachments().Attachments)
	request := map[string]any{"message": "fresh turn with new file", "submission_id": "cold-1", "attachment_revision": 0}
	w := doAgentUploadMultipart(t, r, "/api/agent/sessions/"+session.ID+"/prompt?idle_only=1&stream_id="+session.StreamID,
		request, []agentUploadTestFile{{name: "new.txt", contentType: "text/plain", data: []byte("new")}})
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	require.Len(t, promptLines(t, writes), 1)
	active := session.ActiveAttachments()
	require.Len(t, active.Attachments, 1, "cold resume carries no saved History attachments automatically")
	assert.Equal(t, "new.txt", active.Attachments[0].Name)
	for _, summary := range active.Attachments {
		assert.NotEqual(t, oldFile.ID, summary.ID)
	}
	rows, err := r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 2, "history keeps its saved file and the new turn staged its own")

	// Explicit reuse of the saved History file replaces the live set, and an
	// explicit empty attachment_ids clears it.
	reuse := map[string]any{
		"message": "reuse history", "submission_id": "cold-2", "attachment_revision": 1,
		"attachment_ids": []string{oldFile.ID},
	}
	w = doAgentUploadMultipart(t, r, "/api/agent/sessions/"+session.ID+"/prompt?idle_only=1&stream_id="+session.StreamID, reuse, nil)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	active = session.ActiveAttachments()
	require.Len(t, active.Attachments, 1)
	assert.Equal(t, oldFile.ID, active.Attachments[0].ID)
	assert.Equal(t, "history.txt", active.Attachments[0].Name)

	clear := map[string]any{
		"message": "clear set", "submission_id": "cold-3", "attachment_revision": 2,
		"attachment_ids": []string{},
	}
	w = doAgentUploadMultipart(t, r, "/api/agent/sessions/"+session.ID+"/prompt?idle_only=1&stream_id="+session.StreamID, clear, nil)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Empty(t, session.ActiveAttachments().Attachments)
	assert.Len(t, promptLines(t, writes), 3)
}

func TestAgentPromptAttachmentPrivacyRefusalReleasesStaging(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Private", "body": "<html><body>x</body></html>"})
	_, session, writes := newScriptedAttachmentSession(t, r, id, false)
	w := doJSON(t, r, "PUT", "/api/agent/sessions/"+session.ID+"/privacy?stream_id="+session.StreamID, map[string]any{"private_state": true})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	request := map[string]any{
		"message": "should be held", "submission_id": "privacy-1", "attachment_revision": 0,
		"expect_private_state": false,
	}
	w = doAgentUploadMultipart(t, r, "/api/agent/sessions/"+session.ID+"/prompt?idle_only=1&stream_id="+session.StreamID,
		request, []agentUploadTestFile{{name: "note.txt", contentType: "text/plain", data: []byte("note")}})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "privacy_changed")
	assert.Empty(t, promptLines(t, writes), "privacy mismatch never writes to the runtime")
	rows, err := r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	assert.Empty(t, rows, "the staged upload is released on refusal")
	assert.Empty(t, session.ActiveAttachments().Attachments)
}

func TestAgentPromptAttachmentDisabledKeepsReadAndDelete(t *testing.T) {
	r, blobDir := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = false
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Off", "body": "<html><body>x</body></html>"})
	_, session, writes := newScriptedAttachmentSession(t, r, id, false)

	request := map[string]any{"message": "with file", "submission_id": "off-1", "attachment_revision": 0}
	w := doAgentUploadMultipart(t, r, "/api/agent/sessions/"+session.ID+"/prompt?idle_only=1&stream_id="+session.StreamID,
		request, []agentUploadTestFile{{name: "off.txt", contentType: "text/plain", data: []byte("off")}})
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "attachments_disabled")
	assert.Empty(t, promptLines(t, writes))
	rows, err := r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	assert.Empty(t, rows)

	// Legacy JSON prompts stay unchanged while the switch is off.
	w = doJSON(t, r, "POST", "/api/agent/sessions/"+session.ID+"/prompt?idle_only=1&stream_id="+session.StreamID,
		map[string]any{"message": "plain legacy prompt"})
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Len(t, promptLines(t, writes), 1)

	// Existing attachments remain readable and removable.
	staged := stageTestUpload(t, r, id, session.ID, "kept.txt", "text/plain", []byte("kept"))
	att, err := r.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, session.ID, staged.ID)
	require.NoError(t, err)
	require.NotNil(t, att)
	blobPath := filepath.Join(blobDir, att.BlobID)
	require.FileExists(t, blobPath)
	path := "/api/artifacts/" + id + "/transcripts/" + session.ID + "/attachments/" + staged.ID
	w = doJSON(t, r, "GET", path, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []byte("kept"), w.Body.Bytes())
	w = doJSON(t, r, "DELETE", path, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var deleted agentAttachmentDeleteResult
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &deleted))
	assert.True(t, deleted.Deleted)
	att, err = r.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, session.ID, staged.ID)
	require.NoError(t, err)
	assert.Nil(t, att)
	assert.NoFileExists(t, blobPath)
}

func TestAgentAttachmentRoutesOwnerOnlyAndNoAgentScope(t *testing.T) {
	r, blobDir := newTestRouterWithBlobDir(t)
	ctx := context.Background()
	st := r.cfg.Store
	_, err := st.CreateLocalUser(ctx, store.NewLocalUser{ExternalID: auth.LocalExternalID("owner"), Email: "owner@example.test", PasswordHash: "x"})
	require.NoError(t, err)
	other, err := st.CreateLocalUser(ctx, store.NewLocalUser{ExternalID: auth.LocalExternalID("other"), Email: "other@example.test", PasswordHash: "x"})
	require.NoError(t, err)
	r.cfg.LocalUsers = true
	ownerCookie := sessionCookieFor(t, st, defaultOwnerID, "session-owner-att")
	otherCookie := sessionCookieFor(t, st, other.ID, "session-other-att")
	reg := agentscope.NewRegistry()
	r.cfg.AgentCredentials = reg

	id := createArtifact(t, r, map[string]any{"title": "Owned", "body": "<html><body>x</body></html>"})
	a := stageTestUpload(t, r, id, "s1", "a.txt", "text/plain", []byte("alpha"))
	b := stageTestUpload(t, r, id, "s1", "b.txt", "text/plain", []byte("beta"))
	pathB := "/api/artifacts/" + id + "/transcripts/s1/attachments/" + b.ID
	pathA := "/api/artifacts/" + id + "/transcripts/s1/attachments/" + a.ID

	// Agent/MCP-style grant cannot read or delete conversation attachments.
	grant, err := reg.Issue(defaultOwnerID, id, "sidecar")
	require.NoError(t, err)
	w := doWithToken(t, r, http.MethodGet, pathB, grant.Token(), nil)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	w = doWithToken(t, r, http.MethodDelete, pathB, grant.Token(), nil)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())

	// Another owner gets the same 404 as a missing row, with no bytes.
	req := httptest.NewRequest(http.MethodGet, pathB, nil)
	req.AddCookie(otherCookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	req = httptest.NewRequest(http.MethodDelete, pathB, nil)
	req.AddCookie(otherCookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// The owner's session cookie reads it; a missing blob answers clearly.
	req = httptest.NewRequest(http.MethodGet, pathB, nil)
	req.AddCookie(ownerCookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []byte("beta"), w.Body.Bytes())

	attA, err := st.GetAttachment(ctx, defaultOwnerID, id, "s1", a.ID)
	require.NoError(t, err)
	require.NotNil(t, attA)
	require.NoError(t, os.Remove(filepath.Join(blobDir, attA.BlobID)))
	req = httptest.NewRequest(http.MethodGet, pathA, nil)
	req.AddCookie(ownerCookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "attachment_not_found")

	// The owner removes their own staged upload.
	req = httptest.NewRequest(http.MethodDelete, pathB, nil)
	req.AddCookie(ownerCookie)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	gone, err := st.GetAttachment(ctx, defaultOwnerID, id, "s1", b.ID)
	require.NoError(t, err)
	assert.Nil(t, gone)
}

func TestTranscriptTombstoneOverlayAllRepresentations(t *testing.T) {
	r := newTestRouter(t)
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "History", "body": "<html><body>x</body></html>"})
	a := stageTestUpload(t, r, id, "s1", "notes.md", "text/markdown", []byte("# Notes\n"))
	file := `{"type":"message","id":"user-1","message":{"role":"user","content":"show files"}}` + "\n" + agentUploadTranscriptFile(t, "turn-1", false, a.Summary())
	require.NoError(t, r.cfg.Store.SaveTranscript(ctx, defaultOwnerID, store.Transcript{
		ArtifactID: id, SessionID: "s1", Title: "history", SessionFile: file,
	}))

	w := doJSON(t, r, "GET", "/api/artifacts/"+id+"/transcripts/s1", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var before struct {
		Messages []agent.TranscriptMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &before))
	require.Len(t, before.Messages, 1)
	require.Len(t, before.Messages[0].Attachments, 1)
	assert.False(t, before.Messages[0].Attachments[0].Unavailable)

	w = doJSON(t, r, "DELETE", "/api/artifacts/"+id+"/transcripts/s1/attachments/"+a.ID, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	w = doJSON(t, r, "GET", "/api/artifacts/"+id+"/transcripts/s1", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var after struct {
		Messages []agent.TranscriptMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &after))
	require.Len(t, after.Messages, 1)
	require.Len(t, after.Messages[0].Attachments, 1)
	assert.True(t, after.Messages[0].Attachments[0].Unavailable, "saved History keeps the tombstone marker")
	assert.Equal(t, "notes.md", after.Messages[0].Attachments[0].Name)

	// The same overlay applies to a live prefix message list without mutating
	// the input slice.
	live := []agent.TranscriptMessage{{Role: "user", Text: "live", TurnID: "turn-1", Attachments: []agent.AttachmentSummary{{ID: a.ID, Name: "notes.md", MimeType: "text/markdown", Size: a.Size}}}}
	turns, err := r.cfg.Store.ListAttachmentTurns(ctx, defaultOwnerID, id, "s1")
	require.NoError(t, err)
	overlaid := applyAgentAttachmentTurns(live, turns)
	require.Len(t, overlaid, 1)
	require.Len(t, overlaid[0].Attachments, 1)
	assert.True(t, overlaid[0].Attachments[0].Unavailable)
	assert.False(t, live[0].Attachments[0].Unavailable, "the live snapshot input is not mutated")

	frag := getPage(t, r, "/partials/agent-transcript?artifact="+id+"&session=s1")
	assert.Contains(t, frag, "history", "the fragment still renders from the overlaid messages")
}

func TestBoundedAgentSubmissionStore(t *testing.T) {
	var store agentSubmissionStore
	scope := agentSubmissionScope{ownerID: 1, sessionID: "s"}
	for i := 0; i < maxAgentSubmissionsPerSession+5; i++ {
		id := "sub-" + strconv.Itoa(i)
		rec, role := store.acquire(scope, id, [32]byte{byte(i)})
		require.Equal(t, agentSubmissionOwner, role)
		store.complete(scope, id, rec, bufferedAgentResponse{header: http.Header{"Content-Type": []string{"application/json"}}, status: http.StatusAccepted})
	}
	store.mu.Lock()
	assert.LessOrEqual(t, len(store.sessions[scope].records), maxAgentSubmissionsPerSession)
	store.mu.Unlock()

	// Cap total sessions rather than growing forever.
	for i := 0; i < maxAgentSubmissionSessions+5; i++ {
		other := agentSubmissionScope{ownerID: 1, sessionID: "session-" + strconv.Itoa(i)}
		rec, role := store.acquire(other, "one", [32]byte{1})
		require.Equal(t, agentSubmissionOwner, role)
		store.complete(other, "one", rec, bufferedAgentResponse{status: http.StatusAccepted})
	}
	store.mu.Lock()
	assert.LessOrEqual(t, len(store.sessions), maxAgentSubmissionSessions)
	store.mu.Unlock()
}

func TestAttachmentMaintenanceExpiresAbandonedStaging(t *testing.T) {
	r, blobDir := newTestRouterWithBlobDir(t)
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Sweep", "body": "<html><body>x</body></html>"})
	now := time.Now().UTC()
	expired := stageTestUploadUntil(t, r, id, "s1", agentUploadFile{
		Name: "old.txt", MIMEType: "text/plain", Size: 3, Data: []byte("old"),
	}, now.Add(-time.Hour))
	att, err := r.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, "s1", expired.ID)
	require.NoError(t, err)
	require.NotNil(t, att)
	blocked, err := r.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, "s1", expired.ID)
	require.NoError(t, err)
	assert.NotNil(t, blocked)

	count, err := r.ExpireAbandonedAgentAttachmentStaging(ctx, now)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	assert.NoFileExists(t, filepath.Join(blobDir, att.BlobID))
	gone, err := r.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, "s1", expired.ID)
	require.NoError(t, err)
	assert.Nil(t, gone)
}

func TestAttachmentMaintenanceProtectsActiveStaging(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	r.cfg.ModifyAttachmentsEnabled = true
	ctx := context.Background()
	id := createArtifact(t, r, map[string]any{"title": "Protect", "body": "<html><body>x</body></html>"})
	_, session, _ := newScriptedAttachmentSession(t, r, id, true)
	request := map[string]any{"message": "keep this", "submission_id": "protect-1", "attachment_revision": 0}
	w := doAgentUploadMultipart(t, r, "/api/agent/sessions/"+session.ID+"/prompt?idle_only=1&stream_id="+session.StreamID,
		request, []agentUploadTestFile{{name: "active.txt", contentType: "text/plain", data: []byte("active")}})
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	activeRows, err := r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	require.Len(t, activeRows, 1)
	activeID := activeRows[0].ID

	now := time.Now().UTC()
	expired := stageTestUploadUntil(t, r, id, "other-session", agentUploadFile{
		Name: "abandoned.txt", MIMEType: "text/plain", Size: 9, Data: []byte("abandoned"),
	}, now.Add(-time.Hour))
	count, err := r.ExpireAbandonedAgentAttachmentStaging(ctx, now)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	gone, err := r.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, "other-session", expired.ID)
	require.NoError(t, err)
	assert.Nil(t, gone)
	kept, err := r.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, session.ID, activeID)
	require.NoError(t, err)
	assert.NotNil(t, kept, "the live session's active staged file is protected from expiry")
}
