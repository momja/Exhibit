package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dispositionStdin answers each prompt command with the configured response.
// Like Pi's read loop, signals are delivered before the correlated response.
type dispositionStdin struct {
	session *Session
	mu      sync.Mutex
	writes  int
	respond func(session *Session, write int, id string)
	records [][]byte
}

func (w *dispositionStdin) Write(data []byte) (int, error) {
	w.mu.Lock()
	w.writes++
	write := w.writes
	w.records = append(w.records, append([]byte(nil), data...))
	respond := w.respond
	w.mu.Unlock()
	var cmd struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(bytes.TrimSpace(data), &cmd) == nil && cmd.ID != "" {
		respond(w.session, write, cmd.ID)
	}
	return len(data), nil
}

func (w *dispositionStdin) Close() error { return nil }

func promptResponse(id, disposition string) string {
	if disposition == "" {
		return `{"type":"response","id":"` + id + `","success":true}`
	}
	return `{"type":"response","id":"` + id + `","success":true,"data":{"disposition":"` + disposition + `"}}`
}

func pendingStagedRef(s *Session) string {
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	if s.pendingAttachment == nil || s.pendingAttachment.staged == nil {
		return ""
	}
	return s.pendingAttachment.staged.ref
}

func plainPromptRef(s *Session) string {
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	return s.plainPromptRef
}

func assertNoPromptManifests(t *testing.T, s *Session) {
	t.Helper()
	entries, err := os.ReadDir(s.attachmentsDir())
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	require.NoError(t, err)
	for _, entry := range entries {
		assert.False(t, strings.HasPrefix(entry.Name(), attachmentPromptManifestPrefix),
			"unexpected leftover prompt manifest %s", entry.Name())
	}
}

func assertPendingReleased(t *testing.T, s *Session) {
	t.Helper()
	s.attachmentMu.Lock()
	assert.Nil(t, s.pendingAttachment)
	s.attachmentMu.Unlock()
	assert.Empty(t, attachmentFiles(t, s))
	if manifest := readAttachmentManifestIfAny(t, s); manifest != nil {
		assert.Nil(t, manifest.Pending)
	}
	assertNoPromptManifests(t, s)
}

// A prompt Pi handled without starting a turn is a typed pre-acceptance
// failure for attachment-aware and plain prompts alike. Its pending manifest,
// staged files and reservations are released so a fresh send can proceed.
func TestHandledPromptDispositionIsPreAcceptanceFailure(t *testing.T) {
	t.Run("attachment", func(t *testing.T) {
		s := newAttachmentSession(t)
		stdin := &dispositionStdin{session: s}
		stdin.respond = func(session *Session, write int, id string) {
			session.handleLine([]byte(promptResponse(id, "handled")))
		}
		s.stdin = stdin
		const turnID = "handled-attachment-turn"
		err := s.PromptIdleAttachments(context.Background(), "with file", nil, nil, "", AttachmentAdmission{
			TurnID: turnID, SubmissionID: "handled-attachment-sub",
			Attachments: []ResolvedAttachment{{ID: "a1", Name: "a.txt", MimeType: "text/plain", Size: 1, Data: []byte("a")}},
		})
		require.ErrorIs(t, err, ErrAttachmentInputUnavailable)
		assert.ErrorIs(t, err, ErrPromptInputUnavailable)
		assert.False(t, s.PromptBlockedByGuardrail())
		assert.NotEqual(t, "running", s.AttachmentTurnOutcome(turnID))
		assertPendingReleased(t, s)
		assert.Empty(t, s.ActiveAttachments().Attachments)

		stdin.mu.Lock()
		stdin.respond = func(session *Session, write int, id string) {
			session.handleLine([]byte(promptResponse(id, "started")))
		}
		stdin.mu.Unlock()
		require.NoError(t, s.PromptIdleAttachments(context.Background(), "fresh file", nil, nil, "", AttachmentAdmission{
			TurnID: "fresh-attachment-turn", SubmissionID: "fresh-attachment-sub",
			Attachments: []ResolvedAttachment{{ID: "a2", Name: "b.txt", MimeType: "text/plain", Size: 1, Data: []byte("b")}},
		}))
		s.handleAttachmentSignal("bound " + pendingStagedRef(s))
		active := s.ActiveAttachments()
		require.Len(t, active.Attachments, 1)
		assert.Equal(t, "a2", active.Attachments[0].ID)
	})

	t.Run("plain", func(t *testing.T) {
		s := newAttachmentSession(t)
		stdin := &dispositionStdin{session: s}
		stdin.respond = func(session *Session, write int, id string) {
			session.handleLine([]byte(promptResponse(id, "handled")))
		}
		s.stdin = stdin
		err := s.PromptIdle(context.Background(), "plain handled", nil, nil, "")
		require.ErrorIs(t, err, ErrPromptInputUnavailable)
		assert.False(t, errors.Is(err, ErrAttachmentInputUnavailable), "a plain prompt is not an attachment input failure")
		assert.False(t, s.PromptBlockedByGuardrail())
		assert.Empty(t, plainPromptRef(s))
		assertNoPromptManifests(t, s)

		stdin.mu.Lock()
		stdin.respond = func(session *Session, write int, id string) {
			session.handleLine([]byte(promptResponse(id, "started")))
		}
		stdin.mu.Unlock()
		require.NoError(t, s.PromptIdle(context.Background(), "plain fresh", nil, nil, ""))
	})
}

// Stop and a real policy refusal keep their existing, more specific outcomes
// even when Pi reports the prompt as handled.
func TestStopAndGuardRefusalTakePriorityOverHandledDisposition(t *testing.T) {
	t.Run("stopped wins", func(t *testing.T) {
		s := newAttachmentSession(t)
		stdin := &dispositionStdin{session: s}
		stdin.respond = func(session *Session, write int, id string) {
			session.attachmentMu.Lock()
			if session.pendingAttachment != nil && session.pendingAttachment.staged != nil {
				session.pendingAttachment.staged.stopped = true
			}
			session.attachmentMu.Unlock()
			session.handleLine([]byte(promptResponse(id, "handled")))
		}
		s.stdin = stdin
		err := s.PromptIdleAttachments(context.Background(), "stopped", nil, nil, "", AttachmentAdmission{
			TurnID: "stopped-turn", SubmissionID: "stopped-sub",
			Attachments: []ResolvedAttachment{{ID: "s1", Name: "s.txt", MimeType: "text/plain", Size: 1, Data: []byte("s")}},
		})
		require.ErrorIs(t, err, ErrAttachmentStoppedBeforeAcceptance)
		assert.False(t, errors.Is(err, ErrAttachmentInputUnavailable))
		assertPendingReleased(t, s)
	})

	t.Run("attachment guard refusal wins", func(t *testing.T) {
		s := newAttachmentSession(t)
		stdin := &dispositionStdin{session: s}
		stdin.respond = func(session *Session, write int, id string) {
			ref := pendingStagedRef(session)
			session.handleLine([]byte(`{"type":"extension_ui_request","method":"notify","message":"exhibit_guard:blocked p(violates)=0.99 admission=` + ref + `"}`))
			session.handleLine([]byte(promptResponse(id, "handled")))
		}
		s.stdin = stdin
		err := s.PromptIdleAttachments(context.Background(), "blocked", nil, nil, "", AttachmentAdmission{
			Attachments: []ResolvedAttachment{{ID: "g1", Name: "g.txt", MimeType: "text/plain", Size: 1, Data: []byte("g")}},
		})
		require.ErrorIs(t, err, ErrAttachmentGuardRefused)
		assert.False(t, errors.Is(err, ErrAttachmentInputUnavailable))
		assert.True(t, s.PromptBlockedByGuardrail())
		assertPendingReleased(t, s)
	})

	t.Run("plain legacy guard refusal still accepted", func(t *testing.T) {
		s := newAttachmentSession(t)
		stdin := &dispositionStdin{session: s}
		stdin.respond = func(session *Session, write int, id string) {
			ref := plainPromptRef(session)
			session.handleLine([]byte(`{"type":"extension_ui_request","method":"notify","message":"exhibit_guard:blocked p(violates)=0.99 admission=` + ref + `"}`))
			session.handleLine([]byte(promptResponse(id, "handled")))
		}
		s.stdin = stdin
		require.NoError(t, s.PromptIdle(context.Background(), "legacy blocked", nil, nil, ""))
		assert.True(t, s.PromptBlockedByGuardrail())
		assert.Empty(t, plainPromptRef(s))
		assertNoPromptManifests(t, s)
	})
}

// A guard manifest read failure is reported as unavailable input rather than
// a policy refusal, even when an older Pi response omits disposition.
func TestGuardManifestFailureIsInputUnavailableNotGuardRefusal(t *testing.T) {
	s := newAttachmentSession(t)
	stdin := &dispositionStdin{session: s}
	stdin.respond = func(session *Session, write int, id string) {
		ref := pendingStagedRef(session)
		session.handleLine([]byte(`{"type":"extension_ui_request","method":"notify","message":"exhibit_guard:error attachment manifest unavailable admission=` + ref + `"}`))
		session.handleLine([]byte(promptResponse(id, "")))
	}
	s.stdin = stdin
	err := s.PromptIdleAttachments(context.Background(), "manifest unavailable", nil, nil, "", AttachmentAdmission{
		TurnID: "manifest-turn", SubmissionID: "manifest-sub",
		Attachments: []ResolvedAttachment{{ID: "m1", Name: "m.txt", MimeType: "text/plain", Size: 1, Data: []byte("m")}},
	})
	require.ErrorIs(t, err, ErrAttachmentInputUnavailable)
	assert.False(t, s.PromptBlockedByGuardrail())
	assertPendingReleased(t, s)
	for _, raw := range s.backlog {
		assert.NotContains(t, string(raw.Data), "exhibit_guard_blocked")
	}
	// A fresh prompt is not poisoned by the earlier input failure.
	stdin.mu.Lock()
	stdin.respond = func(session *Session, write int, id string) {
		session.handleLine([]byte(promptResponse(id, "started")))
	}
	stdin.mu.Unlock()
	require.NoError(t, s.PromptIdleAttachments(context.Background(), "fresh after failure", nil, nil, "", AttachmentAdmission{
		TurnID: "fresh-manifest-turn", SubmissionID: "fresh-manifest-sub",
		Attachments: []ResolvedAttachment{{ID: "m2", Name: "n.txt", MimeType: "text/plain", Size: 1, Data: []byte("n")}},
	}))
}

// Outcome effects emitted during an attachment turn carry its top-level
// turn_id in live events and in replay; events from legacy turns do not.
func TestAttachmentOutcomeEffectsCarryTurnIDBeforeReplay(t *testing.T) {
	s := newAttachmentSession(t)
	staged, err := s.stageAttachments(AttachmentAdmission{TurnID: "turn-attach"})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(staged, nil))
	s.handleAttachmentSignal("bound " + staged.ref)
	require.Equal(t, "turn-attach", func() string {
		s.attachmentMu.Lock()
		defer s.attachmentMu.Unlock()
		return s.currentTurnID
	}())

	emitEffect := func(line string, typ string) map[string]any {
		t.Helper()
		s.mu.Lock()
		before := len(s.backlog)
		s.mu.Unlock()
		s.handleLine([]byte(line))
		s.mu.Lock()
		defer s.mu.Unlock()
		var effect map[string]any
		for _, event := range s.backlog[before:] {
			var decoded map[string]any
			require.NoError(t, json.Unmarshal(event.Data, &decoded))
			if decoded["type"] == typ {
				effect = decoded
			}
		}
		require.NotNil(t, effect, "expected %s", typ)
		return effect
	}
	saved := emitEffect(`{"type":"tool_execution_end","toolName":"write_artifact","isError":false,"result":{"details":{"exhibit":"artifact_saved","action":"updated","title":"T"}}}`, "exhibit_artifact_saved")
	assert.Equal(t, "turn-attach", saved["turn_id"])
	state := emitEffect(`{"type":"tool_execution_end","toolName":"edit_state","isError":false,"result":{"details":{"exhibit":"state_changed","action":"set","key":"k"}}}`, "exhibit_state_changed")
	assert.Equal(t, "turn-attach", state["turn_id"])
	widget := emitEffect(`{"type":"tool_execution_end","toolName":"set_widget","isError":false,"result":{"details":{"exhibit":"widget_saved","widgetUrl":"https://w.example"}}}`, "exhibit_widget_saved")
	assert.Equal(t, "turn-attach", widget["turn_id"])
	home := emitEffect(`{"type":"tool_execution_end","toolName":"save_home_widget","isError":false,"result":{"details":{"exhibit":"home_widget_saved","artifactId":"artifact"}}}`, "exhibit_home_widget_saved")
	assert.Equal(t, "turn-attach", home["turn_id"])

	// Permission save during the same attachment turn is attributable too.
	s.stdin = &questionStdin{}
	s.handleLine(permissionDialog(t, "perm-attach", PermissionRequest{
		Kind: "clipboard", Reason: "Copy this list.", SourceRevision: store.ContentRevision("a"), Version: 1,
	}))
	permEvent := map[string]any{}
	for _, event := range s.backlog {
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(event.Data, &decoded))
		if decoded["type"] == "exhibit_interaction" && decoded["requestId"] == "perm-attach" {
			permEvent = decoded
		}
	}
	require.NotEmpty(t, permEvent)
	assert.Equal(t, "turn-attach", permEvent["turn_id"])
	require.NoError(t, s.ResolveInteraction(context.Background(), "perm-attach", 1, InteractionPermission,
		func(context.Context, Interaction) (InteractionCompletion, error) { return PermissionSaved(true), nil }))
	var savedPerm map[string]any
	s.mu.Lock()
	for _, event := range s.backlog {
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(event.Data, &decoded))
		if decoded["type"] == "exhibit_interaction" && decoded["requestId"] == "perm-attach" && decoded["decisionCommitted"] == true {
			savedPerm = decoded
		}
	}
	replayCount := len(s.backlog)
	s.mu.Unlock()
	require.NotEmpty(t, savedPerm)
	assert.Equal(t, "turn-attach", savedPerm["turn_id"])

	// Replay carries the same stamped identity before any live delivery.
	replayed, unsubscribe, _ := s.Subscribe()
	defer unsubscribe()
	sawStampedReplay := false
	for i := 0; i < replayCount; i++ {
		select {
		case event := <-replayed:
			if bytes.Contains(event.Data, []byte(`"turn_id":"turn-attach"`)) {
				sawStampedReplay = true
			}
		case <-time.After(time.Second):
			t.Fatal("replay did not deliver retained events")
		}
	}
	assert.True(t, sawStampedReplay, "retained replay events keep their turn identity")

	// Settlement clears the active attachment turn identity; later legacy
	// effects are unstamped and byte-preserved.
	s.finishAttachmentTurnOnSettleWithOutcome()
	legacy := emitEffect(`{"type":"tool_execution_end","toolName":"write_artifact","isError":false,"result":{"details":{"exhibit":"artifact_saved","action":"updated"}}}`, "exhibit_artifact_saved")
	assert.NotContains(t, legacy, "turn_id")

	legacySession := newDetachedSession(t, "artifact")
	legacyEvents := feed(t, legacySession, `{"type":"tool_execution_end","toolName":"write_artifact","isError":false,"result":{"details":{"exhibit":"artifact_saved","action":"updated"}}}`)
	legacySaved := find(legacyEvents, "exhibit_artifact_saved")
	require.NotNil(t, legacySaved)
	assert.NotContains(t, legacySaved, "turn_id")
}
