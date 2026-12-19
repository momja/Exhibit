package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/stretchr/testify/assert"
)

func recordedAgentStream(oldest, since uint64, records ...agent.StreamEvent) string {
	events := make(chan agent.StreamEvent, len(records))
	for _, event := range records {
		events <- event
	}
	close(events)
	response := httptest.NewRecorder()
	streamAgentEvents(response, httptest.NewRequest(http.MethodGet, "/events", nil), response, events, oldest, since, []byte(`{"type":"exhibit_stream_gap"}`))
	return response.Body.String()
}

func TestAgentStreamResumesMarkdownAtAcknowledgedDelta(t *testing.T) {
	wire := recordedAgentStream(1, 2,
		agent.StreamEvent{Sequence: 1, Data: markdownWireEvent("text_delta", "**bo", 0)},
		agent.StreamEvent{Sequence: 2, Data: markdownWireEvent("text_delta", "ld**", 0)},
		agent.StreamEvent{Sequence: 3, Data: markdownWireEvent("text_delta", " and more", 0)},
		agent.StreamEvent{Sequence: 4, Data: markdownWireEvent("text_end", "**bold** and more", 0)},
	)
	assert.True(t, strings.HasPrefix(wire, "data: "), "the open block is refreshed before live events")
	assert.Contains(t, wire, `"type":"exhibit_message"`)
	assert.Contains(t, wire, `\u003cstrong\u003ebold\u003c/strong\u003e`)
	assert.NotContains(t, wire, "id: 1\n")
	assert.NotContains(t, wire, "id: 2\n")
	assert.Contains(t, wire, "id: 3\n")
	assert.Contains(t, wire, "id: 4\n")
}

func TestAgentStreamDistinguishesExpiredReplayAndSlowSubscribers(t *testing.T) {
	delta := markdownWireEvent("text_delta", "tail", 0)
	t.Run("retention expired", func(t *testing.T) {
		wire := recordedAgentStream(8, 3, agent.StreamEvent{Sequence: 8, Data: delta})
		assert.True(t, strings.HasPrefix(wire, "id: 7\ndata: {\"type\":\"exhibit_stream_gap\"}\n\n"))
		assert.Contains(t, wire, "id: 8\ndata: "+string(delta), "an incomplete Markdown block stays plain text")
	})
	t.Run("only the Markdown prefix expired", func(t *testing.T) {
		wire := recordedAgentStream(8, 8,
			agent.StreamEvent{Sequence: 8, Data: delta},
			agent.StreamEvent{Sequence: 9, Data: markdownWireEvent("text_delta", " continues", 0)},
			agent.StreamEvent{Sequence: 10, Data: markdownWireEvent("text_end", "**the whole block**", 0)},
		)
		assert.NotContains(t, wire, "exhibit_stream_gap")
		assert.NotContains(t, wire, "exhibit_message")
		assert.Contains(t, wire, `\u003cstrong\u003ethe whole block\u003c/strong\u003e`)
	})
	t.Run("subscriber fell behind", func(t *testing.T) {
		wire := recordedAgentStream(8, 7, agent.StreamEvent{Sequence: 10, Data: delta})
		assert.Empty(t, wire, "disconnect so the browser can retry from its cursor")
	})
}
