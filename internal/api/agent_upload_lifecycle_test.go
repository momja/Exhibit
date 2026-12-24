package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/blob"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func agentUploadTranscriptFile(t *testing.T, turnID string, inherited bool, summaries ...store.AttachmentSummary) string {
	t.Helper()
	type ref struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		MIMEType string `json:"mime_type"`
		Size     int64  `json:"size"`
	}
	refs := make([]ref, 0, len(summaries))
	for _, s := range summaries {
		refs = append(refs, ref{ID: s.ID, Name: s.Name, MIMEType: s.MIMEType, Size: s.Size})
	}
	line, err := json.Marshal(map[string]any{
		"type": "custom", "customType": "exhibit_attachments",
		"data": map[string]any{"anchor": "user-1", "turn_id": turnID, "inherited": inherited, "attachments": refs},
	})
	require.NoError(t, err)
	return string(line) + "\n"
}

func stageTestUpload(t *testing.T, ro *Router, artifactID, sessionID string, name, mimeType string, data []byte) stagedAgentAttachment {
	t.Helper()
	files := []agentUploadFile{{Name: name, MIMEType: mimeType, Size: int64(len(data)), Data: data, IsImage: isAgentAttachmentImageMIME(mimeType)}}
	staged, err := ro.stageAgentUploadFiles(context.Background(), defaultOwnerID, artifactID, sessionID, files)
	require.NoError(t, err)
	require.Len(t, staged, 1)
	return staged[0]
}

func stageTestUploadUntil(t *testing.T, ro *Router, artifactID, sessionID string, file agentUploadFile, expiresAt time.Time) stagedAgentAttachment {
	t.Helper()
	staged, err := ro.stageAgentUploadFilesUntil(context.Background(), defaultOwnerID, artifactID, sessionID, []agentUploadFile{file}, expiresAt)
	require.NoError(t, err)
	require.Len(t, staged, 1)
	return staged[0]
}

func TestStageAgentUploadFilesQuotaAndCleanup(t *testing.T) {
	ro, blobDir := newTestRouterWithBlobDir(t)
	ctx := context.Background()
	id := createArtifact(t, ro, map[string]any{"title": "Attachments", "body": "<html><body>base</body></html>"})
	pngData := agentUploadTestPNG(t, 2, 2)
	textData := []byte("a,b\n1,2\n")
	upload := &agentPromptUpload{Files: []agentUploadFile{
		{Name: "shot.png", MIMEType: "image/png", Size: int64(len(pngData)), Data: pngData, IsImage: true},
		{Name: "rows.csv", MIMEType: "text/csv", Size: int64(len(textData)), Data: textData},
	}}
	beforeUsage := storageUsed(t, ro)
	staged, err := ro.stageAgentUploadFiles(ctx, defaultOwnerID, id, "session-1", upload.Files)
	require.NoError(t, err)
	require.Len(t, staged, 2)
	assert.NotEqual(t, staged[0].ID, staged[1].ID)
	assert.NotZero(t, staged[0].ExpiresAt)
	assert.Equal(t, store.AttachmentSummary{ID: staged[0].ID, Name: "shot.png", MIMEType: "image/png", Size: int64(len(pngData))}, staged[0].Summary())

	for _, s := range staged {
		att, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, "session-1", s.ID)
		require.NoError(t, err)
		require.NotNil(t, att)
		assert.Equal(t, store.AttachmentStaged, att.Status)
		assert.Equal(t, s.Size, att.Size)
		assert.NotEmpty(t, att.BlobID)
		require.FileExists(t, filepath.Join(blobDir, att.BlobID))
		require.NotNil(t, att.ExpiresAt)
		assert.WithinDuration(t, s.ExpiresAt, *att.ExpiresAt, time.Second)
	}
	assert.Equal(t, beforeUsage+int64(len(pngData)+len(textData)), storageUsed(t, ro))

	// Quota is checked before either blob is written or a row staged.
	beforeBlobs := quotaBlobContents(t, blobDir)
	ro.cfg.Entitlements = enforcing(storageUsed(t, ro) + 1)
	_, err = ro.stageAgentUploadFiles(ctx, defaultOwnerID, id, "session-1", []agentUploadFile{{
		Name: "over.txt", MIMEType: "text/plain", Size: 2, Data: []byte("no"),
	}})
	var quota *storageQuotaError
	require.ErrorAs(t, err, &quota)
	ro.cfg.Entitlements = Entitlements{}
	assert.Equal(t, beforeBlobs, quotaBlobContents(t, blobDir), "quota refusal stages no bytes")

	// A transaction failure removes the blobs this call wrote.
	realStore := ro.cfg.Store
	ro.cfg.Store = failingStageAttachmentsStore{Store: realStore}
	_, err = ro.stageAgentUploadFiles(ctx, defaultOwnerID, id, "session-1", []agentUploadFile{{
		Name: "no-save.txt", MIMEType: "text/plain", Size: 3, Data: []byte("abc"),
	}})
	ro.cfg.Store = realStore
	require.Error(t, err)
	assert.Equal(t, beforeBlobs, quotaBlobContents(t, blobDir), "failed staging reclaims written bytes")
	rows, err := realStore.ListAttachments(ctx, defaultOwnerID, id, "session-1")
	require.NoError(t, err)
	assert.Len(t, rows, 2, "failed staging leaves no attachment row")

	// A blob-write failure also leaves no partial bytes or rows.
	realBlob := ro.cfg.Blob
	ro.cfg.Blob = failingAgentUploadBlob{Store: realBlob}
	_, err = ro.stageAgentUploadFiles(ctx, defaultOwnerID, id, "session-1", []agentUploadFile{{
		Name: "no-blob.txt", MIMEType: "text/plain", Size: 3, Data: []byte("xyz"),
	}})
	ro.cfg.Blob = realBlob
	require.Error(t, err)
	assert.Equal(t, beforeBlobs, quotaBlobContents(t, blobDir), "failed blob write leaves no bytes")
	queued, err := realStore.PendingBlobDeletions(ctx)
	require.NoError(t, err)
	assert.Empty(t, queued, "cleanup drains its own queue")
}

type failingStageAttachmentsStore struct{ Store }

func (s failingStageAttachmentsStore) StageAttachments(context.Context, int64, string, string, []store.NewAttachment, time.Time) error {
	return errors.New("stage failed")
}

type failingAgentUploadBlob struct{ blob.Store }

func (b failingAgentUploadBlob) Put(ctx context.Context, id string, r io.Reader) error {
	return errors.New("blob write failed")
}

func TestResolveActiveAgentAttachmentsAndInheritance(t *testing.T) {
	ro := newTestRouter(t)
	ctx := context.Background()
	id := createArtifact(t, ro, map[string]any{"title": "Active", "body": "<html></html>"})

	a := stageTestUpload(t, ro, id, "s1", "a.txt", "text/plain", []byte("first"))
	b := stageTestUpload(t, ro, id, "s1", "b.png", "image/png", agentUploadTestPNG(t, 1, 1))
	// Bind only A to the first saved turn; B stays staged.
	file := agentUploadTranscriptFile(t, "turn-1", false, a.Summary())
	require.NoError(t, ro.cfg.Store.SaveTranscript(ctx, defaultOwnerID, store.Transcript{
		ArtifactID: id, SessionID: "s1", Title: "turn", SessionFile: file,
	}))
	c := stageTestUpload(t, ro, id, "s1", "c.json", "application/json", []byte(`{"ok":true}`))

	// Omitted attachment_ids inherits the latest saved turn, then new files.
	active, err := ro.resolveActiveAgentAttachments(ctx, resolveAgentAttachmentsInput{
		Locale: messages.EnglishUS, OwnerID: defaultOwnerID, ArtifactID: id, SessionID: "s1",
		NewIDs: []string{c.ID},
	})
	require.NoError(t, err)
	require.Len(t, active, 2)
	assert.Equal(t, []string{a.ID, c.ID}, []string{active[0].ID, active[1].ID})
	assert.Equal(t, store.AttachmentSaved, active[0].Status)
	assert.Equal(t, store.AttachmentStaged, active[1].Status)

	// Caller-supplied live active IDs override History's fallback.
	active, err = ro.resolveActiveAgentAttachments(ctx, resolveAgentAttachmentsInput{
		Locale: messages.EnglishUS, OwnerID: defaultOwnerID, ArtifactID: id, SessionID: "s1",
		InheritedIDs: []string{b.ID}, NewIDs: []string{c.ID},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{b.ID, c.ID}, []string{active[0].ID, active[1].ID})

	// Explicit empty selection clears inherited files but still appends new ones.
	active, err = ro.resolveActiveAgentAttachments(ctx, resolveAgentAttachmentsInput{
		Locale: messages.EnglishUS, OwnerID: defaultOwnerID, ArtifactID: id, SessionID: "s1",
		Selection: agentAttachmentSelection{IDs: []string{}, Specified: true}, NewIDs: []string{c.ID},
	})
	require.NoError(t, err)
	require.Len(t, active, 1)
	assert.Equal(t, c.ID, active[0].ID)

	// Explicit reuse preserves order.
	active, err = ro.resolveActiveAgentAttachments(ctx, resolveAgentAttachmentsInput{
		Locale: messages.EnglishUS, OwnerID: defaultOwnerID, ArtifactID: id, SessionID: "s1",
		Selection: agentAttachmentSelection{IDs: []string{b.ID, a.ID}, Specified: true},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{b.ID, a.ID}, []string{active[0].ID, active[1].ID})

	// Foreign/unknown/duplicate IDs and missing files are refused.
	for _, tc := range []struct {
		name      string
		input     resolveAgentAttachmentsInput
		status    int
		errorPart string
	}{
		{"missing id", resolveAgentAttachmentsInput{OwnerID: defaultOwnerID, ArtifactID: id, SessionID: "s1", Selection: agentAttachmentSelection{IDs: []string{"missing"}, Specified: true}}, 400, "not found"},
		{"foreign session", resolveAgentAttachmentsInput{OwnerID: defaultOwnerID, ArtifactID: id, SessionID: "other", Selection: agentAttachmentSelection{IDs: []string{a.ID}, Specified: true}}, 400, "not found"},
		{"duplicate id", resolveAgentAttachmentsInput{OwnerID: defaultOwnerID, ArtifactID: id, SessionID: "s1", Selection: agentAttachmentSelection{IDs: []string{a.ID, a.ID}, Specified: true}}, 400, "more than once"},
		{"too many files", resolveAgentAttachmentsInput{OwnerID: defaultOwnerID, ArtifactID: id, SessionID: "s1", Selection: agentAttachmentSelection{IDs: []string{a.ID, b.ID, c.ID, "x4", "x5", "x6", "x7", "x8"}, Specified: true}, NewIDs: []string{"x9"}}, 400, "At most"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.input.Locale = messages.EnglishUS
			_, err := ro.resolveActiveAgentAttachments(ctx, tc.input)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.errorPart)
		})
	}

	// Count mark rasters against image limits.
	mark := agent.ImageContent{Type: "image", Data: "AAAA", MimeType: "image/png"}
	marks := make([]agent.ImageContent, maxAgentImages)
	for i := range marks {
		marks[i] = mark
	}
	_, err = ro.resolveActiveAgentAttachments(ctx, resolveAgentAttachmentsInput{
		Locale: messages.EnglishUS, OwnerID: defaultOwnerID, ArtifactID: id, SessionID: "s1",
		Selection: agentAttachmentSelection{IDs: []string{b.ID}, Specified: true}, MarkImages: marks, MarkImageBytes: int64(maxAgentImages),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "at most")

	// Combined text content has a 64 KiB ceiling even across reused files.
	t1 := stageTestUpload(t, ro, id, "s2", "one.txt", "text/plain", bytes.Repeat([]byte("a"), maxAgentAttachmentTextBytes/2+1))
	t2 := stageTestUpload(t, ro, id, "s2", "two.txt", "text/plain", bytes.Repeat([]byte("b"), maxAgentAttachmentTextBytes/2+1))
	_, err = ro.resolveActiveAgentAttachments(ctx, resolveAgentAttachmentsInput{
		Locale: messages.EnglishUS, OwnerID: defaultOwnerID, ArtifactID: id, SessionID: "s2",
		Selection: agentAttachmentSelection{IDs: []string{t1.ID, t2.ID}, Specified: true},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "combined")

	// An unavailable inherited file blocks sending until replaced or cleared.
	queued, err := ro.cfg.Store.TombstoneAttachment(ctx, defaultOwnerID, id, "s1", a.ID)
	require.NoError(t, err)
	_, err = ro.cfg.Store.DrainBlobDeletions(ctx, ro.cfg.Blob, queued)
	require.NoError(t, err)
	_, err = ro.resolveActiveAgentAttachments(ctx, resolveAgentAttachmentsInput{
		Locale: messages.EnglishUS, OwnerID: defaultOwnerID, ArtifactID: id, SessionID: "s1",
	})
	require.Error(t, err)
	var uploadErr *agentUploadError
	require.ErrorAs(t, err, &uploadErr)
	assert.Equal(t, http.StatusConflict, uploadErr.Status)
	assert.Contains(t, err.Error(), "unavailable")
	active, err = ro.resolveActiveAgentAttachments(ctx, resolveAgentAttachmentsInput{
		Locale: messages.EnglishUS, OwnerID: defaultOwnerID, ArtifactID: id, SessionID: "s1",
		Selection: agentAttachmentSelection{IDs: []string{}, Specified: true},
	})
	require.NoError(t, err)
	assert.Empty(t, active)
}

func TestResolveAgentAttachmentFilesReturnsValidatedBytes(t *testing.T) {
	ro, blobDir := newTestRouterWithBlobDir(t)
	ctx := context.Background()
	id := createArtifact(t, ro, map[string]any{"title": "Files", "body": "<html></html>"})
	pngData := agentUploadTestPNG(t, 2, 2)
	textData := []byte("plain notes")
	a := stageTestUpload(t, ro, id, "s1", "shot.png", "image/png", pngData)
	b := stageTestUpload(t, ro, id, "s1", "notes.txt", "text/plain", textData)

	resolved, err := ro.resolveAgentAttachmentFiles(ctx, messages.EnglishUS, defaultOwnerID, id, "s1", []string{a.ID, b.ID})
	require.NoError(t, err)
	require.Len(t, resolved, 2)
	assert.Equal(t, a.ID, resolved[0].ID)
	assert.Equal(t, "shot.png", resolved[0].Name)
	assert.Equal(t, "image/png", resolved[0].MimeType)
	assert.Equal(t, a.Size, resolved[0].Size)
	assert.Equal(t, pngData, resolved[0].Data)
	assert.Equal(t, b.ID, resolved[1].ID)
	assert.Equal(t, textData, resolved[1].Data)

	// Scope and duplicates are refused, and a missing blob is corruption.
	for _, tc := range []struct {
		name, session string
		ids           []string
		status        int
	}{
		{"wrong session", "other", []string{a.ID}, http.StatusBadRequest},
		{"duplicate", "s1", []string{a.ID, a.ID}, http.StatusBadRequest},
		{"too many", "s1", []string{a.ID, a.ID, a.ID, a.ID, a.ID, a.ID, a.ID, a.ID, a.ID}, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ro.resolveAgentAttachmentFiles(ctx, messages.EnglishUS, defaultOwnerID, id, tc.session, tc.ids)
			require.Error(t, err)
			var uerr *agentUploadError
			require.ErrorAs(t, err, &uerr)
			assert.Equal(t, tc.status, uerr.Status)
		})
	}
	att, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, "s1", b.ID)
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(blobDir, att.BlobID)))
	_, err = ro.resolveAgentAttachmentFiles(ctx, messages.EnglishUS, defaultOwnerID, id, "s1", []string{b.ID})
	require.Error(t, err)
	var corrupt *agentUploadError
	require.ErrorAs(t, err, &corrupt)
	assert.Equal(t, http.StatusConflict, corrupt.Status)
	assert.Contains(t, err.Error(), "could not be read")

	require.NoError(t, ro.cfg.Store.SaveTranscript(ctx, defaultOwnerID, store.Transcript{
		ArtifactID: id, SessionID: "s1", Title: "saved", SessionFile: agentUploadTranscriptFile(t, "turn-1", false, a.Summary()),
	}))
	queued, err := ro.cfg.Store.TombstoneAttachment(ctx, defaultOwnerID, id, "s1", a.ID)
	require.NoError(t, err)
	_, err = ro.cfg.Store.DrainBlobDeletions(ctx, ro.cfg.Blob, queued)
	require.NoError(t, err)
	_, err = ro.resolveAgentAttachmentFiles(ctx, messages.EnglishUS, defaultOwnerID, id, "s1", []string{a.ID})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unavailable")
}

func TestGetAgentAttachmentHandlerPrivateAndScoped(t *testing.T) {
	ro, blobDir := newTestRouterWithBlobDir(t)
	ctx := context.Background()
	id := createArtifact(t, ro, map[string]any{"title": "Files", "body": "<html></html>"})
	pngData := agentUploadTestPNG(t, 2, 2)
	markdown := []byte("# Title\n<script>alert(1)</script>\n")
	a := stageTestUpload(t, ro, id, "s1", "shot.png", "image/png", pngData)
	b := stageTestUpload(t, ro, id, "s1", "notes.md", "text/markdown", markdown)

	callGet := func(principal Principal, artifact, session, attachment string) *httptest.ResponseRecorder {
		t.Helper()
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("artifactID", artifact)
		rctx.URLParams.Add("sessionID", session)
		rctx.URLParams.Add("attachmentID", attachment)
		req := httptest.NewRequest(http.MethodGet, "/api/artifacts/"+artifact+"/transcripts/"+session+"/attachments/"+attachment, nil)
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
		req = req.WithContext(withPrincipal(req.Context(), principal))
		w := httptest.NewRecorder()
		ro.getAgentAttachment(w, req)
		return w
	}
	service := Principal{OwnerID: defaultOwnerID, Kind: PrincipalServiceToken}

	w := callGet(service, id, "s1", a.ID)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, pngData, w.Body.Bytes())
	assert.Equal(t, "image/png", w.Header().Get("Content-Type"))
	assert.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.Contains(t, w.Header().Get("Content-Disposition"), "inline")
	assert.Contains(t, w.Header().Get("Content-Disposition"), "shot.png")
	assert.Contains(t, w.Header().Get("Content-Security-Policy"), "sandbox")

	w = callGet(service, id, "s1", b.ID)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, markdown, w.Body.Bytes())
	assert.Equal(t, "text/markdown", w.Header().Get("Content-Type"))
	assert.Contains(t, w.Header().Get("Content-Disposition"), "attachment", "documents are never rendered inline")
	assert.Contains(t, w.Header().Get("Content-Disposition"), "notes.md")
	assert.NotContains(t, w.Header().Get("Content-Type"), "html")

	for _, tc := range []struct {
		name      string
		principal Principal
		artifact  string
		session   string
		id        string
	}{
		{"other owner", Principal{OwnerID: 99, Kind: PrincipalSession}, id, "s1", a.ID},
		{"wrong session", service, id, "other", a.ID},
		{"wrong artifact", service, "other-artifact", "s1", a.ID},
		{"missing id", service, id, "s1", "missing"},
		{"agent grant", Principal{OwnerID: defaultOwnerID, Kind: PrincipalAgentGrant}, id, "s1", a.ID},
		{"public visitor", Principal{OwnerID: defaultOwnerID, Kind: PrincipalPublic, ReadOnly: true}, id, "s1", a.ID},
		{"read only", Principal{OwnerID: defaultOwnerID, Kind: PrincipalSession, ReadOnly: true}, id, "s1", a.ID},
		{"no principal", Principal{OwnerID: noOwner, Kind: PrincipalNone}, id, "s1", a.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := callGet(tc.principal, tc.artifact, tc.session, tc.id)
			assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
		})
	}

	// Missing bytes and removed records answer private 404s.
	att, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, "s1", a.ID)
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(blobDir, att.BlobID)))
	w = callGet(service, id, "s1", a.ID)
	assert.Equal(t, http.StatusNotFound, w.Code)
	require.NoError(t, ro.cfg.Store.SaveTranscript(ctx, defaultOwnerID, store.Transcript{
		ArtifactID: id, SessionID: "s1", Title: "saved", SessionFile: agentUploadTranscriptFile(t, "turn-1", false, b.Summary()),
	}))
	_, err = ro.cfg.Store.TombstoneAttachment(ctx, defaultOwnerID, id, "s1", b.ID)
	require.NoError(t, err)
	w = callGet(service, id, "s1", b.ID)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestDeleteAgentAttachmentScopedInUseAndLifecycle(t *testing.T) {
	ro, blobDir := newTestRouterWithBlobDir(t)
	ctx := context.Background()
	id := createArtifact(t, ro, map[string]any{"title": "Delete", "body": "<html></html>"})
	text := []byte("private note")
	a := stageTestUpload(t, ro, id, "s1", "note.txt", "text/plain", text)
	att, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, "s1", a.ID)
	require.NoError(t, err)
	blobPath := filepath.Join(blobDir, att.BlobID)
	require.FileExists(t, blobPath)

	called := false
	_, err = ro.deleteAgentAttachmentScoped(ctx, defaultOwnerID, id, "s1", a.ID, func(ctx context.Context, got *store.Attachment) (bool, error) {
		called = true
		assert.Equal(t, a.ID, got.ID)
		return true, nil
	})
	require.ErrorIs(t, err, store.ErrAttachmentInUse)
	assert.True(t, called)
	require.FileExists(t, blobPath)
	still, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, "s1", a.ID)
	require.NoError(t, err)
	require.NotNil(t, still)

	// Discard a staged upload.
	result, err := ro.deleteAgentAttachmentScoped(ctx, defaultOwnerID, id, "s1", a.ID, func(context.Context, *store.Attachment) (bool, error) { return false, nil })
	require.NoError(t, err)
	assert.True(t, result.Deleted)
	assert.Equal(t, a.ID, result.Attachment.ID)
	assert.False(t, result.Attachment.Unavailable)
	assert.NoFileExists(t, blobPath)
	gone, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, "s1", a.ID)
	require.NoError(t, err)
	assert.Nil(t, gone)

	// A saved file is tombstoned, not hard-deleted, so History keeps a marker.
	b := stageTestUpload(t, ro, id, "s1", "saved.txt", "text/plain", []byte("saved"))
	file := agentUploadTranscriptFile(t, "turn-1", false, b.Summary())
	require.NoError(t, ro.cfg.Store.SaveTranscript(ctx, defaultOwnerID, store.Transcript{
		ArtifactID: id, SessionID: "s1", Title: "saved", SessionFile: file,
	}))
	saved, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, "s1", b.ID)
	require.NoError(t, err)
	savedPath := filepath.Join(blobDir, saved.BlobID)
	require.FileExists(t, savedPath)

	_, err = ro.deleteAgentAttachmentScoped(ctx, defaultOwnerID, id, "s1", b.ID, func(context.Context, *store.Attachment) (bool, error) { return true, nil })
	require.ErrorIs(t, err, store.ErrAttachmentInUse)
	require.FileExists(t, savedPath)

	result, err = ro.deleteAgentAttachmentScoped(ctx, defaultOwnerID, id, "s1", b.ID, nil)
	require.NoError(t, err)
	assert.False(t, result.Deleted)
	assert.True(t, result.Attachment.Unavailable)
	assert.NoFileExists(t, savedPath)
	tomb, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, "s1", b.ID)
	require.NoError(t, err)
	require.NotNil(t, tomb)
	assert.Equal(t, store.AttachmentUnavailable, tomb.Status)
	turns, err := ro.cfg.Store.ListAttachmentTurns(ctx, defaultOwnerID, id, "s1")
	require.NoError(t, err)
	require.Len(t, turns, 1)
	require.Len(t, turns[0].Attachments, 1)
	assert.True(t, turns[0].Attachments[0].Unavailable)
	assert.Equal(t, "saved.txt", turns[0].Attachments[0].Name)

	// Repeating removal is idempotent and missing/foreign IDs are not found.
	result, err = ro.deleteAgentAttachmentScoped(ctx, defaultOwnerID, id, "s1", b.ID, nil)
	require.NoError(t, err)
	assert.False(t, result.Deleted)
	assert.True(t, result.Attachment.Unavailable)
	_, err = ro.deleteAgentAttachmentScoped(ctx, defaultOwnerID, id, "s1", "missing", nil)
	assert.ErrorIs(t, err, store.ErrNotFound)
	_, err = ro.deleteAgentAttachmentScoped(ctx, 99, id, "s1", b.ID, nil)
	assert.ErrorIs(t, err, store.ErrNotFound)

	// Handler maps in-use to 409 and refuses foreign principals.
	callDelete := func(principal Principal, inUse agentAttachmentUseCheck) *httptest.ResponseRecorder {
		t.Helper()
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("artifactID", id)
		rctx.URLParams.Add("sessionID", "s1")
		rctx.URLParams.Add("attachmentID", b.ID)
		req := httptest.NewRequest(http.MethodDelete, "/api/artifacts/"+id+"/transcripts/s1/attachments/"+b.ID, nil)
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
		req = req.WithContext(withPrincipal(req.Context(), principal))
		w := httptest.NewRecorder()
		ro.deleteAgentAttachmentWithUseCheck(w, req, inUse)
		return w
	}
	service := Principal{OwnerID: defaultOwnerID, Kind: PrincipalServiceToken}
	w := callDelete(Principal{OwnerID: defaultOwnerID, Kind: PrincipalAgentGrant}, nil)
	assert.Equal(t, http.StatusNotFound, w.Code)
	w = callDelete(service, func(context.Context, *store.Attachment) (bool, error) { return true, nil })
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "attachment_in_use")
	w = callDelete(service, nil)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var response agentAttachmentDeleteResult
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	assert.True(t, response.Attachment.Unavailable)
}

func TestReleaseAndExpireAgentAttachmentStaging(t *testing.T) {
	ro, blobDir := newTestRouterWithBlobDir(t)
	ctx := context.Background()
	id := createArtifact(t, ro, map[string]any{"title": "Expiry", "body": "<html></html>"})
	now := time.Now().UTC()
	old1 := stageTestUploadUntil(t, ro, id, "s1", agentUploadFile{Name: "one.txt", MIMEType: "text/plain", Size: 1, Data: []byte("1")}, now.Add(-2*time.Hour))
	old2 := stageTestUploadUntil(t, ro, id, "s1", agentUploadFile{Name: "two.txt", MIMEType: "text/plain", Size: 1, Data: []byte("2")}, now.Add(-time.Hour))
	future := stageTestUploadUntil(t, ro, id, "s1", agentUploadFile{Name: "three.txt", MIMEType: "text/plain", Size: 1, Data: []byte("3")}, now.Add(time.Hour))

	blobID := func(session string, staged stagedAgentAttachment) string {
		att, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, session, staged.ID)
		require.NoError(t, err)
		require.NotNil(t, att)
		return att.BlobID
	}
	old1Blob, old2Blob, futureBlob := blobID("s1", old1), blobID("s1", old2), blobID("s1", future)

	count, err := ro.expireAgentAttachmentStaging(ctx, defaultOwnerID, now, []string{old1.ID})
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	assert.FileExists(t, filepath.Join(blobDir, old1Blob))
	assert.NoFileExists(t, filepath.Join(blobDir, old2Blob))
	assert.FileExists(t, filepath.Join(blobDir, futureBlob))
	kept, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, "s1", old1.ID)
	require.NoError(t, err)
	assert.NotNil(t, kept)
	gone, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, "s1", old2.ID)
	require.NoError(t, err)
	assert.Nil(t, gone)

	count, err = ro.expireAllAgentAttachmentStaging(ctx, now.Add(2*time.Hour), []string{old1.ID})
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	assert.NoFileExists(t, filepath.Join(blobDir, futureBlob))
	kept, err = ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, id, "s1", old1.ID)
	require.NoError(t, err)
	assert.NotNil(t, kept)

	// Named release removes only the requested staged records.
	extra := stageTestUpload(t, ro, id, "s2", "extra.txt", "text/plain", []byte("extra"))
	extraBlob := blobID("s2", extra)
	count, err = ro.releaseAgentUploadStaging(ctx, defaultOwnerID, id, "s2", []string{extra.ID, old1.ID})
	require.NoError(t, err)
	assert.Equal(t, 1, count, "only the staged record in this scope is released")
	assert.NoFileExists(t, filepath.Join(blobDir, extraBlob))
	assert.FileExists(t, filepath.Join(blobDir, old1Blob))
	count, err = ro.releaseAgentUploadStaging(ctx, defaultOwnerID, id, "s1", []string{old1.ID})
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	assert.NoFileExists(t, filepath.Join(blobDir, old1Blob))
}
