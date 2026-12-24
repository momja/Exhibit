package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func attachmentTestArtifact(t *testing.T, s *SQLiteStore, owner int64, id string) {
	t.Helper()
	require.NoError(t, s.PutArtifact(context.Background(), &Artifact{
		ID: id, OwnerID: owner, Title: id, SourceBlobID: "body-" + id, Tier: Tier1,
	}))
}

func stageOne(t *testing.T, s *SQLiteStore, owner int64, artifactID, sessionID, id, blobID string, size int64, expires time.Time) {
	t.Helper()
	require.NoError(t, s.StageAttachments(context.Background(), owner, artifactID, sessionID, []NewAttachment{{
		ID: id, Name: id + ".txt", MIMEType: "text/plain", Size: size, BlobID: blobID,
	}}, expires))
}

func TestAttachmentInventoryIsScopedValidatedAndSummarized(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedOwnerAccounts(t, s)
	attachmentTestArtifact(t, s, alice, "a1")
	attachmentTestArtifact(t, s, bob, "a2")
	expires := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	require.NoError(t, s.StageAttachments(ctx, alice, "a1", "s1", []NewAttachment{
		{ID: "one", Name: "notes.txt", MIMEType: "text/plain", Size: 5, BlobID: "blob-one"},
		{ID: "two", Name: "shot.png", MIMEType: "image/png", Size: 9, BlobID: "blob-two"},
	}, expires))
	got, err := s.ListAttachments(ctx, alice, "a1", "s1")
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, AttachmentStaged, got[0].Status)
	assert.Equal(t, "blob-one", got[0].BlobID)
	require.NotNil(t, got[0].ExpiresAt)
	assert.True(t, expires.Equal(*got[0].ExpiresAt))

	one, err := s.GetAttachment(ctx, alice, "a1", "s1", "one")
	require.NoError(t, err)
	require.NotNil(t, one)
	assert.Equal(t, "notes.txt", one.Name)
	raw, err := json.Marshal(one.Summary())
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"one","name":"notes.txt","mime_type":"text/plain","size":5}`, string(raw))
	assert.NotContains(t, string(raw), "blob-one")

	for _, read := range []func() (*Attachment, error){
		func() (*Attachment, error) { return s.GetAttachment(ctx, bob, "a1", "s1", "one") },
		func() (*Attachment, error) { return s.GetAttachment(ctx, alice, "a1", "other", "one") },
		func() (*Attachment, error) { return s.GetAttachment(ctx, alice, "a2", "s1", "one") },
	} {
		missing, err := read()
		require.NoError(t, err)
		assert.Nil(t, missing)
	}
	list, err := s.ListAttachments(ctx, bob, "a1", "s1")
	require.NoError(t, err)
	assert.Empty(t, list)

	assert.ErrorIs(t, s.StageAttachments(ctx, bob, "a1", "s1", []NewAttachment{
		{ID: "foreign", Name: "x.txt", MIMEType: "text/plain", Size: 1, BlobID: "b"},
	}, expires), ErrNotFound)
	assert.ErrorIs(t, s.StageAttachments(ctx, alice, "a1", "s1", []NewAttachment{
		{ID: "one", Name: "dup.txt", MIMEType: "text/plain", Size: 1, BlobID: "b"},
	}, expires), ErrAttachmentExists)
	for _, tc := range []struct {
		name    string
		session string
		upload  NewAttachment
		expires time.Time
	}{
		{"empty session", "", NewAttachment{ID: "x", Name: "x.txt", MIMEType: "text/plain", Size: 1, BlobID: "b"}, expires},
		{"missing expiry", "s1", NewAttachment{ID: "x", Name: "x.txt", MIMEType: "text/plain", Size: 1, BlobID: "b"}, time.Time{}},
		{"path name", "s1", NewAttachment{ID: "x", Name: "../x.txt", MIMEType: "text/plain", Size: 1, BlobID: "b"}, expires},
		{"empty mime", "s1", NewAttachment{ID: "x", Name: "x.txt", MIMEType: "", Size: 1, BlobID: "b"}, expires},
		{"negative size", "s1", NewAttachment{ID: "x", Name: "x.txt", MIMEType: "text/plain", Size: -1, BlobID: "b"}, expires},
		{"empty blob", "s1", NewAttachment{ID: "x", Name: "x.txt", MIMEType: "text/plain", Size: 1, BlobID: ""}, expires},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := s.StageAttachments(ctx, alice, "a1", tc.session, []NewAttachment{tc.upload}, tc.expires)
			assert.ErrorIs(t, err, ErrInvalidAttachment)
		})
	}
	var count int
	require.NoError(t, s.db.QueryRow(`SELECT COUNT(*) FROM agent_attachments`).Scan(&count))
	assert.Equal(t, 2, count, "a refused batch writes nothing")
}

func TestSaveTranscriptPromotesOnlySuppliedScopedAttachmentIDs(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedOwnerAccounts(t, s)
	attachmentTestArtifact(t, s, alice, "a1")
	attachmentTestArtifact(t, s, bob, "b1")
	expires := time.Now().Add(time.Hour).UTC()
	stageOne(t, s, alice, "a1", "s1", "included", "blob-included", 12, expires)
	stageOne(t, s, alice, "a1", "s1", "inflight", "blob-inflight", 7, expires)
	stageOne(t, s, bob, "b1", "s1", "foreign", "blob-foreign", 3, expires)
	stageOne(t, s, alice, "a1", "other-session", "elsewhere", "blob-elsewhere", 3, expires)

	// Ordinary callers supply no IDs and no JSONL is parsed: staged rows stay
	// staged, even when the session file contains a lookalike custom entry.
	file := `{"type":"custom","customType":"jigsmith_attachments","data":{"anchor":"u1","turn_id":"t1","attachments":[{"id":"included"}]}}` + "\n"
	require.NoError(t, s.SaveTranscript(ctx, alice, Transcript{
		ArtifactID: "a1", SessionID: "s1", Title: "ordinary", SessionFile: file,
	}))
	kept, err := s.GetAttachment(ctx, alice, "a1", "s1", "included")
	require.NoError(t, err)
	assert.Equal(t, AttachmentStaged, kept.Status)

	// Supplying the trusted prefix ID promotes only that staged row; the
	// in-flight row stays staged and the exact file is kept verbatim.
	require.NoError(t, s.SaveTranscript(ctx, alice, Transcript{
		ArtifactID: "a1", SessionID: "s1", Title: "accepted", SessionFile: file,
		AttachmentIDs: []string{"included", "included"},
	}))
	included, err := s.GetAttachment(ctx, alice, "a1", "s1", "included")
	require.NoError(t, err)
	assert.Equal(t, AttachmentSaved, included.Status)
	assert.Nil(t, included.ExpiresAt)
	inflight, err := s.GetAttachment(ctx, alice, "a1", "s1", "inflight")
	require.NoError(t, err)
	assert.Equal(t, AttachmentStaged, inflight.Status)
	require.NotNil(t, inflight.ExpiresAt)
	tr, err := s.GetTranscript(ctx, alice, "a1", "s1")
	require.NoError(t, err)
	require.NotNil(t, tr)
	assert.Equal(t, file, tr.SessionFile)

	// Missing, foreign and cross-session IDs fail the whole save closed; the
	// previous snapshot and staged rows survive.
	for _, invalid := range [][]string{
		{"missing"},
		{"included", "foreign"},
		{"included", "elsewhere"},
		{"included", "inflight", ""},
	} {
		err := s.SaveTranscript(ctx, alice, Transcript{
			ArtifactID: "a1", SessionID: "s1", Title: "bad", SessionFile: "replaced\n",
			AttachmentIDs: invalid,
		})
		assert.ErrorIs(t, err, ErrInvalidAttachment, "%v", invalid)
	}
	tr, err = s.GetTranscript(ctx, alice, "a1", "s1")
	require.NoError(t, err)
	require.NotNil(t, tr)
	assert.Equal(t, "accepted", tr.Title)
	assert.Equal(t, file, tr.SessionFile)
	stillStaged, err := s.GetAttachment(ctx, alice, "a1", "s1", "inflight")
	require.NoError(t, err)
	assert.Equal(t, AttachmentStaged, stillStaged.Status)
}

func TestTombstoneReleasesBlobAndStaysUnavailableOnResave(t *testing.T) {
	fx := newQueueFixture(t)
	ctx := context.Background()
	seedOwnerAccounts(t, fx.store)
	attachmentTestArtifact(t, fx.store, alice, "a1")
	fx.putBody(t, "att-blob", "private bytes")

	expires := time.Now().Add(time.Hour)
	stageOne(t, fx.store, alice, "a1", "s1", "att", "att-blob", 13, expires)
	stageOne(t, fx.store, alice, "a1", "s1", "live", "body-a1", 3, expires)
	file := "settled\n"
	require.NoError(t, fx.store.SaveTranscript(ctx, alice, Transcript{
		ArtifactID: "a1", SessionID: "s1", SessionFile: file, AttachmentIDs: []string{"att"},
	}))

	_, err := fx.store.TombstoneAttachment(ctx, alice, "a1", "s1", "live")
	assert.ErrorIs(t, err, ErrAttachmentInUse, "a staged upload is still being accepted")

	queued, err := fx.store.TombstoneAttachment(ctx, alice, "a1", "s1", "att")
	require.NoError(t, err)
	assert.Equal(t, []string{"att-blob"}, queued)
	att, err := fx.store.GetAttachment(ctx, alice, "a1", "s1", "att")
	require.NoError(t, err)
	require.NotNil(t, att)
	assert.Equal(t, AttachmentUnavailable, att.Status)
	assert.Empty(t, att.BlobID)
	assert.Equal(t, "att.txt", att.Name)
	assert.Equal(t, int64(13), att.Size)
	assert.Nil(t, att.ExpiresAt)
	again, err := fx.store.TombstoneAttachment(ctx, alice, "a1", "s1", "att")
	require.NoError(t, err)
	assert.Empty(t, again)
	_, err = fx.store.TombstoneAttachment(ctx, bob, "a1", "s1", "att")
	assert.ErrorIs(t, err, ErrNotFound)

	_, err = fx.store.DrainBlobDeletions(ctx, fx.blobs, queued)
	require.NoError(t, err)
	assert.NoFileExists(t, fx.path("att-blob"))

	require.NoError(t, fx.store.SaveTranscript(ctx, alice, Transcript{
		ArtifactID: "a1", SessionID: "s1", Title: "again", SessionFile: file, AttachmentIDs: []string{"att"},
	}))
	att, err = fx.store.GetAttachment(ctx, alice, "a1", "s1", "att")
	require.NoError(t, err)
	assert.Equal(t, AttachmentUnavailable, att.Status)
	assert.Empty(t, att.BlobID)
	var references int
	require.NoError(t, fx.store.db.QueryRow(`SELECT COUNT(*) FROM blob_references WHERE blob_id = 'att-blob'`).Scan(&references))
	assert.Zero(t, references)
	remaining, err := fx.store.DrainAllBlobDeletions(ctx, fx.blobs)
	require.NoError(t, err)
	assert.Zero(t, remaining)
}

func TestReleaseAndExpiryProtectScopedLiveAndPendingAttachments(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedOwnerAccounts(t, s)
	attachmentTestArtifact(t, s, alice, "a1")
	attachmentTestArtifact(t, s, bob, "b1")

	past := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	require.NoError(t, s.StageAttachments(ctx, alice, "a1", "s1", []NewAttachment{
		{ID: "a", Name: "a.txt", MIMEType: "text/plain", Size: 1, BlobID: "blob-a"},
		{ID: "b", Name: "b.txt", MIMEType: "text/plain", Size: 1, BlobID: "blob-b"},
	}, past))
	stageOne(t, s, alice, "a1", "s1", "saved", "blob-saved", 1, past.Add(2*time.Hour))
	require.NoError(t, s.SaveTranscript(ctx, alice, Transcript{
		ArtifactID: "a1", SessionID: "s1", SessionFile: "s\n", AttachmentIDs: []string{"saved"},
	}))
	stageOne(t, s, bob, "b1", "s1", "bob-att", "blob-bob", 1, past)

	queued, err := s.ExpireStagedAttachments(ctx, alice, past.Add(-time.Minute), nil)
	require.NoError(t, err)
	assert.Empty(t, queued)

	queued, err = s.ExpireStagedAttachments(ctx, alice, past.Add(time.Hour), []string{"a"})
	require.NoError(t, err)
	assert.Equal(t, []string{"blob-b"}, queued)
	still, err := s.GetAttachment(ctx, alice, "a1", "s1", "a")
	require.NoError(t, err)
	assert.NotNil(t, still, "protected pending/live staging survives expiry")
	gone, err := s.GetAttachment(ctx, alice, "a1", "s1", "b")
	require.NoError(t, err)
	assert.Nil(t, gone)
	other, err := s.GetAttachment(ctx, bob, "b1", "s1", "bob-att")
	require.NoError(t, err)
	assert.NotNil(t, other, "another owner's staging is outside the scoped sweep")

	queued, err = s.ExpireAllStagedAttachments(ctx, past.Add(time.Hour), []string{"a"})
	require.NoError(t, err)
	assert.Equal(t, []string{"blob-bob"}, queued)
	still, err = s.GetAttachment(ctx, alice, "a1", "s1", "a")
	require.NoError(t, err)
	assert.NotNil(t, still)

	queued, err = s.ReleaseStagedAttachments(ctx, alice, "a1", "s1", []string{"a", "saved"})
	require.NoError(t, err)
	assert.Equal(t, []string{"blob-a"}, queued)
	saved, err := s.GetAttachment(ctx, alice, "a1", "s1", "saved")
	require.NoError(t, err)
	require.NotNil(t, saved)
	assert.Equal(t, AttachmentSaved, saved.Status)

	stageOne(t, s, alice, "a1", "s1", "c", "blob-c", 1, past.Add(2*time.Hour))
	queued, err = s.ReleaseStagedAttachments(ctx, alice, "a1", "s1", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"blob-c"}, queued)
	saved, err = s.GetAttachment(ctx, alice, "a1", "s1", "saved")
	require.NoError(t, err)
	assert.NotNil(t, saved, "releasing staged files never touches saved ones")
	_, err = s.ReleaseStagedAttachments(ctx, bob, "a1", "s1", nil)
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestAttachmentStorageUsageAndArtifactDeletion(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedOwnerAccounts(t, s)
	attachmentTestArtifact(t, s, alice, "a1")
	require.NoError(t, s.RecordBlobSize(ctx, "body-a1", 100))
	require.NoError(t, s.RecordBlobSize(ctx, "att-blob", 10))
	require.NoError(t, s.RecordBlobSize(ctx, "new-blob", 25))
	stageOne(t, s, alice, "a1", "s1", "att", "att-blob", 10, time.Now().Add(time.Hour))

	usage, err := s.StorageUsage(ctx, alice)
	require.NoError(t, err)
	assert.Equal(t, int64(110), usage, "staged attachments are charged through blob_references")
	current, additional, err := s.ProjectStorageUsage(ctx, alice, map[string]int64{"att-blob": 10, "new-blob": 25})
	require.NoError(t, err)
	assert.Equal(t, int64(110), current)
	assert.Equal(t, int64(25), additional)
	require.NoError(t, s.SaveTranscript(ctx, alice, Transcript{
		ArtifactID: "a1", SessionID: "s1", SessionFile: "s\n", AttachmentIDs: []string{"att"},
	}))
	queued, err := s.TombstoneAttachment(ctx, alice, "a1", "s1", "att")
	require.NoError(t, err)
	assert.Equal(t, []string{"att-blob"}, queued)
	usage, err = s.StorageUsage(ctx, alice)
	require.NoError(t, err)
	assert.Equal(t, int64(100), usage, "tombstoning releases the blob reference in the same transaction")

	fx := newQueueFixture(t)
	seedOwnerAccounts(t, fx.store)
	attachmentTestArtifact(t, fx.store, alice, "a1")
	for _, blob := range []string{"body-a1", "att-staged", "att-saved"} {
		fx.putBody(t, blob, blob)
	}
	stageOne(t, fx.store, alice, "a1", "s1", "staged", "att-staged", 10, time.Now().Add(time.Hour))
	stageOne(t, fx.store, alice, "a1", "s1", "saved", "att-saved", 9, time.Now().Add(time.Hour))
	require.NoError(t, fx.store.SaveTranscript(ctx, alice, Transcript{
		ArtifactID: "a1", SessionID: "s1", SessionFile: "s\n", AttachmentIDs: []string{"saved"},
	}))
	queued, err = fx.store.DeleteArtifact(ctx, alice, "a1")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"body-a1", "att-staged", "att-saved"}, queued)
	_, err = fx.store.DrainBlobDeletions(ctx, fx.blobs, queued)
	require.NoError(t, err)
	for _, blob := range []string{"body-a1", "att-staged", "att-saved"} {
		assert.NoFileExists(t, fx.path(blob))
	}
	var attachments int
	require.NoError(t, fx.store.db.QueryRow(`SELECT COUNT(*) FROM agent_attachments`).Scan(&attachments))
	assert.Zero(t, attachments)
}
