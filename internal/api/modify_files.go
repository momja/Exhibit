package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/momja/Exhibit/internal/inference"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/store"
)

// Private Modify conversation files (Exh-b81t).
//
// The inventory belongs to store. This file is the compact API seam over it:
// one operation resolves an ordered modifyUpload against reused inventory and
// new validated bytes, stages only new files through the blob/quota funnel,
// reserves every selected ID against deletion, and hands the runtime its
// ordered bytes and staged IDs. Reading and removal are available even while
// new sends are switched off.

const modifyAttachmentStagingTTL = 15 * time.Minute

var (
	errModifyAttachmentMissing = errors.New("modify attachment bytes are missing")
	errModifyAttachmentCorrupt = errors.New("modify attachment is corrupt")
)

// modifyReferenceFile is one resolved attachment in request order. Data is the
// validated stored representation: metadata-free raster for images, exact
// UTF-8 bytes for documents.
type modifyReferenceFile struct {
	Summary store.AttachmentSummary
	Data    []byte
}

// modifyReferenceResolution is one resolved upload. StagedIDs are the new
// rows created by this call, for SaveTranscript after acceptance or
// ReleaseModifyStagedUploads after a definite refusal. Release frees the
// in-flight deletion reservations; call it once after admission or refusal.
type modifyReferenceResolution struct {
	Files     []modifyReferenceFile
	StagedIDs []string
	Release   func()
}

type modifyAttachmentDeleteResult struct {
	Attachment store.AttachmentSummary `json:"attachment"`
	Deleted    bool                    `json:"deleted"`
}

type modifyAttachmentKey struct {
	OwnerID      int64
	ArtifactID   string
	SessionID    string
	AttachmentID string
}

// modifyAttachmentState is the small in-memory part of the file slice:
// reservations for IDs currently being admitted, plus optional runtime hooks.
// It deliberately holds no file lifecycle state; SQL owns that.
type modifyAttachmentState struct {
	mu           sync.Mutex
	reservations map[modifyAttachmentKey]int
	invalidate   func(ownerID int64, artifactID, sessionID, attachmentID string)
	useCheck     func(context.Context, *store.Attachment) (bool, error)
}

func (s *modifyAttachmentState) reserve(keys []modifyAttachmentKey) func() {
	if len(keys) == 0 {
		return func() {}
	}
	s.mu.Lock()
	if s.reservations == nil {
		s.reservations = make(map[modifyAttachmentKey]int, len(keys))
	}
	for _, key := range keys {
		if key.AttachmentID != "" {
			s.reservations[key]++
		}
	}
	s.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() { s.release(keys) })
	}
}

func (s *modifyAttachmentState) release(keys []modifyAttachmentKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, key := range keys {
		switch count := s.reservations[key]; count {
		case 0:
		case 1:
			delete(s.reservations, key)
		default:
			s.reservations[key] = count - 1
		}
	}
}

func (s *modifyAttachmentState) reserved(key modifyAttachmentKey) bool {
	if key.AttachmentID == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reservations[key] > 0
}

func (s *modifyAttachmentState) invalidator() func(int64, string, string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.invalidate
}

func (s *modifyAttachmentState) useCheckFunc() func(context.Context, *store.Attachment) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.useCheck
}

// SetModifyAttachmentInvalidator installs the runtime callback invoked after
// an attachment in a conversation is discarded or tombstoned, so a live active
// selection can drop it or mark it unavailable.
func (ro *Router) SetModifyAttachmentInvalidator(fn func(ownerID int64, artifactID, sessionID, attachmentID string)) {
	ro.modifyAttachments.mu.Lock()
	ro.modifyAttachments.invalidate = fn
	ro.modifyAttachments.mu.Unlock()
}

// SetModifyAttachmentUseCheck lets the runtime veto removal while a pending
// save or live turn references an attachment. Reservation and active-run
// checks still apply on their own.
func (ro *Router) SetModifyAttachmentUseCheck(fn func(context.Context, *store.Attachment) (bool, error)) {
	ro.modifyAttachments.mu.Lock()
	ro.modifyAttachments.useCheck = fn
	ro.modifyAttachments.mu.Unlock()
}

func modifyFileError(loc messages.Locale, status int, code, messageKey string, args ...any) *modifyUploadError {
	return &modifyUploadError{Status: status, Code: code, Message: messages.Text(loc, messageKey, args...)}
}

func (ro *Router) writeModifyFileError(w http.ResponseWriter, r *http.Request, err error) {
	var quota *storageQuotaError
	if errors.As(err, &quota) {
		quota.respond(w, r)
		return
	}
	var uploadErr *modifyUploadError
	if errors.As(err, &uploadErr) {
		if uploadErr.Status == http.StatusRequestEntityTooLarge && uploadErr.LimitBytes > 0 {
			writeBodyTooLarge(w, r, uploadErr.LimitBytes)
			return
		}
		status := uploadErr.Status
		if status == 0 {
			status = http.StatusBadRequest
		}
		if uploadErr.Code != "" {
			writeJSON(w, status, map[string]string{"error": uploadErr.Message, "code": uploadErr.Code})
			return
		}
		writeError(w, status, uploadErr.Message)
		return
	}
	loc := requestLocale(r)
	switch {
	case errors.Is(err, store.ErrAttachmentInUse):
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": messages.Text(loc, "server.agent.changeRunning"), "code": "attachment_in_use",
		})
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{
			"error": messages.Text(loc, "server.api.status.notFound"), "code": "attachment_not_found",
		})
	case errors.Is(err, store.ErrInvalidAttachment):
		writeError(w, http.StatusBadRequest, messages.Text(loc, "server.api.modifyUpload.invalidRequest"))
	default:
		serverError(w, r, "handle modify attachment", err)
	}
}

// resolveModifyUploadReferences resolves upload.References in order against
// the owner's artifact/conversation inventory and the upload's validated new
// files. New files are the only bytes written, under one storage lock followed
// by blob locks, with quota checked before bytes and the deletion queue row
// before the first write. Every selected ID is reserved before the lock is
// released.
func (ro *Router) resolveModifyUploadReferences(ctx context.Context, loc messages.Locale, ownerID int64, artifactID, sessionID string, upload *modifyUpload) (*modifyReferenceResolution, error) {
	if loc == "" {
		loc = messages.EnglishUS
	}
	if upload == nil {
		return nil, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.invalidRequest"))
	}
	if err := validateModifyUploadReferences(loc, upload.References, len(upload.Files)); err != nil {
		return nil, err
	}
	if len(upload.References) == 0 {
		return &modifyReferenceResolution{Files: []modifyReferenceFile{}, StagedIDs: []string{}, Release: func() {}}, nil
	}

	type preparedFile struct {
		id, blobID string
		file       modifyUploadFile
	}
	prepared := make([]preparedFile, len(upload.Files))
	for i, file := range upload.Files {
		if file.Size != int64(len(file.Data)) || file.Size <= 0 ||
			(!isModifyImageMIME(file.MIMEType) && !isModifyTextMIME(file.MIMEType)) {
			return nil, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.invalidRequest"))
		}
		id, err := store.NewAttachmentID()
		if err != nil {
			return nil, err
		}
		blobID, err := store.NewAttachmentID()
		if err != nil {
			return nil, err
		}
		prepared[i] = preparedFile{id: id, blobID: blobID, file: file}
	}

	files := make([]modifyReferenceFile, len(upload.References))
	budget := make([]modifyBudgetFile, 0, len(upload.References))
	keys := make([]modifyAttachmentKey, 0, len(upload.References))
	blobIDs := make([]string, 0, len(prepared))
	blobs := make(map[string]int64, len(prepared))
	rows := make([]store.NewAttachment, 0, len(prepared))
	for _, item := range prepared {
		blobIDs = append(blobIDs, item.blobID)
		blobs[item.blobID] = item.file.Size
		rows = append(rows, store.NewAttachment{
			ID: item.id, Name: item.file.Name, MIMEType: item.file.MIMEType,
			Size: item.file.Size, BlobID: item.blobID,
		})
	}

	stagedIDs := []string{}
	var (
		release    = func() {}
		cleanup    bool
		failure    error
		stageBlobs []string
	)
	func() {
		unlockStorage := ro.cfg.Store.LockStorage(ownerID)
		defer unlockStorage()

		for i, ref := range upload.References {
			key := modifyAttachmentKey{
				OwnerID: ownerID, ArtifactID: artifactID, SessionID: sessionID,
			}
			if ref.IsFile {
				item := prepared[ref.FileIndex]
				key.AttachmentID = item.id
				files[i] = modifyReferenceFile{
					Summary: store.AttachmentSummary{
						ID: item.id, Name: item.file.Name, MIMEType: item.file.MIMEType, Size: item.file.Size,
					},
					Data: item.file.Data,
				}
				budget = append(budget, item.file.BudgetFile())
				keys = append(keys, key)
				continue
			}
			if err := validateModifyUploadID(ref.ID); err != nil {
				failure = modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.attachmentsInvalid"))
				return
			}
			key.AttachmentID = ref.ID
			att, err := ro.cfg.Store.GetAttachment(ctx, ownerID, artifactID, sessionID, ref.ID)
			if err != nil {
				failure = err
				return
			}
			if att == nil {
				failure = modifyFileError(loc, http.StatusBadRequest, "attachment_missing", "server.api.status.notFound")
				return
			}
			if att.Status == store.AttachmentUnavailable {
				failure = modifyFileError(loc, http.StatusConflict, "attachment_unavailable", "server.api.status.notFound")
				return
			}
			if att.Status != store.AttachmentStaged && att.Status != store.AttachmentSaved {
				failure = modifyFileError(loc, http.StatusConflict, "attachment_unavailable", "server.api.status.notFound")
				return
			}
			data, err := ro.loadModifyAttachment(ctx, att)
			if err != nil {
				if errors.Is(err, errModifyAttachmentMissing) || errors.Is(err, errModifyAttachmentCorrupt) {
					failure = modifyFileError(loc, http.StatusConflict, "attachment_corrupt", "server.api.modifyUpload.invalidRequest")
				} else {
					failure = err
				}
				return
			}
			files[i] = modifyReferenceFile{Summary: att.Summary(), Data: data}
			budget = append(budget, modifyBudgetFile{MIMEType: att.MIMEType, Bytes: att.Size})
			keys = append(keys, key)
		}

		markBytes := upload.MarkImageBytes
		if markBytes == 0 && len(upload.MarkImages) > 0 {
			computed, err := modifyMarkImageBytes(upload.MarkImages)
			if err != nil {
				failure = modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.invalidRequest"))
				return
			}
			markBytes = computed
		}
		if err := checkModifyUploadBudget(loc, len(upload.MarkImages), markBytes, budget); err != nil {
			failure = err
			return
		}
		if err := ro.checkModifyUploadQuotaLocked(ctx, ownerID, blobs); err != nil {
			failure = err
			return
		}

		if len(prepared) > 0 {
			unlockBlobs := ro.cfg.Store.LockBlobs(blobIDs...)
			stageErr := func() error {
				defer unlockBlobs()
				if _, err := ro.cfg.Store.QueueUnreferencedBlobs(ctx, blobIDs); err != nil {
					return err
				}
				cleanup = true
				for _, item := range prepared {
					if err := ro.putBlob(ctx, item.blobID, bytes.NewReader(item.file.Data)); err != nil {
						return err
					}
				}
				return ro.cfg.Store.StageAttachments(ctx, ownerID, artifactID, sessionID, rows, time.Now().UTC().Add(modifyAttachmentStagingTTL))
			}()
			if stageErr != nil {
				stageBlobs = blobIDs
				failure = stageErr
				return
			}
			stagedIDs = make([]string, 0, len(prepared))
			for _, item := range prepared {
				stagedIDs = append(stagedIDs, item.id)
			}
		}
		release = ro.modifyAttachments.reserve(keys)
	}()

	if failure != nil {
		if cleanup {
			ro.cleanupModifyBlobs(ctx, stageBlobs)
		}
		return nil, failure
	}
	if len(stagedIDs) > 0 {
		// The pre-write queue rows are no longer needed: staging references
		// these blobs now. The drain rechecks references and keeps the bytes.
		if err := ro.reclaimBlobs(context.WithoutCancel(ctx), blobIDs); err != nil {
			slog.WarnContext(ctx, "finish modify attachment staging queue", slog.String("err", err.Error()))
		}
	}
	return &modifyReferenceResolution{Files: files, StagedIDs: stagedIDs, Release: release}, nil
}

func (ro *Router) cleanupModifyBlobs(ctx context.Context, ids []string) {
	if len(ids) == 0 {
		return
	}
	cleanupCtx := context.WithoutCancel(ctx)
	if _, err := ro.cfg.Store.QueueUnreferencedBlobs(cleanupCtx, ids); err != nil {
		slog.WarnContext(cleanupCtx, "queue modify attachment cleanup", slog.String("err", err.Error()))
		return
	}
	if err := ro.reclaimBlobs(cleanupCtx, ids); err != nil {
		slog.WarnContext(cleanupCtx, "reclaim modify attachment cleanup", slog.String("err", err.Error()))
	}
}

// checkModifyUploadQuotaLocked mirrors beginStorageWriteProjected while the
// caller already holds the owner's storage lock.
func (ro *Router) checkModifyUploadQuotaLocked(ctx context.Context, ownerID int64, blobs map[string]int64) error {
	if !ro.cfg.Entitlements.Enforced || len(blobs) == 0 {
		return nil
	}
	allowance, err := ro.resolveAllowance(ctx, ownerID)
	if err != nil {
		return err
	}
	current, additional, err := ro.cfg.Store.ProjectStorageUsage(ctx, ownerID, blobs)
	if err != nil {
		return err
	}
	var size int64
	for _, n := range blobs {
		if n < 0 || n > math.MaxInt64-size {
			return fmt.Errorf("%s", messages.Text(messages.EnglishUS, "server.api.storagequota.invalidStorageWriteSize"))
		}
		size += n
	}
	if additional > math.MaxInt64-current || !allowance.Storage.Allows(current+additional) {
		return &storageQuotaError{
			LimitBytes: allowance.Storage.Bytes, UsageBytes: current,
			WriteBytes: size, AdditionalBytes: additional,
		}
	}
	return nil
}

// loadModifyAttachment reads one inventory record's bytes and revalidates the
// stored representation. It never returns a path, blob id or storage error.
func (ro *Router) loadModifyAttachment(ctx context.Context, att *store.Attachment) ([]byte, error) {
	if att == nil || att.Status == store.AttachmentUnavailable || att.BlobID == "" {
		return nil, errModifyAttachmentMissing
	}
	if att.Status != store.AttachmentStaged && att.Status != store.AttachmentSaved {
		return nil, errModifyAttachmentCorrupt
	}
	isImage := isModifyImageMIME(att.MIMEType)
	if !isImage && !isModifyTextMIME(att.MIMEType) {
		return nil, errModifyAttachmentCorrupt
	}
	limit := int64(maxModifyUploadTextBytes)
	if isImage {
		limit = maxAgentImageBytes
	}
	if att.Size <= 0 || att.Size > limit {
		return nil, errModifyAttachmentCorrupt
	}
	rc, err := ro.cfg.Blob.Get(ctx, att.BlobID)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errModifyAttachmentMissing
		}
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(rc, att.Size+1))
	_ = rc.Close()
	if readErr != nil {
		return nil, readErr
	}
	if int64(len(data)) != att.Size {
		return nil, errModifyAttachmentCorrupt
	}
	if isImage {
		if http.DetectContentType(data) != att.MIMEType {
			return nil, errModifyAttachmentCorrupt
		}
		prepared, err := inference.PrepareAttachmentImage(att.MIMEType, data)
		if err != nil || !bytes.Equal(prepared.Data, data) {
			return nil, errModifyAttachmentCorrupt
		}
	} else if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, errModifyAttachmentCorrupt
	}
	return data, nil
}

// ReleaseModifyStagedUploads discards named unaccepted staged uploads after a
// definite refusal or cancellation and drains the released blobs.
func (ro *Router) ReleaseModifyStagedUploads(ctx context.Context, ownerID int64, artifactID, sessionID string, ids []string) (int, error) {
	cleanupCtx := context.WithoutCancel(ctx)
	queued, err := ro.cfg.Store.ReleaseStagedAttachments(cleanupCtx, ownerID, artifactID, sessionID, ids)
	if err != nil {
		return 0, err
	}
	if len(queued) == 0 {
		return 0, nil
	}
	if err := ro.reclaimBlobs(cleanupCtx, queued); err != nil {
		return len(queued), err
	}
	return len(queued), nil
}

// ExpireModifyAttachmentStagingAtStartup releases expired staged uploads across
// all owners. Call it only before live sessions can reference staged files:
// there is deliberately no live-runtime expiry here until active sets can
// supply every protected ID.
func (ro *Router) ExpireModifyAttachmentStagingAtStartup(ctx context.Context, now time.Time) (int, error) {
	queued, err := ro.cfg.Store.ExpireAllStagedAttachments(ctx, now, nil)
	if err != nil {
		return 0, err
	}
	if len(queued) == 0 {
		return 0, nil
	}
	if err := ro.reclaimBlobs(context.WithoutCancel(ctx), queued); err != nil {
		return len(queued), err
	}
	return len(queued), nil
}

// modifyAttachmentPrincipalAllowed limits private file reads and removals to
// the owner's browser/operator session. Agent grants (including MCP), public
// visitors and any read-only principal are refused.
func modifyAttachmentPrincipalAllowed(ctx context.Context) bool {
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

func (ro *Router) getModifyAttachment(w http.ResponseWriter, r *http.Request) {
	loc := requestLocale(r)
	if !modifyAttachmentPrincipalAllowed(r.Context()) {
		writeError(w, http.StatusNotFound, messages.Text(loc, "server.api.status.notFound"))
		return
	}
	ownerID := ownerIDFromCtx(r.Context())
	artifactID := urlParamID(r, "artifactID")
	sessionID := urlParamID(r, "sessionID")
	attachmentID := urlParamID(r, "attachmentID")
	if validateModifyUploadID(attachmentID) != nil {
		ro.writeModifyFileError(w, r, modifyFileError(loc, http.StatusNotFound, "attachment_not_found", "server.api.status.notFound"))
		return
	}
	var (
		att  *store.Attachment
		data []byte
		err  error
	)
	func() {
		unlock := ro.cfg.Store.LockStorage(ownerID)
		defer unlock()
		att, err = ro.cfg.Store.GetAttachment(r.Context(), ownerID, artifactID, sessionID, attachmentID)
		if err != nil {
			return
		}
		if att == nil || att.Status == store.AttachmentUnavailable ||
			(att.Status != store.AttachmentStaged && att.Status != store.AttachmentSaved) {
			err = errModifyAttachmentMissing
			return
		}
		data, err = ro.loadModifyAttachment(r.Context(), att)
	}()
	if err != nil {
		switch {
		case errors.Is(err, errModifyAttachmentMissing):
			ro.writeModifyFileError(w, r, modifyFileError(loc, http.StatusNotFound, "attachment_not_found", "server.api.status.notFound"))
		case errors.Is(err, errModifyAttachmentCorrupt):
			ro.writeModifyFileError(w, r, modifyFileError(loc, http.StatusConflict, "attachment_corrupt", "server.api.modifyUpload.invalidRequest"))
		default:
			ro.writeModifyFileError(w, r, err)
		}
		return
	}
	disposition := "attachment"
	if isModifyImageMIME(att.MIMEType) {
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

func (ro *Router) deleteModifyAttachment(w http.ResponseWriter, r *http.Request) {
	if !modifyAttachmentPrincipalAllowed(r.Context()) {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.notFound"))
		return
	}
	result, err := ro.deleteModifyAttachmentScoped(r.Context(), ownerIDFromCtx(r.Context()),
		urlParamID(r, "artifactID"), urlParamID(r, "sessionID"), urlParamID(r, "attachmentID"))
	if err != nil {
		ro.writeModifyFileError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (ro *Router) deleteModifyAttachmentScoped(ctx context.Context, ownerID int64, artifactID, sessionID, attachmentID string) (modifyAttachmentDeleteResult, error) {
	var result modifyAttachmentDeleteResult
	var queued []string
	key := modifyAttachmentKey{
		OwnerID: ownerID, ArtifactID: artifactID, SessionID: sessionID, AttachmentID: attachmentID,
	}
	err := func() error {
		unlock := ro.cfg.Store.LockStorage(ownerID)
		defer unlock()
		if validateModifyUploadID(attachmentID) != nil {
			return store.ErrNotFound
		}
		att, err := ro.cfg.Store.GetAttachment(ctx, ownerID, artifactID, sessionID, attachmentID)
		if err != nil {
			return err
		}
		if att == nil {
			return store.ErrNotFound
		}
		if ro.modifyAttachments.reserved(key) {
			return fmt.Errorf("%w: reserved by an in-flight prompt", store.ErrAttachmentInUse)
		}
		if ro.cfg.Agent != nil {
			if session := ro.cfg.Agent.Get(ownerID, sessionID); session != nil &&
				session.ArtifactID() == artifactID && session.AttachmentState().Running {
				return fmt.Errorf("%w: conversation is running", store.ErrAttachmentInUse)
			}
		}
		if check := ro.modifyAttachments.useCheckFunc(); check != nil {
			used, err := check(ctx, att)
			if err != nil {
				return err
			}
			if used {
				return fmt.Errorf("%w: used by a live turn or pending save", store.ErrAttachmentInUse)
			}
		}
		switch att.Status {
		case store.AttachmentStaged:
			queued, err = ro.cfg.Store.ReleaseStagedAttachments(ctx, ownerID, artifactID, sessionID, []string{attachmentID})
			if err != nil {
				return err
			}
			result = modifyAttachmentDeleteResult{Attachment: att.Summary(), Deleted: true}
		case store.AttachmentSaved:
			queued, err = ro.cfg.Store.TombstoneAttachment(ctx, ownerID, artifactID, sessionID, attachmentID)
			if err != nil {
				return err
			}
			summary := att.Summary()
			summary.Unavailable = true
			result = modifyAttachmentDeleteResult{Attachment: summary, Deleted: false}
		case store.AttachmentUnavailable:
			queued, err = ro.cfg.Store.TombstoneAttachment(ctx, ownerID, artifactID, sessionID, attachmentID)
			if err != nil {
				return err
			}
			summary := att.Summary()
			summary.Unavailable = true
			result = modifyAttachmentDeleteResult{Attachment: summary, Deleted: false}
		default:
			return fmt.Errorf("modify attachment %s has unknown status %q", attachmentID, att.Status)
		}
		return nil
	}()
	if result.Attachment.ID != "" {
		if invalidate := ro.modifyAttachments.invalidator(); invalidate != nil {
			invalidate(ownerID, artifactID, sessionID, attachmentID)
		}
	}
	if err != nil {
		return modifyAttachmentDeleteResult{}, err
	}
	if len(queued) > 0 {
		if err := ro.reclaimBlobs(context.WithoutCancel(ctx), queued); err != nil {
			return result, err
		}
	}
	return result, nil
}
