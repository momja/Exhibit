package agent

import (
	"context"
	"encoding/json"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func referenceScratchManifests(t *testing.T, s *Session) []string {
	t.Helper()
	entries := mustReadDir(t, s.attachmentsDir())
	var out []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasPrefix(entry.Name(), referencePromptPrefix) && strings.HasSuffix(entry.Name(), ".json") {
			out = append(out, entry.Name())
		}
	}
	return out
}

func TestRealPiReferencesGuardRefusalKeepsActiveSetAndHidesBytes(t *testing.T) {
	m, sqlite, provider := newReferenceRealPiHarness(t, &Guardrail{Provider: "jigsmith-mock", Model: "jigsmith-mock-1", APIKey: "test"})
	provider.blockMarker = "BLOCKED_POLICY_MARKER"
	s := createReferenceSession(t, m, "")

	imageData := referenceTinyPNG(t, color.RGBA{255, 0, 0, 255})
	allowedCSV := []byte("name,value\nallowed,1\nALLOWED_CSV_MARKER\n")
	stageReferenceAttachment(t, sqlite, s.ID, "att-png", "shot.png", "image/png", imageData)
	stageReferenceAttachment(t, sqlite, s.ID, "att-csv", "allowed.csv", "text/csv", allowedCSV)
	allowed := sendReferencePrompt(t, s, "sub-allowed", "first allowed prompt", nil, &ReferenceSet{Revision: 0, Files: []ReferenceFile{
		{Summary: store.AttachmentSummary{ID: "att-png", Name: "shot.png", MIMEType: "image/png", Size: int64(len(imageData))}, Data: imageData},
		{Summary: store.AttachmentSummary{ID: "att-csv", Name: "allowed.csv", MIMEType: "text/csv", Size: int64(len(allowedCSV))}, Data: allowedCSV},
	}})
	require.NotNil(t, allowed.echo)
	require.Equal(t, 1, provider.agentCount())
	require.GreaterOrEqual(t, provider.guardCount(), 1)
	activeBefore := s.AttachmentState()
	require.Len(t, activeBefore.Attachments, 2)

	blockedCSV := []byte("name,value\nblocked,1\nBLOCKED_POLICY_MARKER\n")
	stageReferenceAttachment(t, sqlite, s.ID, "att-blocked", "blocked.csv", "text/csv", blockedCSV)
	guardBefore := provider.guardCount()
	start := backlogLen(s)
	result, err := s.PromptWithReferences(context.Background(), "sub-blocked", referenceSubmissionFingerprint("sub-blocked"), true, nil,
		"use blocked file", nil, nil, "", referenceSubmissionRefusal, &ReferenceSet{Revision: activeBefore.AttachmentRevision, Files: []ReferenceFile{
			{Summary: store.AttachmentSummary{ID: "att-blocked", Name: "blocked.csv", MIMEType: "text/csv", Size: int64(len(blockedCSV))}, Data: blockedCSV},
		}})
	require.ErrorIs(t, err, ErrPromptBlocked)
	assert.Equal(t, SubmissionRefused, result.Status)
	require.NotNil(t, result.Refusal)
	assert.Equal(t, GuardrailBlockedReply, result.Refusal.Message)

	assert.Greater(t, provider.guardCount(), guardBefore, "the policy screen ran on the staged text")
	screenedText := false
	guardRequests := provider.guardRequestsCopy()
	for _, raw := range guardRequests[guardBefore:] {
		if strings.Contains(raw, "BLOCKED_POLICY_MARKER") && !strings.Contains(raw, "ALLOWED_CSV_MARKER") {
			screenedText = true
		}
	}
	assert.True(t, screenedText, "the guard screen evaluated only this send's staged text attachment")
	assert.Equal(t, 1, provider.agentCount(), "a refused prompt never reaches the agent provider")
	state := s.AttachmentState()
	assert.Equal(t, activeBefore.Attachments, state.Attachments, "a refused send leaves the active set unchanged")
	assert.Equal(t, activeBefore.AttachmentRevision, state.AttachmentRevision)
	assert.Empty(t, mustReadDir(t, filepath.Join(s.attachmentsDir(), referenceFilesDir)), "refused staging is released")
	assert.Empty(t, referenceScratchManifests(t, s))

	events := eventsSince(t, s, start)
	encodedEvents, err := json.Marshal(events)
	require.NoError(t, err)
	eventText := string(encodedEvents)
	assert.Contains(t, eventText, `"jigsmith_guard_blocked"`)
	assert.NotContains(t, eventText, "BLOCKED_POLICY_MARKER")
	assert.NotContains(t, eventText, "blocked.csv")
	sessionBytes, err := os.ReadFile(s.sessionFile)
	require.NoError(t, err)
	for _, forbidden := range []string{"BLOCKED_POLICY_MARKER", "ALLOWED_CSV_MARKER", "blocked.csv", "allowed.csv"} {
		assert.NotContains(t, string(sessionBytes), forbidden)
	}
}

func TestRealPiReferencesStopDuringDelayedGuardDoesNotDispatch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block bool
	}{
		{name: "late allow"},
		{name: "late block", block: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, sqlite, provider := newReferenceRealPiHarness(t, &Guardrail{Provider: "jigsmith-mock", Model: "jigsmith-mock-1", APIKey: "test"})
			provider.guardEntered = make(chan struct{}, 1)
			provider.guardRelease = make(chan struct{})
			if tc.block {
				provider.blockMarker = "STOPPED_POLICY_MARKER"
			}
			s := createReferenceSession(t, m, "")
			data := []byte("name,value\nstopped,1\nSTOP_GUARD_MARKER\n")
			if tc.block {
				data = []byte("name,value\nstopped,1\nSTOPPED_POLICY_MARKER\n")
			}
			stageReferenceAttachment(t, sqlite, s.ID, "att-stop", "stop.csv", "text/csv", data)
			refs := &ReferenceSet{Revision: 0, Files: []ReferenceFile{
				{Summary: store.AttachmentSummary{ID: "att-stop", Name: "stop.csv", MIMEType: "text/csv", Size: int64(len(data))}, Data: data},
			}}
			type promptOutcome struct {
				result SubmissionResult
				err    error
			}
			start := backlogLen(s)
			promptDone := make(chan promptOutcome, 1)
			go func() {
				result, err := s.PromptWithReferences(context.Background(), "sub-stop", referenceSubmissionFingerprint("sub-stop"), true, nil,
					"stop during screening", nil, nil, "", referenceSubmissionRefusal, refs)
				promptDone <- promptOutcome{result: result, err: err}
			}()
			select {
			case <-provider.guardEntered:
			case <-time.After(15 * time.Second):
				t.Fatal("guard screen never started")
			}
			require.NotEmpty(t, provider.guardRequestsCopy())
			abortCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			abortDone := make(chan error, 1)
			go func() { abortDone <- s.AbortSubmission(abortCtx, "sub-stop") }()
			select {
			case err := <-abortDone:
				require.NoError(t, err, "scoped Stop returns without waiting for the delayed screen")
			case <-time.After(3 * time.Second):
				t.Fatal("scoped Stop did not return while the guard screen was delayed")
			}
			close(provider.guardRelease)
			var outcome promptOutcome
			select {
			case outcome = <-promptDone:
			case <-time.After(20 * time.Second):
				t.Fatal("stopped prompt did not return")
			}
			require.ErrorIs(t, outcome.err, ErrSubmissionStopped)
			assert.Equal(t, SubmissionRefused, outcome.result.Status)
			require.NotNil(t, outcome.result.Refusal)
			assert.Equal(t, ErrSubmissionStopped.Error(), outcome.result.Refusal.Message)
			require.Eventually(t, func() bool {
				return s.AttachmentState().Running == false && len(s.AttachmentState().Attachments) == 0
			}, 5*time.Second, 10*time.Millisecond)
			assert.Zero(t, provider.agentCount(), "a stopped delayed guard must never dispatch the agent provider")
			assert.Empty(t, s.AttachmentState().Attachments)
			assert.Empty(t, mustReadDir(t, filepath.Join(s.attachmentsDir(), referenceFilesDir)))
			assert.Empty(t, referenceScratchManifests(t, s))
			if tc.block {
				events := eventsSince(t, s, start)
				encoded, err := json.Marshal(events)
				require.NoError(t, err)
				assert.NotContains(t, string(encoded), `"jigsmith_guard_blocked"`, "a late refusal for a stopped prompt must not surface")
			}
		})
	}
}

func TestGuardRefusalAfterCallerLossReleasesStagedReference(t *testing.T) {
	s := newDetachedSession(t, "artifact")
	s.workDir = t.TempDir()
	s.mgr = &Manager{}
	st, err := s.stageReferences("sub-lost", referenceTestFiles())
	require.NoError(t, err)
	require.NoError(t, s.writeReferenceManifest(st, "lost caller"))
	require.NoError(t, s.admitReferences(st))
	pendingSubmission(t, s, "sub-lost", SubmissionUnknown)
	require.NotEmpty(t, referenceScratchManifests(t, s))
	require.True(t, s.AttachmentInUse("att-png"))

	s.handleLine([]byte(`{"type":"extension_ui_request","method":"notify","message":"jigsmith_guard:blocked policy"}`))
	_, ticket := s.TicketState("sub-lost")
	assert.Equal(t, SubmissionRefused, ticket.Status)
	assert.Empty(t, referenceScratchManifests(t, s))
	assert.Empty(t, mustReadDir(t, filepath.Join(s.attachmentsDir(), referenceFilesDir)))
	assert.False(t, s.AttachmentInUse("att-png"))

	next := &ReferenceSet{Revision: 0, Files: []ReferenceFile{{
		Summary: store.AttachmentSummary{ID: "att-next", Name: "next.csv", MIMEType: "text/csv", Size: 4},
		Data:    []byte("a,b\n"),
	}}}
	nextStaged, err := s.stageReferences("sub-next", next)
	require.NoError(t, err)
	require.NoError(t, s.writeReferenceManifest(nextStaged, "next"))
	require.NoError(t, s.admitReferences(nextStaged), "terminal refusal must release the pending binding")
	s.discardStagedReferences(nextStaged)
}
