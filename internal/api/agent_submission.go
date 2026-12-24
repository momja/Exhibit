package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/store"
)

const (
	agentSubmissionIDHeader       = "X-Exhibit-Submission-ID"
	agentSubmissionStatusHeader   = "X-Exhibit-Submission-Status"
	agentSubmissionReplayedHeader = "X-Exhibit-Submission-Replayed"
)

func agentPromptFingerprint(idleOnly bool, req agentPromptRequest) [32]byte {
	hash := sha256.New()
	_ = json.NewEncoder(hash).Encode(struct {
		IdleOnly bool
		Request  agentPromptRequest
	}{idleOnly, req})
	var out [32]byte
	copy(out[:], hash.Sum(nil))
	return out
}

func (ro *Router) submissionPromptRefusal(r *http.Request, s *agent.Session) func(error) agent.SubmissionRefusal {
	loc := requestLocale(r)
	return func(err error) agent.SubmissionRefusal {
		switch {
		case errors.Is(err, agent.ErrPrivacyUnknown):
			return agent.SubmissionRefusal{Status: http.StatusInternalServerError, Message: messages.Text(loc, "server.api.artifacts.requestFailed")}
		case errors.Is(err, agent.ErrPrivacyChanged):
			private, revision, perr := ro.sessionPrivacy(r.Context(), s)
			if perr != nil {
				return agent.SubmissionRefusal{Status: http.StatusInternalServerError, Message: messages.Text(loc, "server.api.artifacts.requestFailed")}
			}
			return agent.SubmissionRefusal{
				Status:          http.StatusConflict,
				Code:            "privacy_changed",
				Message:         messages.Text(loc, "server.api.agent.privacyChanged"),
				PrivateState:    &private,
				PrivacyRevision: revision,
			}
		case errors.Is(err, agent.ErrQuestionPending):
			return agent.SubmissionRefusal{Status: http.StatusConflict, Message: messages.Text(loc, "server.agent.answerQuestions")}
		case errors.Is(err, agent.ErrPermissionPending):
			return agent.SubmissionRefusal{Status: http.StatusConflict, Message: messages.Text(loc, "server.agent.reviewPermission")}
		case errors.Is(err, agent.ErrThemePending):
			return agent.SubmissionRefusal{Status: http.StatusConflict, Message: messages.Text(loc, "server.agent.chooseTheme")}
		case errors.Is(err, agent.ErrConnectorPending):
			return agent.SubmissionRefusal{Status: http.StatusConflict, Message: messages.Text(loc, "server.agent.reviewConnection")}
		case errors.Is(err, agent.ErrPromptBlocked):
			return agent.SubmissionRefusal{Status: http.StatusUnprocessableEntity, Message: agent.GuardrailBlockedReply}
		case errors.Is(err, agent.ErrAttachmentsChanged):
			return agent.SubmissionRefusal{
				Status:  http.StatusConflict,
				Code:    "attachment_changed",
				Message: messages.Text(loc, "server.api.modifyUpload.attachmentChanged"),
			}
		case errors.Is(err, agent.ErrInvalidReference):
			return agent.SubmissionRefusal{Status: http.StatusBadRequest, Code: "invalid_attachment", Message: err.Error()}
		case errors.Is(err, agent.ErrReferencePending):
			return agent.SubmissionRefusal{
				Status:  http.StatusConflict,
				Code:    "attachment_pending",
				Message: messages.Text(loc, "server.api.modifyUpload.attachmentPending"),
			}
		case errors.Is(err, agent.ErrReferenceFailed):
			return agent.SubmissionRefusal{
				Status:  http.StatusConflict,
				Code:    "attachment_failed",
				Message: messages.Text(loc, "server.api.modifyUpload.attachmentFailed"),
			}
		case errors.Is(err, agent.ErrSubmissionStopped):
			return agent.SubmissionRefusal{Status: http.StatusConflict, Message: err.Error()}
		case errors.Is(err, agent.ErrInteractionStopping), errors.Is(err, agent.ErrPromptWhileRunning):
			return agent.SubmissionRefusal{Status: http.StatusConflict, Message: messages.Text(loc, "server.agent.changeRunning")}
		}
		var capRefusal *agent.CapRefusal
		if errors.As(err, &capRefusal) {
			return agent.SubmissionRefusal{Status: http.StatusTooManyRequests, Message: capRefusal.Message()}
		}
		return agent.SubmissionRefusal{Status: http.StatusBadGateway, Message: messages.Text(loc, "server.agent.platformFailure")}
	}
}

func (ro *Router) writeSubmissionRefusal(w http.ResponseWriter, r *http.Request, s *agent.Session, id string, fingerprint [32]byte, refusal agent.SubmissionRefusal) {
	result, err := s.RefuseSubmission(id, fingerprint, refusal)
	if err != nil {
		writeSubmissionError(w, r, err)
		return
	}
	writeSubmissionResult(w, r, s, result)
}

func writeSubmissionResult(w http.ResponseWriter, r *http.Request, s *agent.Session, result agent.SubmissionResult) {
	switch result.Status {
	case agent.SubmissionRefused:
		writeSubmissionRefusalResult(w, r, s, result)
	case agent.SubmissionAccepted, agent.SubmissionDone, agent.SubmissionStopped, agent.SubmissionFailed:
		setSubmissionHeaders(w, result.Status, result.Replayed)
		writeJSON(w, http.StatusAccepted, map[string]bool{"accepted": true})
	default:
		setSubmissionHeaders(w, result.Status, result.Replayed)
		writeError(w, http.StatusServiceUnavailable, messages.Text(requestLocale(r), "server.agent.platformFailure"))
	}
}

func writeSubmissionRefusalResult(w http.ResponseWriter, r *http.Request, s *agent.Session, result agent.SubmissionResult) {
	setSubmissionHeaders(w, agent.SubmissionRefused, result.Replayed)
	refusal := result.Refusal
	if refusal == nil {
		refusal = &agent.SubmissionRefusal{Status: http.StatusConflict, Message: messages.Text(requestLocale(r), "server.agent.platformFailure")}
	}
	status := refusal.Status
	if status == 0 {
		status = http.StatusConflict
	}
	body := map[string]any{"error": refusal.Message}
	if refusal.Code != "" {
		body["code"] = refusal.Code
	}
	if refusal.Code == "privacy_changed" && refusal.PrivateState != nil {
		body["private_state"] = *refusal.PrivateState
		body["privacy_revision"] = refusal.PrivacyRevision
	}
	if refusal.Code == "attachment_changed" && s != nil {
		state := s.AttachmentState()
		summaries := state.Attachments
		if summaries == nil {
			summaries = []store.AttachmentSummary{}
		}
		body["attachments"] = summaries
		body["attachment_revision"] = state.AttachmentRevision
	}
	w.Header().Set("X-Exhibit-Error", "true")
	writeJSON(w, status, body)
}

func writeSubmissionError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, agent.ErrInvalidSubmissionID):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, agent.ErrSubmissionConflict):
		setSubmissionHeaders(w, agent.SubmissionRefused, false)
		w.Header().Set("X-Exhibit-Error", "true")
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": agent.ErrSubmissionConflict.Error(),
			"code":  "submission_conflict",
		})
	case errors.Is(err, agent.ErrSubmissionCapacity):
		setSubmissionHeaders(w, agent.SubmissionRefused, false)
		writeError(w, http.StatusServiceUnavailable, err.Error())
	default:
		writeError(w, http.StatusBadGateway, messages.Text(requestLocale(r), "server.agent.platformFailure"))
	}
}

func setSubmissionHeaders(w http.ResponseWriter, status string, replayed bool) {
	if status != "" {
		w.Header().Set(agentSubmissionStatusHeader, status)
	}
	if replayed {
		w.Header().Set(agentSubmissionReplayedHeader, "true")
	}
}

// durableSubmissionAccepted answers whether a submission id already has an
// accepted user entry in this owner's saved conversation. It is only consulted
// when a reconnect names submission_id and stream_id but no matching live
// process exists, so it is scoped to the owner, the artifact when known, and
// the original conversation id; another owner's or conversation's entry answers
// false, as does an unknown id.
func (ro *Router) durableSubmissionAccepted(ctx context.Context, ownerID int64, artifactID, sessionID, submissionID string) (bool, error) {
	if artifactID != "" {
		return ro.transcriptAcceptedSubmission(ctx, ownerID, artifactID, sessionID, submissionID)
	}
	const pageSize = 100
	for offset := 0; ; {
		artifacts, err := ro.cfg.Store.ListArtifacts(ctx, store.ListOptions{OwnerID: ownerID, Limit: pageSize, Offset: offset})
		if err != nil {
			return false, err
		}
		for _, artifact := range artifacts {
			ok, err := ro.transcriptAcceptedSubmission(ctx, ownerID, artifact.ID, sessionID, submissionID)
			if err != nil {
				return false, err
			}
			if ok {
				return true, nil
			}
		}
		if len(artifacts) < pageSize {
			return false, nil
		}
		offset += len(artifacts)
	}
}

func (ro *Router) transcriptAcceptedSubmission(ctx context.Context, ownerID int64, artifactID, sessionID, submissionID string) (bool, error) {
	transcript, err := ro.cfg.Store.GetTranscript(ctx, ownerID, artifactID, sessionID)
	if err != nil || transcript == nil {
		return false, err
	}
	for _, row := range agent.Messages(transcript) {
		if row.Role == "user" && row.SubmissionID == submissionID {
			return true, nil
		}
	}
	return false, nil
}
