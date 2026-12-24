package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/inference"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/store"
)

// stagedAgentAttachment is a newly uploaded file's safe identity and display
// metadata after StageAttachments commits. It never carries a blob id, path
// or content.
type stagedAgentAttachment struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	MIMEType  string    `json:"mime_type"`
	Size      int64     `json:"size"`
	ExpiresAt time.Time `json:"-"`
}

func (a stagedAgentAttachment) Summary() store.AttachmentSummary {
	return store.AttachmentSummary{ID: a.ID, Name: a.Name, MIMEType: a.MIMEType, Size: a.Size}
}

// agentAttachmentUseCheck is supplied by the integration layer for owner
// removal. It runs while the owner's storage lock is held; returning true
// refuses the deletion with store.ErrAttachmentInUse.
type agentAttachmentUseCheck func(ctx context.Context, att *store.Attachment) (bool, error)

// agentAttachmentDeleteResult is the safe response data for a scoped delete.
// When a saved attachment is tombstoned the row remains as unavailable and
// Deleted is false; a staged upload discard is Deleted true.
type agentAttachmentDeleteResult struct {
	Attachment store.AttachmentSummary `json:"attachment"`
	Deleted    bool                    `json:"deleted"`
}

// stageAgentUploadFiles writes new validated files under the owner's quota,
// stages their rows with the default staging lease and cleans every freshly
// written blob on any definite failure. It returns safe staged metadata in
// the same order as files.
func (ro *Router) stageAgentUploadFiles(ctx context.Context, ownerID int64, artifactID, sessionID string, files []agentUploadFile) ([]stagedAgentAttachment, error) {
	return ro.stageAgentUploadFilesUntil(ctx, ownerID, artifactID, sessionID, files, time.Now().UTC().Add(agentAttachmentStagingTTL))
}

// stageAgentUploadFilesUntil is stageAgentUploadFiles with an explicit lease
// deadline, so tests and expiry callers can control the clock.
func (ro *Router) stageAgentUploadFilesUntil(ctx context.Context, ownerID int64, artifactID, sessionID string, files []agentUploadFile, expiresAt time.Time) ([]stagedAgentAttachment, error) {
	if len(files) == 0 {
		return []stagedAgentAttachment{}, nil
	}
	if err := validateAgentUploadFilesForStage(messages.EnglishUS, files); err != nil {
		return nil, err
	}
	if expiresAt.IsZero() {
		expiresAt = time.Now().UTC().Add(agentAttachmentStagingTTL)
	}
	expiresAt = expiresAt.UTC()
	type prepared struct {
		attachmentID string
		blobID       string
		file         agentUploadFile
	}
	preparedFiles := make([]prepared, len(files))
	blobIDs := make([]string, len(files))
	blobs := make(map[string]int64, len(files))
	for i, file := range files {
		id, err := store.NewAttachmentID()
		if err != nil {
			return nil, err
		}
		blobID, err := store.NewAttachmentID()
		if err != nil {
			return nil, err
		}
		preparedFiles[i] = prepared{attachmentID: id, blobID: blobID, file: file}
		blobIDs[i] = blobID
		blobs[blobID] = int64(len(file.Data))
	}

	var unlockStorage func()
	if ro.cfg.Entitlements.Enforced {
		var err error
		unlockStorage, err = ro.beginStorageWrite(ctx, ownerID, blobs)
		if err != nil {
			return nil, err
		}
	} else {
		unlockStorage = ro.cfg.Store.LockStorage(ownerID)
	}
	var stageErr error
	func() {
		defer unlockStorage()
		unlockBlobs := ro.cfg.Store.LockBlobs(blobIDs...)
		defer unlockBlobs()
		// Queue before the first byte, as the other blob funnel call sites do,
		// so a crash between writing bytes and committing the referencing row
		// still leaves durable cleanup work. On success the drain rechecks
		// the staged references and keeps the bytes.
		if _, err := ro.cfg.Store.QueueUnreferencedBlobs(ctx, blobIDs); err != nil {
			stageErr = err
			return
		}
		for i := range preparedFiles {
			file := preparedFiles[i].file
			if err := ro.putBlob(ctx, preparedFiles[i].blobID, bytes.NewReader(file.Data)); err != nil {
				stageErr = err
				return
			}
		}
		rows := make([]store.NewAttachment, len(preparedFiles))
		for i, p := range preparedFiles {
			rows[i] = store.NewAttachment{
				ID: p.attachmentID, Name: p.file.Name, MIMEType: p.file.MIMEType,
				Size: p.file.Size, BlobID: p.blobID,
			}
		}
		stageErr = ro.cfg.Store.StageAttachments(ctx, ownerID, artifactID, sessionID, rows, expiresAt)
	}()
	cleanupCtx := context.WithoutCancel(ctx)
	if stageErr != nil {
		if _, err := ro.cfg.Store.QueueUnreferencedBlobs(cleanupCtx, blobIDs); err == nil {
			if reclaimErr := ro.reclaimBlobs(cleanupCtx, blobIDs); reclaimErr != nil {
				slog.WarnContext(cleanupCtx, "reclaim failed attachment upload blobs", slog.String("err", reclaimErr.Error()))
			}
		} else {
			slog.WarnContext(cleanupCtx, "queue failed attachment upload blobs", slog.String("err", err.Error()))
		}
		return nil, stageErr
	}
	// Release the queue rows created before the write. Referenced bytes are
	// kept by the drain's reference recheck and the rows disappear.
	if reclaimErr := ro.reclaimBlobs(cleanupCtx, blobIDs); reclaimErr != nil {
		slog.WarnContext(cleanupCtx, "finish attachment upload blob queue", slog.String("err", reclaimErr.Error()))
	}
	staged := make([]stagedAgentAttachment, len(preparedFiles))
	for i, p := range preparedFiles {
		staged[i] = stagedAgentAttachment{
			ID: p.attachmentID, Name: p.file.Name, MIMEType: p.file.MIMEType,
			Size: p.file.Size, ExpiresAt: expiresAt,
		}
	}
	return staged, nil
}

func validateAgentUploadFilesForStage(loc messages.Locale, files []agentUploadFile) error {
	if len(files) > maxAgentAttachmentFiles {
		return agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.tooManyFiles", "count", messages.Number(loc, maxAgentAttachmentFiles)))
	}
	var imageBytes, textBytes int64
	imageCount := 0
	for i, file := range files {
		index := messages.Number(loc, int64(i+1))
		if err := validateAgentUploadFilename(file.Name); err != nil {
			return agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.invalidFilename", "index", index))
		}
		if file.Size != int64(len(file.Data)) || file.Size < 0 || len(file.Data) == 0 {
			return agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.invalidRequest"))
		}
		if isAgentAttachmentImageMIME(file.MIMEType) {
			if file.Size > maxAgentImageBytes {
				return agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.fileTooLarge", "index", index, "limit", messages.Number(loc, maxAgentImageBytes)))
			}
			imageCount++
			imageBytes += file.Size
			if imageCount > maxAgentImages {
				return newAgentUploadError(http.StatusBadRequest, "invalid_attachment",
					messages.Text(loc, "server.api.agentprompt.mostImagesMayAttached", "count", maxAgentImages), nil)
			}
			if imageBytes > maxAgentTotalImageBytes {
				return newAgentUploadError(http.StatusBadRequest, "invalid_attachment",
					messages.Text(loc, "server.api.agentUpload.imagesTooLarge", "limit", messages.Number(loc, maxAgentTotalImageBytes)), nil)
			}
		} else if isAgentAttachmentTextMIME(file.MIMEType) {
			if !utf8.Valid(file.Data) || bytes.IndexByte(file.Data, 0) >= 0 {
				return agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.textInvalid", "index", index))
			}
			textBytes += file.Size
			if textBytes > maxAgentAttachmentTextBytes {
				return newAgentUploadError(http.StatusBadRequest, "invalid_attachment",
					messages.Text(loc, "server.api.agentUpload.textTooLarge", "limit", messages.Number(loc, maxAgentAttachmentTextBytes)), nil)
			}
		} else {
			return agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.unsupportedFileType", "index", index))
		}
	}
	return nil
}

// resolveAgentAttachmentsInput describes one prompt's active-set resolution.
// When Selection is not explicit, InheritedIDs is used if non-nil; a nil
// InheritedIDs falls back to the latest saved turn's active set. Passing an
// explicit empty inherited slice starts fresh and never inherits History by
// default, which is what resume and "start fresh" need.
type resolveAgentAttachmentsInput struct {
	Locale         messages.Locale
	OwnerID        int64
	ArtifactID     string
	SessionID      string
	Selection      agentAttachmentSelection
	InheritedIDs   []string
	NewIDs         []string
	MarkImages     []agent.ImageContent
	MarkImageBytes int64
}

// latestActiveAgentAttachmentIDs returns the ordered active IDs of the latest
// saved attachment turn in one owner's conversation, or an empty list when
// History has no accepted attachment entry. It never reads blobs or a session
// file.
func (ro *Router) latestActiveAgentAttachmentIDs(ctx context.Context, ownerID int64, artifactID, sessionID string) ([]string, error) {
	turns, err := ro.cfg.Store.ListAttachmentTurns(ctx, ownerID, artifactID, sessionID)
	if err != nil {
		return nil, err
	}
	if len(turns) == 0 {
		return []string{}, nil
	}
	last := turns[len(turns)-1]
	ids := make([]string, 0, len(last.Attachments))
	for _, attachment := range last.Attachments {
		ids = append(ids, attachment.ID)
	}
	return ids, nil
}

// resolveActiveAgentAttachments resolves attachment_ids (explicit reuse) or
// the inherited active set, appends newly staged IDs in order, checks scope
// and returns the validated records. Missing/unavailable files, duplicates,
// file count and combined image/text/mark budgets are refused before dispatch.
func (ro *Router) resolveActiveAgentAttachments(ctx context.Context, in resolveAgentAttachmentsInput) ([]store.Attachment, error) {
	unlock := ro.cfg.Store.LockStorage(in.OwnerID)
	defer unlock()
	return ro.resolveActiveAgentAttachmentsLocked(ctx, in)
}

// resolveActiveAgentAttachmentsLocked is resolveActiveAgentAttachments with the
// owner's storage lock already held by the caller.
func (ro *Router) resolveActiveAgentAttachmentsLocked(ctx context.Context, in resolveAgentAttachmentsInput) ([]store.Attachment, error) {
	loc := in.Locale
	if loc == "" {
		loc = messages.EnglishUS
	}
	var base []string
	switch {
	case in.Selection.Specified:
		base = in.Selection.IDs
	case in.InheritedIDs != nil:
		base = in.InheritedIDs
	default:
		ids, err := ro.latestActiveAgentAttachmentIDs(ctx, in.OwnerID, in.ArtifactID, in.SessionID)
		if err != nil {
			return nil, err
		}
		base = ids
	}
	ids := make([]string, 0, len(base)+len(in.NewIDs))
	seen := make(map[string]bool, len(base)+len(in.NewIDs))
	add := func(id string) error {
		if err := validateAgentAttachmentID(id); err != nil {
			return agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.selectionInvalid"))
		}
		if seen[id] {
			return agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.duplicateAttachmentID"))
		}
		seen[id] = true
		ids = append(ids, id)
		return nil
	}
	for _, id := range base {
		if err := add(id); err != nil {
			return nil, err
		}
	}
	for _, id := range in.NewIDs {
		if err := add(id); err != nil {
			return nil, err
		}
	}
	if len(ids) > maxAgentAttachmentFiles {
		return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.tooManyFiles", "count", messages.Number(loc, maxAgentAttachmentFiles)))
	}
	imageCount := len(in.MarkImages)
	imageBytes := in.MarkImageBytes
	if imageBytes == 0 && len(in.MarkImages) > 0 {
		computed, err := agentImageContentBytes(in.MarkImages)
		if err != nil {
			return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.invalidRequest"))
		}
		imageBytes = computed
	}
	if imageCount > maxAgentImages {
		return nil, newAgentUploadError(http.StatusBadRequest, "invalid_attachment",
			messages.Text(loc, "server.api.agentprompt.mostImagesMayAttached", "count", maxAgentImages), nil)
	}
	textBytes := int64(0)
	active := make([]store.Attachment, 0, len(ids))
	for _, id := range ids {
		att, err := ro.cfg.Store.GetAttachment(ctx, in.OwnerID, in.ArtifactID, in.SessionID, id)
		if err != nil {
			return nil, err
		}
		if att == nil {
			return nil, newAgentUploadError(http.StatusBadRequest, "attachment_missing",
				messages.Text(loc, "server.api.agentUpload.attachmentMissing"), store.ErrNotFound)
		}
		if att.Status == store.AttachmentUnavailable {
			return nil, newAgentUploadError(http.StatusConflict, "attachment_unavailable",
				messages.Text(loc, "server.api.agentUpload.attachmentUnavailable"), store.ErrAttachmentInUse)
		}
		if att.Status != store.AttachmentStaged && att.Status != store.AttachmentSaved {
			return nil, newAgentUploadError(http.StatusConflict, "attachment_unavailable",
				messages.Text(loc, "server.api.agentUpload.attachmentUnavailable"), nil)
		}
		if isAgentAttachmentImageMIME(att.MIMEType) {
			imageCount++
			if imageCount > maxAgentImages {
				return nil, newAgentUploadError(http.StatusBadRequest, "invalid_attachment",
					messages.Text(loc, "server.api.agentprompt.mostImagesMayAttached", "count", maxAgentImages), nil)
			}
			imageBytes += att.Size
			if imageBytes > maxAgentTotalImageBytes {
				return nil, newAgentUploadError(http.StatusBadRequest, "invalid_attachment",
					messages.Text(loc, "server.api.agentUpload.imagesTooLarge", "limit", messages.Number(loc, maxAgentTotalImageBytes)), nil)
			}
		} else if isAgentAttachmentTextMIME(att.MIMEType) {
			textBytes += att.Size
			if textBytes > maxAgentAttachmentTextBytes {
				return nil, newAgentUploadError(http.StatusBadRequest, "invalid_attachment",
					messages.Text(loc, "server.api.agentUpload.textTooLarge", "limit", messages.Number(loc, maxAgentAttachmentTextBytes)), nil)
			}
		} else {
			return nil, newAgentUploadError(http.StatusConflict, "attachment_unavailable",
				messages.Text(loc, "server.api.agentUpload.attachmentUnavailable"), nil)
		}
		active = append(active, *att)
	}
	return active, nil
}

// resolvedAgentAttachment is one validated active file for the integration
// layer to project into the runtime. Data is a private copy of the stored
// representation (metadata-free image or UTF-8 document bytes).
type resolvedAgentAttachment struct {
	ID       string
	Name     string
	MimeType string
	Size     int64
	Data     []byte
}

// resolveAgentAttachmentFiles loads and validates the active attachment IDs
// in order. It is the only read path the runtime must call for model input:
// every ID is checked against the owner's artifact and conversation, every
// file must be staged or saved (not unavailable), and bytes are bounded and
// revalidated before they are returned.
func (ro *Router) resolveAgentAttachmentFiles(ctx context.Context, loc messages.Locale, ownerID int64, artifactID, sessionID string, activeIDs []string) ([]resolvedAgentAttachment, error) {
	unlock := ro.cfg.Store.LockStorage(ownerID)
	defer unlock()
	return ro.resolveAgentAttachmentFilesLocked(ctx, loc, ownerID, artifactID, sessionID, activeIDs)
}

// resolveAgentAttachmentFilesLocked is resolveAgentAttachmentFiles with the
// owner's storage lock already held by the caller.
func (ro *Router) resolveAgentAttachmentFilesLocked(ctx context.Context, loc messages.Locale, ownerID int64, artifactID, sessionID string, activeIDs []string) ([]resolvedAgentAttachment, error) {
	if loc == "" {
		loc = messages.EnglishUS
	}
	if len(activeIDs) > maxAgentAttachmentFiles {
		return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.tooManyFiles", "count", messages.Number(loc, maxAgentAttachmentFiles)))
	}
	seen := make(map[string]bool, len(activeIDs))
	out := make([]resolvedAgentAttachment, 0, len(activeIDs))
	var imageBytes, textBytes int64
	imageCount := 0
	for _, id := range activeIDs {
		if err := validateAgentAttachmentID(id); err != nil {
			return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.selectionInvalid"))
		}
		if seen[id] {
			return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.duplicateAttachmentID"))
		}
		seen[id] = true
		att, err := ro.cfg.Store.GetAttachment(ctx, ownerID, artifactID, sessionID, id)
		if err != nil {
			return nil, err
		}
		if att == nil {
			return nil, newAgentUploadError(http.StatusBadRequest, "attachment_missing",
				messages.Text(loc, "server.api.agentUpload.attachmentMissing"), store.ErrNotFound)
		}
		if att.Status != store.AttachmentStaged && att.Status != store.AttachmentSaved {
			return nil, newAgentUploadError(http.StatusConflict, "attachment_unavailable",
				messages.Text(loc, "server.api.agentUpload.attachmentUnavailable"), nil)
		}
		if att.Size <= 0 || att.BlobID == "" {
			return nil, newAgentUploadError(http.StatusConflict, "attachment_corrupt",
				messages.Text(loc, "server.api.agentUpload.attachmentCorrupt"), nil)
		}
		isImage := isAgentAttachmentImageMIME(att.MIMEType)
		isText := isAgentAttachmentTextMIME(att.MIMEType)
		if !isImage && !isText {
			return nil, newAgentUploadError(http.StatusConflict, "attachment_corrupt",
				messages.Text(loc, "server.api.agentUpload.attachmentCorrupt"), nil)
		}
		limit := int64(maxAgentAttachmentTextBytes)
		if isImage {
			limit = maxAgentImageBytes
			imageCount++
			imageBytes += att.Size
			if imageCount > maxAgentImages {
				return nil, newAgentUploadError(http.StatusBadRequest, "invalid_attachment",
					messages.Text(loc, "server.api.agentprompt.mostImagesMayAttached", "count", maxAgentImages), nil)
			}
			if imageBytes > maxAgentTotalImageBytes {
				return nil, newAgentUploadError(http.StatusBadRequest, "invalid_attachment",
					messages.Text(loc, "server.api.agentUpload.imagesTooLarge", "limit", messages.Number(loc, maxAgentTotalImageBytes)), nil)
			}
		} else {
			textBytes += att.Size
			if textBytes > maxAgentAttachmentTextBytes {
				return nil, newAgentUploadError(http.StatusBadRequest, "invalid_attachment",
					messages.Text(loc, "server.api.agentUpload.textTooLarge", "limit", messages.Number(loc, maxAgentAttachmentTextBytes)), nil)
			}
		}
		if att.Size > limit {
			return nil, newAgentUploadError(http.StatusConflict, "attachment_corrupt",
				messages.Text(loc, "server.api.agentUpload.attachmentCorrupt"), nil)
		}
		rc, err := ro.cfg.Blob.Get(ctx, att.BlobID)
		if err != nil {
			return nil, newAgentUploadError(http.StatusConflict, "attachment_corrupt",
				messages.Text(loc, "server.api.agentUpload.attachmentCorrupt"), err)
		}
		data, readErr := io.ReadAll(io.LimitReader(rc, att.Size+1))
		_ = rc.Close()
		if readErr != nil || int64(len(data)) != att.Size {
			return nil, newAgentUploadError(http.StatusConflict, "attachment_corrupt",
				messages.Text(loc, "server.api.agentUpload.attachmentCorrupt"), readErr)
		}
		if isImage {
			if http.DetectContentType(data) != att.MIMEType {
				return nil, newAgentUploadError(http.StatusConflict, "attachment_corrupt",
					messages.Text(loc, "server.api.agentUpload.attachmentCorrupt"), nil)
			}
			prepared, err := inference.PrepareAttachmentImage(att.MIMEType, data)
			if err != nil || !bytes.Equal(prepared.Data, data) {
				return nil, newAgentUploadError(http.StatusConflict, "attachment_corrupt",
					messages.Text(loc, "server.api.agentUpload.attachmentCorrupt"), err)
			}
		} else if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return nil, newAgentUploadError(http.StatusConflict, "attachment_corrupt",
				messages.Text(loc, "server.api.agentUpload.attachmentCorrupt"), nil)
		}
		out = append(out, resolvedAgentAttachment{
			ID: att.ID, Name: att.Name, MimeType: att.MIMEType, Size: att.Size, Data: data,
		})
	}
	return out, nil
}

// resolveAndReserveAgentAttachmentFiles resolves the effective active set,
// loads its validated bytes, and reserves every selected attachment ID in one
// owner-storage critical section. Removal and expiry take the same lock and
// refuse reserved IDs, so a confirmed removal cannot delete a reused file
// between resolution and admission. The caller must invoke the returned
// release after admission or refusal.
func (ro *Router) resolveAndReserveAgentAttachmentFiles(ctx context.Context, in resolveAgentAttachmentsInput) ([]resolvedAgentAttachment, func(), error) {
	unlock := ro.cfg.Store.LockStorage(in.OwnerID)
	defer unlock()
	active, err := ro.resolveActiveAgentAttachmentsLocked(ctx, in)
	if err != nil {
		return nil, nil, err
	}
	ids := make([]string, 0, len(active))
	keys := make([]agentAttachmentReservationKey, 0, len(active))
	for _, attachment := range active {
		ids = append(ids, attachment.ID)
		keys = append(keys, agentAttachmentReservationKey{
			OwnerID: in.OwnerID, ArtifactID: in.ArtifactID, SessionID: in.SessionID, AttachmentID: attachment.ID,
		})
	}
	files, err := ro.resolveAgentAttachmentFilesLocked(ctx, in.Locale, in.OwnerID, in.ArtifactID, in.SessionID, ids)
	if err != nil {
		return nil, nil, err
	}
	ro.attachmentReservations.reserve(keys)
	release := func() { ro.attachmentReservations.release(keys) }
	return files, release, nil
}

// readAgentAttachmentScoped reads one attachment's bytes for the owner's GET
// route, checking owner, artifact, conversation and lifecycle under the
// owner's storage lock so a concurrent removal cannot race the read. It never
// returns a path, session file or blob id to the caller.
func (ro *Router) readAgentAttachmentScoped(ctx context.Context, loc messages.Locale, ownerID int64, artifactID, sessionID, attachmentID string) (*store.Attachment, []byte, error) {
	if loc == "" {
		loc = messages.EnglishUS
	}
	if err := validateAgentAttachmentID(attachmentID); err != nil {
		return nil, nil, newAgentUploadError(http.StatusNotFound, "attachment_not_found",
			messages.Text(loc, "server.api.agentUpload.attachmentNotFound"), store.ErrNotFound)
	}
	unlock := ro.cfg.Store.LockStorage(ownerID)
	defer unlock()
	att, err := ro.cfg.Store.GetAttachment(ctx, ownerID, artifactID, sessionID, attachmentID)
	if err != nil {
		return nil, nil, err
	}
	if att == nil || att.Status == store.AttachmentUnavailable || att.BlobID == "" {
		return nil, nil, newAgentUploadError(http.StatusNotFound, "attachment_not_found",
			messages.Text(loc, "server.api.agentUpload.attachmentNotFound"), store.ErrNotFound)
	}
	if att.Status != store.AttachmentStaged && att.Status != store.AttachmentSaved {
		return nil, nil, newAgentUploadError(http.StatusNotFound, "attachment_not_found",
			messages.Text(loc, "server.api.agentUpload.attachmentNotFound"), store.ErrNotFound)
	}
	isImage := isAgentAttachmentImageMIME(att.MIMEType)
	if !isImage && !isAgentAttachmentTextMIME(att.MIMEType) {
		return nil, nil, newAgentUploadError(http.StatusNotFound, "attachment_not_found",
			messages.Text(loc, "server.api.agentUpload.attachmentNotFound"), nil)
	}
	limit := int64(maxAgentAttachmentTextBytes)
	if isImage {
		limit = maxAgentImageBytes
	}
	if att.Size <= 0 || att.Size > limit {
		return nil, nil, newAgentUploadError(http.StatusConflict, "attachment_corrupt",
			messages.Text(loc, "server.api.agentUpload.attachmentCorrupt"), nil)
	}
	rc, err := ro.cfg.Blob.Get(ctx, att.BlobID)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, newAgentUploadError(http.StatusNotFound, "attachment_not_found",
				messages.Text(loc, "server.api.agentUpload.attachmentNotFound"), err)
		}
		return nil, nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(rc, att.Size+1))
	_ = rc.Close()
	if readErr != nil || int64(len(data)) != att.Size {
		return nil, nil, newAgentUploadError(http.StatusConflict, "attachment_corrupt",
			messages.Text(loc, "server.api.agentUpload.attachmentCorrupt"), readErr)
	}
	if isImage {
		if http.DetectContentType(data) != att.MIMEType {
			return nil, nil, newAgentUploadError(http.StatusConflict, "attachment_corrupt",
				messages.Text(loc, "server.api.agentUpload.attachmentCorrupt"), nil)
		}
	} else if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, nil, newAgentUploadError(http.StatusConflict, "attachment_corrupt",
			messages.Text(loc, "server.api.agentUpload.attachmentCorrupt"), nil)
	}
	return att, data, nil
}

func agentAttachmentPrincipalAllowed(ctx context.Context) bool {
	p := principalFromCtx(ctx)
	if p.OwnerID <= 0 || p.ReadOnly {
		return false
	}
	switch p.Kind {
	case PrincipalSession, PrincipalServiceToken, PrincipalNone:
		return true
	}
	return false
}

// getAgentAttachment serves GET
// /api/artifacts/{artifactID}/transcripts/{sessionID}/attachments/{attachmentID}.
// It is an owner-only private response: raster images preview inline; text,
// Markdown, CSV and JSON are always downloads and never rendered. Shares,
// public visitors, agent/MCP credentials and other owners are refused alike.
func (ro *Router) getAgentAttachment(w http.ResponseWriter, r *http.Request) {
	if !agentAttachmentPrincipalAllowed(r.Context()) {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.notFound"))
		return
	}
	loc := requestLocale(r)
	att, data, err := ro.readAgentAttachmentScoped(r.Context(), loc,
		ownerIDFromCtx(r.Context()), urlParamID(r, "artifactID"), urlParamID(r, "sessionID"), urlParamID(r, "attachmentID"))
	if err != nil {
		ro.writeAgentUploadError(w, r, err)
		return
	}
	disposition := "attachment"
	if isAgentAttachmentImageMIME(att.MIMEType) {
		disposition = "inline"
	}
	w.Header().Set("Content-Type", att.MIMEType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Content-Length", strconv.FormatInt(int64(len(data)), 10))
	if value := mime.FormatMediaType(disposition, map[string]string{"filename": att.Name}); value != "" {
		w.Header().Set("Content-Disposition", value)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// deleteAgentAttachmentScoped removes one upload in the owner's artifact and
// conversation. The integration-supplied inUse callback runs under the owner's
// storage lock, so a live turn or pending save can refuse removal without a
// race. A saved upload is tombstoned (bindings remain as unavailable markers
// and the blob is released); a staged upload is discarded. Queued blob ids are
// drained after the lock is released.
func (ro *Router) deleteAgentAttachmentScoped(ctx context.Context, ownerID int64, artifactID, sessionID, attachmentID string, inUse agentAttachmentUseCheck) (agentAttachmentDeleteResult, error) {
	var result agentAttachmentDeleteResult
	var queued []string
	err := func() error {
		unlock := ro.cfg.Store.LockStorage(ownerID)
		defer unlock()
		if err := validateAgentAttachmentID(attachmentID); err != nil {
			return store.ErrNotFound
		}
		att, err := ro.cfg.Store.GetAttachment(ctx, ownerID, artifactID, sessionID, attachmentID)
		if err != nil {
			return err
		}
		if att == nil {
			return store.ErrNotFound
		}
		if ro.attachmentReservations.reserved(agentAttachmentReservationKey{
			OwnerID: ownerID, ArtifactID: artifactID, SessionID: sessionID, AttachmentID: attachmentID,
		}) {
			return fmt.Errorf("%w: attachment is reserved by an in-flight prompt", store.ErrAttachmentInUse)
		}
		if inUse != nil {
			used, err := inUse(ctx, att)
			if err != nil {
				return err
			}
			if used {
				return fmt.Errorf("%w: attachment is used by a live turn or pending save", store.ErrAttachmentInUse)
			}
		}
		switch att.Status {
		case store.AttachmentStaged:
			queued, err = ro.cfg.Store.DeleteAttachment(ctx, ownerID, artifactID, sessionID, attachmentID)
			if err != nil {
				return err
			}
			result = agentAttachmentDeleteResult{Attachment: att.Summary(), Deleted: true}
		case store.AttachmentSaved:
			queued, err = ro.cfg.Store.TombstoneAttachment(ctx, ownerID, artifactID, sessionID, attachmentID)
			if err != nil {
				return err
			}
			summary := att.Summary()
			summary.Unavailable = true
			result = agentAttachmentDeleteResult{Attachment: summary, Deleted: false}
		case store.AttachmentUnavailable:
			queued, err = ro.cfg.Store.TombstoneAttachment(ctx, ownerID, artifactID, sessionID, attachmentID)
			if err != nil {
				return err
			}
			summary := att.Summary()
			summary.Unavailable = true
			result = agentAttachmentDeleteResult{Attachment: summary, Deleted: false}
		default:
			return fmt.Errorf("attachment %s has unknown status %q", attachmentID, att.Status)
		}
		return nil
	}()
	if err != nil {
		return agentAttachmentDeleteResult{}, err
	}
	if len(queued) > 0 {
		if _, drainErr := ro.cfg.Store.DrainBlobDeletions(context.WithoutCancel(ctx), ro.cfg.Blob, queued); drainErr != nil {
			return result, drainErr
		}
	}
	return result, nil
}

// deleteAgentAttachment serves DELETE
// /api/artifacts/{artifactID}/transcripts/{sessionID}/attachments/{attachmentID}
// with no integration in-use callback. The integration layer can wrap
// deleteAgentAttachmentWithUseCheck to supply live-turn/pending-save checks.
func (ro *Router) deleteAgentAttachment(w http.ResponseWriter, r *http.Request) {
	ownerID := ownerIDFromCtx(r.Context())
	artifactID := urlParamID(r, "artifactID")
	sessionID := urlParamID(r, "sessionID")
	ro.deleteAgentAttachmentWithUseCheck(w, r, ro.agentAttachmentUseCheck(ownerID, artifactID, sessionID))
}

func (ro *Router) deleteAgentAttachmentWithUseCheck(w http.ResponseWriter, r *http.Request, inUse agentAttachmentUseCheck) {
	if !agentAttachmentPrincipalAllowed(r.Context()) {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.notFound"))
		return
	}
	ownerID := ownerIDFromCtx(r.Context())
	artifactID := urlParamID(r, "artifactID")
	sessionID := urlParamID(r, "sessionID")
	attachmentID := urlParamID(r, "attachmentID")
	result, err := ro.deleteAgentAttachmentScoped(r.Context(), ownerID, artifactID, sessionID, attachmentID, inUse)
	// The scoped delete returns its committed result even when draining the
	// released blob queue fails. A live tab still needs the tombstone event so
	// a removed file cannot reappear as available from retained replay.
	if result.Attachment.ID != "" {
		ro.markAgentAttachmentUnavailable(ownerID, artifactID, sessionID, attachmentID)
	}
	if err != nil {
		ro.writeAgentUploadError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// releaseAgentUploadStaging discards unaccepted staged uploads after refusal,
// cancellation or a lost request and drains their blobs. Passing named IDs is
// preferred so an unrelated live prompt's staging is never touched; empty IDs
// releases every staged upload in the scope, matching the store contract.
func (ro *Router) releaseAgentUploadStaging(ctx context.Context, ownerID int64, artifactID, sessionID string, attachmentIDs []string) (int, error) {
	cleanupCtx := context.WithoutCancel(ctx)
	queued, err := ro.cfg.Store.ReleaseStagedAttachments(cleanupCtx, ownerID, artifactID, sessionID, attachmentIDs)
	if err != nil {
		return 0, err
	}
	if len(queued) == 0 {
		return 0, nil
	}
	if _, err := ro.cfg.Store.DrainBlobDeletions(cleanupCtx, ro.cfg.Blob, queued); err != nil {
		return len(queued), err
	}
	return len(queued), nil
}

// expireAgentAttachmentStaging releases this owner's expired staged uploads,
// protecting live/pending IDs supplied by the integration layer, and drains
// their blobs. It returns how many staged blobs were queued for release.
func (ro *Router) expireAgentAttachmentStaging(ctx context.Context, ownerID int64, now time.Time, protectedIDs []string) (int, error) {
	queued, err := ro.cfg.Store.ExpireStagedAttachments(ctx, ownerID, now, protectedIDs)
	if err != nil {
		return 0, err
	}
	if len(queued) == 0 {
		return 0, nil
	}
	if _, err := ro.cfg.Store.DrainBlobDeletions(context.WithoutCancel(ctx), ro.cfg.Blob, queued); err != nil {
		return len(queued), err
	}
	return len(queued), nil
}

// expireAllAgentAttachmentStaging is the process-wide startup janitor for
// expired staged uploads across owners, protecting live/pending IDs supplied
// by the integration layer, and draining their blobs.
func (ro *Router) expireAllAgentAttachmentStaging(ctx context.Context, now time.Time, protectedIDs []string) (int, error) {
	queued, err := ro.cfg.Store.ExpireAllStagedAttachments(ctx, now, protectedIDs)
	if err != nil {
		return 0, err
	}
	if len(queued) == 0 {
		return 0, nil
	}
	if _, err := ro.cfg.Store.DrainBlobDeletions(context.WithoutCancel(ctx), ro.cfg.Blob, queued); err != nil {
		return len(queued), err
	}
	return len(queued), nil
}
