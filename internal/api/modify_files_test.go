package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/momja/Jigsmith/internal/blob"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func modifyTestUpload(t *testing.T, request map[string]any, files []modifyTestFile) *modifyUpload {
	t.Helper()
	body, contentType := modifyTestMultipart(t, request, files, true)
	upload, err := parseModifyUploadHTTP(t, body, contentType)
	require.NoError(t, err)
	return upload
}

func modifyTestBlobNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	return names
}

type failingModifyStageStore struct{ Store }

func (s failingModifyStageStore) StageAttachments(context.Context, int64, string, string, []store.NewAttachment, time.Time) error {
	return errors.New("stage failed")
}

type failingModifyBlob struct{ blob.Store }

func (b failingModifyBlob) Put(context.Context, string, io.Reader) error {
	return errors.New("blob write failed")
}

type cancelOnModifyStageStore struct {
	Store
	cancel context.CancelFunc
}

func (s *cancelOnModifyStageStore) StageAttachments(ctx context.Context, _ int64, _, _ string, _ []store.NewAttachment, _ time.Time) error {
	s.cancel()
	return ctx.Err()
}

func TestResolveModifyUploadReferencesStagesOrdersReusesAndReserves(t *testing.T) {
	ro, blobDir := newTestRouterWithBlobDir(t)
	ctx := context.Background()
	artifactID := createArtifact(t, ro, map[string]any{"title": "Files", "body": "<html><body>base</body></html>"})
	pngData := modifyTestPNG(t, 2, 2)
	notesData := []byte("hello, notes\n")

	upload := modifyTestUpload(t, map[string]any{
		"message": "use files", "attachment_revision": 0,
		"attachments": []any{map[string]any{"file": 1}, map[string]any{"file": 0}},
	}, []modifyTestFile{
		{name: "notes.txt", contentType: "text/plain", data: notesData},
		{name: "shot.png", contentType: "image/png", data: pngData},
	})
	before := storageUsed(t, ro)
	resolved, err := ro.resolveModifyUploadReferences(ctx, messages.EnglishUS, defaultOwnerID, artifactID, "sess-1", upload)
	require.NoError(t, err)
	require.Len(t, resolved.Files, 2)
	require.Len(t, resolved.StagedIDs, 2)
	assert.Equal(t, "shot.png", resolved.Files[0].Summary.Name)
	assert.Equal(t, "image/png", resolved.Files[0].Summary.MIMEType)
	assert.Equal(t, pngData, resolved.Files[0].Data)
	assert.Equal(t, "notes.txt", resolved.Files[1].Summary.Name)
	assert.Equal(t, "text/plain", resolved.Files[1].Summary.MIMEType)
	assert.Equal(t, notesData, resolved.Files[1].Data)
	assert.Equal(t, resolved.Files[1].Summary.ID, resolved.StagedIDs[0])
	assert.Equal(t, resolved.Files[0].Summary.ID, resolved.StagedIDs[1])
	assert.Equal(t, before+int64(len(pngData)+len(notesData)), storageUsed(t, ro))

	for _, file := range resolved.Files {
		att, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, artifactID, "sess-1", file.Summary.ID)
		require.NoError(t, err)
		require.NotNil(t, att)
		assert.Equal(t, store.AttachmentStaged, att.Status)
		assert.Equal(t, file.Summary.Size, att.Size)
		require.FileExists(t, filepath.Join(blobDir, att.BlobID))
	}

	// A held resolution reserves every selected ID against removal.
	_, err = ro.deleteModifyAttachmentScoped(ctx, defaultOwnerID, artifactID, "sess-1", resolved.Files[0].Summary.ID)
	require.ErrorIs(t, err, store.ErrAttachmentInUse)
	resolved.Release()

	// Reuse preserves request order, returns validated bytes, and stages nothing.
	reuse := modifyTestUpload(t, map[string]any{
		"message": "reuse files", "attachment_revision": 0,
		"attachments": []any{
			map[string]any{"id": resolved.Files[1].Summary.ID},
			map[string]any{"id": resolved.Files[0].Summary.ID},
		},
	}, nil)
	reused, err := ro.resolveModifyUploadReferences(ctx, messages.EnglishUS, defaultOwnerID, artifactID, "sess-1", reuse)
	require.NoError(t, err)
	require.Len(t, reused.Files, 2)
	assert.Empty(t, reused.StagedIDs)
	assert.Equal(t, "notes.txt", reused.Files[0].Summary.Name)
	assert.Equal(t, notesData, reused.Files[0].Data)
	assert.Equal(t, "shot.png", reused.Files[1].Summary.Name)
	assert.Equal(t, pngData, reused.Files[1].Data)
	assert.Equal(t, before+int64(len(pngData)+len(notesData)), storageUsed(t, ro))

	// Scope is owner/artifact/conversation bound, and missing IDs never resolve.
	for _, tc := range []struct {
		name, session, artifact string
		owner                   int64
		ids                     []string
	}{
		{"wrong session", "other", artifactID, defaultOwnerID, []string{resolved.Files[0].Summary.ID}},
		{"wrong artifact", "sess-1", "other-artifact", defaultOwnerID, []string{resolved.Files[0].Summary.ID}},
		{"wrong owner", "sess-1", artifactID, 99, []string{resolved.Files[0].Summary.ID}},
		{"missing ID", "sess-1", artifactID, defaultOwnerID, []string{"missing"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refs := make([]any, len(tc.ids))
			for i, id := range tc.ids {
				refs[i] = map[string]any{"id": id}
			}
			bad := modifyTestUpload(t, map[string]any{
				"message": "reuse", "attachment_revision": 0, "attachments": refs,
			}, nil)
			_, err := ro.resolveModifyUploadReferences(ctx, messages.EnglishUS, tc.owner, tc.artifact, tc.session, bad)
			require.Error(t, err)
			var uploadErr *modifyUploadError
			require.ErrorAs(t, err, &uploadErr)
			assert.Equal(t, http.StatusBadRequest, uploadErr.Status)
			assert.Equal(t, "attachment_missing", uploadErr.Code)
		})
	}

	// Marks are counted again against reused images.
	marksUpload := modifyTestUpload(t, map[string]any{
		"message": "marks reuse", "attachment_revision": 0,
		"attachments": []any{map[string]any{"id": resolved.Files[0].Summary.ID}},
		"images":      modifyTestMarkImages(t, maxAgentImages),
	}, nil)
	_, err = ro.resolveModifyUploadReferences(ctx, messages.EnglishUS, defaultOwnerID, artifactID, "sess-1", marksUpload)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "at most")

	// Combined text budget is enforced across reused documents.
	stageText := func(name string, data []byte) string {
		up := modifyTestUpload(t, map[string]any{
			"message": name, "attachment_revision": 0,
			"attachments": []any{map[string]any{"file": 0}},
		}, []modifyTestFile{{name: name, contentType: "text/plain", data: data}})
		res, err := ro.resolveModifyUploadReferences(ctx, messages.EnglishUS, defaultOwnerID, artifactID, "sess-2", up)
		require.NoError(t, err)
		res.Release()
		return res.Files[0].Summary.ID
	}
	largeID1 := stageText("one.txt", []byte(strings.Repeat("a", maxModifyUploadTextBytes/2+1)))
	largeID2 := stageText("two.txt", []byte(strings.Repeat("b", maxModifyUploadTextBytes/2+1)))
	tooMuch := modifyTestUpload(t, map[string]any{
		"message": "too much text", "attachment_revision": 0,
		"attachments": []any{map[string]any{"id": largeID1}, map[string]any{"id": largeID2}},
	}, nil)
	_, err = ro.resolveModifyUploadReferences(ctx, messages.EnglishUS, defaultOwnerID, artifactID, "sess-2", tooMuch)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "combined")

	// Releasing refused staged uploads survives a cancelled caller context and
	// removes only the named rows, draining their bytes.
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	queued, err := ro.ReleaseModifyStagedUploads(canceledCtx, defaultOwnerID, artifactID, "sess-2", []string{largeID1, largeID2})
	require.NoError(t, err)
	assert.Equal(t, 2, queued)
	for _, id := range []string{largeID1, largeID2} {
		att, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, artifactID, "sess-2", id)
		require.NoError(t, err)
		assert.Nil(t, att)
	}
	assert.Equal(t, before+int64(len(pngData)+len(notesData)), storageUsed(t, ro), "released uploads release their bytes")
}

func TestResolveModifyUploadReferencesQuotaAndFailedStagingCleanup(t *testing.T) {
	ro, blobDir := newTestRouterWithBlobDir(t)
	ctx := context.Background()
	artifactID := createArtifact(t, ro, map[string]any{"title": "Quota", "body": "<html><body>base</body></html>"})
	upload := func(message, name string, data []byte) *modifyUpload {
		return modifyTestUpload(t, map[string]any{
			"message": message, "attachment_revision": 0,
			"attachments": []any{map[string]any{"file": 0}},
		}, []modifyTestFile{{name: name, contentType: "text/plain", data: data}})
	}
	beforeUsage := storageUsed(t, ro)
	beforeBlobs := modifyTestBlobNames(t, blobDir)

	ro.cfg.Entitlements = enforcing(beforeUsage + 1)
	_, err := ro.resolveModifyUploadReferences(ctx, messages.EnglishUS, defaultOwnerID, artifactID, "s1", upload("over", "over.txt", []byte("no")))
	var quota *storageQuotaError
	require.ErrorAs(t, err, &quota)
	ro.cfg.Entitlements = Entitlements{}
	assert.Equal(t, beforeUsage, storageUsed(t, ro))
	assert.Equal(t, beforeBlobs, modifyTestBlobNames(t, blobDir), "quota refusal stages no bytes")
	rows, err := ro.cfg.Store.ListAttachments(ctx, defaultOwnerID, artifactID, "s1")
	require.NoError(t, err)
	assert.Empty(t, rows)

	realStore := ro.cfg.Store
	ro.cfg.Store = failingModifyStageStore{Store: realStore}
	_, err = ro.resolveModifyUploadReferences(ctx, messages.EnglishUS, defaultOwnerID, artifactID, "s1", upload("stage fail", "no-save.txt", []byte("abc")))
	ro.cfg.Store = realStore
	require.Error(t, err)
	assert.Equal(t, beforeBlobs, modifyTestBlobNames(t, blobDir), "failed staging reclaims written bytes")
	rows, err = realStore.ListAttachments(ctx, defaultOwnerID, artifactID, "s1")
	require.NoError(t, err)
	assert.Empty(t, rows)
	pending, err := realStore.PendingBlobDeletions(ctx)
	require.NoError(t, err)
	assert.Empty(t, pending)

	realBlob := ro.cfg.Blob
	ro.cfg.Blob = failingModifyBlob{Store: realBlob}
	_, err = ro.resolveModifyUploadReferences(ctx, messages.EnglishUS, defaultOwnerID, artifactID, "s1", upload("blob fail", "no-blob.txt", []byte("xyz")))
	ro.cfg.Blob = realBlob
	require.Error(t, err)
	assert.Equal(t, beforeBlobs, modifyTestBlobNames(t, blobDir), "failed blob write leaves no bytes")
	rows, err = realStore.ListAttachments(ctx, defaultOwnerID, artifactID, "s1")
	require.NoError(t, err)
	assert.Empty(t, rows)
	pending, err = realStore.PendingBlobDeletions(ctx)
	require.NoError(t, err)
	assert.Empty(t, pending)

	// When the request context is cancelled during staging, the refused write
	// cleans its bytes up through the bounded detached path.
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ro.cfg.Store = &cancelOnModifyStageStore{Store: realStore, cancel: cancel}
	_, err = ro.resolveModifyUploadReferences(cancelCtx, messages.EnglishUS, defaultOwnerID, artifactID, "s1",
		upload("cancelled stage", "cancelled.txt", []byte("cancel")))
	ro.cfg.Store = realStore
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, beforeUsage, storageUsed(t, ro))
	assert.Equal(t, beforeBlobs, modifyTestBlobNames(t, blobDir), "cancelled staging reclaims its blobs")
	rows, err = realStore.ListAttachments(ctx, defaultOwnerID, artifactID, "s1")
	require.NoError(t, err)
	assert.Empty(t, rows)
	pending, err = realStore.PendingBlobDeletions(ctx)
	require.NoError(t, err)
	assert.Empty(t, pending)
}

func callModifyGet(ro *Router, principal Principal, artifactID, sessionID, attachmentID string) *httptest.ResponseRecorder {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("artifactID", artifactID)
	rctx.URLParams.Add("sessionID", sessionID)
	rctx.URLParams.Add("attachmentID", attachmentID)
	req := httptest.NewRequest(http.MethodGet, "/api/artifacts/"+artifactID+"/transcripts/"+sessionID+"/attachments/"+attachmentID, nil)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	req = req.WithContext(withPrincipal(req.Context(), principal))
	w := httptest.NewRecorder()
	ro.getModifyAttachment(w, req)
	return w
}

func TestModifyAttachmentRoutesOwnerHeadersDeletionAndLiveProtection(t *testing.T) {
	ro, blobDir := newTestRouterWithBlobDir(t)
	ctx := context.Background()
	artifactID := createArtifact(t, ro, map[string]any{"title": "Private", "body": "<html><body>base</body></html>"})
	pngData := modifyTestPNG(t, 2, 2)
	markdown := []byte("# Title\n<script>alert(1)</script>\n")
	upload := modifyTestUpload(t, map[string]any{
		"message": "files", "attachment_revision": 0,
		"attachments": []any{map[string]any{"file": 0}, map[string]any{"file": 1}},
	}, []modifyTestFile{
		{name: "shot.png", contentType: "image/png", data: pngData},
		{name: "notes.md", contentType: "text/markdown", data: markdown},
	})
	resolved, err := ro.resolveModifyUploadReferences(ctx, messages.EnglishUS, defaultOwnerID, artifactID, "sess-1", upload)
	require.NoError(t, err)
	resolved.Release()
	imageID := resolved.Files[0].Summary.ID
	docID := resolved.Files[1].Summary.ID

	service := Principal{OwnerID: defaultOwnerID, Kind: PrincipalServiceToken}
	w := callModifyGet(ro, service, artifactID, "sess-1", imageID)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, pngData, w.Body.Bytes())
	assert.Equal(t, "image/png", w.Header().Get("Content-Type"))
	assert.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.Contains(t, w.Header().Get("Content-Disposition"), "inline")
	assert.Contains(t, w.Header().Get("Content-Disposition"), "shot.png")
	assert.Contains(t, w.Header().Get("Content-Security-Policy"), "sandbox")

	w = callModifyGet(ro, service, artifactID, "sess-1", docID)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, markdown, w.Body.Bytes())
	assert.Equal(t, "text/markdown", w.Header().Get("Content-Type"))
	assert.Contains(t, w.Header().Get("Content-Disposition"), "attachment", "documents are never rendered inline")
	assert.NotContains(t, w.Header().Get("Content-Type"), "html")

	for _, tc := range []struct {
		name      string
		principal Principal
		artifact  string
		session   string
		id        string
	}{
		{"other owner", Principal{OwnerID: 99, Kind: PrincipalSession}, artifactID, "sess-1", imageID},
		{"wrong session", service, artifactID, "other", imageID},
		{"wrong artifact", service, "other-artifact", "sess-1", imageID},
		{"missing id", service, artifactID, "sess-1", "missing"},
		{"agent grant", Principal{OwnerID: defaultOwnerID, Kind: PrincipalAgentGrant}, artifactID, "sess-1", imageID},
		{"public visitor", Principal{OwnerID: defaultOwnerID, Kind: PrincipalPublic, ReadOnly: true}, artifactID, "sess-1", imageID},
		{"read only", Principal{OwnerID: defaultOwnerID, Kind: PrincipalSession, ReadOnly: true}, artifactID, "sess-1", imageID},
		{"no principal", Principal{OwnerID: noOwner, Kind: PrincipalNone}, artifactID, "sess-1", imageID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := callModifyGet(ro, tc.principal, tc.artifact, tc.session, tc.id)
			assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
		})
	}

	// GET route is registered and reachable by the owner's browser credential.
	req := httptest.NewRequest(http.MethodGet, "/api/artifacts/"+artifactID+"/transcripts/sess-1/attachments/"+imageID, nil)
	req.Header.Set("Authorization", authHeader())
	w = httptest.NewRecorder()
	ro.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, pngData, w.Body.Bytes())

	// Missing bytes are a private 404; saved files tombstone on DELETE.
	imageAtt, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, artifactID, "sess-1", imageID)
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(blobDir, imageAtt.BlobID)))
	assert.Equal(t, http.StatusNotFound, callModifyGet(ro, service, artifactID, "sess-1", imageID).Code)

	file := `{"type":"custom","customType":"jigsmith_attachments","data":{"anchor":"u1","turn_id":"t1","attachments":[{"id":"` + docID + `"}]}}` + "\n"
	require.NoError(t, ro.cfg.Store.SaveTranscript(ctx, defaultOwnerID, store.Transcript{
		ArtifactID: artifactID, SessionID: "sess-1", Title: "saved", SessionFile: file,
		AttachmentIDs: []string{docID},
	}))
	result, err := ro.deleteModifyAttachmentScoped(ctx, defaultOwnerID, artifactID, "sess-1", docID)
	require.NoError(t, err)
	assert.False(t, result.Deleted)
	assert.True(t, result.Attachment.Unavailable)
	att, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, artifactID, "sess-1", docID)
	require.NoError(t, err)
	require.NotNil(t, att)
	assert.Equal(t, store.AttachmentUnavailable, att.Status)
	assert.Empty(t, att.BlobID)
	assert.Equal(t, http.StatusNotFound, callModifyGet(ro, service, artifactID, "sess-1", docID).Code)

	// Repeated removal is idempotent and reports unavailable.
	result, err = ro.deleteModifyAttachmentScoped(ctx, defaultOwnerID, artifactID, "sess-1", docID)
	require.NoError(t, err)
	assert.False(t, result.Deleted)
	assert.True(t, result.Attachment.Unavailable)

	// A fresh staged upload is discarded by the DELETE route; its reservation
	// refuses removal until released.
	stagedUpload := modifyTestUpload(t, map[string]any{
		"message": "one", "attachment_revision": 0,
		"attachments": []any{map[string]any{"file": 0}},
	}, []modifyTestFile{{name: "note.txt", contentType: "text/plain", data: []byte("note")}})
	staged, err := ro.resolveModifyUploadReferences(ctx, messages.EnglishUS, defaultOwnerID, artifactID, "sess-1", stagedUpload)
	require.NoError(t, err)
	stagedID := staged.StagedIDs[0]
	req = httptest.NewRequest(http.MethodDelete, "/api/artifacts/"+artifactID+"/transcripts/sess-1/attachments/"+stagedID, nil)
	req.Header.Set("Authorization", authHeader())
	w = httptest.NewRecorder()
	ro.ServeHTTP(w, req)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "attachment_in_use")
	still, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, artifactID, "sess-1", stagedID)
	require.NoError(t, err)
	require.NotNil(t, still)

	staged.Release()
	req = httptest.NewRequest(http.MethodDelete, "/api/artifacts/"+artifactID+"/transcripts/sess-1/attachments/"+stagedID, nil)
	req.Header.Set("Authorization", authHeader())
	w = httptest.NewRecorder()
	ro.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var response modifyAttachmentDeleteResult
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	assert.True(t, response.Deleted)
	assert.Equal(t, stagedID, response.Attachment.ID)
	gone, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, artifactID, "sess-1", stagedID)
	require.NoError(t, err)
	assert.Nil(t, gone)

	// Foreign principals cannot delete through the handler either.
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("artifactID", artifactID)
	rctx.URLParams.Add("sessionID", "sess-1")
	rctx.URLParams.Add("attachmentID", docID)
	deleteReq := httptest.NewRequest(http.MethodDelete, "/api/artifacts/"+artifactID+"/transcripts/sess-1/attachments/"+docID, nil)
	deleteReq = deleteReq.WithContext(context.WithValue(deleteReq.Context(), chi.RouteCtxKey, rctx))
	deleteReq = deleteReq.WithContext(withPrincipal(deleteReq.Context(), Principal{OwnerID: defaultOwnerID, Kind: PrincipalAgentGrant}))
	delW := httptest.NewRecorder()
	ro.deleteModifyAttachment(delW, deleteReq)
	assert.Equal(t, http.StatusNotFound, delW.Code)
}

func TestExpireModifyAttachmentStagingAtStartupReleasesOnlyExpired(t *testing.T) {
	ro, blobDir := newTestRouterWithBlobDir(t)
	ctx := context.Background()
	artifactID := createArtifact(t, ro, map[string]any{"title": "Expiry", "body": "<html><body>base</body></html>"})
	now := time.Now().UTC()
	require.NoError(t, ro.putBlob(ctx, "expired-blob", strings.NewReader("old")))
	require.NoError(t, ro.putBlob(ctx, "future-blob", strings.NewReader("new")))
	require.NoError(t, ro.cfg.Store.StageAttachments(ctx, defaultOwnerID, artifactID, "s1", []store.NewAttachment{{
		ID: "expired", Name: "old.txt", MIMEType: "text/plain", Size: 3, BlobID: "expired-blob",
	}}, now.Add(-time.Hour)))
	require.NoError(t, ro.cfg.Store.StageAttachments(ctx, defaultOwnerID, artifactID, "s1", []store.NewAttachment{{
		ID: "future", Name: "new.txt", MIMEType: "text/plain", Size: 3, BlobID: "future-blob",
	}}, now.Add(time.Hour)))

	count, err := ro.ExpireModifyAttachmentStagingAtStartup(ctx, now)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	expired, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, artifactID, "s1", "expired")
	require.NoError(t, err)
	assert.Nil(t, expired)
	future, err := ro.cfg.Store.GetAttachment(ctx, defaultOwnerID, artifactID, "s1", "future")
	require.NoError(t, err)
	require.NotNil(t, future)
	assert.NoFileExists(t, filepath.Join(blobDir, "expired-blob"))
	assert.FileExists(t, filepath.Join(blobDir, "future-blob"))
}
