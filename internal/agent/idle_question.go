package agent

import "time"

// Keep only the identity of the interrupted turn. The browser holds its own
// draft, and the ordinary transcript supplies the last settled conversation.
type idleQuestion struct {
	owner                     int64
	artifact, stream, request string
	private                   *bool
	until                     time.Time
}

func (q idleQuestion) matches(opts CreateOpts) bool {
	return q.stream == opts.IdleQuestionStream && q.owner == opts.OwnerID &&
		q.artifact == opts.ArtifactID && time.Now().Before(q.until) && opts.MobileDeviceID == ""
}

// Called under both manager and session locks. Never replay an approval or a
// reply that may already have reached the tool.
func (m *Manager) rememberQuestion(s *Session) string {
	if s.grant == nil || !s.grant.Scope().Modify || s.aborting || s.interactionsStopped {
		return ""
	}
	var id string
	for _, i := range s.interactions {
		if !i.Pending() || !i.Blocking {
			continue
		}
		if i.Kind != InteractionQuestions || id != "" {
			return ""
		}
		id = i.ID
	}
	if id != "" {
		if m.idleQuestions == nil {
			m.idleQuestions = make(map[string]idleQuestion)
		}
		m.idleQuestions[s.ID] = idleQuestion{
			owner: s.OwnerID, artifact: s.ArtifactID(), stream: s.StreamID, request: id,
			private: s.grant.StateChoice(), until: time.Now().Add(24 * time.Hour),
		}
	}
	return id
}

// IdleQuestion identifies a lost waiter even if the browser missed the last
// stream event. Other owners and ordinary session closures still see a 404.
func (m *Manager) IdleQuestion(owner int64, id string) (stream, request string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	q := m.idleQuestions[id]
	if q.owner != owner || !time.Now().Before(q.until) {
		return "", ""
	}
	return q.stream, q.request
}
