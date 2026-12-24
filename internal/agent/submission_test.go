package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pendingSubmission(t *testing.T, s *Session, id string, status string) *submissionReceipt {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.submissions == nil {
		s.submissions = map[string]*submissionReceipt{}
	}
	r := newSubmissionReceipt(id, [32]byte{1}, s.eventSequence)
	r.status = status
	if status != SubmissionPending {
		close(r.done)
		r.doneClosed = true
	}
	s.submissions[id] = r
	s.activeSubmission = id
	return r
}

func eventMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var ev map[string]any
	require.NoError(t, json.Unmarshal(raw, &ev))
	return ev
}

func eventsSince(t *testing.T, s *Session, start int) []map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, raw := range s.backlog[start:] {
		out = append(out, eventMap(t, raw.Data))
	}
	return out
}

func backlogLen(s *Session) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.backlog)
}

func TestSubmissionAttributionSequenceAndStaleIsolation(t *testing.T) {
	s := newDetachedSession(t, "art-1")
	s.mgr = &Manager{}
	s.stdin = deadPipe{}
	pendingSubmission(t, s, "sub-a", SubmissionPending)

	start := backlogLen(s)
	s.handleLine([]byte(`{"type":"message_end","message":{"role":"user","content":"make it green"}}`))
	echoEvents := eventsSince(t, s, start)
	require.Len(t, echoEvents, 1)
	assert.Equal(t, "sub-a", echoEvents[0]["submission_id"], "the accepted echo carries its submission id")
	view, ticket := s.TicketState("sub-a")
	assert.Equal(t, SubmissionAccepted, ticket.Status)
	assert.LessOrEqual(t, ticket.Sequence, view.Sequence)

	start = backlogLen(s)
	s.handleLine([]byte(`{"type":"tool_execution_end","toolName":"write_artifact","isError":false,` +
		`"result":{"details":{"jigsmith":"artifact_saved","action":"updated","title":"x"}}}`))
	saved := find(eventsSince(t, s, start), "jigsmith_artifact_saved")
	require.NotNil(t, saved)
	assert.Equal(t, "sub-a", saved["submission_id"])

	start = backlogLen(s)
	require.True(t, s.addInteraction(Interaction{ID: "q-1", Kind: InteractionPermission, Blocking: true}))
	interaction := eventsSince(t, s, start)
	require.Len(t, interaction, 1)
	assert.Equal(t, "jigsmith_interaction", interaction[0]["type"])
	assert.Equal(t, "sub-a", interaction[0]["submission_id"])

	start = backlogLen(s)
	s.handleLine([]byte(`{"type":"agent_settled"}`))
	settled := find(eventsSince(t, s, start), "agent_settled")
	require.NotNil(t, settled)
	assert.Equal(t, "sub-a", settled["submission_id"])
	s.mu.Lock()
	settleSequence := s.backlog[len(s.backlog)-1].Sequence
	s.mu.Unlock()
	view, ticket = s.TicketState("sub-a")
	assert.Equal(t, SubmissionDone, ticket.Status)
	assert.Equal(t, settleSequence, ticket.Sequence, "terminal receipt advances when settlement is published")
	assert.LessOrEqual(t, ticket.Sequence, view.Sequence)

	// No active turn now: unrelated records stay byte-for-byte unlabelled.
	start = backlogLen(s)
	s.handleLine([]byte(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"hi"}]}}`))
	plain := eventsSince(t, s, start)
	require.Len(t, plain, 1)
	_, hasID := plain[0]["submission_id"]
	assert.False(t, hasID)

	// A later turn's records carry only the later submission id.
	pendingSubmission(t, s, "sub-b", SubmissionPending)
	start = backlogLen(s)
	s.handleLine([]byte(`{"type":"message_end","message":{"role":"user","content":"second"}}`))
	second := eventsSince(t, s, start)
	require.Len(t, second, 1)
	assert.Equal(t, "sub-b", second[0]["submission_id"])
	_, firstTicket := s.TicketState("sub-a")
	assert.Equal(t, SubmissionDone, firstTicket.Status, "the earlier receipt is unchanged")
}

func TestSubmissionProviderFailureIsTerminalFailed(t *testing.T) {
	s := newDetachedSession(t, "art-1")
	s.mgr = &Manager{}
	s.stdin = deadPipe{}
	pendingSubmission(t, s, "sub-fail", SubmissionPending)
	s.handleLine([]byte(`{"type":"agent_start"}`))
	s.handleLine([]byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"failed"}}`))
	s.handleLine([]byte(`{"type":"agent_settled"}`))
	_, ticket := s.TicketState("sub-fail")
	assert.Equal(t, SubmissionFailed, ticket.Status)
}

func TestSubmissionGuardBlockFencesBeforeAcceptance(t *testing.T) {
	s := newDetachedSession(t, "art-1")
	pendingSubmission(t, s, "sub-guard", SubmissionPending)
	events, unsubscribe, _ := s.Subscribe()
	defer unsubscribe()
	s.noteGuardBlocked("blocked")
	ev := eventMap(t, (<-events).Data)
	assert.Equal(t, "jigsmith_guard_blocked", ev["type"])
	_, hasID := ev["submission_id"]
	assert.False(t, hasID)
	_, ticket := s.TicketState("sub-guard")
	assert.Equal(t, SubmissionRefused, ticket.Status)
	assert.Empty(t, s.activeSubmission)
}

func TestSubmissionFenceConflictCapacityAndTicketScope(t *testing.T) {
	s := newDetachedSession(t, "art-1")
	assert.NoError(t, s.AbortSubmission(context.Background(), "stop-early"))
	_, ticket := s.TicketState("stop-early")
	assert.Equal(t, SubmissionRefused, ticket.Status)
	res, err := s.PromptSubmission(context.Background(), "stop-early", [32]byte{9}, true, nil,
		"never sent", nil, nil, "", func(error) SubmissionRefusal { return SubmissionRefusal{Status: 500} })
	require.NoError(t, err)
	assert.False(t, res.Replayed)
	assert.Equal(t, SubmissionRefused, res.Status)
	assert.Equal(t, ErrSubmissionStopped.Error(), res.Refusal.Message)
	res, err = s.PromptSubmission(context.Background(), "stop-early", [32]byte{9}, true, nil,
		"never sent", nil, nil, "", func(error) SubmissionRefusal { return SubmissionRefusal{Status: 500} })
	require.NoError(t, err)
	assert.True(t, res.Replayed)
	assert.Equal(t, SubmissionRefused, res.Status)

	conflicting := [32]byte{10}
	_, err = s.PromptSubmission(context.Background(), "stop-early", conflicting, true, nil,
		"changed", nil, nil, "", func(error) SubmissionRefusal { return SubmissionRefusal{Status: 500} })
	assert.ErrorIs(t, err, ErrSubmissionConflict)

	// Pending, not yet dispatched: exact Stop fences without touching Pi.
	s.mu.Lock()
	r := newSubmissionReceipt("pending-stop", [32]byte{3}, 0)
	s.submissions["pending-stop"] = r
	s.mu.Unlock()
	assert.NoError(t, s.AbortSubmission(context.Background(), "pending-stop"))
	_, ticket = s.TicketState("pending-stop")
	assert.Equal(t, SubmissionRefused, ticket.Status)
	assert.Empty(t, s.activeSubmission)

	// Capacity fails closed and never evicts an existing identity.
	capSession := newDetachedSession(t, "art-1")
	for i := 0; i < maxSubmissionsPerSession; i++ {
		id := fmt.Sprintf("cap-%d", i)
		_, err := capSession.RefuseSubmission(id, [32]byte{byte(i), byte(i >> 8)}, SubmissionRefusal{Status: 400, Message: "no"})
		require.NoError(t, err)
	}
	_, err = capSession.RefuseSubmission("over-cap", [32]byte{99}, SubmissionRefusal{Status: 400, Message: "no"})
	assert.ErrorIs(t, err, ErrSubmissionCapacity)
	err = capSession.AbortSubmission(context.Background(), "over-cap-stop")
	assert.ErrorIs(t, err, ErrSubmissionCapacity)
	replayed, err := capSession.RefuseSubmission("cap-0", [32]byte{0, 0}, SubmissionRefusal{Status: 400, Message: "no"})
	require.NoError(t, err)
	assert.True(t, replayed.Replayed)
	_, ticket = capSession.TicketState("missing")
	assert.Equal(t, SubmissionUnknown, ticket.Status)
	assert.Zero(t, ticket.Sequence)

	// Receipts are process-scoped: another session with the same id is unknown.
	other := newDetachedSession(t, "art-1")
	_, otherTicket := other.TicketState("cap-0")
	assert.Equal(t, SubmissionUnknown, otherTicket.Status)
}

func TestSubmissionNotificationDoesNotLeakPromptText(t *testing.T) {
	s := newDetachedSession(t, "art-1")
	secret := "private prompt content"
	_, err := s.RefuseSubmission("safe-id", [32]byte{1}, SubmissionRefusal{Status: 400, Message: "message is required"})
	require.NoError(t, err)
	view, ticket := s.TicketState("safe-id")
	encoded, _ := json.Marshal(ticket)
	assert.NotContains(t, string(encoded), secret)
	assert.LessOrEqual(t, ticket.Sequence, view.Sequence)
	assert.False(t, strings.Contains(string(encoded), "fingerprint"))
}

func TestSubmissionTicketIncludesPendingInteractionSnapshot(t *testing.T) {
	s := newDetachedSession(t, "art-1")
	s.mgr = &Manager{}

	_, ticket := s.TicketState("missing")
	require.NotNil(t, ticket.PendingInteractions)
	assert.Empty(t, ticket.PendingInteractions)
	encoded, err := json.Marshal(ticket)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"pending_interactions":[]`)

	require.True(t, s.addInteraction(Interaction{ID: "q-1", Kind: InteractionPermission, Blocking: true}))
	_, ticket = s.TicketState("missing")
	require.Len(t, ticket.PendingInteractions, 1)
	item := ticket.PendingInteractions[0]
	assert.Equal(t, "jigsmith_interaction", item["type"])
	assert.Equal(t, "q-1", item["requestId"])
	assert.Equal(t, InteractionPermission, item["kind"])
	assert.Equal(t, InteractionPending, item["state"])
	assert.Equal(t, true, item["blocking"])
	assert.Equal(t, true, item["pending"])
	_, hasSubmission := item["submission_id"]
	assert.False(t, hasSubmission)

	s.expireInteractions("")
	_, ticket = s.TicketState("missing")
	require.NotNil(t, ticket.PendingInteractions)
	assert.Empty(t, ticket.PendingInteractions)
}

func TestAbortSubmissionRevalidatesTargetUnderDecisionGate(t *testing.T) {
	s := newDetachedSession(t, "art-1")
	s.mgr = &Manager{}
	input := &interactionCommandStdin{commands: make(chan []byte, 8)}
	s.stdin = input
	pendingSubmission(t, s, "sub-a", SubmissionAccepted)

	release, err := s.acquireDecision(context.Background())
	require.NoError(t, err)
	aborted := make(chan error, 1)
	go func() { aborted <- s.AbortSubmission(context.Background(), "sub-a") }()
	select {
	case err := <-aborted:
		t.Fatalf("scoped Stop returned before the decision gate opened: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	// A settles and B takes its place while Stop is still waiting to admit.
	s.handleLine([]byte(`{"type":"agent_settled"}`))
	pendingSubmission(t, s, "sub-b", SubmissionAccepted)
	require.True(t, s.addInteraction(Interaction{ID: "q-b", Kind: InteractionPermission, Blocking: true}))
	release()

	select {
	case err := <-aborted:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("scoped Stop did not return")
	}

	s.mu.Lock()
	active := s.activeSubmission
	stopA := s.submissions["sub-a"].stopRequested
	stopB := s.submissions["sub-b"].stopRequested
	aborting := s.aborting
	s.mu.Unlock()
	assert.Equal(t, "sub-b", active, "the replacement turn remains active")
	assert.False(t, stopA, "the settled target is not marked stopped")
	assert.False(t, stopB, "the replacement turn must not be marked stopped")
	assert.False(t, aborting)
	question, ok := s.Interaction("q-b")
	require.True(t, ok)
	assert.True(t, question.Pending(), "the replacement turn's question must remain open")
	for {
		select {
		case line := <-input.commands:
			var command struct {
				Type string `json:"type"`
			}
			require.NoError(t, json.Unmarshal(line, &command))
			assert.NotEqual(t, "abort", command.Type, "scoped Stop wrote an abort command for another turn")
			continue
		default:
		}
		break
	}
}
