package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func stageTranscriptAttachment(t *testing.T, r *Router, artifactID, id, name, mime string, size int64, blobID string) {
	t.Helper()
	require.NoError(t, r.cfg.Store.StageAttachments(context.Background(), defaultOwnerID, artifactID, "sess-1",
		[]store.NewAttachment{{ID: id, Name: name, MIMEType: mime, Size: size, BlobID: blobID}}, transcriptTestExpiry()))
}

func saveTranscriptWithAttachmentFile(t *testing.T, r *Router, artifactID string, ids []string) {
	t.Helper()
	const file = `{"type":"message","id":"u1","message":{"role":"user","content":"look at these"}}
{"type":"custom","id":"c1","parentId":"u1","customType":"jigsmith_attachments","data":{"anchor":"u1","submission_id":"sub-1","attachments":["att-image","att-doc","att-removed","att-missing"],"inherited":false}}
{"type":"message","id":"u2","message":{"role":"user","content":"follow up"}}
{"type":"custom","id":"c2","parentId":"u2","customType":"jigsmith_attachments","data":{"anchor":"u2","submission_id":"sub-2","attachments":["att-doc"],"inherited":true}}
{"type":"message","id":"u3","message":{"role":"user","content":"too big"}}
{"type":"custom","id":"c3","parentId":"u3","customType":"jigsmith_attachments","data":{"anchor":"u3","submission_id":"sub-3","attachments":[],"inherited":false,"attachment_failure":"context"}}
`
	require.NoError(t, r.cfg.Store.SaveTranscript(context.Background(), defaultOwnerID, store.Transcript{
		ArtifactID: artifactID, SessionID: "sess-1", Title: "files", SessionFile: file, AttachmentIDs: ids,
	}))
}

func transcriptTestExpiry() (t time.Time) { return time.Now().UTC().Add(time.Hour) }

func TestTranscriptOverlayResolvesOrderedSafeSummariesWithoutMutatingSnapshot(t *testing.T) {
	r := newTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Files", "body": "<html><body>base</body></html>"})
	stageTranscriptAttachment(t, r, id, "att-image", "shot.png", "image/png", 12, "blob-image-secret")
	stageTranscriptAttachment(t, r, id, "att-doc", "notes.csv", "text/csv", 8, "blob-doc-secret")
	stageTranscriptAttachment(t, r, id, "att-removed", "old.txt", "text/plain", 5, "blob-removed-secret")
	saveTranscriptWithAttachmentFile(t, r, id, []string{"att-image", "att-doc", "att-removed"})
	_, err := r.cfg.Store.TombstoneAttachment(context.Background(), defaultOwnerID, id, "sess-1", "att-removed")
	require.NoError(t, err)

	stored, err := r.cfg.Store.GetTranscript(context.Background(), defaultOwnerID, id, "sess-1")
	require.NoError(t, err)
	require.NotNil(t, stored)
	original := agent.Messages(stored)
	require.Len(t, original, 3)
	require.Len(t, original[0].Attachments, 4)
	assert.Equal(t, "att-image", original[0].Attachments[0].ID)
	assert.Empty(t, original[0].Attachments[0].Name, "projection is ID-only before the overlay")

	rows, err := r.overlayTranscriptAttachments(context.Background(), defaultOwnerID, id, "sess-1", original)
	require.NoError(t, err)
	require.Len(t, rows, 3)
	require.Len(t, rows[0].Attachments, 4)
	assert.Equal(t, "att-image", rows[0].Attachments[0].ID)
	assert.Equal(t, "shot.png", rows[0].Attachments[0].Name)
	assert.Equal(t, "image/png", rows[0].Attachments[0].MIMEType)
	assert.Equal(t, int64(12), rows[0].Attachments[0].Size)
	assert.False(t, rows[0].Attachments[0].Unavailable)
	assert.Equal(t, "att-doc", rows[0].Attachments[1].ID)
	assert.Equal(t, "notes.csv", rows[0].Attachments[1].Name)
	assert.Equal(t, "att-removed", rows[0].Attachments[2].ID)
	assert.True(t, rows[0].Attachments[2].Unavailable, "a tombstone stays unavailable")
	assert.Equal(t, "att-missing", rows[0].Attachments[3].ID)
	assert.True(t, rows[0].Attachments[3].Unavailable, "an unknown ID is unavailable")
	assert.Equal(t, "sub-1", rows[0].SubmissionID)
	assert.False(t, rows[0].AttachmentsInherited)
	assert.Equal(t, []store.AttachmentSummary{{ID: "att-doc", Name: "notes.csv", MIMEType: "text/csv", Size: 8}}, rows[1].Attachments)
	assert.True(t, rows[1].AttachmentsInherited)
	assert.Equal(t, "sub-2", rows[1].SubmissionID)
	assert.Equal(t, "context", rows[2].AttachmentFailure)

	// The input snapshot keeps its ID-only references; callers that share it
	// across live and saved reads never see one request's metadata leak in.
	assert.Empty(t, original[0].Attachments[0].Name)
	assert.Zero(t, original[0].Attachments[0].Size)
	assert.Equal(t, []store.AttachmentSummary{{ID: "att-doc"}}, original[1].Attachments)

	// Another owner sees only unavailable markers, never this owner's names.
	other, err := r.overlayTranscriptAttachments(context.Background(), 99, id, "sess-1", original)
	require.NoError(t, err)
	for _, attachment := range other[0].Attachments {
		assert.True(t, attachment.Unavailable)
		assert.Empty(t, attachment.Name)
	}
}

func TestTranscriptHistoryJsonAndPartialUseOverlay(t *testing.T) {
	r := newTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Files", "body": "<html><body>base</body></html>"})
	stageTranscriptAttachment(t, r, id, "att-image", "<img src=x>.png", "image/png", 12, "blob-image-secret")
	stageTranscriptAttachment(t, r, id, "att-doc", "notes.csv", "text/csv", 8, "blob-doc-secret")
	stageTranscriptAttachment(t, r, id, "att-removed", "old.txt", "text/plain", 5, "blob-removed-secret")
	saveTranscriptWithAttachmentFile(t, r, id, []string{"att-image", "att-doc", "att-removed"})
	_, err := r.cfg.Store.TombstoneAttachment(context.Background(), defaultOwnerID, id, "sess-1", "att-removed")
	require.NoError(t, err)

	w := doJSON(t, r, "GET", "/api/artifacts/"+id+"/transcripts/sess-1", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var got struct {
		Messages []agent.TranscriptMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	require.Len(t, got.Messages, 3)
	require.Len(t, got.Messages[0].Attachments, 4)
	assert.Equal(t, "notes.csv", got.Messages[0].Attachments[1].Name)
	assert.True(t, got.Messages[0].Attachments[2].Unavailable)
	assert.True(t, got.Messages[0].Attachments[3].Unavailable)
	assert.True(t, got.Messages[1].AttachmentsInherited)
	assert.Equal(t, "context", got.Messages[2].AttachmentFailure)
	for _, secret := range []string{"blob-image-secret", "blob-doc-secret", "blob-removed-secret", `"blob_id"`} {
		assert.NotContains(t, w.Body.String(), secret)
	}

	frag := getPage(t, r, "/partials/agent-transcript?artifact="+id+"&session=sess-1")
	assert.Contains(t, frag, `data-attachment-id="att-image"`)
	assert.Contains(t, frag, `data-attachment-name="&lt;img src=x&gt;.png"`)
	assert.NotContains(t, frag, `<img src=x>`)
	assert.Contains(t, frag, `data-attachment-name="notes.csv"`)
	assert.Contains(t, frag, `is-inherited`)
	assert.Contains(t, frag, `data-attachment-unavailable`)
	assert.Contains(t, frag, `Check for saved changes before retrying with fewer files or a shorter message.`)
	assert.Contains(t, frag, `data-attachment-failure="context"`)
	assert.Contains(t, frag, `Download &lt;img src=x&gt;.png`)
	assert.Contains(t, frag, `data-attachment-use`)
	assert.Contains(t, frag, `data-attachment-remove`)
}

func TestOverlayTranscriptAttachmentsKeepsRowsWithoutReferencesUntouched(t *testing.T) {
	r := newTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Plain", "body": "<html><body>base</body></html>"})
	rows := []agent.TranscriptMessage{{Role: "user", Text: "hello"}}
	got, err := r.overlayTranscriptAttachments(context.Background(), defaultOwnerID, id, "sess-1", rows)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "hello", strings.TrimSpace(got[0].Text))
}
