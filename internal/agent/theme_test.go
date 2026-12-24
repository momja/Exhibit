package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/momja/Jigsmith/internal/agentscope"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newThemeSession(t *testing.T) (*Session, *questionStdin) {
	t.Helper()
	s, input := newQuestionSession(t)
	s.expireInteractions("")
	payload, _ := json.Marshal(map[string]string{"toolCallId": "tool-theme", "token": "token-theme-1"})
	line, _ := json.Marshal(map[string]string{"type": "extension_ui_request", "method": "input", "id": "theme-1", "title": themeDialogTitle, "placeholder": string(payload)})
	s.handleLine(line)
	return s, input
}

func testThemeCompletion(capture *capturedTranscriptStore, look string) (InteractionCompletion, error) {
	if capture == nil {
		return ThemeCompletion(look, nil)
	}
	return ThemeCompletion(look, capture.SetLibraryLookAndThemeChoices)
}

func TestThemeInteractionWaitsForTheSettingsChoice(t *testing.T) {
	s, input := newThemeSession(t)
	interaction, ok := s.Interaction("theme-1")
	require.True(t, ok)
	assert.Equal(t, InteractionTheme, interaction.Kind)
	assert.True(t, interaction.Blocking)
	require.NotNil(t, interaction.Theme)
	assert.True(t, interaction.Theme.Pending)
	assert.Empty(t, interaction.Theme.Look)

	require.ErrorIs(t, s.Prompt(context.Background(), "change it instead", nil, nil, ""), ErrThemePending)
	require.ErrorIs(t, s.AnswerQuestions("theme-1", QuestionResponse{Cancelled: true}), ErrQuestionExpired)
	assert.Empty(t, input.String())

	require.NoError(t, s.ResolveInteraction(context.Background(), "theme-1", 1, InteractionTheme,
		func(context.Context, Interaction) (InteractionCompletion, error) {
			return testThemeCompletion(nil, store.LookStudio)
		}))
	interaction, _ = s.Interaction("theme-1")
	assert.Equal(t, InteractionCompleted, interaction.State)
	assert.False(t, interaction.Theme.Pending)
	assert.Equal(t, store.LookStudio, interaction.Theme.Look)
	assert.Equal(t, "theme-1", interaction.Theme.ID)
	assert.Contains(t, input.String(), `\"status\":\"selected\",\"theme\":\"studio\"`)
	assert.ErrorIs(t, s.ResolveInteraction(context.Background(), "theme-1", 2, InteractionTheme,
		func(context.Context, Interaction) (InteractionCompletion, error) {
			return testThemeCompletion(nil, store.LookStudio)
		}), ErrInteractionClosed)
}

func TestThemeCompletionRejectsUnknownThemesAndKeepsTheCardEditableOnCancel(t *testing.T) {
	s, input := newThemeSession(t)
	for _, look := range []string{"", "invented", "<script>"} {
		_, err := testThemeCompletion(nil, look)
		assert.ErrorIs(t, err, ErrInvalidInteractionAction, look)
	}
	require.ErrorIs(t, s.ResolveInteraction(context.Background(), "theme-1", 0, InteractionTheme,
		func(context.Context, Interaction) (InteractionCompletion, error) {
			return testThemeCompletion(nil, store.LookIris)
		}), ErrInvalidInteractionAction)
	input.fail = true
	err := s.ResolveInteraction(context.Background(), "theme-1", 1, InteractionTheme,
		func(context.Context, Interaction) (InteractionCompletion, error) {
			return ThemeCancelledCompletion(), nil
		})
	require.Error(t, err)
	interaction, _ := s.Interaction("theme-1")
	assert.True(t, interaction.Pending(), "a cancelled card stays available after a failed write")
	input.fail = false
	require.NoError(t, s.ResolveInteraction(context.Background(), "theme-1", 1, InteractionTheme,
		func(context.Context, Interaction) (InteractionCompletion, error) {
			return ThemeCancelledCompletion(), nil
		}))
	interaction, _ = s.Interaction("theme-1")
	assert.Equal(t, InteractionCancelled, interaction.State)
	assert.True(t, interaction.Theme.Cancelled)
	assert.False(t, interaction.Theme.Expired)
	assert.Empty(t, interaction.Theme.Look)
	assert.Contains(t, input.String(), `\"status\":\"cancelled\"`)
	assert.Contains(t, input.String(), `"cancelled":true`)
}

func TestThemeDecisionRecoversAfterDeliveryFailure(t *testing.T) {
	s, input := newThemeSession(t)
	input.fail = true
	require.ErrorIs(t, s.ResolveInteraction(context.Background(), "theme-1", 1, InteractionTheme,
		func(context.Context, Interaction) (InteractionCompletion, error) {
			return testThemeCompletion(nil, store.LookGrove)
		}), ErrInteractionDeliveryPending)
	interaction, _ := s.Interaction("theme-1")
	assert.True(t, interaction.Pending())
	assert.True(t, interaction.DeliveryPending)
	assert.EqualValues(t, 2, interaction.Revision)
	require.NotNil(t, interaction.Theme)
	assert.Equal(t, store.LookGrove, interaction.Theme.Look, "recovery keeps the committed choice")
	input.fail = false
	require.ErrorIs(t, s.ResolveInteraction(context.Background(), "theme-1", 2, InteractionTheme,
		func(context.Context, Interaction) (InteractionCompletion, error) {
			return testThemeCompletion(nil, store.LookIris)
		}), ErrInteractionDeliveryPending, "a fresh theme cannot repeat the durable choice")
	require.NoError(t, s.RedeliverInteraction(context.Background(), "theme-1", 2, InteractionTheme,
		func(_ context.Context, current Interaction) (InteractionCompletion, error) {
			require.NotNil(t, current.Theme)
			return testThemeCompletion(nil, current.Theme.Look)
		}))
	interaction, _ = s.Interaction("theme-1")
	assert.Equal(t, InteractionCompleted, interaction.State)
	assert.False(t, interaction.DeliveryPending)
	assert.Equal(t, store.LookGrove, interaction.Theme.Look)
	assert.NotContains(t, input.String(), "iris")
	assert.Contains(t, input.String(), `\"theme\":\"grove\"`)
}

func TestCommittedThemeExpiryKeepsTheSavedChoice(t *testing.T) {
	s, input := newThemeSession(t)
	input.fail = true
	require.ErrorIs(t, s.ResolveInteraction(context.Background(), "theme-1", 1, InteractionTheme,
		func(context.Context, Interaction) (InteractionCompletion, error) {
			return testThemeCompletion(nil, store.LookGrove)
		}), ErrInteractionDeliveryPending)
	s.expireInteractions("tool-theme")
	interaction, _ := s.Interaction("theme-1")
	assert.Equal(t, InteractionExpired, interaction.State)
	require.NotNil(t, interaction.Theme)
	assert.Equal(t, store.LookGrove, interaction.Theme.Look, "the saved choice survives a stopped delivery")
	assert.False(t, interaction.Theme.Cancelled, "an expired delivery is not a cancelled choice after commit")
	assert.True(t, interaction.Theme.Expired)
}

type capturedTranscriptStore struct {
	saved   *store.Transcript
	choices string
	title   string
	look    string
}

func (c *capturedTranscriptStore) SaveTranscript(_ context.Context, _ int64, transcript store.Transcript) error {
	copy := transcript
	copy.Resumable = transcript.SessionFile != ""
	copy.ThemeChoices = c.choices
	c.saved = &copy
	return nil
}
func (c *capturedTranscriptStore) SetTranscriptThemeChoices(_ context.Context, _ int64, _, _, title, choices string) error {
	c.title, c.choices = title, choices
	if c.saved != nil {
		c.saved.ThemeChoices = choices
	}
	return nil
}
func (c *capturedTranscriptStore) SetLibraryLookAndThemeChoices(_ context.Context, _ store.OwnerID, _, _, title, look, choices string) error {
	c.look = look
	return c.SetTranscriptThemeChoices(context.Background(), 0, "", "", title, choices)
}
func (c *capturedTranscriptStore) GetTranscript(context.Context, int64, string, string) (*store.Transcript, error) {
	if c.saved != nil {
		copy := *c.saved
		return &copy, nil
	}
	if c.choices == "" {
		return nil, nil
	}
	return &store.Transcript{Title: c.title, ThemeChoices: c.choices}, nil
}
func (*capturedTranscriptStore) SetTranscriptStatePrivate(context.Context, int64, string, string, bool) error {
	return nil
}
func (*capturedTranscriptStore) RecordAgentUsage(context.Context, store.AgentUsage) error { return nil }
func (*capturedTranscriptStore) OwnerAgentSpend(context.Context, int64, time.Time) (store.UsageTotals, error) {
	return store.UsageTotals{}, nil
}
func (*capturedTranscriptStore) SessionAgentSpend(context.Context, int64, string) (store.UsageTotals, error) {
	return store.UsageTotals{}, nil
}
func (*capturedTranscriptStore) InstanceAgentSpend(context.Context, time.Time) (store.UsageTotals, error) {
	return store.UsageTotals{}, nil
}

func TestResumedSessionRestoresCommittedThemeChoices(t *testing.T) {
	resume := &store.Transcript{ThemeChoices: `[{"token":"old-token","look":"grove"}]`}
	restored := initialCommittedThemes(resume)
	require.Len(t, restored, 1)
	assert.Equal(t, committedTheme{Token: "old-token", Look: store.LookGrove}, restored[0])
	merged := append(restored, committedTheme{Token: "new-token", Look: store.LookIris})
	assert.JSONEq(t, `[{"token":"old-token","look":"grove"},{"token":"new-token","look":"iris"}]`, encodeCommittedThemes(merged))
}

func TestCommittedThemeOutcomeBindsToTheExecutedToolCall(t *testing.T) {
	file := `{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"shared","name":"choose_theme","arguments":{}}]}}
{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"shared","name":"choose_theme","arguments":{}}]}}
{"type":"custom","customType":"jigsmith_theme_request","data":{"toolCallId":"shared","token":"tok-2"}}
{"type":"message","message":{"role":"toolResult","toolCallId":"shared","details":{"jigsmith":"theme_chosen","status":"cancelled","expired":true}}}
`
	rows := projectSessionFile(file, []committedTheme{{Token: "tok-2", Look: store.LookGrove}})
	require.Len(t, rows, 2)
	require.NotNil(t, rows[0].Theme)
	assert.True(t, rows[0].Theme.Cancelled)
	assert.Empty(t, rows[0].Theme.Look, "the aborted first call stays closed")
	require.NotNil(t, rows[1].Theme)
	assert.Equal(t, store.LookGrove, rows[1].Theme.Look, "the token binds to the executed call")
}

func TestCommittedThemeSurvivesHistoryWhenDeliveryIsStopped(t *testing.T) {
	s, input := newThemeSession(t)
	capture := &capturedTranscriptStore{}
	s.mgr = &Manager{st: capture}
	s.OwnerID, s.ID = 1, "session-theme"
	grant, err := agentscope.NewRegistry().Issue(1, "artifact-1", "session-theme")
	require.NoError(t, err)
	s.grant = grant
	input.fail = true
	require.ErrorIs(t, s.ResolveInteraction(context.Background(), "theme-1", 1, InteractionTheme,
		func(context.Context, Interaction) (InteractionCompletion, error) {
			return testThemeCompletion(capture, store.LookGrove)
		}), ErrInteractionDeliveryPending)
	// The committed choice is durable before Pi settles or Stop can kill it,
	// written in the same transaction as the library preference.
	assert.Equal(t, store.LookGrove, capture.look)
	assert.Contains(t, capture.choices, `"token":"token-theme-1"`)
	assert.Contains(t, capture.choices, `"look":"grove"`)
	assert.Contains(t, capture.choices, `"position":1`)
	// History can already read the committed outcome without waiting for Pi.
	early, err := capture.GetTranscript(context.Background(), 1, "artifact-1", "session-theme")
	require.NoError(t, err)
	require.NotNil(t, early)
	assert.False(t, early.Resumable)
	earlyRows := Messages(early)
	require.Len(t, earlyRows, 1)
	require.NotNil(t, earlyRows[0].Theme)
	assert.Equal(t, store.LookGrove, earlyRows[0].Theme.Look)
	assert.False(t, earlyRows[0].Theme.Cancelled)
	s.expireInteractions("tool-theme")
	live, _ := s.Interaction("theme-1")
	require.NotNil(t, live.Theme)
	assert.Equal(t, store.LookGrove, live.Theme.Look)
	assert.False(t, live.Theme.Cancelled)

	// Pi can record a cancelled result, or none at all, after the committed
	// choice failed delivery and Stop ended the turn. The stored conversation
	// keeps the authoritative outcome beside Pi's file.
	const liveFile = `{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"tool-theme","name":"choose_theme","arguments":{}}]}}
{"type":"custom","customType":"jigsmith_theme_request","data":{"toolCallId":"tool-theme","token":"token-theme-1"}}
{"type":"message","message":{"role":"toolResult","toolCallId":"tool-theme","details":{"jigsmith":"theme_chosen","status":"cancelled","expired":true}}}
`
	s.sessionFile = filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(s.sessionFile, []byte(liveFile), 0o600))
	s.persistTranscript("artifact-1", 0, 0)
	require.NotNil(t, capture.saved)
	assert.Equal(t, liveFile, capture.saved.SessionFile, "Pi's session bytes stay untouched")
	assert.Contains(t, capture.saved.ThemeChoices, `"token":"token-theme-1"`)
	assert.Contains(t, capture.saved.ThemeChoices, `"look":"grove"`)
	rows := Messages(capture.saved)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].Theme)
	assert.Equal(t, store.LookGrove, rows[0].Theme.Look)
	assert.False(t, rows[0].Theme.Cancelled)
}

func TestMultipleInterruptedThemeChoicesKeepTheirOrder(t *testing.T) {
	file := `{"type":"message","message":{"role":"user","content":"old"}}
{"type":"message","message":{"role":"user","content":"new"}}
`
	rows := projectSessionFile(file, []committedTheme{
		{Token: "grove-token", Look: store.LookGrove, Position: 2},
		{Token: "iris-token", Look: store.LookIris, Position: 3},
	})
	require.Len(t, rows, 4)
	assert.Equal(t, "old", rows[0].Text)
	require.NotNil(t, rows[1].Theme)
	assert.Equal(t, store.LookGrove, rows[1].Theme.Look)
	require.NotNil(t, rows[2].Theme)
	assert.Equal(t, store.LookIris, rows[2].Theme.Look)
	assert.Equal(t, "new", rows[3].Text, "both interrupted choices stay before the later turn")
}

func TestDeliveredThemeCancellationIsHistoryBeforeSettlement(t *testing.T) {
	s, _ := newThemeSession(t)
	capture := &capturedTranscriptStore{}
	s.mgr = &Manager{st: capture}
	s.OwnerID, s.ID = 1, "session-theme"
	grant, err := agentscope.NewRegistry().Issue(1, "artifact-1", "session-theme")
	require.NoError(t, err)
	s.grant = grant
	require.NoError(t, s.ResolveInteraction(context.Background(), "theme-1", 1, InteractionTheme,
		func(context.Context, Interaction) (InteractionCompletion, error) {
			return ThemeCancelledCompletion(), nil
		}))
	assert.Empty(t, capture.look, "cancelling leaves the library preference untouched")
	assert.Contains(t, capture.choices, `"token":"token-theme-1"`)
	assert.Contains(t, capture.choices, `"cancelled":true`)
	early, err := capture.GetTranscript(context.Background(), 1, "artifact-1", "session-theme")
	require.NoError(t, err)
	require.NotNil(t, early)
	rows := Messages(early)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].Theme)
	assert.True(t, rows[0].Theme.Cancelled)
	assert.Empty(t, rows[0].Theme.Look)
}

func TestCancelledThemeRequestDoesNotCommitAfterWaitingForPersistence(t *testing.T) {
	s, _ := newThemeSession(t)
	capture := &capturedTranscriptStore{}
	s.mgr = &Manager{st: capture}
	s.OwnerID, s.ID = 1, "session-theme"
	grant, err := agentscope.NewRegistry().Issue(1, "artifact-1", "session-theme")
	require.NoError(t, err)
	s.grant = grant

	ctx, cancel := context.WithCancel(context.Background())
	releasePersist, err := s.acquirePersist(context.Background())
	require.NoError(t, err)
	decided := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- s.ResolveInteraction(ctx, "theme-1", 1, InteractionTheme,
			func(context.Context, Interaction) (InteractionCompletion, error) {
				close(decided)
				return testThemeCompletion(capture, store.LookGrove)
			})
	}()
	<-decided
	cancel()
	select {
	case err := <-result:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("a cancelled request kept waiting for persistence admission")
	}
	releasePersist()
	assert.Empty(t, capture.look, "a cancelled request saves no preference")
	assert.Empty(t, capture.choices, "a cancelled request writes no history")
	pending, _ := s.Interaction("theme-1")
	assert.True(t, pending.Pending())
	assert.EqualValues(t, 1, pending.Revision)
}

func TestDeliveredThemeCancellationOutlivesCancelledRequest(t *testing.T) {
	s, _ := newThemeSession(t)
	capture := &capturedTranscriptStore{}
	s.mgr = &Manager{st: capture}
	s.OwnerID, s.ID = 1, "session-theme"
	grant, err := agentscope.NewRegistry().Issue(1, "artifact-1", "session-theme")
	require.NoError(t, err)
	s.grant = grant

	releasePersist, err := s.acquirePersist(context.Background())
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		result <- s.ResolveInteraction(ctx, "theme-1", 1, InteractionTheme,
			func(context.Context, Interaction) (InteractionCompletion, error) {
				return ThemeCancelledCompletion(), nil
			})
	}()
	deadline := time.Now().Add(time.Second)
	for {
		current, _ := s.Interaction("theme-1")
		if current.State == InteractionCancelled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cancellation was not delivered to Pi")
		}
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	releasePersist()
	select {
	case err := <-result:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("delivered cancellation history did not finish on its bounded lifetime")
	}
	assert.Contains(t, capture.choices, `"cancelled":true`)
}

type expireOnWriteStdin struct {
	*questionStdin
	after func()
}

func (w *expireOnWriteStdin) Write(p []byte) (int, error) {
	n, err := w.questionStdin.Write(p)
	if err == nil {
		w.after()
	}
	return n, err
}

func TestDeliveredThemeCancellationPersistsWhenWaiterExpiresDuringWrite(t *testing.T) {
	s, input := newThemeSession(t)
	s.stdin = &expireOnWriteStdin{questionStdin: input, after: func() { s.expireInteractions("tool-theme") }}
	capture := &capturedTranscriptStore{}
	s.mgr = &Manager{st: capture}
	s.OwnerID, s.ID = 1, "session-theme"
	grant, err := agentscope.NewRegistry().Issue(1, "artifact-1", "session-theme")
	require.NoError(t, err)
	s.grant = grant

	err = s.ResolveInteraction(context.Background(), "theme-1", 1, InteractionTheme,
		func(context.Context, Interaction) (InteractionCompletion, error) {
			return ThemeCancelledCompletion(), nil
		})
	require.ErrorIs(t, err, ErrInteractionClosed)
	live, _ := s.Interaction("theme-1")
	assert.Equal(t, InteractionExpired, live.State, "the expired waiter is not revived")
	assert.False(t, live.Pending())
	assert.Empty(t, capture.look)
	assert.Contains(t, capture.choices, `"cancelled":true`)
	early, err := capture.GetTranscript(context.Background(), 1, "artifact-1", "session-theme")
	require.NoError(t, err)
	require.NotNil(t, early)
	rows := Messages(early)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].Theme)
	assert.True(t, rows[0].Theme.Cancelled)
}

func TestCommittedThemeIsDisplayableBeforePiWritesItsDialog(t *testing.T) {
	rows := Messages(&store.Transcript{ThemeChoices: `[{"token":"token-1","look":"studio"}]`})
	require.Len(t, rows, 1)
	assert.Equal(t, "theme", rows[0].Role)
	require.NotNil(t, rows[0].Theme)
	assert.Equal(t, store.LookStudio, rows[0].Theme.Look)
	assert.False(t, rows[0].Theme.Cancelled)

	// A partial Pi file may have the tool call but not yet its custom token.
	unresolved := `{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"t","name":"choose_theme","arguments":{}}]}}
`
	// An unverified token must not rewrite an unresolved call (it could be an
	// earlier aborted call reusing the provider id).
	rows = projectSessionFile(unresolved, []committedTheme{{Token: "missing", Look: store.LookGrove}})
	require.Len(t, rows, 2)
	require.NotNil(t, rows[0].Theme)
	assert.True(t, rows[0].Theme.Cancelled, "the uncorrelated call stays closed")
	require.NotNil(t, rows[1].Theme)
	assert.Equal(t, store.LookGrove, rows[1].Theme.Look)

	// A stored position keeps an unmatched older choice before later turns
	// and their matched choices.
	withLaterTurn := `{"type":"message","message":{"role":"user","content":"old"}}
{"type":"message","message":{"role":"user","content":"new"}}
{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"new","name":"choose_theme","arguments":{}}]}}
{"type":"custom","customType":"jigsmith_theme_request","data":{"toolCallId":"new","token":"new-token"}}
{"type":"message","message":{"role":"toolResult","toolCallId":"new","details":{"jigsmith":"theme_chosen","status":"selected","theme":"iris"}}}
`
	rows = projectSessionFile(withLaterTurn, []committedTheme{
		{Token: "old-missing", Look: store.LookGrove, Position: 2},
		{Token: "new-token", Look: store.LookIris},
	})
	require.Len(t, rows, 4)
	assert.Equal(t, "old", rows[0].Text)
	require.NotNil(t, rows[1].Theme)
	assert.Equal(t, store.LookGrove, rows[1].Theme.Look, "older unmatched choice stays before the new turn")
	assert.Equal(t, "new", rows[2].Text)
	require.NotNil(t, rows[3].Theme)
	assert.Equal(t, store.LookIris, rows[3].Theme.Look)
}

func TestSessionTeardownWaitsForAdmittedThemeDecision(t *testing.T) {
	s, input := newThemeSession(t)
	input.fail = true
	capture := &capturedTranscriptStore{}
	mgr := &Manager{st: capture, sessions: map[string]*Session{}}
	s.mgr, s.OwnerID, s.ID = mgr, 1, "session-theme"
	mgr.sessions[s.ID] = s
	grant, err := agentscope.NewRegistry().Issue(1, "artifact-1", "session-theme")
	require.NoError(t, err)
	s.grant = grant
	s.workDir = t.TempDir()
	s.readDone = make(chan struct{})
	close(s.readDone)

	entered := make(chan struct{})
	release := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- s.ResolveInteraction(context.Background(), "theme-1", 1, InteractionTheme,
			func(context.Context, Interaction) (InteractionCompletion, error) {
				close(entered)
				<-release
				return testThemeCompletion(capture, store.LookGrove)
			})
	}()
	<-entered
	removed := make(chan struct{})
	go func() { s.removeScratch(); close(removed) }()
	select {
	case <-removed:
		t.Fatal("teardown released the conversation before the admitted decision committed")
	case <-time.After(30 * time.Millisecond):
	}
	mgr.mu.Lock()
	assert.Same(t, s, mgr.sessions[s.ID], "identity stays reserved while the decision is in flight")
	mgr.mu.Unlock()
	_, err = os.Stat(s.workDir)
	require.NoError(t, err)

	close(release)
	require.ErrorIs(t, <-result, ErrInteractionDeliveryPending)
	<-removed
	assert.Equal(t, store.LookGrove, capture.look)
	assert.Contains(t, capture.choices, `"look":"grove"`, "the committed choice is written before teardown releases the identity")
	_, err = os.Stat(s.workDir)
	assert.True(t, os.IsNotExist(err), "scratch is removed only after the decision persisted")
	mgr.mu.Lock()
	assert.Nil(t, mgr.sessions[s.ID])
	mgr.mu.Unlock()
}

func TestThemeTranscriptProjectionUsesOnlyTheToolOutcome(t *testing.T) {
	file := `{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"t","name":"choose_theme","arguments":{"theme":"invented"}}]}}
{"type":"message","message":{"role":"toolResult","toolCallId":"t","details":{"jigsmith":"theme_chosen","status":"selected","theme":"grove","secret":"private"}}}
`
	rows := ProjectSessionFile(file)
	require.Len(t, rows, 1)
	assert.Equal(t, "theme", rows[0].Role)
	require.NotNil(t, rows[0].Theme)
	assert.Equal(t, "grove", rows[0].Theme.Look)
	assert.False(t, rows[0].Theme.Cancelled)
	encoded, _ := json.Marshal(rows)
	assert.NotContains(t, string(encoded), "invented")
	assert.NotContains(t, string(encoded), "private")

	cancelled := ProjectSessionFile(`{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"t","name":"choose_theme","arguments":{}}]}}
{"type":"message","message":{"role":"toolResult","toolCallId":"t","details":{"jigsmith":"theme_chosen","status":"cancelled","expired":false}}}
`)
	require.Len(t, cancelled, 1)
	require.NotNil(t, cancelled[0].Theme)
	assert.True(t, cancelled[0].Theme.Cancelled)
	assert.False(t, cancelled[0].Theme.Expired)

	bad := ProjectSessionFile(`{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"t","name":"choose_theme","arguments":{}}]}}
{"type":"message","message":{"role":"toolResult","toolCallId":"t","details":{"jigsmith":"theme_chosen","status":"selected","theme":"<script>"}}}
`)
	require.Len(t, bad, 1)
	require.NotNil(t, bad[0].Theme)
	assert.Empty(t, bad[0].Theme.Look)
	assert.True(t, bad[0].Theme.Cancelled)
	assert.NotContains(t, strings.ToLower(string(mustJSON(bad))), "script")
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
