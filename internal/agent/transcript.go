package agent

import (
	"bytes"
	"cmp"
	"encoding/json"
	"strings"

	"github.com/momja/Jigsmith/internal/exhibitcompat"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// A stored conversation is Pi's session file, and that is for Pi: it holds the
// system prompt, every tool result in full, the model's reasoning, and the
// provider and model that answered. None of that is what a person looking back
// at a conversation needs, and some of it is not theirs to be shown (on a
// platform instance the model is deliberately unreported, redact.go).
//
// So what leaves the server is a projection: the things a person saw — what
// they said, what the assistant said, which tools it used — built from named
// fields, so a field Pi adds later is not published by default.

// TranscriptMessage is one thing a person saw in a conversation.
type TranscriptMessage struct {
	// Role is "user", "assistant", or "tool" for a tool the assistant used.
	Role string `json:"role"`
	// Text is what was said; for a tool, what it did ("Editing artifact").
	Text string `json:"text"`
	// Images counts the pictures attached to something the user said. They are
	// not shown: a session file carries them inline as base64.
	Images int `json:"images,omitempty"`
	// Attachments are the ordered conversation references stored against this
	// user message. Only IDs are persisted; the API overlays authoritative
	// metadata from the private attachment inventory.
	Attachments []store.AttachmentSummary `json:"attachments,omitempty"`
	// AttachmentsInherited marks a follow-up that carried the previous active
	// set rather than a new selection.
	AttachmentsInherited bool `json:"attachments_inherited,omitempty"`
	// SubmissionID is the client request identity carried by the accepted row.
	SubmissionID string `json:"submission_id,omitempty"`
	// AttachmentFailure is a fixed safe failure code when projection failed.
	AttachmentFailure string `json:"attachment_failure,omitempty"`
	// Failed marks a tool that returned an error.
	Failed bool `json:"failed,omitempty"`
	// Unavailable marks a check that returned no report.
	Unavailable bool `json:"unavailable,omitempty"`
	// Questions contains only the explicitly projected prompts and answers,
	// never a tool's arbitrary details or source content.
	Questions *QuestionRequest `json:"questions,omitempty"`
	// Theme contains only the explicitly projected theme choice, never tool
	// arguments or arbitrary details.
	Theme *ThemeRequest `json:"theme,omitempty"`
}

// titleRunes is the longest a conversation's title gets.
const titleRunes = 80

// ConversationTitle shortens a conversation's first prompt to a line a list can
// show.
func ConversationTitle(prompt string) string {
	line := strings.Join(strings.Fields(prompt), " ")
	if r := []rune(line); len(r) > titleRunes {
		return string(r[:titleRunes-1]) + "…"
	}
	return line
}

// piMessage is the part of Pi's message envelope the projection reads.
type piMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCallID string          `json:"toolCallId"`
	IsError    bool            `json:"isError"`
	Details    json.RawMessage `json:"details"`
	EntryID    string          `json:"-"`
}

type referenceMessageMetadata struct {
	Attachments  []string
	SubmissionID string
	Inherited    bool
	Failure      string
	HasBinding   bool
}

// piBlock is one content block of a message.
type piBlock struct {
	Type      string         `json:"type"`
	Text      string         `json:"text"`
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

// Messages returns what a person saw in a stored conversation, whichever form
// it was kept in.
func Messages(t *store.Transcript) []TranscriptMessage {
	committed := decodeCommittedThemes(t.ThemeChoices)
	if t.Resumable {
		return projectSessionFile(t.SessionFile, committed)
	}
	return project(messageDump(t.Messages), committed)
}

// ProjectSessionFile returns what a person saw in a conversation kept as a Pi
// session file, in order. A line that is not an entry — anything unparseable —
// is skipped: the file is Pi's, and the projection reads what it understands.
func ProjectSessionFile(file string) []TranscriptMessage {
	return projectSessionFile(file, nil)
}

func projectSessionFile(file string, committed []committedTheme) []TranscriptMessage {
	messages, _ := parseSessionFile(file, committed)
	return messages
}

// parseSessionFile parses one Pi session file once, producing both the safe
// transcript projection and the ordered trusted attachment IDs from its exact
// prefix. Custom attachment entries carry only IDs, anchored to the accepted
// Pi user entry; metadata is resolved separately by the API.
func parseSessionFile(file string, committed []committedTheme) ([]TranscriptMessage, []string) {
	var msgs []piMessage
	references := map[string]*referenceMessageMetadata{}
	var attachmentIDs []string
	seenIDs := map[string]bool{}
	for _, line := range bytes.Split([]byte(file), []byte("\n")) {
		var entry struct {
			Type       string          `json:"type"`
			ID         string          `json:"id"`
			CustomType string          `json:"customType"`
			Message    piMessage       `json:"message"`
			Data       json.RawMessage `json:"data"`
		}
		if json.Unmarshal(line, &entry) != nil {
			continue
		}
		switch {
		case entry.Type == "custom" && (entry.CustomType == "jigsmith_source_read" || entry.CustomType == exhibitcompat.SourceReadEntry):
			// A host-prepared read is recorded explicitly, never attributed to
			// the model as a tool it chose to call. Snapshot bytes stay private.
			msgs = append(msgs, piMessage{Role: "prepared_source"})
		case entry.Type == "custom" && (entry.CustomType == themeRequestEntry || entry.CustomType == exhibitcompat.ThemeRequestEntry):
			var data struct {
				ToolCallID string `json:"toolCallId"`
				Token      string `json:"token"`
			}
			if json.Unmarshal(entry.Data, &data) == nil && data.ToolCallID != "" && validThemeToken(data.Token) {
				token, _ := json.Marshal(data.Token)
				msgs = append(msgs, piMessage{Role: "theme_request", ToolCallID: data.ToolCallID, Content: token})
			}
		case entry.Type == "custom" && entry.CustomType == referenceCustomType:
			var data struct {
				Anchor            string   `json:"anchor"`
				SubmissionID      string   `json:"submission_id"`
				Attachments       []string `json:"attachments"`
				Inherited         bool     `json:"inherited"`
				AttachmentFailure string   `json:"attachment_failure"`
			}
			if json.Unmarshal(entry.Data, &data) != nil || data.Anchor == "" {
				continue
			}
			meta := references[data.Anchor]
			if meta == nil {
				meta = &referenceMessageMetadata{}
				references[data.Anchor] = meta
			}
			ids := make([]string, 0, len(data.Attachments))
			for _, id := range data.Attachments {
				if id == "" || len(id) > 255 {
					continue
				}
				ids = append(ids, id)
				if !seenIDs[id] {
					seenIDs[id] = true
					attachmentIDs = append(attachmentIDs, id)
				}
			}
			failure := ""
			if data.AttachmentFailure != "" {
				failure = safeReferenceFailureCode(data.AttachmentFailure)
			}
			if failure == "" {
				meta.HasBinding = true
				meta.Attachments = ids
				meta.SubmissionID = data.SubmissionID
				meta.Inherited = data.Inherited
			} else {
				if !meta.HasBinding && len(ids) == 0 {
					meta.Attachments = []string{}
					meta.Inherited = data.Inherited
				}
				if meta.SubmissionID == "" {
					meta.SubmissionID = data.SubmissionID
				}
				meta.Failure = failure
			}
		case entry.Type == "message":
			entry.Message.EntryID = entry.ID
			msgs = append(msgs, entry.Message)
		}
	}
	if len(references) == 0 {
		references = nil
	}
	return projectWithReferences(msgs, references, committed), attachmentIDs
}

// ProjectMessageDump is ProjectSessionFile for a conversation kept before
// session files were: Pi's message list as one JSON array.
func ProjectMessageDump(dump string) []TranscriptMessage {
	return project(messageDump(dump), nil)
}

func messageDump(dump string) []piMessage {
	var msgs []piMessage
	if json.Unmarshal([]byte(dump), &msgs) != nil {
		return nil
	}
	return msgs
}

func project(msgs []piMessage, committed []committedTheme) []TranscriptMessage {
	return projectWithReferences(msgs, nil, committed)
}

func projectWithReferences(msgs []piMessage, references map[string]*referenceMessageMetadata, committed []committedTheme) []TranscriptMessage {
	out := []TranscriptMessage{}
	// Match each result to the preceding call. Providers can reuse a tool ID
	// in a later turn. Its reply must not replace an earlier outcome.
	type pendingTool struct {
		row  int
		name string
	}
	pending := map[string]pendingTool{}
	themeRowsByCall := map[string][]int{}
	themeRowsByToken := map[string]int{}
	for _, m := range msgs {
		switch m.Role {
		case "theme_request":
			rows := themeRowsByCall[m.ToolCallID]
			if len(rows) == 0 {
				continue
			}
			var token string
			if json.Unmarshal(m.Content, &token) == nil && validThemeToken(token) {
				themeRowsByToken[token] = rows[len(rows)-1]
			}
		case "toolResult":
			call, ok := pending[m.ToolCallID]
			if !ok {
				continue
			}
			delete(pending, m.ToolCallID)
			out[call.row].projectResult(call.name, m)
		case "user":
			text, images := userContent(m.Content)
			row := TranscriptMessage{Role: "user", Text: withoutHostNotices(text), Images: images}
			if meta := references[m.EntryID]; meta != nil {
				summaries := make([]store.AttachmentSummary, 0, len(meta.Attachments))
				for _, id := range meta.Attachments {
					summaries = append(summaries, store.AttachmentSummary{ID: id})
				}
				row.Attachments = summaries
				row.AttachmentsInherited = meta.Inherited
				row.SubmissionID = meta.SubmissionID
				row.AttachmentFailure = meta.Failure
			}
			out = append(out, row)
		case "assistant":
			var blocks []piBlock
			if json.Unmarshal(m.Content, &blocks) != nil {
				continue
			}
			for _, b := range blocks {
				switch b.Type {
				case "text":
					if strings.TrimSpace(b.Text) != "" {
						out = append(out, TranscriptMessage{Role: "assistant", Text: b.Text})
					}
				case "toolCall":
					if b.Name == "choose_theme" {
						request := ThemeRequest{Cancelled: true, Expired: true}
						pending[b.ID] = pendingTool{row: len(out), name: b.Name}
						themeRowsByCall[b.ID] = append(themeRowsByCall[b.ID], len(out))
						out = append(out, TranscriptMessage{Role: "theme", Theme: &request})
						continue
					}
					if b.Name == "ask_user" {
						args, _ := json.Marshal(b.Arguments)
						var prompts struct {
							Questions []Question `json:"questions"`
						}
						_ = json.Unmarshal(args, &prompts)
						request := QuestionRequest{Questions: prompts.Questions, Cancelled: true, Expired: true}
						if validQuestions(request.Questions) {
							pending[b.ID] = pendingTool{row: len(out), name: b.Name}
							out = append(out, TranscriptMessage{Role: "questions", Questions: &request})
							continue
						}
					}
					pending[b.ID] = pendingTool{row: len(out), name: b.Name}
					out = append(out, TranscriptMessage{
						Role: "tool", Text: toolLabel(b.Name, b.Arguments),
						Unavailable: b.Name == "get_diagnostics", // until a report arrives
					})
				}
			}
		}
	}
	applied := map[int]bool{}
	for _, outcome := range committed {
		if row, ok := themeRowsByToken[outcome.Token]; ok && !applied[row] {
			out[row].Theme = committedThemeRequest(outcome)
			applied[row] = true
		}
	}
	// Insert unmatched outcomes in commit order against the growing slice:
	// their positions were recorded from the displayed rows (including earlier
	// unmatched choices), so sequential insertion keeps the same coordinates
	// even when a resumed file later adds turns between them.
	for _, outcome := range committed {
		if _, ok := themeRowsByToken[outcome.Token]; ok {
			continue
		}
		at := len(out)
		if outcome.Position > 0 {
			at = outcome.Position - 1
			if at < 0 {
				at = 0
			}
			if at > len(out) {
				at = len(out)
			}
		}
		out = append(out, TranscriptMessage{})
		copy(out[at+1:], out[at:])
		out[at] = TranscriptMessage{Role: "theme", Theme: committedThemeRequest(outcome)}
	}
	return out
}

func committedThemeRequest(outcome committedTheme) *ThemeRequest {
	if outcome.Cancelled {
		return &ThemeRequest{Cancelled: true}
	}
	return &ThemeRequest{Look: outcome.Look}
}

// toolStatus is the outcome our extension puts in a tool result's details.
type toolStatus struct {
	Jigsmith string `json:"jigsmith"`
	Exhibit  string `json:"exhibit"` // in conversations from before the rename
}

func (s toolStatus) value() string { return cmp.Or(s.Jigsmith, s.Exhibit) }

// Only statuses and validated answers can change the row. The result text
// and arbitrary details stay in Pi's session file.
func (row *TranscriptMessage) projectResult(name string, m piMessage) {
	row.Failed = m.IsError && row.Role == "tool"
	if name == "choose_theme" && row.Role == "theme" {
		if m.IsError {
			return
		}
		var result themeResultDetails
		if json.Unmarshal(m.Details, &result) == nil {
			if theme, ok := themeResult(result); ok {
				row.Theme = &theme
			}
		}
		return
	}
	if name == "get_diagnostics" {
		var status toolStatus
		_ = json.Unmarshal(m.Details, &status)
		row.Unavailable = !m.IsError && status.value() != "diagnostics_read"
		switch {
		case m.IsError && status.value() == "state_private":
			row.Text = messages.Text(messages.EnglishUS, "server.agent.tool.diagnosticsPrivate")
		case m.IsError:
			row.Text = messages.Text(messages.EnglishUS, "server.agent.tool.diagnosticsFailed")
		case row.Unavailable:
			row.Text = messages.Text(messages.EnglishUS, "server.agent.tool.diagnosticsUnavailable")
		default:
			row.Text = messages.Text(messages.EnglishUS, "server.agent.tool.diagnosticsChecked")
		}
		return
	}
	if m.IsError || row.Role != "questions" {
		return
	}
	var result struct {
		toolStatus
		QuestionRequest
	}
	if json.Unmarshal(m.Details, &result) != nil || result.value() != "questions_answered" || !validQuestions(result.Questions) {
		return
	}
	answer := QuestionResponse{Answers: result.Answers, Message: result.Message, Cancelled: result.Cancelled}
	if validateQuestionResponse(result.Questions, answer) == nil {
		result.Pending = false
		result.ID, result.ToolCallID = "", ""
		row.Questions = &result.QuestionRequest
	}
}

// userContent flattens a user message — a string, or text and image blocks —
// to its text and a count of its images.
func userContent(raw json.RawMessage) (string, int) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, 0
	}
	var blocks []piBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return "", 0
	}
	var text []string
	images := 0
	for _, b := range blocks {
		switch b.Type {
		case "text":
			text = append(text, b.Text)
		case "image":
			images++
		}
	}
	return strings.Join(text, "\n"), images
}

// toolLabel says what a tool call did, in the words the live chat uses for it
// (web/gallery/modify-conversation.js toolStatusLabel). Arguments are read for a title or a key and
// nothing else: the rest of a call — an artifact's whole source, say — is not
// something to publish to read a conversation.
func toolLabel(name string, args map[string]any) string {
	str := func(k, fallback string) string {
		if v, ok := args[k].(string); ok && v != "" {
			return v
		}
		return fallback
	}
	loc := messages.EnglishUS
	switch name {
	case "create_artifact":
		return messages.Text(loc, "server.agent.tool.creatingArtifact", "title", str("title", "artifact"))
	case "write_artifact":
		return messages.Text(loc, "server.agent.tool.writingArtifact")
	case "edit_artifact":
		return messages.Text(loc, "server.agent.tool.editingArtifact")
	case "get_artifact":
		return messages.Text(loc, "server.agent.tool.readingArtifact")
	case "get_home_widget":
		return messages.Text(loc, "server.agent.tool.readingHomeWidget")
	case "set_home_widget":
		return messages.Text(loc, "server.agent.tool.savingHomeWidget")
	case "set_widget":
		return messages.Text(loc, "server.agent.tool.savingWidget")
	case "edit_widget":
		return messages.Text(loc, "server.agent.tool.editingWidget")
	case "get_widget":
		return messages.Text(loc, "server.agent.tool.readingWidget")
	case "list_actions":
		return messages.Text(loc, "server.agent.tool.readingActions")
	case "get_permissions":
		return messages.Text(loc, "server.agent.tool.checkingPermissions")
	case "request_permission":
		return messages.Text(loc, "server.agent.tool.requestingPermission")
	case "call_action":
		if action := str("name", ""); action != "" {
			return messages.Text(loc, "server.agent.tool.runningAction", "name", action)
		}
		return messages.Text(loc, "server.agent.tool.runningAppAction")
	case "get_state":
		return messages.Text(loc, "server.agent.tool.readingState")
	case "set_state":
		return messages.Text(loc, "server.agent.tool.settingKey", "key", str("key", ""))
	case "delete_state":
		if k := str("key", ""); k != "" {
			return messages.Text(loc, "server.agent.tool.deletingKey", "key", k)
		}
		return messages.Text(loc, "server.agent.tool.erasingState")
	case "get_selection":
		return messages.Text(loc, "server.agent.tool.readingSelection")
	case "get_diagnostics":
		return messages.Text(loc, "server.agent.tool.readingDiagnostics")
	case "codemode":
		return messages.Text(loc, "server.agent.tool.computing")
	case "get_current_time":
		return messages.Text(loc, "server.agent.tool.checkingTime")
	case "ask_user":
		return messages.Text(loc, "server.agent.tool.askingYou")
	}
	return name
}
