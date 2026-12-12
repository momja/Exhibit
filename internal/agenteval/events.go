package agenteval

import (
	"encoding/json"
	"strings"
)

// eventTracker folds a session's Pi event stream into Process metrics.
type eventTracker struct {
	p *Process
	// lastSaved is "artifact" or "widget" when the most recent completed tool
	// call saved that thing, so an immediate read of it can be counted.
	lastSaved     string
	lastReply     string
	providerError string
}

func newEventTracker(p *Process) *eventTracker { return &eventTracker{p: p} }

// observedEvent is the little of an event the harness acts on.
type observedEvent struct {
	Type      string
	RequestID string
	Pending   bool
}

var saveTools = map[string]string{
	"create_artifact": "artifact", "write_artifact": "artifact", "edit_artifact": "artifact",
	"set_widget": "widget", "edit_widget": "widget",
}

var readTools = map[string]string{"get_artifact": "artifact", "get_widget": "widget"}

func (t *eventTracker) observe(raw []byte) observedEvent {
	var ev struct {
		Type      string          `json:"type"`
		RequestID string          `json:"requestId"`
		Pending   bool            `json:"pending"`
		ToolName  string          `json:"toolName"`
		IsError   bool            `json:"isError"`
		Message   json.RawMessage `json:"message"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return observedEvent{}
	}
	switch ev.Type {
	case "turn_end":
		t.p.Turns++
	case "tool_execution_start":
		t.p.ToolCalls[ev.ToolName]++
		if kind, ok := readTools[ev.ToolName]; ok && kind == t.lastSaved {
			t.p.RereadsAfterSave++
		}
	case "tool_execution_end":
		if ev.IsError {
			t.p.ToolErrors++
			t.lastSaved = ""
		} else {
			t.lastSaved = saveTools[ev.ToolName]
		}
	case "message_end":
		t.observeMessage(ev.Message)
	}
	return observedEvent{Type: ev.Type, RequestID: ev.RequestID, Pending: ev.Pending}
}

func (t *eventTracker) observeMessage(raw json.RawMessage) {
	var msg struct {
		Role         string          `json:"role"`
		StopReason   string          `json:"stopReason"`
		ErrorMessage string          `json:"errorMessage"`
		Content      json.RawMessage `json:"content"`
		Usage        *struct {
			Input     float64 `json:"input"`
			Output    float64 `json:"output"`
			CacheRead float64 `json:"cacheRead"`
			Cost      struct {
				Total float64 `json:"total"`
			} `json:"cost"`
		} `json:"usage"`
	}
	if json.Unmarshal(raw, &msg) != nil || msg.Role != "assistant" {
		return
	}
	if msg.Usage != nil {
		t.p.InputTokens += int64(msg.Usage.Input)
		t.p.OutputTokens += int64(msg.Usage.Output)
		t.p.CacheRead += int64(msg.Usage.CacheRead)
		t.p.CostUSD += msg.Usage.Cost.Total
	}
	if msg.StopReason == "error" {
		t.providerError = msg.ErrorMessage
		if t.providerError == "" {
			t.providerError = "the provider returned an error"
		}
		return
	}
	t.providerError = ""
	if text := strings.TrimSpace(contentText(msg.Content)); text != "" {
		t.lastReply = text
	}
}

// contentText flattens a message's content, a string or a list of parts, to
// its text parts.
func contentText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var b strings.Builder
	for _, p := range parts {
		if p.Type == "text" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// keepEvent reports whether an event belongs in the saved event log. Streaming
// deltas are dropped: they repeat what message_end records in full and make up
// almost all of the stream by count.
func keepEvent(raw []byte) bool {
	var ev struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return false
	}
	switch ev.Type {
	case "message_update", "tool_execution_update":
		return false
	}
	return true
}
