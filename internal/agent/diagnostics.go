package agent

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// PreviewPeriod lets an owner page recognize an uninterrupted privacy
// setting before a conversation exists. A change in another tab invalidates
// the marker even when the default changes back. Losing a marker on restart
// or eviction simply discards the older errors. No reports are cached here.
func (m *Manager) PreviewPeriod(artifactID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if period := m.previewPeriods[artifactID]; period != "" {
		return period
	}
	if m.previewPeriods == nil || len(m.previewPeriods) >= 4096 {
		m.previewPeriods = make(map[string]string)
	}
	period := uuid.NewString()
	m.previewPeriods[artifactID] = period
	return period
}

// PreviewDiagnostics is a snapshot of the document the person is using.
// Only fixed categories and bounded numbers cross the frame boundary.
// Error text, stack traces and URLs can all contain private values.
type PreviewDiagnostics struct {
	Version   int                 `json:"version"`
	Width     uint16              `json:"width"`
	Height    uint16              `json:"height"`
	Events    []PreviewDiagnostic `json:"events"`
	Truncated bool                `json:"truncated,omitempty"`
}

type PreviewDiagnostic struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
	Line   uint32 `json:"line,omitempty"`
	Column uint32 `json:"column,omitempty"`
	Count  uint16 `json:"count"`
	AgeMS  uint32 `json:"age_ms"`
}

func (d *PreviewDiagnostics) Valid() bool {
	if d == nil || d.Version <= 0 || d.Events == nil || len(d.Events) > 20 {
		return false
	}
	total := 0
	for _, event := range d.Events {
		total += int(event.Count)
		if event.Count == 0 || total > 20 || !event.validCategory() {
			return false
		}
	}
	return true
}

func (e PreviewDiagnostic) validCategory() bool {
	switch e.Kind {
	case "error", "unhandledrejection":
		switch e.Detail {
		case "Error", "TypeError", "ReferenceError", "SyntaxError", "RangeError", "URIError", "EvalError", "AggregateError", "DOMException", "unknown":
			return true
		}
	case "resource":
		switch e.Detail {
		case "script", "link", "img", "video", "audio", "source", "track", "iframe", "other":
			return true
		}
	case "policy":
		switch e.Detail {
		case "connect-src", "script-src", "script-src-elem", "script-src-attr", "img-src", "font-src", "style-src", "style-src-elem", "style-src-attr", "media-src", "worker-src", "frame-src", "form-action", "other":
			return true
		}
	}
	return false
}

type diagnosticsRequest struct {
	id     string
	result chan *PreviewDiagnostics
}

// RequestDiagnostics asks the page driving this turn for a fresh snapshot.
// A disconnected tab, a simultaneous read or an earlier client can leave us
// without an answer. Never substitute a previous document's diagnostics.
func (s *Session) RequestDiagnostics(ctx context.Context) (*PreviewDiagnostics, uint64) {
	s.mu.Lock()
	revision := s.privacyRevision
	if ctx.Err() != nil || !s.streaming || s.stopping || s.closed || s.aborting || s.interactionsStopped || s.diagnostics != nil {
		s.mu.Unlock()
		return nil, revision
	}
	req := &diagnosticsRequest{id: uuid.NewString(), result: make(chan *PreviewDiagnostics, 1)}
	s.diagnostics = req
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.diagnostics == req {
			s.diagnostics = nil
		}
		s.mu.Unlock()
	}()

	event, _ := json.Marshal(map[string]any{
		"type": "exhibit_diagnostics_requested", "request_id": req.id, "privacy_revision": revision,
	})
	s.broadcast(event)
	select {
	case snapshot := <-req.result:
		return snapshot, revision
	case <-ctx.Done():
	case <-s.Done():
	case <-time.After(4 * time.Second):
	}
	return nil, revision
}

// AnswerDiagnostics delivers at most one reply, exclusively to the waiting
// call. A late answer cannot overwrite another turn's data.
func (s *Session) AnswerDiagnostics(id string, snapshot *PreviewDiagnostics) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.diagnostics == nil || s.diagnostics.id != id || s.stopping || s.closed {
		return false
	}
	s.finishDiagnosticsLocked(snapshot)
	return true
}

func (s *Session) finishDiagnosticsLocked(snapshot *PreviewDiagnostics) {
	if s.diagnostics != nil {
		s.diagnostics.result <- snapshot
		s.diagnostics = nil
	}
}
