package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tamperPromptManifestStdin deletes the exact immutable prompt manifest named
// by the leading host marker before the prompt line reaches Pi, simulating a
// manifest that became unavailable between staging and Pi's input hook.
type tamperPromptManifestStdin struct {
	io.WriteCloser
	session *Session
	mu      sync.Mutex
	pending int
}

func (w *tamperPromptManifestStdin) Write(p []byte) (int, error) {
	w.mu.Lock()
	tamper := w.pending > 0
	if tamper {
		w.pending--
	}
	w.mu.Unlock()
	if tamper {
		var cmd struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		}
		if json.Unmarshal(bytes.TrimSpace(p), &cmd) == nil && cmd.Type == "prompt" {
			if ref, ok := markerRefOf(cmd.Message); ok {
				_ = os.Remove(w.session.promptManifestPath(ref))
			}
		}
	}
	return w.WriteCloser.Write(p)
}

func markerRefOf(text string) (string, bool) {
	prefix, suffix := attachmentPromptMarkerPrefix, attachmentPromptMarkerSuffix
	if !strings.HasPrefix(text, prefix) {
		return "", false
	}
	rest := text[len(prefix):]
	end := strings.Index(rest, suffix)
	if end <= 0 || end > 200 {
		return "", false
	}
	return rest[:end], true
}

// A shipping-Pi input hook can handle a prompt with no turn when its manifest
// is unavailable. That is a typed pre-acceptance failure: pending state and
// scratch files are released, no provider request occurs, and a fresh send
// succeeds. Both guarded and unguarded runs, for attached and plain prompts.
func TestRealPiUnavailablePromptManifestIsPreAcceptanceFailureAndRetryable(t *testing.T) {
	for _, tc := range []struct {
		name  string
		guard bool
		plain bool
	}{
		{"attachment without guard", false, false},
		{"attachment with guard", true, false},
		{"plain without guard", false, true},
		{"plain with guard", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, provider := newAttachmentRealPiHarness(t)
			if tc.guard {
				m.cfg.Guardrail = &Guardrail{Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"}
			}
			ctx := context.Background()
			s, err := m.Create(ctx, CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test"})
			require.NoError(t, err)
			writer := &tamperPromptManifestStdin{WriteCloser: s.stdin, session: s, pending: 1}
			s.stdin = writer

			if tc.plain {
				err = s.PromptIdle(ctx, "first plain prompt", nil, nil, "")
				require.ErrorIs(t, err, ErrPromptInputUnavailable)
				assert.False(t, s.PromptBlockedByGuardrail())
				assert.Empty(t, plainPromptRef(s))
				assertNoPromptManifests(t, s)
				// The fresh plain prompt reaches Pi, is accepted and settles.
				require.NoError(t, s.PromptIdle(ctx, "fresh plain prompt", nil, nil, ""))
				require.Eventually(t, func() bool { return provider.agentCount() == 1 }, 20*time.Second, 20*time.Millisecond,
					"Pi never reached the provider for the fresh prompt")
				require.Eventually(t, func() bool {
					s.mu.Lock()
					defer s.mu.Unlock()
					return s.settled && !s.streaming
				}, 20*time.Second, 20*time.Millisecond, "fresh plain prompt did not settle")
				raw := provider.agentRequest(t, 0)
				assert.Contains(t, raw, "fresh plain prompt")
				assert.NotContains(t, raw, "first plain prompt")
			} else {
				data := []byte("name,value\nfirst,1\nFIRST_UNAVAILABLE_MARKER\n")
				first := ResolvedAttachment{ID: "att-first", Name: "first.csv", MimeType: "text/csv", Size: int64(len(data)), Data: data}
				stageRealAttachmentUploads(t, m, s.ID, first)
				err = s.PromptIdleAttachments(ctx, "first attached prompt", nil, nil, "", AttachmentAdmission{
					TurnID: "unavailable-manifest-turn", SubmissionID: "unavailable-manifest-sub",
					Attachments: []ResolvedAttachment{first},
				})
				require.ErrorIs(t, err, ErrAttachmentInputUnavailable)
				assert.False(t, s.PromptBlockedByGuardrail())
				assert.Equal(t, "unknown", s.AttachmentTurnOutcome("unavailable-manifest-turn"))
				assertPendingReleased(t, s)
				assert.Empty(t, s.ActiveAttachments().Attachments)
				assert.Zero(t, provider.agentCount(), "an unavailable manifest starts no turn and reaches no provider")

				// The pending manifest was released, so a fresh send works.
				freshData := []byte("name,value\nfresh,2\nFRESH_RETRY_MARKER\n")
				fresh := ResolvedAttachment{ID: "att-fresh", Name: "fresh.csv", MimeType: "text/csv", Size: int64(len(freshData)), Data: freshData}
				stageRealAttachmentUploads(t, m, s.ID, fresh)
				require.NoError(t, s.PromptIdleAttachments(ctx, "fresh attached prompt", nil, nil, "", AttachmentAdmission{
					TurnID: "fresh-after-unavailable-turn", SubmissionID: "fresh-after-unavailable-sub",
					Attachments: []ResolvedAttachment{fresh},
				}))
				require.Eventually(t, func() bool { return provider.agentCount() == 1 }, 20*time.Second, 20*time.Millisecond,
					"Pi never reached the provider for the fresh attachment prompt")
				require.Eventually(t, func() bool {
					s.mu.Lock()
					defer s.mu.Unlock()
					return s.settled && !s.streaming
				}, 20*time.Second, 20*time.Millisecond, "fresh attachment prompt did not settle")
				raw := provider.agentRequest(t, 0)
				assert.Contains(t, raw, "FRESH_RETRY_MARKER")
				assert.NotContains(t, raw, "FIRST_UNAVAILABLE_MARKER")
				assert.Equal(t, "done", s.AttachmentTurnOutcome("fresh-after-unavailable-turn"))
				active := s.ActiveAttachments()
				require.Len(t, active.Attachments, 1)
				assert.Equal(t, "att-fresh", active.Attachments[0].ID)
			}
			s.mu.Lock()
			for _, event := range s.backlog {
				assert.NotContains(t, string(event.Data), "exhibit_guard_blocked",
					"an unavailable manifest is input failure, not a policy refusal")
				assert.NotContains(t, string(event.Data), "FIRST_UNAVAILABLE_MARKER")
				assert.NotContains(t, string(event.Data), "first attached prompt")
				assert.NotContains(t, string(event.Data), "first plain prompt")
			}
			s.mu.Unlock()
		})
	}
}
