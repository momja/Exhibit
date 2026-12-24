package agent

import (
	"bytes"
	"encoding/json"
	"strings"
)

// Provider diagnostics for an attachment-bearing turn can echo the private
// file bytes the provider just rejected. Sanitize them before logging,
// broadcasting or persisting the Pi session file, for every provider mode and
// for retry/compaction envelopes as well as assistant error messages.
func redactAttachmentProviderDiagnostics(doc []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(doc))
	// Keep millisecond timestamps as exact integers, like redact.go.
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return doc
	}
	event, ok := v.(map[string]any)
	if !ok {
		return doc
	}
	changed := false
	switch event["type"] {
	case "message_start", "message_end", "turn_end", "message":
		changed = sanitizeAssistantErrorMessage(event["message"]) || changed
	case "message_update":
		changed = sanitizeAssistantErrorMessage(event["message"]) || changed
		if update, ok := event["assistantMessageEvent"].(map[string]any); ok {
			changed = sanitizeAssistantErrorMessage(update["error"]) || changed
		}
	case "agent_end":
		if messages, ok := event["messages"].([]any); ok {
			for _, message := range messages {
				if sanitizeAssistantErrorMessage(message) {
					changed = true
				}
			}
		}
	case "auto_retry_start", "compaction_end", "summarization_retry_scheduled":
		changed = replaceAttachmentProviderDetail(event, "errorMessage") || changed
	case "auto_retry_end":
		changed = replaceAttachmentProviderDetail(event, "finalError") || changed
	case "extension_error":
		if detail, ok := event["error"].(string); ok && detail != "" &&
			detail != attachmentProjectionFailedError && detail != platformAgentFailureMessage {
			event["error"] = platformAgentFailureMessage
			changed = true
		}
	}
	if !changed {
		return doc
	}
	out, err := json.Marshal(v)
	if err != nil {
		return doc
	}
	return out
}

func sanitizeAssistantErrorMessage(v any) bool {
	message, ok := v.(map[string]any)
	if !ok || message["role"] != "assistant" || message["stopReason"] != "error" {
		return false
	}
	return replaceAttachmentProviderDetail(message, "errorMessage")
}

func replaceAttachmentProviderDetail(fields map[string]any, name string) bool {
	detail, ok := fields[name].(string)
	if !ok || detail == "" || detail == platformAgentFailureMessage {
		return false
	}
	fields[name] = platformAgentFailureMessage
	return true
}

// sanitizeAttachmentSessionDiagnostics rewrites only provider error fields on
// assistant messages belonging to an attachment turn. Other conversation data
// and non-attachment turns stay byte-for-byte untouched.
func sanitizeAttachmentSessionDiagnostics(file string) string {
	if !strings.Contains(file, attachmentCustomType) {
		return file
	}
	lines := strings.Split(file, "\n")
	type sessionNode struct {
		parent string
		user   bool
	}
	nodes := map[string]*sessionNode{}
	anchors := map[string]bool{}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var entry struct {
			Type       string          `json:"type"`
			ID         string          `json:"id"`
			ParentID   string          `json:"parentId"`
			CustomType string          `json:"customType"`
			Data       json.RawMessage `json:"data"`
			Message    json.RawMessage `json:"message"`
		}
		if json.Unmarshal([]byte(trimmed), &entry) != nil {
			continue
		}
		if entry.ID != "" {
			node := nodes[entry.ID]
			if node == nil {
				node = &sessionNode{}
				nodes[entry.ID] = node
			}
			node.parent = entry.ParentID
			if entry.Type == "message" && len(entry.Message) > 0 {
				var message struct {
					Role string `json:"role"`
				}
				if json.Unmarshal(entry.Message, &message) == nil && message.Role == "user" {
					node.user = true
				}
			}
		}
		if entry.Type == "custom" && entry.CustomType == attachmentCustomType {
			var data struct {
				Anchor string `json:"anchor"`
			}
			if json.Unmarshal(entry.Data, &data) == nil && data.Anchor != "" {
				anchors[data.Anchor] = true
			}
		}
	}
	if len(anchors) == 0 {
		return file
	}
	memo := map[string]bool{}
	var inAttachmentTurn func(id string) bool
	inAttachmentTurn = func(id string) bool {
		if id == "" {
			return false
		}
		if value, ok := memo[id]; ok {
			return value
		}
		seen := map[string]bool{}
		owner := ""
		for current := id; current != ""; {
			if seen[current] {
				break
			}
			seen[current] = true
			node := nodes[current]
			if node == nil {
				break
			}
			if node.user {
				owner = current
				break
			}
			current = node.parent
		}
		result := owner != "" && anchors[owner]
		memo[id] = result
		return result
	}
	changed := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var entry struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if json.Unmarshal([]byte(trimmed), &entry) != nil || entry.Type != "message" || entry.ID == "" {
			continue
		}
		if !inAttachmentTurn(entry.ID) {
			continue
		}
		sanitized := redactAttachmentProviderDiagnostics([]byte(trimmed))
		if string(sanitized) == trimmed {
			continue
		}
		lines[i] = string(sanitized)
		changed = true
	}
	if !changed {
		return file
	}
	return strings.Join(lines, "\n")
}
