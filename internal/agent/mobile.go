package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// MobileChat is an idempotent view of the latest turn, not a Pi event dump.
// The regular stream contains arguments, raw tool output, provider diagnostics
// and private images. Project before retention and expose only named fields.
type MobileChat struct {
	SessionID   string              `json:"session_id"`
	StreamID    string              `json:"stream_id"`
	ArtifactID  string              `json:"artifact_id"`
	Revision    uint64              `json:"revision"`
	Phase       string              `json:"phase"`
	LastRequest string              `json:"last_request"`
	Saved       uint64              `json:"saved"`
	HomeSaved   uint64              `json:"home_saved"`
	Messages    []TranscriptMessage `json:"messages"`
	Partial     string              `json:"partial,omitempty"`
	Omitted     bool                `json:"omitted,omitempty"`
	Pending     *MobileQuestions    `json:"pending,omitempty"`
}

type MobileQuestions struct {
	ID        string     `json:"id"`
	Revision  uint64     `json:"revision"`
	Questions []Question `json:"questions"`
}

type promptRecord struct {
	digest   [32]byte
	accepted bool
}

// Only a mobile-started process has this observer. Session.mu protects it.
// A short wait returns a complete, bounded replacement. Background suspension
// or losing a response can neither duplicate a delta nor send a prompt.
type mobileObserver struct {
	device  string
	chat    MobileChat
	wake    chan struct{}
	prompts map[string]promptRecord
}

var ErrMobilePrompt = errors.New("check this conversation before sending another request")

func newMobileObserver(device string, baseline []TranscriptMessage) *mobileObserver {
	if device == "" {
		return nil
	}
	o := &mobileObserver{device: device, prompts: map[string]promptRecord{}}
	o.chat.Phase = "ready"
	o.chat.Revision = 1
	o.chat.Messages = []TranscriptMessage{}
	for _, row := range baseline {
		o.add(row)
	}
	return o
}

func (s *Session) OnDevice(device string) bool {
	return device != "" && s.mobile != nil && s.mobile.device == device
}

// OnAnyDevice reports whether the session was started from the native app.
func (s *Session) OnAnyDevice() bool {
	return s.mobile != nil
}

func clip(text string, n int) string {
	if len(text) <= n {
		return text
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n] + "…"
}

func (o *mobileObserver) add(row TranscriptMessage) {
	if row.Theme != nil {
		// The iPhone app has no theme-choice card; omit that transcript row.
		return
	}
	if row.Questions != nil {
		for _, q := range row.Questions.Questions {
			o.add(TranscriptMessage{Role: "assistant", Text: q.Question})
		}
		for _, answer := range row.Questions.Answers {
			o.add(TranscriptMessage{Role: "user", Text: strings.TrimSpace(strings.Join(answer.Selected, ", ") + " " + answer.Text)})
		}
		if row.Questions.Message != "" {
			o.add(TranscriptMessage{Role: "user", Text: row.Questions.Message})
		}
		return
	}
	rows := o.chat.Messages
	row.Text = clip(row.Text, 12<<10)
	size := len(row.Text)
	first := len(rows)
	for first > 0 && len(rows)-first < 63 && size+len(rows[first-1].Text) <= 64<<10 {
		first--
		size += len(rows[first].Text)
	}
	if first > 0 {
		o.chat.Omitted = true
		rows = slices.Clone(rows[first:])
	}
	o.chat.Messages = append(rows, row)
}

func (o *mobileObserver) notify() {
	o.chat.Revision++
	if o.wake != nil {
		close(o.wake)
		o.wake = nil
	}
}

func (o *mobileObserver) observe(line []byte) {
	var event struct {
		Type                  string
		IsError               bool
		Message               json.RawMessage
		AssistantMessageEvent struct{ Type, Delta string }
	}
	if json.Unmarshal(line, &event) != nil {
		return
	}
	switch event.Type {
	case "agent_start":
		o.chat.Phase = "working"
		o.chat.Partial = ""
	case "message_update":
		delta := event.AssistantMessageEvent
		if delta.Type != "text_delta" || len(o.chat.Partial) >= 12<<10 {
			return
		}
		o.chat.Partial = clip(o.chat.Partial+delta.Delta, 12<<10)
	case "message_end":
		var msg struct {
			Role, StopReason string
			Content          json.RawMessage
			Attachments      []AttachmentSummary `json:"attachments"`
			TurnID           string              `json:"turn_id"`
			Inherited        bool                `json:"inherited"`
		}
		if json.Unmarshal(event.Message, &msg) != nil || msg.Role != "user" && msg.Role != "assistant" {
			return
		}
		o.chat.Partial = ""
		for _, row := range project([]piMessage{{Role: msg.Role, Content: msg.Content,
			Attachments: msg.Attachments, TurnID: msg.TurnID, Inherited: msg.Inherited}}, nil) {
			if row.Questions == nil {
				o.add(row)
			}
		}
		if msg.StopReason == "error" {
			o.chat.Phase = "failed"
		}
		if msg.StopReason == "aborted" {
			o.chat.Phase = "stopped"
		}
	case "tool_execution_end":
		rows := o.chat.Messages
		if !event.IsError || len(rows) == 0 || rows[len(rows)-1].Role != "tool" {
			return
		}
		rows[len(rows)-1].Failed = true
	case "exhibit_artifact_saved", "exhibit_state_changed":
		o.chat.Saved++
	case "exhibit_home_widget_saved":
		o.chat.Saved++
		o.chat.HomeSaved++
	case "exhibit_guard_blocked":
		o.chat.Phase = "blocked"
	case "exhibit_spend_cap":
		o.chat.Phase = "allowance"
	case "exhibit_interaction":
		// Read the current interaction under the same lock at delivery.
	case "agent_settled":
		if o.chat.Phase == "working" || o.chat.Phase == "sending" {
			o.chat.Phase = "ready"
		}
		o.chat.Partial = ""
	default:
		return
	}
	o.notify()
}

// MobileUpdates wakes only for a change visible to the foreground UI. A
// bounded wait also lets the HTTP layer recheck enrollment before delivery.
func (s *Session) MobileUpdates(ctx context.Context, since uint64) (MobileChat, error) {
	s.mu.Lock()
	o := s.mobile
	if o == nil {
		s.mu.Unlock()
		return MobileChat{}, ErrMobilePrompt
	}
	if since == o.chat.Revision {
		if o.wake == nil {
			o.wake = make(chan struct{})
		}
		wake := o.wake
		s.mu.Unlock()
		timer := time.NewTimer(7 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return MobileChat{}, ctx.Err()
		case <-s.done:
			return MobileChat{}, ErrMobilePrompt
		case <-wake:
		case <-timer.C:
		}
		s.mu.Lock()
	}
	defer s.mu.Unlock()
	if s.closed || s.stopping {
		return MobileChat{}, ErrMobilePrompt
	}
	out := o.chat
	out.SessionID = s.ID
	out.StreamID = s.StreamID
	out.ArtifactID = s.ArtifactID()
	out.Messages = slices.Clone(out.Messages)
	if out.Messages == nil {
		out.Messages = []TranscriptMessage{}
	}
	for _, q := range s.interactions {
		if q.Pending() && q.Kind == InteractionQuestions && q.Questions != nil {
			out.Pending = &MobileQuestions{ID: q.ID, Revision: q.Revision, Questions: cloneQuestionRequest(q.Questions).Questions}
			break
		}
	}
	return out, nil
}

// MobilePrompt reserves the request ID before writing Pi's stdin. A repeated
// accepted ID is a read, including after settlement. An uncertain admission
// cannot be submitted again. The process ID is separately checked by the API.
func (s *Session) MobilePrompt(ctx context.Context, id, message, zone string) error {
	digest := sha256.Sum256([]byte(zone + "\x00" + message))
	s.mu.Lock()
	o := s.mobile
	if o == nil || id == "" {
		s.mu.Unlock()
		return ErrMobilePrompt
	}
	if old, exists := o.prompts[id]; exists {
		s.mu.Unlock()
		if old.digest == digest && old.accepted {
			return nil
		}
		return ErrMobilePrompt
	}
	if len(o.prompts) >= 512 || o.chat.Phase == "sending" || s.streaming || s.promptInFlight {
		s.mu.Unlock()
		return ErrMobilePrompt
	}
	o.prompts[id] = promptRecord{digest: digest}
	o.chat.Phase = "sending"
	o.notify()
	s.mu.Unlock()
	err := s.PromptIdle(ctx, message, nil, nil, zone)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		o.prompts[id] = promptRecord{digest: digest, accepted: true}
		o.chat.LastRequest = id
	} else if o.chat.Phase == "sending" {
		o.chat.Phase = "failed"
	}
	o.notify()
	return err
}

// Revoke the sidecar credential as well as disconnecting waiting readers.
func (m *Manager) CloseDevice(owner int64, device string) {
	var closing []*Session
	m.mu.Lock()
	for _, s := range m.sessions {
		if s.OwnerID == owner && s.OnDevice(device) {
			s.markStopping()
			closing = append(closing, s)
		}
	}
	m.mu.Unlock()
	for _, s := range closing {
		m.cfg.Credentials.Revoke(s.grant)
		s.kill()
	}
}
