package agent

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/momja/Jigsmith/internal/store"
)

// The theme dialog carries no browser input: the server renders the owner's
// settings themes, so the agent cannot offer invented options or pre-select one.
const themeDialogTitle = "jigsmith:theme:v1"

// The extension records this custom entry beside the tool call when its dialog
// opens, binding a unique token to that specific call occurrence.
const themeRequestEntry = "jigsmith_theme_request"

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

// themeHistoryPosition gives the next theme outcome's display insertion point,
// counting every row History currently shows, including earlier synthetic ones.
func (s *Session) themeHistoryPosition(ctx context.Context, artifactID string) (int, error) {
	transcript, err := s.mgr.st.GetTranscript(ctx, s.OwnerID, artifactID, s.ID)
	if err != nil {
		return 0, err
	}
	if transcript == nil {
		return 1, nil
	}
	return len(Messages(transcript)) + 1, nil
}

// prepareThemeCommit is the theme adapter's durable half of a committed
// choice: it saves the library preference and History record atomically and
// returns the in-memory update for the shared resolver to apply under mu.
// ThemeCommitWriter is the domain handler's atomic library-theme write. The
// theme adapter computes the safe History entry and hands byte strings only.
type ThemeCommitWriter func(ctx context.Context, ownerID store.OwnerID, artifactID, sessionID, title, look, choices string) error

func prepareThemeCommit(look string, write ThemeCommitWriter) func(context.Context, *Session, string) (func(*Interaction), func(), error) {
	return func(ctx context.Context, s *Session, id string) (func(*Interaction), func(), error) {
		releasePersist, err := s.acquirePersist(ctx)
		if err != nil {
			return nil, nil, err
		}
		fail := func(err error) (func(*Interaction), func(), error) {
			releasePersist()
			return nil, nil, err
		}
		s.mu.Lock()
		nextTheme := &ThemeRequest{Look: look}
		if current := s.interactions[id]; current.Theme != nil {
			nextTheme.ID, nextTheme.ToolCallID, nextTheme.Token = current.Theme.ID, current.Theme.ToolCallID, current.Theme.Token
		}
		choices := append([]committedTheme(nil), s.committedThemes...)
		title := s.title
		artifactID := ""
		if s.grant != nil {
			artifactID = s.ArtifactID()
		}
		stored := s.mgr != nil && s.mgr.st != nil && s.grant != nil
		s.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		if validThemeToken(nextTheme.Token) {
			position := 1
			if stored && artifactID != "" {
				position, err = s.themeHistoryPosition(ctx, artifactID)
				if err != nil {
					return fail(err)
				}
			}
			choices = append(choices, committedTheme{Token: nextTheme.Token, Look: nextTheme.Look, Position: position})
		}
		if stored {
			if err := ctx.Err(); err != nil {
				return fail(err)
			}
			if write == nil {
				return fail(errors.New("theme commit has no domain writer"))
			}
			if err := write(ctx, store.OwnerID(s.OwnerID), artifactID, s.ID, title, nextTheme.Look, encodeCommittedThemes(choices)); err != nil {
				return fail(err)
			}
		}
		apply := func(interaction *Interaction) {
			interaction.Theme = nextTheme
			if validThemeToken(nextTheme.Token) {
				s.committedThemes = choices
			}
		}
		return apply, releasePersist, nil
	}
}

// persistDeliveredThemeCancellation records a delivered skip independently of
// Pi's settlement, on a bounded lifetime detached from the HTTP connection, so
// closing before the tool result is saved keeps the History outcome. It
// changes no library preference.
func (s *Session) persistDeliveredThemeCancellation(interaction Interaction) error {
	if s.mgr == nil || s.mgr.st == nil || s.grant == nil || interaction.Theme == nil || !validThemeToken(interaction.Theme.Token) {
		return nil
	}
	artifactID := s.ArtifactID()
	if artifactID == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	releasePersist, err := s.acquirePersist(ctx)
	if err != nil {
		return err
	}
	defer releasePersist()
	s.mu.Lock()
	title := s.title
	choices := append([]committedTheme(nil), s.committedThemes...)
	s.mu.Unlock()
	position, err := s.themeHistoryPosition(ctx, artifactID)
	if err != nil {
		return err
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
func ThemeCompletion(look string, write ThemeCommitWriter) (InteractionCompletion, error) {
	if !validThemeLook(look) {
		return InteractionCompletion{}, ErrInvalidInteractionAction
	}
	value, _ := json.Marshal(struct {
		Status string `json:"status"`
		Theme  string `json:"theme"`
	}{"selected", look})
	return InteractionCompletion{
		kind: InteractionTheme, state: InteractionCompleted, value: string(value), committed: true,
		theme: &ThemeRequest{Look: look}, prepareCommit: prepareThemeCommit(look, write),
	}, nil
}

// ThemeCancelledCompletion reports an explicit skip. Nothing changed, so a
// failed write leaves the card editable instead of becoming delivery-pending.
func ThemeCancelledCompletion() InteractionCompletion {
	value, _ := json.Marshal(struct {
		Status string `json:"status"`
	}{"cancelled"})
	return InteractionCompletion{
		kind: InteractionTheme, state: InteractionCancelled, value: string(value), cancelled: true,
		afterDelivery: func(_ context.Context, s *Session, interaction Interaction) error {
			return s.persistDeliveredThemeCancellation(interaction)
		},
	}
}

func cloneThemeRequest(request *ThemeRequest) *ThemeRequest {
	if request == nil {
		return nil
	}
	copy := *request
	return &copy
}

type themeResultDetails struct {
	Jigsmith string `json:"jigsmith"`
	Status  string `json:"status"`
	Theme   string `json:"theme"`
	Expired bool   `json:"expired"`
}

// themeResult converts the extension's tool-result details into a safe history
// projection. Unknown statuses or non-canonical theme IDs are rejected.
func themeResult(details themeResultDetails) (ThemeRequest, bool) {
	switch details.Status {
	case "selected":
		if details.Jigsmith != "theme_chosen" || !validThemeLook(details.Theme) {
			return ThemeRequest{}, false
		}
		return ThemeRequest{Look: details.Theme}, true
	case "cancelled":
		if details.Jigsmith != "theme_chosen" {
			return ThemeRequest{}, false
		}
		return ThemeRequest{Cancelled: true, Expired: details.Expired}, true
	default:
		return ThemeRequest{}, false
	}
}
