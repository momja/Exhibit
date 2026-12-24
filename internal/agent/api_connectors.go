package agent

import (
	"encoding/json"
	"errors"

	"github.com/google/uuid"
)

var ErrConnectorPending = errors.New("connection approval is waiting")

const apiConnectorDialogTitle = "jigsmith:api-connector:v1"

// The session retains only a pointer to the durable, immutable proposal. Key
// acquisition and validation happen in the owner-authenticated HTTP handler.
func (s *Session) receiveAPIConnector(line []byte) bool {
	var dialog struct{ Type, ID, Method, Title, Placeholder string }
	if json.Unmarshal(line, &dialog) != nil || dialog.Type != "extension_ui_request" || dialog.Method != "input" || dialog.Title != apiConnectorDialogTitle {
		return false
	}
	var request struct {
		ToolCallID string `json:"toolCallId"`
		ProposalID string `json:"proposalId"`
	}
	if json.Unmarshal([]byte(dialog.Placeholder), &request) != nil || request.ToolCallID == "" || dialog.ID == "" {
		s.sendQuestionCancellation(dialog.ID)
		return true
	}
	if _, err := uuid.Parse(request.ProposalID); err != nil {
		s.sendQuestionCancellation(dialog.ID)
		return true
	}
	if !s.addInteraction(Interaction{ID: dialog.ID, ToolCallID: request.ToolCallID, Kind: InteractionAPIConnector, Blocking: true, ProposalID: request.ProposalID}) {
		s.sendQuestionCancellation(dialog.ID)
	}
	return true
}

// APIConnectorCompletion is the only connector-to-model projection. The
// private approval DTO is deliberately not a parameter: only these statuses
// can cross the shared interaction delivery boundary.
func APIConnectorCompletion(state string) (InteractionCompletion, error) {
	if state != "approved" && state != "denied" && state != "disconnected" {
		return InteractionCompletion{}, ErrInvalidInteractionAction
	}
	value, _ := json.Marshal(struct {
		Status string `json:"status"`
	}{state})
	outcome := InteractionCompleted
	if state == "denied" {
		outcome = InteractionCancelled
	}
	return InteractionCompletion{kind: InteractionAPIConnector, state: outcome, value: string(value), committed: true}, nil
}
