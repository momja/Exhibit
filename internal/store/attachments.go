package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
)

// Private conversation attachments (Exh-b81t).
//
// An attachment is an uploaded file kept beside a Modify conversation, never an
// artifact asset. This table owns its scope, display metadata, blob reference
// and lifecycle. Pi's saved session file, outside this package, records which
// messages carried which IDs; SaveTranscript receives those trusted IDs from
// its caller and promotes their staged rows in the same transaction.

// AttachmentStatus is an upload's private lifecycle state.
type AttachmentStatus string

const (
	// AttachmentStaged is uploaded but not yet accepted in saved History. Its
	// blob is charged and referenced, and its staging lease can expire.
	AttachmentStaged AttachmentStatus = "staged"
	// AttachmentSaved is accepted in saved History.
	AttachmentSaved AttachmentStatus = "saved"
	// AttachmentUnavailable is a tombstone retained so History can show that a
	// file existed after its owner removed it. It names no blob.
	AttachmentUnavailable AttachmentStatus = "unavailable"
)

// Attachment errors, in addition to the package's ErrNotFound for missing or
// foreign resources.
var (
	ErrInvalidAttachment = errors.New("invalid attachment")
	ErrAttachmentExists  = errors.New("attachment already exists")
	ErrAttachmentInUse   = errors.New("attachment is in use")
)

// Attachment is a private upload record as the store keeps it. BlobID is for
// the server's authorized bytes path only and is never serialized into a wire
// summary.
type Attachment struct {
	ID         string           `json:"id"`
	ArtifactID string           `json:"artifact_id"`
	SessionID  string           `json:"session_id"`
	Name       string           `json:"name"`
	MIMEType   string           `json:"mime_type"`
	Size       int64            `json:"size"`
	BlobID     string           `json:"-"`
	Status     AttachmentStatus `json:"status"`
	ExpiresAt  *time.Time       `json:"expires_at,omitempty"`
	CreatedAt  time.Time        `json:"created_at"`
	UpdatedAt  time.Time        `json:"updated_at"`
}

// Summary returns the safe shape History and the browser may carry: opaque ID
// and display metadata, with an unavailable marker after removal.
func (a Attachment) Summary() AttachmentSummary {
	return AttachmentSummary{
		ID:          a.ID,
		Name:        a.Name,
		MIMEType:    a.MIMEType,
		Size:        a.Size,
		Unavailable: a.Status == AttachmentUnavailable,
	}
}

// AttachmentSummary is the wire summary shared with History and the browser.
type AttachmentSummary struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	MIMEType    string `json:"mime_type"`
	Size        int64  `json:"size"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

// NewAttachment is one file in a staging batch. The caller has already
// validated the representation and written the blob through the blob-writing
// funnel; Store owns only the metadata and reference.
type NewAttachment struct {
	ID       string
	Name     string
	MIMEType string
	Size     int64
	BlobID   string
}

// attachmentTimeLayout is fixed-width UTC so stored expiry strings compare
// chronologically as text in SQLite.
const attachmentTimeLayout = "2006-01-02T15:04:05.000000000Z"

// NewAttachmentID mints an opaque upload ID.
func NewAttachmentID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func invalidAttachment(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidAttachment, fmt.Sprintf(format, args...))
}

func validateNewAttachment(a NewAttachment) error {
	if strings.TrimSpace(a.ID) == "" || len(a.ID) > 255 {
		return invalidAttachment("id is required")
	}
	if strings.TrimSpace(a.Name) == "" || a.Name == "." || a.Name == ".." || len(a.Name) > 255 {
		return invalidAttachment("name must be a safe display name")
	}
	for _, r := range a.Name {
		if r == '/' || r == '\\' || r == 0 || unicode.IsControl(r) {
			return invalidAttachment("name must not contain path separators or control characters")
		}
	}
	if strings.TrimSpace(a.MIMEType) == "" || len(a.MIMEType) > 255 {
		return invalidAttachment("mime type is required")
	}
	for _, r := range a.MIMEType {
		if r == 0 || unicode.IsControl(r) {
			return invalidAttachment("mime type contains control characters")
		}
	}
	if a.Size < 0 {
		return invalidAttachment("size must not be negative")
	}
	if strings.TrimSpace(a.BlobID) == "" {
		return invalidAttachment("blob id is required")
	}
	return nil
}

// StageAttachments records a batch of uploaded files as staged for one owned
// artifact and conversation. The caller holds the owner's storage lock (and
// blob locks for freshly written blobs) across bytes and this commit. Staging
// may precede the first transcript row, so the session only has to be named.
func (s *SQLiteStore) StageAttachments(ctx context.Context, ownerID int64, artifactID, sessionID string, uploads []NewAttachment, expiresAt time.Time) error {
	if strings.TrimSpace(sessionID) == "" {
		return invalidAttachment("session id is required")
	}
	if expiresAt.IsZero() {
		return invalidAttachment("staging expiry is required")
	}
	seen := make(map[string]bool, len(uploads))
	for _, upload := range uploads {
		if err := validateNewAttachment(upload); err != nil {
			return err
		}
		if seen[upload.ID] {
			return invalidAttachment("duplicate attachment id %q in batch", upload.ID)
		}
		seen[upload.ID] = true
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := ownsArtifactTx(ctx, tx, ownerID, artifactID); err != nil {
		return err
	}
	expires := expiresAt.UTC().Format(attachmentTimeLayout)
	for _, upload := range uploads {
		var exists int
		err := tx.QueryRowContext(ctx, "SELECT 1 FROM agent_attachments WHERE id = ?", upload.ID).Scan(&exists)
		if err == nil {
			return ErrAttachmentExists
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO agent_attachments
			 (id, artifact_id, session_id, name, mime_type, size_bytes, blob_id, status, expires_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, 'staged', ?)`,
			upload.ID, artifactID, sessionID, upload.Name, upload.MIMEType,
			upload.Size, upload.BlobID, expires); err != nil {
			return fmt.Errorf("stage attachment %s: %w", upload.ID, err)
		}
	}
	return tx.Commit()
}

// GetAttachment returns one upload in its owner's artifact and conversation, or
// (nil, nil) when it does not exist or is out of scope. An unavailable record
// is still returned so callers can render its marker without reading a blob.
func (s *SQLiteStore) GetAttachment(ctx context.Context, ownerID int64, artifactID, sessionID, attachmentID string) (*Attachment, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT att.id, att.artifact_id, att.session_id, att.name, att.mime_type,
		        att.size_bytes, att.blob_id, att.status, att.expires_at,
		        att.created_at, att.updated_at
		   FROM agent_attachments att
		   JOIN artifacts a ON a.id = att.artifact_id
		  WHERE att.id = ? AND att.artifact_id = ? AND att.session_id = ? AND a.owner_id = ?`,
		attachmentID, artifactID, sessionID, ownerID)
	att, err := scanAttachment(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &att, nil
}

// ListAttachments returns every upload record in one owner's artifact and
// conversation, including staged and unavailable records, oldest first.
func (s *SQLiteStore) ListAttachments(ctx context.Context, ownerID int64, artifactID, sessionID string) ([]Attachment, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT att.id, att.artifact_id, att.session_id, att.name, att.mime_type,
		        att.size_bytes, att.blob_id, att.status, att.expires_at,
		        att.created_at, att.updated_at
		   FROM agent_attachments att
		   JOIN artifacts a ON a.id = att.artifact_id
		  WHERE att.artifact_id = ? AND att.session_id = ? AND a.owner_id = ?
		  ORDER BY att.created_at, att.id`, artifactID, sessionID, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Attachment{}
	for rows.Next() {
		att, err := scanAttachment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, att)
	}
	return out, rows.Err()
}

func scanAttachment(row interface{ Scan(...any) error }) (Attachment, error) {
	var att Attachment
	var status string
	var expires sql.NullString
	var created, updated any
	if err := row.Scan(&att.ID, &att.ArtifactID, &att.SessionID, &att.Name,
		&att.MIMEType, &att.Size, &att.BlobID, &status, &expires,
		&created, &updated); err != nil {
		return Attachment{}, err
	}
	att.Status = AttachmentStatus(status)
	if expires.Valid && expires.String != "" {
		parsed, err := time.Parse(attachmentTimeLayout, expires.String)
		if err != nil {
			return Attachment{}, invalidAttachment("invalid attachment expiry %q", expires.String)
		}
		parsed = parsed.UTC()
		att.ExpiresAt = &parsed
	}
	att.CreatedAt = anyToTime(created)
	att.UpdatedAt = anyToTime(updated)
	return att, nil
}

// TombstoneAttachment removes a saved upload from use in this conversation.
// Its record stays as an unavailable marker, its blob reference is dropped and
// its bytes are queued for deletion. A staged upload is still being accepted
// and is refused with ErrAttachmentInUse. Calling it on an unavailable record
// is an idempotent success. The returned blob ids are for the caller to drain.
func (s *SQLiteStore) TombstoneAttachment(ctx context.Context, ownerID int64, artifactID, sessionID, attachmentID string) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var status, blobID string
	err = tx.QueryRowContext(ctx,
		`SELECT att.status, att.blob_id
		   FROM agent_attachments att
		   JOIN artifacts a ON a.id = att.artifact_id
		  WHERE att.id = ? AND att.artifact_id = ? AND att.session_id = ? AND a.owner_id = ?`,
		attachmentID, artifactID, sessionID, ownerID).Scan(&status, &blobID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	switch AttachmentStatus(status) {
	case AttachmentStaged:
		return nil, ErrAttachmentInUse
	case AttachmentUnavailable:
		return nil, nil
	case AttachmentSaved:
	default:
		return nil, fmt.Errorf("attachment %s has unknown status %q", attachmentID, status)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE agent_attachments
		    SET status = 'unavailable', blob_id = '', expires_at = NULL, updated_at = datetime('now')
		  WHERE id = ? AND artifact_id = ? AND session_id = ? AND status = 'saved'`,
		attachmentID, artifactID, sessionID); err != nil {
		return nil, err
	}
	queued, err := enqueueUnreferencedBlobs(ctx, tx, blobID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return queued, nil
}

// ReleaseStagedAttachments drops staged uploads that were not accepted by a
// saved turn (refusal, cancellation or a lost request). With ids empty it
// releases every staged upload in the scope; otherwise only named staged ids
// are touched, so saved or unavailable records survive an accidental overlap.
// It returns blob ids queued for deletion.
func (s *SQLiteStore) ReleaseStagedAttachments(ctx context.Context, ownerID int64, artifactID, sessionID string, ids []string) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := ownsArtifactTx(ctx, tx, ownerID, artifactID); err != nil {
		return nil, err
	}
	stmt := `SELECT id, blob_id FROM agent_attachments
	          WHERE artifact_id = ? AND session_id = ? AND status = 'staged'`
	args := []any{artifactID, sessionID}
	if unique := uniqueStrings(ids); len(unique) > 0 {
		stmt += ` AND id IN (` + placeholders(len(unique)) + `)`
		for _, id := range unique {
			args = append(args, id)
		}
	}
	stmt += ` ORDER BY id`
	rows, err := tx.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	type staged struct{ id, blobID string }
	var releases []staged
	for rows.Next() {
		var r staged
		if err := rows.Scan(&r.id, &r.blobID); err != nil {
			rows.Close()
			return nil, err
		}
		releases = append(releases, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	var blobs []string
	for _, r := range releases {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM agent_attachments WHERE id = ? AND artifact_id = ? AND session_id = ? AND status = 'staged'`,
			r.id, artifactID, sessionID); err != nil {
			return nil, err
		}
		blobs = append(blobs, r.blobID)
	}
	queued, err := enqueueUnreferencedBlobs(ctx, tx, blobs...)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return queued, nil
}

// ExpireStagedAttachments releases one owner's staged uploads whose lease is
// at or before now, except protected ids belonging to live turns or pending
// transcript saves. It returns blob ids queued for deletion.
func (s *SQLiteStore) ExpireStagedAttachments(ctx context.Context, ownerID int64, now time.Time, protectedIDs []string) ([]string, error) {
	return s.expireStagedAttachments(ctx, &ownerID, now, protectedIDs)
}

// ExpireAllStagedAttachments is the process-wide startup janitor for abandoned
// staged uploads. Protected ids are live turns or pending saves; a fresh
// process has none, so expired leftovers are released and queued.
func (s *SQLiteStore) ExpireAllStagedAttachments(ctx context.Context, now time.Time, protectedIDs []string) ([]string, error) {
	return s.expireStagedAttachments(ctx, nil, now, protectedIDs)
}

func (s *SQLiteStore) expireStagedAttachments(ctx context.Context, ownerID *int64, now time.Time, protectedIDs []string) ([]string, error) {
	if now.IsZero() {
		return nil, invalidAttachment("expiry time is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	nowText := now.UTC().Format(attachmentTimeLayout)
	stmt := `SELECT att.id, att.blob_id FROM agent_attachments att`
	var args []any
	if ownerID != nil {
		stmt += ` JOIN artifacts a ON a.id = att.artifact_id
		          WHERE a.owner_id = ? AND att.status = 'staged' AND att.expires_at IS NOT NULL AND att.expires_at <= ?`
		args = append(args, *ownerID, nowText)
	} else {
		stmt += ` WHERE att.status = 'staged' AND att.expires_at IS NOT NULL AND att.expires_at <= ?`
		args = append(args, nowText)
	}
	if protected := uniqueStrings(protectedIDs); len(protected) > 0 {
		stmt += ` AND att.id NOT IN (` + placeholders(len(protected)) + `)`
		for _, id := range protected {
			args = append(args, id)
		}
	}
	stmt += ` ORDER BY att.id`
	rows, err := tx.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	type expired struct{ id, blobID string }
	var expiredRows []expired
	for rows.Next() {
		var r expired
		if err := rows.Scan(&r.id, &r.blobID); err != nil {
			rows.Close()
			return nil, err
		}
		expiredRows = append(expiredRows, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	var blobs []string
	for _, r := range expiredRows {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM agent_attachments WHERE id = ? AND status = 'staged'`, r.id); err != nil {
			return nil, err
		}
		blobs = append(blobs, r.blobID)
	}
	queued, err := enqueueUnreferencedBlobs(ctx, tx, blobs...)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return queued, nil
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, value := range in {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

// attachmentBlobIDs reads an artifact's attachment blobs inside a delete
// transaction, before the artifact cascade removes the rows that name them.
func attachmentBlobIDs(ctx context.Context, tx *sql.Tx, artifactID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT blob_id FROM agent_attachments WHERE artifact_id = ? AND blob_id <> ''`, artifactID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// promoteTranscriptAttachments validates the trusted attachment IDs supplied
// with a transcript save and promotes their staged rows in the same
// transaction. Historical tombstones stay unavailable, and an ID outside this
// owner's artifact and conversation fails closed before the save commits.
func promoteTranscriptAttachments(ctx context.Context, tx *sql.Tx, ownerID int64, artifactID, sessionID string, ids []string) error {
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if strings.TrimSpace(id) == "" || len(id) > 255 {
			return invalidAttachment("attachment id is required")
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		var status string
		err := tx.QueryRowContext(ctx,
			`SELECT att.status
			   FROM agent_attachments att
			   JOIN artifacts a ON a.id = att.artifact_id
			  WHERE att.id = ? AND att.artifact_id = ? AND att.session_id = ? AND a.owner_id = ?`,
			id, artifactID, sessionID, ownerID).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return invalidAttachment("attachment %q is not owned by this artifact and conversation", id)
		}
		if err != nil {
			return err
		}
		switch AttachmentStatus(status) {
		case AttachmentStaged:
			if _, err := tx.ExecContext(ctx,
				`UPDATE agent_attachments
				    SET status = 'saved', expires_at = NULL, updated_at = datetime('now')
				  WHERE id = ? AND artifact_id = ? AND session_id = ? AND status = 'staged'`,
				id, artifactID, sessionID); err != nil {
				return err
			}
		case AttachmentSaved, AttachmentUnavailable:
		default:
			return invalidAttachment("attachment %q has unknown status", id)
		}
	}
	return nil
}
