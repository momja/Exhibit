package agent

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The fixtures below are verbatim lines from a real `pi --mode rpc` turn
// (v0.84.1), trimmed only in length. They are what makes this a test of Pi's
// actual protocol rather than of an assumed one: every assistant message it
// emits carries api/provider/model, on message_start, message_end, turn_end
// and agent_end alike.
const (
	piTurnEnd  = `{"type":"turn_end","message":{"role":"assistant","content":[{"type":"toolCall","id":"call_1","name":"write_artifact","arguments":{"body":"<html>ok</html>"}}],"api":"openai-completions","provider":"anthropic","model":"claude-sonnet-4-5","usage":{"input":12,"output":34,"totalTokens":46,"cost":{"total":0.002}},"stopReason":"toolUse","timestamp":1787034911097,"responseId":"chatcmpl-1"},"toolResults":[{"role":"toolResult","toolCallId":"call_1","toolName":"write_artifact","content":[{"type":"text","text":"Updated artifact abc."}],"isError":false,"timestamp":1787034911128}]}`
	piAgentEnd = `{"type":"agent_end","messages":[{"role":"user","content":[{"type":"text","text":"make it green"}],"timestamp":1787034911051},{"role":"assistant","content":[],"api":"openai-completions","provider":"anthropic","model":"claude-sonnet-4-5","timestamp":1787034911097}],"willRetry":false}`
)

func TestRedactModelIdentityStripsPiMessageEnvelopes(t *testing.T) {
	for _, line := range []string{piTurnEnd, piAgentEnd} {
		out := redactModelIdentity([]byte(line))
		assert.NotContains(t, string(out), "anthropic")
		assert.NotContains(t, string(out), "claude-sonnet-4-5")
		assert.NotContains(t, string(out), "openai-completions")
	}
}

func TestRedactModelIdentityStripsFallbackResponseModel(t *testing.T) {
	line := `{"type":"message_end","message":{"role":"assistant","content":[],"api":"anthropic-messages","provider":"anthropic","model":"requested-model","responseModel":"fallback-model"}}`
	out := redactModelIdentity([]byte(line))
	assert.NotContains(t, string(out), "requested-model")
	assert.NotContains(t, string(out), "fallback-model")
	assert.Contains(t, string(out), `"role":"assistant"`)
}

// Everything that is not an identifier survives, including the usage block:
// it names no model, and metering (av-hyo6) is what will read it.
func TestRedactModelIdentityKeepsEverythingElse(t *testing.T) {
	out := redactModelIdentity([]byte(piTurnEnd))
	var got map[string]any
	require.NoError(t, json.Unmarshal(out, &got))

	msg := got["message"].(map[string]any)
	assert.Equal(t, "assistant", msg["role"])
	assert.Equal(t, "toolUse", msg["stopReason"])
	assert.NotNil(t, msg["usage"], "token usage is not an identifier and metering will need it")
	assert.NotNil(t, msg["content"])
	assert.NotNil(t, got["toolResults"])
}

// Timestamps are milliseconds since the epoch and must survive the round trip
// as integers — a float64 decode would re-marshal them in scientific notation
// and change every event on the wire.
func TestRedactModelIdentityPreservesNumberLiterals(t *testing.T) {
	out := redactModelIdentity([]byte(piTurnEnd))
	assert.Contains(t, string(out), "1787034911097")
	assert.NotContains(t, string(out), "e+")
}

// The match is on Pi's message envelope, not on the key name: a "model" the
// artifact's own data happens to carry is the artifact's, and stripping it
// would corrupt what the chat shows of a tool call. A non-empty content system
// prompt is not Pi's structured prompt envelope and keeps its data intact too.
func TestRedactModelIdentityLeavesArtifactDataAlone(t *testing.T) {
	line := `{"type":"tool_execution_start","toolName":"set_state","args":{"key":"car","value":{"provider":"Volvo","model":"240"}}}`
	out := redactModelIdentity([]byte(line))
	assert.Contains(t, string(out), "Volvo")
	assert.Contains(t, string(out), "240")

	line = `{"type":"tool_execution_start","toolName":"call_action","args":{"value":{"role":"system","content":"car notes","sections":{"model":"240"}}}}`
	out = redactModelIdentity([]byte(line))
	assert.Contains(t, string(out), `"content":"car notes"`)
	assert.Contains(t, string(out), `"model":"240"`)
}

// An untouched line comes back as the exact bytes Pi wrote, so the common case
// costs no re-serialization and no key reordering.
func TestRedactModelIdentityReturnsCleanLinesUnchanged(t *testing.T) {
	line := []byte(`{"type":"agent_start"}`)
	assert.Equal(t, string(line), string(redactModelIdentity(line)))
}

// A transcript is the same filter over Pi's message list — the second seam
// that publishes its protocol, and the one that keeps a record of it.
func TestRedactModelIdentityOverATranscript(t *testing.T) {
	messages := `[{"role":"user","content":[{"type":"text","text":"hi"}]},{"role":"assistant","content":[],"api":"openai-completions","provider":"openai","model":"gpt-5.2"}]`
	out := redactModelIdentity([]byte(messages))
	assert.NotContains(t, string(out), "gpt-5.2")
	assert.NotContains(t, string(out), "openai")
	assert.Contains(t, string(out), `"hi"`)
}

func TestRedactModelIdentityStripsCacheWarmUsageEntry(t *testing.T) {
	line := `{"type":"entry_appended","entry":{"type":"usage","id":"u1","kind":"cache_warm","provider":"anthropic","model":"claude-sonnet-4-6","usage":{"input":12}}}`
	out := redactModelIdentity([]byte(line))
	assert.NotContains(t, string(out), "anthropic")
	assert.NotContains(t, string(out), "claude-sonnet-4-6")
	assert.Contains(t, string(out), `"kind":"cache_warm"`)
	assert.Contains(t, string(out), `"usage":{"input":12}`)

	other := `{"type":"entry_appended","entry":{"type":"custom","data":{"provider":"Volvo","model":"240"}}}`
	assert.Equal(t, other, string(redactModelIdentity([]byte(other))))
}

func TestRedactModelIdentityStripsSystemPromptModelSection(t *testing.T) {
	system := map[string]any{
		"role":    "system",
		"content": "",
		"sections": map[string]any{
			"preamble": "You are the artifact builder inside Jigsmith.",
			"model":    "<model>\nYou are powered by the model Jigsmith Mock 1 (id: jigsmith-mock-1, provider: jigsmith-mock).\n</model>",
			"cwd":      "<cwd>\n/\n</cwd>",
		},
	}
	for _, event := range []map[string]any{
		{"type": "message_start", "message": system},
		{"type": "message_end", "message": system},
		{"type": "agent_end", "messages": []any{system}, "willRetry": false},
	} {
		line, err := json.Marshal(event)
		require.NoError(t, err)
		out := redactModelIdentity(line)
		assert.NotContains(t, string(out), "jigsmith-mock")
		assert.NotContains(t, string(out), `"model"`)
		assert.Contains(t, string(out), "You are the artifact builder inside Jigsmith.")
		assert.Contains(t, string(out), `"cwd"`)
	}
}

func TestHostedProviderErrorDetailsAreRemovedFromEveryEventShape(t *testing.T) {
	const detail = "401 private-provider-diagnostic: API key expired"
	message := map[string]any{"role": "assistant", "stopReason": "error", "errorMessage": detail}
	for _, event := range []map[string]any{
		{"type": "message_start", "message": message},
		{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "error", "reason": "error", "error": message}},
		{"type": "message_end", "message": message},
		{"type": "turn_end", "message": message},
		{"type": "agent_end", "messages": []any{message}, "willRetry": false},
		{"type": "auto_retry_start", "errorMessage": detail, "attempt": 1},
		{"type": "auto_retry_end", "finalError": detail, "success": false},
		{"type": "compaction_end", "errorMessage": detail, "aborted": false},
		{"type": "summarization_retry_scheduled", "errorMessage": detail, "attempt": 1},
		{"type": "extension_error", "error": detail},
	} {
		t.Run(event["type"].(string), func(t *testing.T) {
			line, err := json.Marshal(event)
			require.NoError(t, err)
			s := newDetachedSession(t, "")
			assert.Equal(t, line, s.redact(line), "BYOK keeps the original diagnostics")
			s.hideModelIdentity = true
			out := s.redact(line)
			assert.NotContains(t, string(out), detail)
			assert.Contains(t, string(out), platformAgentFailureMessage)
			assert.Contains(t, string(line), detail, "redaction does not mutate the original event")
		})
	}
}

func TestHostedProviderErrorRedactionPreservesArtifactData(t *testing.T) {
	line := []byte(`{"type":"tool_execution_start","toolName":"set_state","args":{"key":"diagnostics","value":{"type":"auto_retry_start","errorMessage":"invalid API key"}}}`)
	assert.Equal(t, line, redactModelIdentity(line))
}
