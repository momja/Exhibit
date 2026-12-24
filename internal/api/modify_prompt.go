package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"strings"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/store"
)

// Private conversation attachments are opt-in for new sends (Exh-b81t).
// Reading and removing already-saved files stay available whatever this switch
// says; it only decides whether Modify may new-stage or send conversation
// files. New sends are default off while each provider path's lifecycle is
// verified (docs/deployment.md).
const envModifyAttachmentsEnabled = "MODIFY_ATTACHMENTS_ENABLED"

// ModifyAttachmentsFromEnv reads the opt-in switch with the shared fail-closed
// boolean parser: true/1/yes/on enable; an unset, false or unrecognized value
// disables and is logged by envBool.
func ModifyAttachmentsFromEnv() bool { return envBool(envModifyAttachmentsEnabled) }

func agentPromptIsMultipart(r *http.Request) bool {
	contentType := r.Header.Get("Content-Type")
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err == nil && strings.EqualFold(mediaType, "multipart/form-data") {
		return true
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(contentType)), "multipart/form-data")
}

func writeModifyPromptError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{
		"error": message,
		"code":  code,
	})
}

func writeModifyAttachmentChanged(w http.ResponseWriter, r *http.Request, state agent.AttachmentState) {
	summaries := state.Attachments
	if summaries == nil {
		summaries = []store.AttachmentSummary{}
	}
	writeJSON(w, http.StatusConflict, map[string]any{
		"error":               messages.Text(requestLocale(r), "server.api.modifyUpload.attachmentChanged"),
		"code":                "attachment_changed",
		"attachments":         summaries,
		"attachment_revision": state.AttachmentRevision,
	})
}

func agentPromptDescriptors(snippets []string) []string {
	descriptors := make([]string, 0, len(snippets))
	for _, descriptor := range snippets {
		if strings.TrimSpace(descriptor) == "" {
			continue
		}
		descriptors = append(descriptors, descriptor)
	}
	return descriptors
}

func (ro *Router) modifyPromptHeldTo(r *http.Request, s *agent.Session, expected *bool) func() error {
	if expected == nil {
		return nil
	}
	value := *expected
	return func() error {
		private, _, err := s.StatePrivate(ro.artifactPrivacyDefault(r.Context(), s))
		if err != nil {
			return fmt.Errorf("%w: %w", agent.ErrPrivacyUnknown, err)
		}
		if private != value {
			return agent.ErrPrivacyChanged
		}
		return nil
	}
}

func (ro *Router) writePromptSubmissionOutcome(w http.ResponseWriter, r *http.Request, s *agent.Session, result agent.SubmissionResult, err error) {
	if err != nil {
		if errors.Is(err, agent.ErrInvalidSubmissionID) || errors.Is(err, agent.ErrSubmissionConflict) || errors.Is(err, agent.ErrSubmissionCapacity) {
			writeSubmissionError(w, r, err)
			return
		}
		switch result.Status {
		case agent.SubmissionRefused, agent.SubmissionAccepted, agent.SubmissionDone,
			agent.SubmissionStopped, agent.SubmissionFailed, agent.SubmissionUnknown:
			writeSubmissionResult(w, r, s, result)
			return
		}
		writeSubmissionError(w, r, err)
		return
	}
	writeSubmissionResult(w, r, s, result)
}

func existingSubmissionReceipt(s *agent.Session, id string) bool {
	if s == nil || id == "" {
		return false
	}
	_, ticket := s.TicketState(id)
	if ticket.Status != agent.SubmissionUnknown {
		return true
	}
	return ticket.Sequence > 0
}

func modifyUploadSendsFiles(upload *modifyUpload) bool {
	return upload != nil && (len(upload.Files) > 0 || len(upload.References) > 0)
}

type modifyConversationSession interface {
	Modify() bool
}

// sessionIsModifyConversation reports whether this live session is a browser
// Modify conversation on an artifact. The runtime's explicit predicate is used
// when present; the artifact/device fallback covers sessions created before it.
func sessionIsModifyConversation(s *agent.Session) bool {
	if s == nil || s.ArtifactID() == "" || s.OnAnyDevice() {
		return false
	}
	if modify, ok := any(s).(modifyConversationSession); ok {
		return modify.Modify()
	}
	return true
}

func (ro *Router) writeModifyResolutionError(w http.ResponseWriter, r *http.Request, s *agent.Session, submissionID string, fingerprint [32]byte, err error) {
	loc := requestLocale(r)
	var uploadErr *modifyUploadError
	if errors.As(err, &uploadErr) {
		status := uploadErr.Status
		if status == 0 {
			status = http.StatusBadRequest
		}
		refusal := agent.SubmissionRefusal{Status: status, Code: uploadErr.Code, Message: uploadErr.Message}
		ro.writeSubmissionRefusal(w, r, s, submissionID, fingerprint, refusal)
		return
	}
	var quota *storageQuotaError
	if errors.As(err, &quota) {
		refusal := agent.SubmissionRefusal{
			Status:  http.StatusRequestEntityTooLarge,
			Code:    "storage_quota_exceeded",
			Message: quota.message(loc),
		}
		ro.writeSubmissionRefusal(w, r, s, submissionID, fingerprint, refusal)
		return
	}
	switch {
	case errors.Is(err, store.ErrAttachmentInUse):
		ro.writeSubmissionRefusal(w, r, s, submissionID, fingerprint, agent.SubmissionRefusal{
			Status: http.StatusConflict, Code: "attachment_in_use",
			Message: messages.Text(loc, "server.agent.changeRunning"),
		})
	case errors.Is(err, store.ErrNotFound):
		ro.writeSubmissionRefusal(w, r, s, submissionID, fingerprint, agent.SubmissionRefusal{
			Status: http.StatusNotFound, Code: "attachment_not_found",
			Message: messages.Text(loc, "server.api.status.notFound"),
		})
	case errors.Is(err, store.ErrInvalidAttachment):
		ro.writeSubmissionRefusal(w, r, s, submissionID, fingerprint, agent.SubmissionRefusal{
			Status: http.StatusBadRequest, Code: "invalid_attachment",
			Message: messages.Text(loc, "server.api.modifyUpload.invalidRequest"),
		})
	default:
		serverError(w, r, "resolve modify attachment", err)
	}
}

func (ro *Router) releaseRefusedModifyStaged(ctx context.Context, ownerID int64, artifactID, sessionID string, resolved *modifyReferenceResolution) {
	if resolved == nil || len(resolved.StagedIDs) == 0 {
		return
	}
	if _, err := ro.ReleaseModifyStagedUploads(ctx, ownerID, artifactID, sessionID, resolved.StagedIDs); err != nil {
		slog.WarnContext(context.WithoutCancel(ctx), "release refused modify attachment upload",
			slog.String("session_id", sessionID), slog.String("err", err.Error()))
	}
}

func modifySubmissionShouldReleaseStaged(resolved *modifyReferenceResolution, result agent.SubmissionResult, err error) bool {
	if resolved == nil || len(resolved.StagedIDs) == 0 {
		return false
	}
	if result.Replayed {
		return true
	}
	if errors.Is(err, agent.ErrSubmissionConflict) || errors.Is(err, agent.ErrInvalidSubmissionID) || errors.Is(err, agent.ErrSubmissionCapacity) {
		return true
	}
	switch result.Status {
	case agent.SubmissionRefused, "":
		return true
	default:
		return false
	}
}

func (ro *Router) agentPromptMultipart(w http.ResponseWriter, r *http.Request, s *agent.Session, idleOnly bool) {
	loc := requestLocale(r)
	submissionID := r.Header.Get(agentSubmissionIDHeader)
	if submissionID == "" {
		writeModifyPromptError(w, http.StatusBadRequest, "submission_required", messages.Text(loc, "server.api.modifyUpload.submissionRequired"))
		return
	}
	if !agent.ValidSubmissionID(submissionID) {
		writeError(w, http.StatusBadRequest, agent.ErrInvalidSubmissionID.Error())
		return
	}
	if !idleOnly {
		writeModifyPromptError(w, http.StatusBadRequest, "idle_required", messages.Text(loc, "server.api.modifyUpload.idleRequired"))
		return
	}
	if r.URL.Query().Get("stream_id") == "" {
		writeModifyPromptError(w, http.StatusBadRequest, "stream_required", messages.Text(loc, "server.api.modifyUpload.streamRequired"))
		return
	}
	if _, ok := agentStreamCursor(w, r, s); !ok {
		return
	}
	if s.ArtifactID() == "" {
		writeModifyPromptError(w, http.StatusBadRequest, "artifact_required", messages.Text(loc, "server.api.modifyUpload.artifactRequired"))
		return
	}
	if !sessionIsModifyConversation(s) {
		writeModifyPromptError(w, http.StatusForbidden, "modify_required", messages.Text(loc, "server.api.modifyUpload.modifyRequired"))
		return
	}
	ownerID := ownerIDFromCtx(r.Context())
	artifact, err := ro.cfg.Store.GetArtifact(r.Context(), ownerID, s.ArtifactID())
	if err != nil {
		serverError(w, r, "get artifact for modify upload", err)
		return
	}
	if artifact == nil {
		writeModifyPromptError(w, http.StatusBadRequest, "artifact_required", messages.Text(loc, "server.api.modifyUpload.artifactRequired"))
		return
	}

	upload, err := parseModifyUpload(r, loc)
	if err != nil {
		writeModifyUploadError(w, r, err)
		return
	}
	fingerprint := upload.Fingerprint
	refusalFn := ro.submissionPromptRefusal(r, s)
	descriptors := agentPromptDescriptors(upload.Request.Snippets)

	// Replay a known receipt before validating the live selection or staging
	// new bytes, so an exact retry returns the original outcome without
	// writing duplicate inventory rows or blob bytes.
	if existingSubmissionReceipt(s, submissionID) {
		result, err := s.PromptWithReferences(r.Context(), submissionID, fingerprint, idleOnly, nil,
			upload.Request.Message, upload.MarkImages, descriptors, upload.Request.TimeZone, refusalFn, nil)
		ro.writePromptSubmissionOutcome(w, r, s, result, err)
		return
	}

	refuse := func(status int, code, message string) {
		ro.writeSubmissionRefusal(w, r, s, submissionID, fingerprint, agent.SubmissionRefusal{
			Status: status, Code: code, Message: message,
		})
	}
	if !ro.cfg.ModifyAttachmentsEnabled && modifyUploadSendsFiles(upload) {
		refuse(http.StatusForbidden, "attachments_disabled", messages.Text(loc, "server.api.modifyUpload.attachmentsDisabled"))
		return
	}
	state := s.AttachmentState()
	if upload.Revision != state.AttachmentRevision {
		refuse(http.StatusConflict, "attachment_changed", messages.Text(loc, "server.api.modifyUpload.attachmentChanged"))
		return
	}

	req := upload.Request
	if req.ConnectionID != "" {
		// Access may have changed while the draft was open. Resolve the
		// attachment against the session's own artifact at send time.
		app, err := ro.promptConnection(r.Context(), ownerID, s.ArtifactID(), req.ConnectionID)
		if err != nil {
			serverError(w, r, "check message connection", err)
			return
		}
		if app == "" {
			ro.writeSubmissionRefusal(w, r, s, submissionID, fingerprint, agent.SubmissionRefusal{
				Status:  http.StatusBadRequest,
				Message: messages.Text(loc, "server.api.agentprompt.connectionUnavailable"),
			})
			return
		}
		req.Message = agent.WithConnectionNotice(req.Message, app)
	}
	descriptors = agentPromptDescriptors(req.Snippets)

	resolved, err := ro.resolveModifyUploadReferences(r.Context(), loc, ownerID, s.ArtifactID(), s.ID, upload)
	if err != nil {
		ro.writeModifyResolutionError(w, r, s, submissionID, fingerprint, err)
		return
	}
	released := false
	releaseResolution := func() {
		if !released {
			released = true
			resolved.Release()
		}
	}
	defer releaseResolution()

	files := make([]agent.ReferenceFile, len(resolved.Files))
	for i, file := range resolved.Files {
		files[i] = agent.ReferenceFile{Summary: file.Summary, Data: file.Data}
	}
	refs := &agent.ReferenceSet{Revision: upload.Revision, Files: files}
	heldTo := ro.modifyPromptHeldTo(r, s, req.ExpectPrivateState)
	result, promptErr := s.PromptWithReferences(r.Context(), submissionID, fingerprint, idleOnly, heldTo,
		req.Message, upload.MarkImages, descriptors, req.TimeZone, refusalFn, refs)
	if modifySubmissionShouldReleaseStaged(resolved, result, promptErr) {
		ro.releaseRefusedModifyStaged(r.Context(), ownerID, s.ArtifactID(), s.ID, resolved)
	}
	releaseResolution()
	ro.writePromptSubmissionOutcome(w, r, s, result, promptErr)
}
