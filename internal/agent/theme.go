package agent

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/momja/Exhibit/internal/store"
)

// The theme dialog carries no browser input: the server renders the owner's
// settings themes, so the agent cannot offer invented options or pre-select one.
const themeDialogTitle = "exhibit:theme:v1"

// The extension records this custom entry beside the tool call when its dialog
// opens, binding a unique token to that specific call occurrence.
const themeRequestEntry = "exhibit_theme_request"

// A committed outcome is keyed by the dialog's unique token, not a provider
// tool-call id that can be reused across calls.
type committedTheme struct {
	Token     string
	Look      string
	Cancelled bool
	Position  int // 1-based display insertion index; 0 is an older record appended at end
}

type storedThemeChoice struct {
	Token     string `json:"token"`
	Look      string `json:"look"`
	Cancelled bool   `json:"cancelled,omitempty"`
	Position  int    `json:"position,omitempty"`
}

func validCommittedTheme(outcome committedTheme) bool {
	if !validThemeToken(outcome.Token) {
		return false
	}
	if outcome.Cancelled {
		return outcome.Look == ""
	}
	return validThemeLook(outcome.Look)
}

// encodeCommittedThemes is the metadata stored beside Pi's session file. The
// session bytes stay untouched so Pi can resume the exact entry chain.
func encodeCommittedThemes(outcomes []committedTheme) string {
	stored := make([]storedThemeChoice, 0, len(outcomes))
	for _, outcome := range outcomes {
		if !validCommittedTheme(outcome) {
			continue
		}
		stored = append(stored, storedThemeChoice{Token: outcome.Token, Look: outcome.Look, Cancelled: outcome.Cancelled, Position: outcome.Position})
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
		outcome := committedTheme{Token: item.Token, Look: item.Look, Cancelled: item.Cancelled, Position: item.Position}
		if validCommittedTheme(outcome) {
			out = append(out, outcome)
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
	Token      string `json:"-"`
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
		Token      string `json:"token"`
	}
	if json.Unmarshal([]byte(dialog.Placeholder), &request) != nil || request.ToolCallID == "" ||
		!validThemeToken(request.Token) || dialog.ID == "" {
		s.sendQuestionCancellation(dialog.ID)
		return true
	}
	theme := &ThemeRequest{ID: dialog.ID, ToolCallID: request.ToolCallID, Token: request.Token}
	if !s.addInteraction(Interaction{ID: dialog.ID, ToolCallID: request.ToolCallID, Kind: InteractionTheme, Blocking: true, Theme: theme}) {
		s.sendQuestionCancellation(dialog.ID)
	}
	return true
}

func validThemeToken(token string) bool {
	if len(token) < 1 || len(token) > 128 {
		return false
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// persistThemeCancellation records a delivered skip independently of Pi's
// settlement, so closing before the tool result is saved keeps the History
// outcome. It changes no library preference.
func (s *Session) persistThemeCancellation(ctx context.Context, interaction Interaction) error {
	if s.mgr == nil || s.mgr.st == nil || s.grant == nil || interaction.Theme == nil || !validThemeToken(interaction.Theme.Token) {
		return nil
	}
	artifactID := s.ArtifactID()
	if artifactID == "" {
		return nil
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	title := s.title
	choices := append([]committedTheme(nil), s.committedThemes...)
	s.mu.Unlock()
	position := 1
	transcript, err := s.mgr.st.GetTranscript(ctx, s.OwnerID, artifactID, s.ID)
	if err != nil {
		return err
	}
	if transcript != nil {
		position = len(Messages(transcript)) + 1
	}
	choices = append(choices, committedTheme{Token: interaction.Theme.Token, Cancelled: true, Position: position})
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.mgr.st.SetTranscriptThemeChoices(ctx, s.OwnerID, artifactID, s.ID, title, encodeCommittedThemes(choices)); err != nil {
		return err
	}
	s.mu.Lock()
	s.committedThemes = choices
	s.mu.Unlock()
	return nil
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
