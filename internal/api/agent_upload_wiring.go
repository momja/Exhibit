package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/store"
)

// Private conversation attachment API wiring (Exh-b81t).
//
// The parsing, validation, staging, lifecycle and byte-resolution helpers live
// in agent_upload.go and agent_upload_lifecycle.go. This file connects them to
// the live prompt route, the authenticated attachment GET/DELETE routes, the
// History projections and the abandoned-staging janitor.

// agentPromptDelivery reports what one unique prompt delivery attempt did
// with its accepted turn. A replay or duplicate waiter never calls deliver
// again; it reconciles against the original turn identity and fresh runtime
// outcome instead.
type agentPromptDelivery struct {
	turnID                    string
	deliveryCouldHaveOccurred bool
}

func (ro *Router) deliverAgentPrompt(w http.ResponseWriter, r *http.Request, s *agent.Session, upload *agentPromptUpload, idleOnly bool) (delivery agentPromptDelivery) {
	loc := requestLocale(r)
	ctx := r.Context()
	ownerID := ownerIDFromCtx(ctx)
	artifactID := s.ArtifactID()
	sessionID := s.ID
	req := upload.Request

	activeState := s.ActiveAttachments()
	inheritedIDs := make([]string, 0, len(activeState.Attachments))
	for _, summary := range activeState.Attachments {
		inheritedIDs = append(inheritedIDs, summary.ID)
	}
	hasFiles := len(upload.Files) > 0
	selection := upload.Selection

	if artifactID == "" && (hasFiles || selection.Specified || upload.AttachmentRevisionSet) {
		ro.writeAgentUploadError(w, r, newAgentUploadError(http.StatusBadRequest, "artifact_required",
			messages.Text(loc, "server.api.agentUpload.artifactRequired"), nil))
		return
	}
	if !ro.cfg.ModifyAttachmentsEnabled {
		sendsFiles := hasFiles || (!selection.Specified && len(inheritedIDs) > 0) ||
			(selection.Specified && len(selection.IDs) > 0)
		if sendsFiles {
			ro.writeAgentUploadError(w, r, newAgentUploadError(http.StatusForbidden, "attachments_disabled",
				messages.Text(loc, "server.api.agentUpload.attachmentsDisabled"), nil))
			return
		}
	}
	if !selection.Specified && !upload.AttachmentRevisionSet && len(inheritedIDs) > 0 {
		ro.writeAgentAttachmentChanged(w, r, activeState, true)
		return
	}
	if upload.AttachmentRevisionSet && uint64(upload.AttachmentRevision) != activeState.AttachmentRevision {
		ro.writeAgentAttachmentChanged(w, r, activeState, false)
		return
	}

	if req.ConnectionID != "" {
		// Access may have changed while the draft was open. Resolve the
		// attachment against the session's own artifact at send time.
		app, err := ro.promptConnection(ctx, ownerID, artifactID, req.ConnectionID)
		if err != nil {
			serverError(w, r, "check message connection", err)
			return
		}
		if app == "" {
			writeError(w, http.StatusBadRequest, messages.Text(loc, "server.api.agentprompt.connectionUnavailable"))
			return
		}
		req.Message = agent.WithConnectionNotice(req.Message, app)
	}
	descriptors := make([]string, 0, len(req.Snippets))
	for _, descriptor := range req.Snippets {
		if strings.TrimSpace(descriptor) == "" {
			continue
		}
		descriptors = append(descriptors, descriptor)
	}

	useAttachments := upload.Multipart || hasFiles || selection.Specified ||
		upload.AttachmentRevisionSet || len(inheritedIDs) > 0
	var stagedIDs []string
	releaseStaged := func() {
		if len(stagedIDs) == 0 {
			return
		}
		if _, err := ro.releaseAgentUploadStaging(ctx, ownerID, artifactID, sessionID, stagedIDs); err != nil {
			slog.WarnContext(context.WithoutCancel(ctx), "release refused attachment upload",
				slog.String("session_id", sessionID), slog.String("err", err.Error()))
		}
	}

	if hasFiles {
		if protected, err := ro.expireAgentAttachmentStagingForOwner(ctx, ownerID, time.Now()); err != nil {
			slog.WarnContext(ctx, "expire abandoned attachment staging", slog.String("err", err.Error()))
		} else if protected > 0 {
			slog.InfoContext(ctx, "released abandoned attachment staging", slog.Int("count", protected))
		}
		staged, err := ro.stageAgentUploadFiles(ctx, ownerID, artifactID, sessionID, upload.Files)
		if err != nil {
			ro.writeAgentUploadError(w, r, err)
			return
		}
		stagedIDs = make([]string, 0, len(staged))
		for _, item := range staged {
			stagedIDs = append(stagedIDs, item.ID)
		}
	}

	var resolvedFiles []resolvedAgentAttachment
	if useAttachments || hasFiles || len(inheritedIDs) > 0 {
		var releaseReservations func()
		var err error
		resolvedFiles, releaseReservations, err = ro.resolveAndReserveAgentAttachmentFiles(ctx, resolveAgentAttachmentsInput{
			Locale: loc, OwnerID: ownerID, ArtifactID: artifactID, SessionID: sessionID,
			Selection: selection, InheritedIDs: inheritedIDs, NewIDs: stagedIDs,
			MarkImages: upload.MarkImages, MarkImageBytes: upload.MarkImageBytes,
		})
		if err != nil {
			releaseStaged()
			ro.writeAgentUploadError(w, r, err)
			return
		}
		defer releaseReservations()
	}

	var admission agent.ResolvedAttachmentSet
	if useAttachments {
		turnID := uuid.NewString()
		delivery.turnID = turnID
		resolved := make([]agent.ResolvedAttachment, 0, len(resolvedFiles))
		for _, file := range resolvedFiles {
			resolved = append(resolved, agent.ResolvedAttachment{
				ID: file.ID, Name: file.Name, MimeType: file.MimeType, Size: file.Size, Data: file.Data,
			})
		}
		var expected *uint64
		if upload.AttachmentRevisionSet {
			revision := uint64(upload.AttachmentRevision)
			expected = &revision
		}
		// Only a pure inherited follow-up is compact in History. When omitted
		// attachment_ids also append new files, the turn is explicit so every
		// attachment keeps its owner controls on that message.
		inherited := !selection.Specified && len(inheritedIDs) > 0 && !hasFiles
		admission = agent.AttachmentAdmission{
			TurnID:           turnID,
			SubmissionID:     upload.SubmissionID,
			Attachments:      resolved,
			Inherited:        inherited,
			ExpectedRevision: expected,
		}
	}

	send := func() error {
		if admission != nil {
			if idleOnly {
				return s.PromptIdleAttachments(ctx, req.Message, upload.MarkImages, descriptors, req.TimeZone, admission)
			}
			return s.PromptAttachments(ctx, req.Message, upload.MarkImages, descriptors, req.TimeZone, admission)
		}
		if idleOnly {
			return s.PromptIdle(ctx, req.Message, upload.MarkImages, descriptors, req.TimeZone)
		}
		return s.Prompt(ctx, req.Message, upload.MarkImages, descriptors, req.TimeZone)
	}
	if req.ExpectPrivateState != nil {
		expectedPrivate := *req.ExpectPrivateState
		send = func() error {
			if admission != nil {
				return s.PromptHeldToAttachments(ctx, expectedPrivate, ro.artifactPrivacyDefault(ctx, s),
					idleOnly, req.Message, upload.MarkImages, descriptors, req.TimeZone, admission)
			}
			return s.PromptHeldTo(ctx, expectedPrivate, ro.artifactPrivacyDefault(ctx, s),
				idleOnly, req.Message, upload.MarkImages, descriptors, req.TimeZone)
		}
	}

	if err := send(); err != nil {
		definite := agentPromptRefusalDefinite(err)
		delivery.deliveryCouldHaveOccurred = !definite
		if definite {
			releaseStaged()
		}
		switch {
		case errors.Is(err, agent.ErrPrivacyUnknown):
			serverError(w, r, "read agent saved-data privacy", err)
			return
		case errors.Is(err, agent.ErrPrivacyChanged):
			private, revision, err := ro.sessionPrivacy(ctx, s)
			if err != nil {
				serverError(w, r, "read agent saved-data privacy", err)
				return
			}
			writePrivacyChanged(w, r, private, revision)
			return
		case errors.Is(err, agent.ErrAttachmentsChanged):
			ro.writeAgentAttachmentChanged(w, r, s.ActiveAttachments(), false)
			return
		case errors.Is(err, agent.ErrAttachmentGuardRefused):
			ro.writeAgentUploadError(w, r, newAgentUploadError(http.StatusUnprocessableEntity, "attachment_guard_refused",
				messages.Text(loc, "server.api.agentUpload.attachmentGuardRefused"), err))
			return
		case errors.Is(err, agent.ErrAttachmentStoppedBeforeAcceptance):
			ro.writeAgentUploadError(w, r, newAgentUploadError(http.StatusConflict, "attachment_stopped",
				messages.Text(loc, "server.api.agentUpload.attachmentStopped"), err))
			return
		case errors.Is(err, agent.ErrAttachmentInputUnavailable):
			ro.writeAgentUploadError(w, r, newAgentUploadError(http.StatusUnprocessableEntity, "attachment_input_unavailable",
				messages.Text(loc, "server.api.agentUpload.attachmentInputUnavailable"), err))
			return
		case errors.Is(err, agent.ErrPromptInputUnavailable):
			writeError(w, http.StatusUnprocessableEntity, messages.Text(loc, "server.api.agent.promptInputUnavailable"))
			return
		case errors.Is(err, agent.ErrQuestionPending):
			writeError(w, http.StatusConflict, messages.Text(loc, "server.agent.answerQuestions"))
			return
		case errors.Is(err, agent.ErrPermissionPending):
			writeError(w, http.StatusConflict, messages.Text(loc, "server.agent.reviewPermission"))
			return
		case errors.Is(err, agent.ErrThemePending):
			writeError(w, http.StatusConflict, messages.Text(loc, "server.agent.chooseTheme"))
			return
		case errors.Is(err, agent.ErrConnectorPending):
			writeError(w, http.StatusConflict, messages.Text(loc, "server.agent.reviewConnection"))
			return
		case errors.Is(err, agent.ErrInteractionStopping), errors.Is(err, agent.ErrPromptWhileRunning):
			writeError(w, http.StatusConflict, messages.Text(loc, "server.agent.changeRunning"))
			return
		}
		var refusal *agent.CapRefusal
		if errors.As(err, &refusal) {
			writeError(w, http.StatusTooManyRequests, refusal.Message())
			return
		}
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	delivery.deliveryCouldHaveOccurred = true
	if len(stagedIDs) > 0 && s.PromptBlockedByGuardrail() {
		// A guardrail refusal returns an accepted prompt response so the
		// stream can show the fixed notice, but it never accepted the files:
		// release this request's staged rows now.
		releaseStaged()
	}
	accepted := map[string]any{"accepted": true}
	if delivery.turnID != "" {
		accepted["turn_id"] = delivery.turnID
	}
	writeJSON(w, http.StatusAccepted, accepted)
	return delivery
}

// agentPromptRefusalDefinite separates failures before Pi could have accepted
// the user message (safe to release staged rows now) from an uncertain send
// that may yet settle and persist. Uncertain rows stay staged and protected
// until expiry.
func agentPromptRefusalDefinite(err error) bool {
	if err == nil {
		return false
	}
	for _, sentinel := range []error{
		agent.ErrPrivacyUnknown, agent.ErrPrivacyChanged, agent.ErrAttachmentsChanged,
		agent.ErrAttachmentGuardRefused, agent.ErrAttachmentStoppedBeforeAcceptance,
		agent.ErrAttachmentInputUnavailable, agent.ErrPromptInputUnavailable,
		agent.ErrQuestionPending, agent.ErrPermissionPending, agent.ErrConnectorPending,
		agent.ErrInteractionStopping, agent.ErrPromptWhileRunning,
	} {
		if errors.Is(err, sentinel) {
			return true
		}
	}
	var refusal *agent.CapRefusal
	if errors.As(err, &refusal) {
		return true
	}
	text := err.Error()
	switch {
	case strings.Contains(text, "write to pi: context canceled"),
		strings.Contains(text, "write to pi: context deadline exceeded"):
		return true // the context was already done before any write
	case strings.Contains(text, "timed out waiting for pi response"),
		strings.Contains(text, "agent process exited"),
		strings.Contains(text, "write to pi:"),
		errors.Is(err, context.Canceled),
		errors.Is(err, context.DeadlineExceeded):
		return false // a write may have landed; keep staged bytes until settle/expiry
	case strings.Contains(text, "prompt rejected:"),
		strings.Contains(text, "agent session closed"),
		strings.Contains(text, "invalid time zone"),
		strings.Contains(text, "one-shot session only accepts"),
		strings.Contains(text, "another attachment set is already pending"):
		return true
	}
	return true
}

func (ro *Router) writeAgentAttachmentChanged(w http.ResponseWriter, r *http.Request, state agent.ActiveAttachmentState, revisionRequired bool) {
	summaries := state.Attachments
	if summaries == nil {
		summaries = []agent.AttachmentSummary{}
	}
	message := messages.Text(requestLocale(r), "server.api.agentUpload.attachmentChanged")
	if revisionRequired {
		message = messages.Text(requestLocale(r), "server.api.agentUpload.attachmentRevisionRequired")
	}
	writeJSON(w, http.StatusConflict, map[string]any{
		"error":               message,
		"code":                "attachment_changed",
		"attachments":         summaries,
		"attachment_revision": state.AttachmentRevision,
	})
}

func (ro *Router) overlayAgentAttachmentMessages(ctx context.Context, ownerID int64, artifactID, sessionID string, messages []agent.TranscriptMessage) ([]agent.TranscriptMessage, error) {
	if artifactID == "" || sessionID == "" {
		return messages, nil
	}
	turns, err := ro.cfg.Store.ListAttachmentTurns(ctx, ownerID, artifactID, sessionID)
	if err != nil {
		return nil, err
	}
	return applyAgentAttachmentTurns(messages, turns), nil
}

// applyAgentAttachmentTurns overlays the store's authoritative turn bindings
// (including tombstoned unavailable markers) onto any projection of a stored
// or live transcript prefix. Unmatched messages, including live-only rows not
// yet saved, are left untouched.
func applyAgentAttachmentTurns(messages []agent.TranscriptMessage, turns []store.AttachmentTurn) []agent.TranscriptMessage {
	if len(turns) == 0 || len(messages) == 0 {
		return messages
	}
	byTurn := make(map[string]store.AttachmentTurn, len(turns))
	for _, turn := range turns {
		if turn.TurnID != "" {
			byTurn[turn.TurnID] = turn
		}
	}
	if len(byTurn) == 0 {
		return messages
	}
	out := append([]agent.TranscriptMessage(nil), messages...)
	for i := range out {
		turn, ok := byTurn[out[i].TurnID]
		if !ok {
			continue
		}
		summaries := make([]agent.AttachmentSummary, 0, len(turn.Attachments))
		for _, summary := range turn.Attachments {
			summaries = append(summaries, agent.AttachmentSummary{
				ID: summary.ID, Name: summary.Name, MimeType: summary.MIMEType,
				Size: summary.Size, Unavailable: summary.Unavailable,
			})
		}
		out[i].Attachments = summaries
		out[i].TurnID = turn.TurnID
		out[i].Inherited = turn.Inherited
	}
	return out
}

func (ro *Router) agentAttachmentUseCheck(ownerID int64, artifactID, sessionID string) agentAttachmentUseCheck {
	return func(_ context.Context, attachment *store.Attachment) (bool, error) {
		if ro.cfg.Agent == nil || attachment == nil {
			return false, nil
		}
		return ro.cfg.Agent.AttachmentInUse(ownerID, artifactID, sessionID, attachment.ID), nil
	}
}

func (ro *Router) markAgentAttachmentUnavailable(ownerID int64, artifactID, sessionID, attachmentID string) {
	if ro.cfg.Agent == nil {
		return
	}
	session := ro.cfg.Agent.Get(ownerID, sessionID)
	if session == nil || session.ArtifactID() != artifactID {
		return
	}
	session.MarkAttachmentsUnavailable([]string{attachmentID})
}

func (ro *Router) expireAgentAttachmentStagingForOwner(ctx context.Context, ownerID int64, now time.Time) (int, error) {
	var protected []string
	if ro.cfg.Agent != nil {
		protected = ro.cfg.Agent.ProtectedAttachmentIDs(ownerID)
	}
	return ro.expireAgentAttachmentStaging(ctx, ownerID, now, protected)
}

// ExpireAbandonedAgentAttachmentStaging sweeps staged uploads across owners
// whose leases elapsed, protecting every live session's active and pending
// sets. It is exported for the startup/periodic maintenance worker and tests.
func (ro *Router) ExpireAbandonedAgentAttachmentStaging(ctx context.Context, now time.Time) (int, error) {
	var protected []string
	if ro.cfg.Agent != nil {
		protected = ro.cfg.Agent.AllProtectedAttachmentIDs()
	}
	return ro.expireAllAgentAttachmentStaging(ctx, now, protected)
}

// StartAgentAttachmentMaintenance runs the abandoned-staging janitor at
// startup and once per minute until ctx ends. Cleanup stays on even when the
// opt-in upload switch is off, so staged bytes from an earlier enabled run are
// still reclaimed.
func (ro *Router) StartAgentAttachmentMaintenance(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		ro.sweepAgentAttachmentStaging(ctx, time.Now())
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				ro.sweepAgentAttachmentStaging(ctx, now)
			}
		}
	}()
}

func (ro *Router) sweepAgentAttachmentStaging(ctx context.Context, now time.Time) {
	ro.pruneDeadAgentSubmissions()
	count, err := ro.ExpireAbandonedAgentAttachmentStaging(ctx, now)
	if err != nil {
		slog.WarnContext(ctx, "expire abandoned attachment staging failed", slog.String("err", err.Error()))
		return
	}
	if count > 0 {
		slog.InfoContext(ctx, "expired abandoned attachment staging", slog.Int("count", count))
	}
}
