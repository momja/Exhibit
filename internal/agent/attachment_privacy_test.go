package agent

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAttachmentProviderDiagnosticsAreSanitizedAcrossEveryEventShape(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(previous)

	s := newAttachmentSession(t)
	staged, err := s.stageAttachments(AttachmentAdmission{
		TurnID: "turn-private",
		Attachments: []ResolvedAttachment{
			{ID: "a", Name: "data.csv", MimeType: "text/csv", Size: 3, Data: []byte("abc")},
		},
	})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(staged, nil))
	s.handleAttachmentSignal("bound " + staged.ref)
	require.True(t, s.attachmentTurnCarriesPrivateFiles())

	const marker = "PRIVATE_ATTACHMENT_MARKER_5d2"
	message := map[string]any{
		"role": "assistant", "stopReason": "error", "errorMessage": marker,
	}
	events := []map[string]any{
		{"type": "message_start", "message": message},
		{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "error", "error": message}},
		{"type": "message_end", "message": message},
		{"type": "turn_end", "message": message},
		{"type": "agent_end", "messages": []any{message}, "willRetry": false},
		{"type": "auto_retry_start", "errorMessage": marker, "attempt": 1},
		{"type": "auto_retry_end", "finalError": marker, "success": false},
		{"type": "compaction_end", "errorMessage": marker, "aborted": false},
		{"type": "summarization_retry_scheduled", "errorMessage": marker, "attempt": 1},
		{"type": "extension_error", "error": marker},
	}
	base := len(s.backlog)
	for _, event := range events {
		line, err := json.Marshal(event)
		require.NoError(t, err)
		s.handleLine(line)
	}
	require.Len(t, s.backlog, base+len(events))
	for _, event := range s.backlog[base:] {
		assert.NotContains(t, string(event.Data), marker)
		assert.Contains(t, string(event.Data), platformAgentFailureMessage)
	}
	assert.NotContains(t, logged.String(), marker)
	assert.Contains(t, logged.String(), "agent provider request failed")
	assert.Contains(t, logged.String(), platformAgentFailureMessage)

	// Artifact data that merely looks like an event envelope stays untouched.
	artifactData := `{"type":"tool_execution_start","toolName":"set_state","args":{"key":"x","value":{"type":"compaction_end","errorMessage":"artifact marker"}}}`
	s.handleLine([]byte(artifactData))
	s.mu.Lock()
	last := s.backlog[len(s.backlog)-1].Data
	s.mu.Unlock()
	assert.Contains(t, string(last), "artifact marker")

	// Once the attachment turn ends, a later plain provider error keeps its
	// ordinary diagnostic (this is BYOK, not hosted mode).
	s.finishAttachmentTurnOnSettle()
	const plain = "plain provider diagnostic"
	plainLine, _ := json.Marshal(map[string]any{
		"type": "message_end",
		"message": map[string]any{
			"role": "assistant", "stopReason": "error", "errorMessage": plain,
		},
	})
	s.handleLine(plainLine)
	s.mu.Lock()
	lastPlain := s.backlog[len(s.backlog)-1].Data
	s.mu.Unlock()
	assert.Contains(t, string(lastPlain), plain)
	assert.Contains(t, logged.String(), plain)
}

func TestAttachmentSessionFileSanitizationScopesToAttachmentLineage(t *testing.T) {
	file := strings.Join([]string{
		`{"type":"session","id":"session-1"}`,
		`{"type":"message","id":"u1","parentId":null,"message":{"role":"user","content":[{"type":"text","text":"look"}]}}`,
		`{"type":"custom","id":"c1","parentId":"u1","customType":"exhibit_attachments","data":{"anchor":"u1","turn_id":"turn-1","inherited":false,"attachments":[{"id":"att-1","name":"shot.png","mime_type":"image/png","size":7}]}}`,
		`{"type":"message","id":"a1","parentId":"u1","message":{"role":"assistant","stopReason":"error","errorMessage":"PRIVATE_MARKER_1","content":[]}}`,
		`{"type":"message","id":"u2","parentId":"a1","message":{"role":"user","content":[{"type":"text","text":"plain follow-up"}]}}`,
		`{"type":"message","id":"a2","parentId":"u2","message":{"role":"assistant","stopReason":"error","errorMessage":"plain diagnostic","content":[]}}`,
		`{"type":"custom","id":"c2","parentId":"u1","customType":"exhibit_attachments","data":{"anchor":"u1","turn_id":"turn-1","inherited":false,"attachments":[],"attachment_failure":"image"}}`,
	}, "\n") + "\n"
	sanitized := sanitizeAttachmentSessionDiagnostics(file)
	assert.NotContains(t, sanitized, "PRIVATE_MARKER_1")
	assert.Contains(t, sanitized, platformAgentFailureMessage)
	assert.Contains(t, sanitized, "plain diagnostic", "a non-attachment turn keeps its diagnostic")
	assert.Contains(t, sanitized, `"attachment_failure":"image"`, "the persisted failure marker survives")
	assert.True(t, strings.HasSuffix(sanitized, "\n"))

	plainFile := `{"type":"message","id":"a1","parentId":null,"message":{"role":"assistant","stopReason":"error","errorMessage":"plain"}}` + "\n"
	assert.Equal(t, plainFile, sanitizeAttachmentSessionDiagnostics(plainFile))
}

func TestRedactAttachmentProviderDiagnosticsPreservesArtifactData(t *testing.T) {
	line := []byte(`{"type":"tool_execution_start","toolName":"set_state","args":{"key":"x","value":{"role":"assistant","stopReason":"error","errorMessage":"state value"}}}`)
	// Only real provider message envelopes under a known event shape are
	// sanitized; artifact state is not a provider diagnostic.
	assert.Equal(t, line, redactAttachmentProviderDiagnostics(line))
}
