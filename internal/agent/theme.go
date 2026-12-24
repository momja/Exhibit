package agent

import (
	"encoding/json"
	"errors"

	"github.com/momja/Exhibit/internal/store"
)

// The theme dialog carries no browser input: the server renders the owner's
// settings themes, so the agent cannot offer invented options or pre-select one.
const themeDialogTitle = "exhibit:theme:v1"

type committedTheme struct {
	ToolCallID string
	Occurrence int
	Look       string
}

type storedThemeChoice struct {
	ToolCallID string `json:"toolCallId"`
	Occurrence int    `json:"occurrence"`
	Look       string `json:"look"`
}

// encodeCommittedThemes is the metadata stored beside Pi's session file. The
// session bytes stay untouched so Pi can resume the exact entry chain.
func encodeCommittedThemes(outcomes []committedTheme) string {
	stored := make([]storedThemeChoice, 0, len(outcomes))
	for _, outcome := range outcomes {
		if outcome.ToolCallID == "" || outcome.Occurrence < 1 || !validThemeLook(outcome.Look) {
			continue
		}
		stored = append(stored, storedThemeChoice{ToolCallID: outcome.ToolCallID, Occurrence: outcome.Occurrence, Look: outcome.Look})
	}
	b, err := json.Marshal(stored)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func initialCommittedThemes(resume *store.Transcript) []committedTheme {
	if resume == nil {
		return nil
	}
	return decodeCommittedThemes(resume.ThemeChoices)
}

func decodeCommittedThemes(raw string) []committedTheme {
	if raw == "" {
		return nil
	}
	var stored []storedThemeChoice
	if json.Unmarshal([]byte(raw), &stored) != nil {
		return nil
	}
	out := make([]committedTheme, 0, len(stored))
	for _, item := range stored {
		if item.ToolCallID != "" && item.Occurrence >= 1 && validThemeLook(item.Look) {
			out = append(out, committedTheme{ToolCallID: item.ToolCallID, Occurrence: item.Occurrence, Look: item.Look})
		}
	}
	return out
}

var ErrThemePending = errors.New("choose a theme in the conversation or stop this request")

// ThemeRequest is the typed payload and read-only history view of a theme
// choice. Look is set only after the person chose; the server applies it to the
// owner's library setting before the outcome is delivered to Pi.
type ThemeRequest struct {
	ID         string `json:"id,omitempty"`
	ToolCallID string `json:"toolCallId,omitempty"`
	Look       string `json:"look,omitempty"`
	Pending    bool   `json:"pending"`
	Cancelled  bool   `json:"cancelled"`
	Expired    bool   `json:"expired,omitempty"`
}

// receiveTheme consumes only our extension's theme dialog.
func (s *Session) receiveTheme(line []byte) bool {
	var dialog struct{ Type, ID, Method, Title, Placeholder string }
	if json.Unmarshal(line, &dialog) != nil || dialog.Type != "extension_ui_request" || dialog.Method != "input" || dialog.Title != themeDialogTitle {
		return false
	}
	var request struct {
		ToolCallID string `json:"toolCallId"`
	}
	if json.Unmarshal([]byte(dialog.Placeholder), &request) != nil || request.ToolCallID == "" || dialog.ID == "" {
		s.sendQuestionCancellation(dialog.ID)
		return true
	}
	theme := &ThemeRequest{ID: dialog.ID, ToolCallID: request.ToolCallID}
	interaction := Interaction{ID: dialog.ID, ToolCallID: request.ToolCallID, Kind: InteractionTheme, Blocking: true, Theme: theme}
	interaction.themeOccurrence = s.nextThemeToolOccurrence(request.ToolCallID)
	if !s.addInteraction(interaction) {
		s.sendQuestionCancellation(dialog.ID)
	}
	return true
}

func (s *Session) nextThemeToolOccurrence(toolCallID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.themeToolCounts == nil {
		s.themeToolCounts = map[string]int{}
	}
	s.themeToolCounts[toolCallID]++
	return s.themeToolCounts[toolCallID]
}

func validThemeLook(look string) bool {
	return look != "" && store.ValidLook(look)
}

// ThemeCompletion is the only theme-to-model projection. Only a canonical
// theme ID reaches Pi, never browser input, markup or the full settings payload.
func ThemeCompletion(look string) (InteractionCompletion, error) {
	if !validThemeLook(look) {
		return InteractionCompletion{}, ErrInvalidInteractionAction
	}
	value, _ := json.Marshal(struct {
		Status string `json:"status"`
		Theme  string `json:"theme"`
	}{"selected", look})
	return InteractionCompletion{
		kind: InteractionTheme, state: InteractionCompleted, value: string(value), committed: true,
		theme: &ThemeRequest{Look: look},
	}, nil
}

// ThemeCancelledCompletion reports an explicit skip. Nothing changed, so a
// failed write leaves the card editable instead of becoming delivery-pending.
func ThemeCancelledCompletion() InteractionCompletion {
	value, _ := json.Marshal(struct {
		Status string `json:"status"`
	}{"cancelled"})
	return InteractionCompletion{kind: InteractionTheme, state: InteractionCancelled, value: string(value), cancelled: true}
}

func cloneThemeRequest(request *ThemeRequest) *ThemeRequest {
	if request == nil {
		return nil
	}
	copy := *request
	return &copy
}

type themeResultDetails struct {
	Exhibit string `json:"exhibit"`
	Status  string `json:"status"`
	Theme   string `json:"theme"`
	Expired bool   `json:"expired"`
}

// themeResult converts the extension's tool-result details into a safe history
// projection. Unknown statuses or non-canonical theme IDs are rejected.
func themeResult(details themeResultDetails) (ThemeRequest, bool) {
	switch details.Status {
	case "selected":
		if details.Exhibit != "theme_chosen" || !validThemeLook(details.Theme) {
			return ThemeRequest{}, false
		}
		return ThemeRequest{Look: details.Theme}, true
	case "cancelled":
		if details.Exhibit != "theme_chosen" {
			return ThemeRequest{}, false
		}
		return ThemeRequest{Cancelled: true, Expired: details.Expired}, true
	default:
		return ThemeRequest{}, false
	}
}
