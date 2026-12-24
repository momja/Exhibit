package store

import (
	"context"
	"encoding/json"
	"strings"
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

func attachmentEntryLine(t *testing.T, anchor, turnID string, inherited bool, refs ...AttachmentSummary) string {
	t.Helper()
	type ref struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		MIMEType string `json:"mime_type"`
		Size     int64  `json:"size"`
	}
	attachments := make([]ref, 0, len(refs))
	for _, r := range refs {
		attachments = append(attachments, ref{ID: r.ID, Name: r.Name, MIMEType: r.MIMEType, Size: r.Size})
	}
	line, err := json.Marshal(struct {
		Type       string `json:"type"`
		CustomType string `json:"customType"`
		Data       struct {
			Anchor      string `json:"anchor"`
			TurnID      string `json:"turn_id"`
			Attachments []ref  `json:"attachments"`
			Inherited   bool   `json:"inherited"`
		} `json:"data"`
	}{
		Type: "custom", CustomType: "exhibit_attachments",
		Data: struct {
			Anchor      string `json:"anchor"`
			TurnID      string `json:"turn_id"`
			Attachments []ref  `json:"attachments"`
			Inherited   bool   `json:"inherited"`
		}{Anchor: anchor, TurnID: turnID, Attachments: attachments, Inherited: inherited},
	})
	require.NoError(t, err)
	return string(line)
}

func sessionFile(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

func summaryFor(id string) AttachmentSummary {
	return AttachmentSummary{ID: id, Name: id + ".txt", MIMEType: "text/plain", Size: 12}
}

func TestStageAttachmentsRecordsScopedBatchAndValidates(t *testing.T) {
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
	byID := map[string]Attachment{}
	for _, a := range got {
		byID[a.ID] = a
	}
	assert.Equal(t, AttachmentStaged, byID["one"].Status)
	assert.Equal(t, "notes.txt", byID["one"].Name)
	assert.Equal(t, "text/plain", byID["one"].MIMEType)
	assert.Equal(t, int64(5), byID["one"].Size)
	assert.Equal(t, "blob-one", byID["one"].BlobID, "internal bytes handle is retained for the server's blob path")
	require.NotNil(t, byID["one"].ExpiresAt)
	assert.True(t, expires.Equal(*byID["one"].ExpiresAt))

	one, err := s.GetAttachment(ctx, alice, "a1", "s1", "one")
	require.NoError(t, err)
	require.NotNil(t, one)
	assert.Equal(t, "blob-one", one.BlobID)

	// Another owner, artifact or session reads as absent.
	missing, err := s.GetAttachment(ctx, bob, "a1", "s1", "one")
	require.NoError(t, err)
	assert.Nil(t, missing)
	missing, err = s.GetAttachment(ctx, alice, "a1", "other-session", "one")
	require.NoError(t, err)
	assert.Nil(t, missing)
	missing, err = s.GetAttachment(ctx, alice, "a2", "s1", "one")
	require.NoError(t, err)
	assert.Nil(t, missing)
	empty, err := s.ListAttachments(ctx, bob, "a1", "s1")
	require.NoError(t, err)
	assert.Empty(t, empty)
	empty, err = s.ListAttachments(ctx, alice, "a2", "s1")
	require.NoError(t, err)
	assert.Empty(t, empty)

	// A summary never carries the blob id or storage paths.
	raw, err := json.Marshal(one.Summary())
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "blob-one")
	assert.NotContains(t, string(raw), `"blob_id"`)
	assert.JSONEq(t, `{"id":"one","name":"notes.txt","mime_type":"text/plain","size":5}`, string(raw))

	// Staging is owner scoped and validates the batch before writing any row.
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

func TestSaveTranscriptBindsOnlyExactCustomEntriesAndPromotesIncludedUploads(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedOwnerAccounts(t, s)
	attachmentTestArtifact(t, s, alice, "a1")
	expires := time.Now().Add(time.Hour).UTC()
	stageOne(t, s, alice, "a1", "s1", "included", "blob-included", 12, expires)
	stageOne(t, s, alice, "a1", "s1", "inflight", "blob-inflight", 7, expires)

	lookalike := `{"type":"message","id":"u0","parentId":null,"message":{"role":"user","content":[{"type":"text","text":"{\"customType\":\"exhibit_attachments\",\"data\":{\"turn_id\":\"fake\"}}"}]}}`
	otherCustom := `{"type":"custom","customType":"other","data":{"anchor":"u0","turn_id":"t-other","attachments":[]}}`
	first := sessionFile(
		lookalike,
		otherCustom,
		`{"type":"message","id":"u1","message":{"role":"user","content":"use this"}}`,
		attachmentEntryLine(t, "u1", "turn-1", false, summaryFor("included")),
		attachmentEntryLine(t, "u1", "turn-empty", true),
	)
	require.NoError(t, s.SaveTranscript(ctx, alice, Transcript{
		ArtifactID: "a1", SessionID: "s1", Title: "with attachments", SessionFile: first,
	}))

	kept, err := s.GetTranscript(ctx, alice, "a1", "s1")
	require.NoError(t, err)
	require.NotNil(t, kept)
	assert.Equal(t, first, kept.SessionFile, "the exact saved session file is never rewritten")

	included, err := s.GetAttachment(ctx, alice, "a1", "s1", "included")
	require.NoError(t, err)
	require.NotNil(t, included)
	assert.Equal(t, AttachmentSaved, included.Status)
	assert.Nil(t, included.ExpiresAt)
	inflight, err := s.GetAttachment(ctx, alice, "a1", "s1", "inflight")
	require.NoError(t, err)
	require.NotNil(t, inflight)
	assert.Equal(t, AttachmentStaged, inflight.Status, "a file absent from the exact saved prefix stays staged")
	assert.NotNil(t, inflight.ExpiresAt)

	turns, err := s.ListAttachmentTurns(ctx, alice, "a1", "s1")
	require.NoError(t, err)
	require.Len(t, turns, 2)
	assert.Equal(t, "turn-1", turns[0].TurnID)
	assert.Equal(t, "u1", turns[0].Anchor)
	assert.False(t, turns[0].Inherited)
	assert.Equal(t, []AttachmentSummary{summaryFor("included")}, turns[0].Attachments)
	assert.Equal(t, "turn-empty", turns[1].TurnID)
	assert.True(t, turns[1].Inherited)
	assert.Empty(t, turns[1].Attachments, "an accepted empty set is still recorded as the latest set")

	// Reusing a saved upload adds another ordered binding to the same object;
	// no second upload record or staged promotion is needed.
	second := sessionFile(
		attachmentEntryLine(t, "u1", "turn-1", false, summaryFor("included")),
		attachmentEntryLine(t, "u1", "turn-empty", true),
		attachmentEntryLine(t, "u2", "turn-2", true, summaryFor("included")),
	)
	require.NoError(t, s.SaveTranscript(ctx, alice, Transcript{
		ArtifactID: "a1", SessionID: "s1", Title: "with attachments", SessionFile: second,
	}))
	turns, err = s.ListAttachmentTurns(ctx, alice, "a1", "s1")
	require.NoError(t, err)
	require.Len(t, turns, 3)
	assert.Equal(t, "turn-2", turns[2].TurnID)
	assert.True(t, turns[2].Inherited)
	assert.Equal(t, []AttachmentSummary{summaryFor("included")}, turns[2].Attachments)
	records, err := s.ListAttachments(ctx, alice, "a1", "s1")
	require.NoError(t, err)
	assert.Len(t, records, 2, "reuse binds the same upload record")
	var bindingCount int
	require.NoError(t, s.db.QueryRow(`SELECT COUNT(*) FROM agent_attachment_bindings`).Scan(&bindingCount))
	assert.Equal(t, 2, bindingCount)
}

func TestSaveTranscriptAttachmentFailureKeepsLastGoodSnapshot(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedOwnerAccounts(t, s)
	attachmentTestArtifact(t, s, alice, "a1")
	attachmentTestArtifact(t, s, bob, "b1")
	expires := time.Now().Add(time.Hour).UTC()
	stageOne(t, s, alice, "a1", "s1", "att", "blob-att", 12, expires)

	good := sessionFile(attachmentEntryLine(t, "u1", "turn-1", false, summaryFor("att")))
	require.NoError(t, s.SaveTranscript(ctx, alice, Transcript{
		ArtifactID: "a1", SessionID: "s1", Title: "good", SessionFile: good,
	}))

	wrongMetadata := sessionFile(`{"type":"custom","customType":"exhibit_attachments","data":{"anchor":"u2","turn_id":"turn-2","attachments":[{"id":"att","name":"spoof.txt","mime_type":"text/plain","size":12}],"inherited":false}}`)
	err := s.SaveTranscript(ctx, alice, Transcript{
		ArtifactID: "a1", SessionID: "s1", Title: "bad", SessionFile: wrongMetadata,
	})
	assert.ErrorIs(t, err, ErrInvalidAttachment)

	malformed := sessionFile(`{"type":"custom","customType":"exhibit_attachments","data":{"anchor":"","turn_id":"turn-2","attachments":[]}}`)
	err = s.SaveTranscript(ctx, alice, Transcript{
		ArtifactID: "a1", SessionID: "s1", Title: "malformed", SessionFile: malformed,
	})
	assert.ErrorIs(t, err, ErrInvalidAttachment)

	foreign := sessionFile(attachmentEntryLine(t, "u2", "turn-2", false, summaryFor("att")))
	err = s.SaveTranscript(ctx, bob, Transcript{
		ArtifactID: "a1", SessionID: "s1", Title: "foreign", SessionFile: foreign,
	})
	assert.ErrorIs(t, err, ErrNotFound)

	kept, err := s.GetTranscript(ctx, alice, "a1", "s1")
	require.NoError(t, err)
	require.NotNil(t, kept)
	assert.Equal(t, "good", kept.Title)
	assert.Equal(t, good, kept.SessionFile, "a failed save preserves the last good snapshot")
	turns, err := s.ListAttachmentTurns(ctx, alice, "a1", "s1")
	require.NoError(t, err)
	require.Len(t, turns, 1)
	assert.Equal(t, "turn-1", turns[0].TurnID)
	att, err := s.GetAttachment(ctx, alice, "a1", "s1", "att")
	require.NoError(t, err)
	require.NotNil(t, att)
	assert.Equal(t, AttachmentSaved, att.Status)
}

func TestTombstoneMarksBindingsUnavailableAndReleasesBlob(t *testing.T) {
	fx := newQueueFixture(t)
	ctx := context.Background()
	seedOwnerAccounts(t, fx.store)
	attachmentTestArtifact(t, fx.store, alice, "a1")
	fx.putBody(t, "body-a1", "<html></html>")
	fx.putBody(t, "att-blob", "private bytes")

	expires := time.Now().Add(time.Hour).UTC()
	require.NoError(t, fx.store.StageAttachments(ctx, alice, "a1", "s1", []NewAttachment{{
		ID: "att", Name: "private.txt", MIMEType: "text/plain", Size: 13, BlobID: "att-blob",
	}}, expires))
	file := sessionFile(attachmentEntryLine(t, "u1", "turn-1", false,
		AttachmentSummary{ID: "att", Name: "private.txt", MIMEType: "text/plain", Size: 13}))
	require.NoError(t, fx.store.SaveTranscript(ctx, alice, Transcript{ArtifactID: "a1", SessionID: "s1", SessionFile: file}))

	queued, err := fx.store.TombstoneAttachment(ctx, alice, "a1", "s1", "att")
	require.NoError(t, err)
	assert.Equal(t, []string{"att-blob"}, queued)
	require.FileExists(t, fx.path("att-blob"), "removal is queued before the caller drains it")

	att, err := fx.store.GetAttachment(ctx, alice, "a1", "s1", "att")
	require.NoError(t, err)
	require.NotNil(t, att)
	assert.Equal(t, AttachmentUnavailable, att.Status)
	assert.Empty(t, att.BlobID)
	assert.Equal(t, int64(13), att.Size, "display metadata survives removal for the marker")
	assert.Nil(t, att.ExpiresAt)

	turns, err := fx.store.ListAttachmentTurns(ctx, alice, "a1", "s1")
	require.NoError(t, err)
	require.Len(t, turns, 1)
	require.Len(t, turns[0].Attachments, 1)
	assert.True(t, turns[0].Attachments[0].Unavailable)
	assert.Equal(t, "private.txt", turns[0].Attachments[0].Name)
	assert.Equal(t, "text/plain", turns[0].Attachments[0].MIMEType)
	assert.Equal(t, int64(13), turns[0].Attachments[0].Size)

	// Removal is idempotent and a bound unavailable marker cannot be hard deleted.
	queuedAgain, err := fx.store.TombstoneAttachment(ctx, alice, "a1", "s1", "att")
	require.NoError(t, err)
	assert.Empty(t, queuedAgain)
	_, err = fx.store.DeleteAttachment(ctx, alice, "a1", "s1", "att")
	assert.ErrorIs(t, err, ErrAttachmentInUse)

	n, err := fx.store.DrainBlobDeletions(ctx, fx.blobs, queued)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.NoFileExists(t, fx.path("att-blob"))
}

func TestTombstoneStaysUnavailableWhenTheSameTranscriptIsSavedAgain(t *testing.T) {
	fx := newQueueFixture(t)
	ctx := context.Background()
	seedOwnerAccounts(t, fx.store)
	attachmentTestArtifact(t, fx.store, alice, "a1")
	fx.putBody(t, "body-a1", "<html></html>")
	fx.putBody(t, "att-blob", "private bytes")

	expires := time.Now().Add(time.Hour).UTC()
	require.NoError(t, fx.store.StageAttachments(ctx, alice, "a1", "s1", []NewAttachment{{
		ID: "att", Name: "private.txt", MIMEType: "text/plain", Size: 13, BlobID: "att-blob",
	}}, expires))
	file := sessionFile(attachmentEntryLine(t, "u1", "turn-1", false,
		AttachmentSummary{ID: "att", Name: "private.txt", MIMEType: "text/plain", Size: 13}))
	require.NoError(t, fx.store.SaveTranscript(ctx, alice, Transcript{ArtifactID: "a1", SessionID: "s1", SessionFile: file}))

	queued, err := fx.store.TombstoneAttachment(ctx, alice, "a1", "s1", "att")
	require.NoError(t, err)
	assert.Equal(t, []string{"att-blob"}, queued)
	_, err = fx.store.DrainBlobDeletions(ctx, fx.blobs, queued)
	require.NoError(t, err)
	assert.NoFileExists(t, fx.path("att-blob"))
	// Saving the same transcript again is normal after a turn settles: its
	// old turn entry still names the tombstoned id. It must stay an
	// unavailable marker with no blob id, reference or resurrection.
	require.NoError(t, fx.store.SaveTranscript(ctx, alice, Transcript{
		ArtifactID: "a1", SessionID: "s1", Title: "again", SessionFile: file,
	}))
	att, err := fx.store.GetAttachment(ctx, alice, "a1", "s1", "att")
	require.NoError(t, err)
	require.NotNil(t, att)
	assert.Equal(t, AttachmentUnavailable, att.Status)
	assert.Empty(t, att.BlobID)
	assert.Equal(t, "private.txt", att.Name)
	assert.Equal(t, int64(13), att.Size)
	turns, err := fx.store.ListAttachmentTurns(ctx, alice, "a1", "s1")
	require.NoError(t, err)
	require.Len(t, turns, 1)
	require.Len(t, turns[0].Attachments, 1)
	assert.True(t, turns[0].Attachments[0].Unavailable)
	var references int
	require.NoError(t, fx.store.db.QueryRow(`SELECT COUNT(*) FROM blob_references WHERE blob_id = 'att-blob'`).Scan(&references))
	assert.Zero(t, references)
	remaining, err := fx.store.DrainAllBlobDeletions(ctx, fx.blobs)
	require.NoError(t, err)
	assert.Zero(t, remaining, "re-saving a tombstoned attachment queues no deletion or recreation")
	assert.NoFileExists(t, fx.path("att-blob"))
}

func TestStagedReleaseExpiryAndDeleteReleaseOnlyUnacceptedFiles(t *testing.T) {
	fx := newQueueFixture(t)
	ctx := context.Background()
	seedOwnerAccounts(t, fx.store)
	attachmentTestArtifact(t, fx.store, alice, "a1")
	attachmentTestArtifact(t, fx.store, bob, "b1")
	for _, blob := range []string{"blob-a", "blob-b", "blob-c", "blob-saved", "blob-bob"} {
		fx.putBody(t, blob, blob)
	}

	past := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	expired := past
	later := past.Add(2 * time.Hour)
	require.NoError(t, fx.store.StageAttachments(ctx, alice, "a1", "s1", []NewAttachment{
		{ID: "a", Name: "a.txt", MIMEType: "text/plain", Size: 6, BlobID: "blob-a"},
		{ID: "b", Name: "b.txt", MIMEType: "text/plain", Size: 6, BlobID: "blob-b"},
	}, expired))
	require.NoError(t, fx.store.StageAttachments(ctx, alice, "a1", "s1", []NewAttachment{
		{ID: "saved", Name: "saved.txt", MIMEType: "text/plain", Size: 9, BlobID: "blob-saved"},
	}, later))
	file := sessionFile(attachmentEntryLine(t, "u1", "turn-1", false,
		AttachmentSummary{ID: "saved", Name: "saved.txt", MIMEType: "text/plain", Size: 9}))
	require.NoError(t, fx.store.SaveTranscript(ctx, alice, Transcript{ArtifactID: "a1", SessionID: "s1", SessionFile: file}))
	require.NoError(t, fx.store.StageAttachments(ctx, bob, "b1", "s1", []NewAttachment{
		{ID: "bob-att", Name: "bob.txt", MIMEType: "text/plain", Size: 7, BlobID: "blob-bob"},
	}, expired))

	// A staged upload is still being accepted: owner removal is blocked.
	_, err := fx.store.TombstoneAttachment(ctx, alice, "a1", "s1", "a")
	assert.ErrorIs(t, err, ErrAttachmentInUse)

	// Expiry before the deadline does nothing.
	queued, err := fx.store.ExpireStagedAttachments(ctx, alice, past.Add(-time.Minute), nil)
	require.NoError(t, err)
	assert.Empty(t, queued)

	// One expired upload is protected as a live/pending reference; only the
	// other is released. Another owner's expired upload is untouched by an
	// owner-scoped sweep.
	queued, err = fx.store.ExpireStagedAttachments(ctx, alice, past.Add(time.Hour), []string{"a"})
	require.NoError(t, err)
	assert.Equal(t, []string{"blob-b"}, queued)
	protected, err := fx.store.GetAttachment(ctx, alice, "a1", "s1", "a")
	require.NoError(t, err)
	assert.NotNil(t, protected, "protected live/pending staging survives")
	gone, err := fx.store.GetAttachment(ctx, alice, "a1", "s1", "b")
	require.NoError(t, err)
	assert.Nil(t, gone)
	stillBob, err := fx.store.GetAttachment(ctx, bob, "b1", "s1", "bob-att")
	require.NoError(t, err)
	assert.NotNil(t, stillBob, "another owner's staging is outside the scoped sweep")

	// The all-owner janitor protects named ids and takes the rest.
	queued, err = fx.store.ExpireAllStagedAttachments(ctx, past.Add(time.Hour), []string{"a"})
	require.NoError(t, err)
	assert.Equal(t, []string{"blob-bob"}, queued)
	stillAlice, err := fx.store.GetAttachment(ctx, alice, "a1", "s1", "a")
	require.NoError(t, err)
	assert.NotNil(t, stillAlice)

	// Release by id removes only staged records; naming the saved upload too
	// must not touch it. An empty id list releases all remaining staged files.
	queued, err = fx.store.ReleaseStagedAttachments(ctx, alice, "a1", "s1", []string{"a", "saved"})
	require.NoError(t, err)
	assert.Equal(t, []string{"blob-a"}, queued)
	saved, err := fx.store.GetAttachment(ctx, alice, "a1", "s1", "saved")
	require.NoError(t, err)
	require.NotNil(t, saved)
	assert.Equal(t, AttachmentSaved, saved.Status)

	// A single staged delete and an empty release both work.
	require.NoError(t, fx.store.StageAttachments(ctx, alice, "a1", "s1", []NewAttachment{
		{ID: "c", Name: "c.txt", MIMEType: "text/plain", Size: 6, BlobID: "blob-c"},
	}, later))
	queued, err = fx.store.DeleteAttachment(ctx, alice, "a1", "s1", "c")
	require.NoError(t, err)
	assert.Equal(t, []string{"blob-c"}, queued)
	_, err = fx.store.DeleteAttachment(ctx, alice, "a1", "s1", "saved")
	assert.ErrorIs(t, err, ErrAttachmentInUse)
	_, err = fx.store.DeleteAttachment(ctx, alice, "a1", "s1", "missing")
	assert.ErrorIs(t, err, ErrNotFound)

	require.NoError(t, fx.store.StageAttachments(ctx, alice, "a1", "s1", []NewAttachment{
		{ID: "d", Name: "d.txt", MIMEType: "text/plain", Size: 1, BlobID: "blob-d"},
	}, later))
	queued, err = fx.store.ReleaseStagedAttachments(ctx, alice, "a1", "s1", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"blob-d"}, queued)

	// Drain all queued bytes.
	_, err = fx.store.DrainAllBlobDeletions(ctx, fx.blobs)
	require.NoError(t, err)
	for _, blob := range []string{"blob-a", "blob-b", "blob-c", "blob-d", "blob-bob"} {
		assert.NoFileExists(t, fx.path(blob))
	}
	require.FileExists(t, fx.path("blob-saved"), "accepted bytes survive staging cleanup")
}

func TestAttachmentQuotaAccountingCountsStagedAndSavedUntilReleased(t *testing.T) {
	fx := newQueueFixture(t)
	ctx := context.Background()
	seedOwnerAccounts(t, fx.store)
	attachmentTestArtifact(t, fx.store, alice, "a1")
	fx.putBody(t, "body-a1", "<html></html>")
	fx.putBody(t, "att-blob", "1234567890")
	require.NoError(t, fx.store.RecordBlobSize(ctx, "body-a1", 100))
	require.NoError(t, fx.store.RecordBlobSize(ctx, "att-blob", 10))
	require.NoError(t, fx.store.RecordBlobSize(ctx, "new-blob", 25))

	require.NoError(t, fx.store.StageAttachments(ctx, alice, "a1", "s1", []NewAttachment{{
		ID: "att", Name: "data.txt", MIMEType: "text/plain", Size: 10, BlobID: "att-blob",
	}}, time.Now().Add(time.Hour)))

	usage, err := fx.store.StorageUsage(ctx, alice)
	require.NoError(t, err)
	assert.Equal(t, int64(110), usage, "a staged attachment is charged like any other reference")
	current, additional, err := fx.store.ProjectStorageUsage(ctx, alice, map[string]int64{
		"att-blob": 10, "new-blob": 25,
	})
	require.NoError(t, err)
	assert.Equal(t, int64(110), current)
	assert.Equal(t, int64(25), additional, "already staged bytes are not charged twice")

	file := sessionFile(attachmentEntryLine(t, "u1", "turn-1", false,
		AttachmentSummary{ID: "att", Name: "data.txt", MIMEType: "text/plain", Size: 10}))
	require.NoError(t, fx.store.SaveTranscript(ctx, alice, Transcript{ArtifactID: "a1", SessionID: "s1", SessionFile: file}))
	usage, err = fx.store.StorageUsage(ctx, alice)
	require.NoError(t, err)
	assert.Equal(t, int64(110), usage, "promotion changes lifecycle, not the owner's charge")

	queued, err := fx.store.TombstoneAttachment(ctx, alice, "a1", "s1", "att")
	require.NoError(t, err)
	assert.Equal(t, []string{"att-blob"}, queued)
	usage, err = fx.store.StorageUsage(ctx, alice)
	require.NoError(t, err)
	assert.Equal(t, int64(100), usage, "tombstoning drops the blob reference in the same transaction")

	_, err = fx.store.DrainBlobDeletions(ctx, fx.blobs, queued)
	require.NoError(t, err)
	assert.NoFileExists(t, fx.path("att-blob"))
	var sizes int
	require.NoError(t, fx.store.db.QueryRow(`SELECT COUNT(*) FROM blob_sizes WHERE blob_id = 'att-blob'`).Scan(&sizes))
	assert.Zero(t, sizes, "draining forgets the recorded length once nothing references the blob")
}

func TestDeletingArtifactQueuesItsStagedAndSavedAttachmentBlobs(t *testing.T) {
	fx := newQueueFixture(t)
	ctx := context.Background()
	seedOwnerAccounts(t, fx.store)
	attachmentTestArtifact(t, fx.store, alice, "a1")
	for _, blob := range []string{"body-a1", "att-staged", "att-saved"} {
		fx.putBody(t, blob, blob)
	}
	expires := time.Now().Add(time.Hour)
	require.NoError(t, fx.store.StageAttachments(ctx, alice, "a1", "s1", []NewAttachment{
		{ID: "staged", Name: "staged.txt", MIMEType: "text/plain", Size: 10, BlobID: "att-staged"},
		{ID: "saved", Name: "saved.txt", MIMEType: "text/plain", Size: 9, BlobID: "att-saved"},
	}, expires))
	file := sessionFile(attachmentEntryLine(t, "u1", "turn-1", false,
		AttachmentSummary{ID: "saved", Name: "saved.txt", MIMEType: "text/plain", Size: 9}))
	require.NoError(t, fx.store.SaveTranscript(ctx, alice, Transcript{ArtifactID: "a1", SessionID: "s1", SessionFile: file}))

	queued, err := fx.store.DeleteArtifact(ctx, alice, "a1")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"body-a1", "att-staged", "att-saved"}, queued)
	_, err = fx.store.DrainBlobDeletions(ctx, fx.blobs, queued)
	require.NoError(t, err)
	for _, blob := range []string{"body-a1", "att-staged", "att-saved"} {
		assert.NoFileExists(t, fx.path(blob))
	}
	var attachments, turns, bindings int
	require.NoError(t, fx.store.db.QueryRow(`SELECT COUNT(*) FROM agent_attachments`).Scan(&attachments))
	require.NoError(t, fx.store.db.QueryRow(`SELECT COUNT(*) FROM agent_attachment_turns`).Scan(&turns))
	require.NoError(t, fx.store.db.QueryRow(`SELECT COUNT(*) FROM agent_attachment_bindings`).Scan(&bindings))
	assert.Zero(t, attachments)
	assert.Zero(t, turns)
	assert.Zero(t, bindings)
}

func TestAttachmentMethodsAreOwnerAndScopeScoped(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedOwnerAccounts(t, s)
	attachmentTestArtifact(t, s, alice, "a1")
	attachmentTestArtifact(t, s, bob, "b1")
	expires := time.Now().Add(time.Hour).UTC()
	stageOne(t, s, alice, "a1", "s1", "att", "blob-att", 12, expires)
	file := sessionFile(attachmentEntryLine(t, "u1", "turn-1", false, summaryFor("att")))
	require.NoError(t, s.SaveTranscript(ctx, alice, Transcript{ArtifactID: "a1", SessionID: "s1", SessionFile: file}))

	// Bob can neither read nor mutate Alice's attachment, and same-owner wrong
	// sessions/artifacts are equally absent.
	for _, run := range []func() (*Attachment, error){
		func() (*Attachment, error) { return s.GetAttachment(ctx, bob, "a1", "s1", "att") },
		func() (*Attachment, error) { return s.GetAttachment(ctx, alice, "a1", "s2", "att") },
		func() (*Attachment, error) { return s.GetAttachment(ctx, alice, "b1", "s1", "att") },
	} {
		got, err := run()
		require.NoError(t, err)
		assert.Nil(t, got)
	}
	list, err := s.ListAttachments(ctx, bob, "a1", "s1")
	require.NoError(t, err)
	assert.Empty(t, list)
	turns, err := s.ListAttachmentTurns(ctx, bob, "a1", "s1")
	require.NoError(t, err)
	assert.Empty(t, turns)
	_, err = s.TombstoneAttachment(ctx, bob, "a1", "s1", "att")
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = s.DeleteAttachment(ctx, bob, "a1", "s1", "att")
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = s.ReleaseStagedAttachments(ctx, bob, "a1", "s1", nil)
	assert.ErrorIs(t, err, ErrNotFound)
	assert.ErrorIs(t, s.StageAttachments(ctx, bob, "a1", "s2", []NewAttachment{
		{ID: "planted", Name: "x.txt", MIMEType: "text/plain", Size: 1, BlobID: "x"},
	}, expires), ErrNotFound)

	// A foreign SaveTranscript cannot bind or reveal the attachment.
	err = s.SaveTranscript(ctx, bob, Transcript{
		ArtifactID: "a1", SessionID: "s1",
		SessionFile: sessionFile(attachmentEntryLine(t, "u1", "turn-1", false, summaryFor("att"))),
	})
	assert.ErrorIs(t, err, ErrNotFound)

	// Cross-session/cross-artifact references in a legitimate owner's
	// transcript are refused and roll the save back.
	wrongSession := sessionFile(attachmentEntryLine(t, "u1", "turn-x", false, summaryFor("att")))
	require.NoError(t, s.SaveTranscript(ctx, alice, Transcript{ArtifactID: "a1", SessionID: "s1", SessionFile: file}))
	err = s.SaveTranscript(ctx, alice, Transcript{ArtifactID: "a1", SessionID: "s2", SessionFile: wrongSession})
	assert.ErrorIs(t, err, ErrInvalidAttachment)

	// Extra attacker-controlled fields never change the stored blob handle or
	// appear in the wire summary.
	injected := sessionFile(`{"type":"custom","customType":"exhibit_attachments","data":{"anchor":"u1","turn_id":"turn-1","inherited":false,"attachments":[{"id":"att","name":"att.txt","mime_type":"text/plain","size":12,"blob_id":"evil","path":"../../etc/passwd"}]}}`)
	require.NoError(t, s.SaveTranscript(ctx, alice, Transcript{ArtifactID: "a1", SessionID: "s1", SessionFile: injected}))
	got, err := s.GetAttachment(ctx, alice, "a1", "s1", "att")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "blob-att", got.BlobID)
	raw, err := json.Marshal(got.Summary())
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "blob-att")
	assert.NotContains(t, string(raw), "etc/passwd")
}
