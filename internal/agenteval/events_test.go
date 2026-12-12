package agenteval

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEventTrackerCountsToolsUsageAndRereads(t *testing.T) {
	p := Process{ToolCalls: map[string]int{}}
	tr := newEventTracker(&p)
	for _, ev := range []string{
		`{"type":"tool_execution_start","toolName":"create_artifact"}`,
		`{"type":"tool_execution_end","toolName":"create_artifact","isError":false}`,
		`{"type":"tool_execution_start","toolName":"get_artifact"}`,
		`{"type":"tool_execution_end","toolName":"get_artifact"}`,
		`{"type":"tool_execution_start","toolName":"edit_artifact"}`,
		`{"type":"tool_execution_end","toolName":"edit_artifact","isError":true}`,
		`{"type":"tool_execution_start","toolName":"get_artifact"}`,
		`{"type":"turn_end"}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Built it."}],"usage":{"input":100,"output":20,"cacheRead":5,"cost":{"total":0.01}}}}`,
	} {
		tr.observe([]byte(ev))
	}
	assert.Equal(t, map[string]int{"create_artifact": 1, "get_artifact": 2, "edit_artifact": 1}, p.ToolCalls)
	assert.Equal(t, 1, p.RereadsAfterSave, "a read after a failed edit is not a reread")
	assert.Equal(t, 1, p.ToolErrors)
	assert.Equal(t, 1, p.Turns)
	assert.Equal(t, int64(100), p.InputTokens)
	assert.InDelta(t, 0.01, p.CostUSD, 1e-9)
	assert.Equal(t, "Built it.", tr.lastReply)
}

func TestProviderErrorsAreRemembered(t *testing.T) {
	p := Process{ToolCalls: map[string]int{}}
	tr := newEventTracker(&p)
	tr.observe([]byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"rate limited"}}`))
	assert.Equal(t, "rate limited", tr.providerError)
}

func TestStreamingDeltasAreNotKept(t *testing.T) {
	assert.False(t, keepEvent([]byte(`{"type":"message_update"}`)))
	assert.True(t, keepEvent([]byte(`{"type":"tool_execution_start"}`)))
}
