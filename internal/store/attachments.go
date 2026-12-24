package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Private conversation attachments (Exh-b81t).
//
// Modify conversations may reference images and documents without importing
// them into the artifact. The bytes live behind blob.Store; these rows hold
// the owner scope (through the artifact), safe display metadata, lifecycle and
// ordered turn bindings. They are deliberately outside the artifact's assets,
// versions, render manifest, exports and forks.
//
// A staged row exists between accepting an upload for a request and saving the
// exact settled Pi session file that accepted it. SaveTranscript parses only
// the exhibit_attachments custom entries in the file it is handed, validates
// their opaque IDs against this table in the same transaction, binds them to
// their turns and promotes staged records. Expiry, release and tombstoning
// all remove the blob reference in the same transaction that queues its bytes
// for deletion.

// AttachmentStatus is an upload's private lifecycle state.
type AttachmentStatus string

const (
	// AttachmentStaged is an uploaded file not yet accepted in saved History.
	// Its blob is charged and referenced, and its staging lease can expire.
	AttachmentStaged AttachmentStatus = "staged"
	// AttachmentSaved is an accepted attachment bound by one or more turns.
	AttachmentSaved AttachmentStatus = "saved"
	// AttachmentUnavailable is a tombstone retained so History can show that a
	// file existed after its owner removed it. It names no blob.
	AttachmentUnavailable AttachmentStatus = "unavailable"
)

// Attachment errors, in addition to the package's ErrNotFound for missing or
// foreign resources.
var (
	// ErrInvalidAttachment means a caller supplied an upload, a custom entry
	// or a batch that cannot describe a private attachment.
	ErrInvalidAttachment = errors.New("invalid attachment")
	// ErrAttachmentExists means an upload ID is already in use.
	ErrAttachmentExists = errors.New("attachment already exists")
	// ErrAttachmentInUse means a staged attachment cannot be removed yet, or a
	// saved/unbound-in-History attachment would lose data by a hard delete.
	ErrAttachmentInUse = errors.New("attachment is in use")
)

// Attachment is a private upload record as the store keeps it. BlobID is for
// the server's authorized bytes path only and is never serialized into a wire
// summary or a Pi custom entry.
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

// Summary returns the only attachment shape History, live UI and custom entries
// may carry: opaque ID and display metadata, with an unavailable marker after
// removal.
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

// AttachmentTurn is one accepted attachment custom entry, with its files in
// the entry's order and safe summaries.
type AttachmentTurn struct {
	Anchor      string              `json:"anchor"`
	TurnID      string              `json:"turn_id"`
	Inherited   bool                `json:"inherited"`
	Attachments []AttachmentSummary `json:"attachments"`
}

// attachmentEntryCustomType is the Pi custom entry type this store binds.
const attachmentEntryCustomType = "exhibit_attachments"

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

func validateAttachmentName(name string) error {
	if strings.TrimSpace(name) == "" || name == "." || name == ".." {
		return invalidAttachment("name must be a safe display name")
	}
	if len(name) > 255 {
		return invalidAttachment("name is too long")
	}
	for _, r := range name {
		if r == '/' || r == '\\' || r == 0 || unicode.IsControl(r) {
			return invalidAttachment("name must not contain path separators or control characters")
		}
	}
	return nil
}

func validateAttachmentMIME(mime string) error {
	if strings.TrimSpace(mime) == "" || len(mime) > 255 {
		return invalidAttachment("mime type is required")
	}
	for _, r := range mime {
		if r == 0 || unicode.IsControl(r) {
			return invalidAttachment("mime type contains control characters")
		}
	}
	return nil
}

func validateNewAttachment(a NewAttachment) error {
	if strings.TrimSpace(a.ID) == "" || len(a.ID) > 255 {
		return invalidAttachment("id is required")
	}
	if err := validateAttachmentName(a.Name); err != nil {
		return err
	}
	if err := validateAttachmentMIME(a.MIMEType); err != nil {
		return err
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
// may precede the first transcript row, so the session only has to be named;
// it need not have an agent_transcripts row yet.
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
// (nil, nil) when it does not exist or belongs to another owner, artifact or
// session. An unavailable record is still returned so callers can render its
// marker without reading a blob.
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
// conversation, including staged and unavailable records, ordered oldest first.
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
		parsed, err := parseAttachmentTime(expires.String)
		if err != nil {
			return Attachment{}, err
		}
		att.ExpiresAt = &parsed
	}
	att.CreatedAt = anyToTime(created)
	att.UpdatedAt = anyToTime(updated)
	return att, nil
}

func parseAttachmentTime(value string) (time.Time, error) {
	if t, err := time.Parse(attachmentTimeLayout, value); err == nil {
		return t.UTC(), nil
	}
	if t := parseTS(value); !t.IsZero() {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("%w: invalid attachment time %q", ErrInvalidAttachment, value)
}

func attachmentSummariesForTurn(rows *sql.Rows) ([]AttachmentTurn, error) {
	turns := []AttachmentTurn{}
	for rows.Next() {
		var turnID, anchor string
		var inherited bool
		var attachmentID, name, mime, status sql.NullString
		var size sql.NullInt64
		if err := rows.Scan(&turnID, &anchor, &inherited, &attachmentID, &name, &mime, &size, &status); err != nil {
			return nil, err
		}
		if len(turns) == 0 || turns[len(turns)-1].TurnID != turnID {
			turns = append(turns, AttachmentTurn{
				Anchor:      anchor,
				TurnID:      turnID,
				Inherited:   inherited,
				Attachments: []AttachmentSummary{},
			})
		}
		if !attachmentID.Valid {
			continue
		}
		summary := AttachmentSummary{ID: attachmentID.String, Unavailable: true}
		if name.Valid && mime.Valid && size.Valid && status.Valid {
			summary.Name = name.String
			summary.MIMEType = mime.String
			summary.Size = size.Int64
			summary.Unavailable = AttachmentStatus(status.String) == AttachmentUnavailable
		}
		current := &turns[len(turns)-1]
		current.Attachments = append(current.Attachments, summary)
	}
	return turns, rows.Err()
}

// ListAttachmentTurns returns the accepted attachment entries for one owned
// artifact and conversation, in saved custom-entry order. It reads only the
// ordered bindings and upload records; it never reads Pi's session file or a
// blob, and a removed upload appears with unavailable set.
func (s *SQLiteStore) ListAttachmentTurns(ctx context.Context, ownerID int64, artifactID, sessionID string) ([]AttachmentTurn, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT t.turn_id, t.anchor, t.inherited, b.attachment_id,
		        att.name, att.mime_type, att.size_bytes, att.status
		   FROM agent_attachment_turns t
		   JOIN artifacts a ON a.id = t.artifact_id
		   LEFT JOIN agent_attachment_bindings b
		          ON b.artifact_id = t.artifact_id AND b.session_id = t.session_id AND b.turn_id = t.turn_id
		   LEFT JOIN agent_attachments att ON att.id = b.attachment_id
		  WHERE t.artifact_id = ? AND t.session_id = ? AND a.owner_id = ?
		  ORDER BY t.turn_order, b.position`, artifactID, sessionID, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return attachmentSummariesForTurn(rows)
}

// TombstoneAttachment removes an accepted upload from use in this conversation.
// Its record stays as an unavailable marker so every History turn that bound
// it still shows the file, while its blob reference is dropped and the bytes
// are queued for deletion. A staged upload is still being accepted and is
// refused with ErrAttachmentInUse. Calling it on an unavailable record is an
// idempotent success. The returned blob ids are the queue for the caller to
// drain.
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

// DeleteAttachment permanently removes an upload that History no longer shows:
// a staged file being refused or discarded, or an unavailable tombstone with no
// remaining turn bindings. A saved upload, or an unavailable one still used by
// a turn, is refused with ErrAttachmentInUse; owner removal goes through
// TombstoneAttachment instead. A missing or foreign id is ErrNotFound, matching
// the write shape used by the rest of the store.
func (s *SQLiteStore) DeleteAttachment(ctx context.Context, ownerID int64, artifactID, sessionID, attachmentID string) ([]string, error) {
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
	case AttachmentUnavailable:
		var bound int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM agent_attachment_bindings
			  WHERE artifact_id = ? AND session_id = ? AND attachment_id = ?`,
			artifactID, sessionID, attachmentID).Scan(&bound); err != nil {
			return nil, err
		}
		if bound > 0 {
			return nil, ErrAttachmentInUse
		}
	case AttachmentSaved:
		return nil, ErrAttachmentInUse
	default:
		return nil, fmt.Errorf("attachment %s has unknown status %q", attachmentID, status)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM agent_attachments WHERE id = ? AND artifact_id = ? AND session_id = ?`,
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
	if len(ids) > 0 {
		unique := uniqueStrings(ids)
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
	if len(releases) == 0 {
		return nil, tx.Commit()
	}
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
// at or before now, except ids the caller names as protected (live turns and
// pending transcript saves). It returns blob ids queued for deletion.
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
	protected := uniqueStrings(protectedIDs)
	if len(protected) > 0 {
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
	if len(expiredRows) == 0 {
		return nil, tx.Commit()
	}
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

// parsedAttachmentEntry is the exact custom-entry data this store binds. Only
// opaque IDs and display metadata exist in it; paths, bytes and blob IDs are
// not part of the contract and are never read from the session file.
type parsedAttachmentEntry struct {
	Anchor      string
	TurnID      string
	Inherited   bool
	Attachments []parsedAttachmentRef
}

type parsedAttachmentRef struct {
	ID       string
	Name     string
	MIMEType string
	Size     int64
}

type piAttachmentEntryEnvelope struct {
	Type       string          `json:"type"`
	CustomType string          `json:"customType"`
	Data       json.RawMessage `json:"data"`
}

type piAttachmentEntryData struct {
	Anchor      string `json:"anchor"`
	TurnID      string `json:"turn_id"`
	Inherited   bool   `json:"inherited"`
	Attachments []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		MIMEType string `json:"mime_type"`
		Size     int64  `json:"size"`
	} `json:"attachments"`
}

// parseAttachmentEntries reads only exhibit_attachments custom entries from
// the exact session file being saved. Every other line, including user text
// that merely contains the entry name or another custom type, is ignored.
func parseAttachmentEntries(sessionFile string) ([]parsedAttachmentEntry, error) {
	var entries []parsedAttachmentEntry
	seenTurns := map[string]bool{}
	for _, line := range bytes.Split([]byte(sessionFile), []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var envelope piAttachmentEntryEnvelope
		if json.Unmarshal(trimmed, &envelope) != nil {
			continue
		}
		if envelope.Type != "custom" || envelope.CustomType != attachmentEntryCustomType {
			continue
		}
		var data piAttachmentEntryData
		if len(envelope.Data) == 0 || json.Unmarshal(envelope.Data, &data) != nil {
			return nil, invalidAttachment("malformed exhibit_attachments entry")
		}
		if strings.TrimSpace(data.Anchor) == "" || strings.TrimSpace(data.TurnID) == "" {
			return nil, invalidAttachment("attachment entry requires anchor and turn_id")
		}
		refs := make([]parsedAttachmentRef, 0, len(data.Attachments))
		for _, raw := range data.Attachments {
			if strings.TrimSpace(raw.ID) == "" || len(raw.ID) > 255 {
				return nil, invalidAttachment("attachment entry requires a valid id")
			}
			if err := validateAttachmentName(raw.Name); err != nil {
				return nil, err
			}
			if err := validateAttachmentMIME(raw.MIMEType); err != nil {
				return nil, err
			}
			if raw.Size < 0 {
				return nil, invalidAttachment("attachment entry size must not be negative")
			}
			refs = append(refs, parsedAttachmentRef{
				ID: raw.ID, Name: raw.Name, MIMEType: raw.MIMEType, Size: raw.Size,
			})
		}
		// A duplicate turn entry in an identical or retried file binds once.
		if seenTurns[data.TurnID] {
			continue
		}
		seenTurns[data.TurnID] = true
		entries = append(entries, parsedAttachmentEntry{
			Anchor:      data.Anchor,
			TurnID:      data.TurnID,
			Inherited:   data.Inherited,
			Attachments: refs,
		})
	}
	return entries, nil
}

// bindTranscriptAttachments reconciles turn bindings for one transcript to the
// custom entries in the exact saved file. It validates every entry against the
// owner's attachment rows, promotes included staged uploads, and leaves all
// other staged uploads untouched. The caller runs this in SaveTranscript's
// transaction so a failure rolls back both the transcript and every binding.
func bindTranscriptAttachments(ctx context.Context, tx *sql.Tx, ownerID int64, artifactID, sessionID string, entries []parsedAttachmentEntry) error {
	type resolvedRef struct {
		id string
	}
	resolved := make([][]resolvedRef, len(entries))
	promoteIDs := map[string]bool{}
	for i, entry := range entries {
		refs := make([]resolvedRef, 0, len(entry.Attachments))
		for _, ref := range entry.Attachments {
			var name, mime, status string
			var size int64
			err := tx.QueryRowContext(ctx,
				`SELECT att.name, att.mime_type, att.size_bytes, att.status
				   FROM agent_attachments att
				   JOIN artifacts a ON a.id = att.artifact_id
				  WHERE att.id = ? AND att.artifact_id = ? AND att.session_id = ? AND a.owner_id = ?`,
				ref.ID, artifactID, sessionID, ownerID).Scan(&name, &mime, &size, &status)
			if errors.Is(err, sql.ErrNoRows) {
				return invalidAttachment("attachment %q is not owned by this artifact and conversation", ref.ID)
			}
			if err != nil {
				return err
			}
			if name != ref.Name || mime != ref.MIMEType || size != ref.Size {
				return invalidAttachment("attachment %q metadata does not match its upload", ref.ID)
			}
			switch AttachmentStatus(status) {
			case AttachmentStaged:
				promoteIDs[ref.ID] = true
			case AttachmentSaved:
				// Reuse binds the same saved upload for another turn.
			case AttachmentUnavailable:
				// A tombstone stays a history marker. Re-saving the exact
				// transcript (or a later one that still names the id) must
				// never promote it back to staged/saved or restore bytes.
			default:
				return invalidAttachment("attachment %q has unknown status", ref.ID)
			}
			refs = append(refs, resolvedRef{id: ref.ID})
		}
		resolved[i] = refs
	}

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM agent_attachment_turns WHERE artifact_id = ? AND session_id = ?`,
		artifactID, sessionID); err != nil {
		return err
	}
	for turnOrder, entry := range entries {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO agent_attachment_turns
			 (artifact_id, session_id, turn_id, anchor, inherited, turn_order)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			artifactID, sessionID, entry.TurnID, entry.Anchor, entry.Inherited, turnOrder); err != nil {
			return err
		}
		for position, ref := range resolved[turnOrder] {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO agent_attachment_bindings
				 (artifact_id, session_id, turn_id, position, attachment_id)
				 VALUES (?, ?, ?, ?, ?)`,
				artifactID, sessionID, entry.TurnID, position, ref.id); err != nil {
				return err
			}
		}
	}
	promotions := make([]string, 0, len(promoteIDs))
	for id := range promoteIDs {
		promotions = append(promotions, id)
	}
	sort.Strings(promotions)
	for _, id := range promotions {
		if _, err := tx.ExecContext(ctx,
			`UPDATE agent_attachments
			    SET status = 'saved', expires_at = NULL, updated_at = datetime('now')
			  WHERE id = ? AND artifact_id = ? AND session_id = ? AND status = 'staged'`,
			id, artifactID, sessionID); err != nil {
			return err
		}
	}
	return nil
}
