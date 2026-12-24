package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"sync"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/messages"
)

// Submission idempotency for private conversation attachment sends (Exh-b81t).
//
// A browser hashes its stable submission_id per logical send. Replaying the
// same parsed request body returns the recorded outcome without staging or
// prompting again; reusing the id for a different body is a conflict. Records
// live in bounded per-conversation rings so a long-lived process cannot grow
// memory with every send.

const (
	maxAgentSubmissionsPerSession = 64
	maxAgentSubmissionSessions    = 128
)

type agentSubmissionScope struct {
	ownerID   int64
	sessionID string
	// streamID identifies the live process. A conversation resumed after a
	// restart reuses sessionID with a new streamID, and compact accepted
	// identities belong to the stream lifetime, never the older process.
	streamID string
}

type agentSubmissionRecord struct {
	fingerprint [32]byte
	ready       chan struct{}
	complete    bool
	status      int
	header      http.Header
	body        []byte
	turnID      string
}

// agentSubmissionAccepted is the compact identity retained for a live stream
// even after its detailed replay body is evicted from the bounded cache. It
// proves an exact retry belongs to an earlier attempt that must never be
// dispatched again. Accepted identities were accepted; uncertain identities
// are retained 5xx sends whose delivery could have occurred, so they only
// claim acceptance when the live runtime later proves the exact turn.
type agentSubmissionAccepted struct {
	fingerprint [32]byte
	turnID      string
	uncertain   bool
}

type agentSubmissionSession struct {
	records map[string]*agentSubmissionRecord
	// order keeps every detailed record, including incomplete in-flight sends,
	// until it can be evicted as a completed outcome. An in-flight record is
	// never dropped from this ordering merely because it is not evictable yet.
	order []string
}

type agentSubmissionStore struct {
	mu       sync.Mutex
	sessions map[agentSubmissionScope]*agentSubmissionSession
	order    []agentSubmissionScope
	accepted map[agentSubmissionScope]map[string]agentSubmissionAccepted
}

type agentSubmissionRole int

const (
	agentSubmissionOwner agentSubmissionRole = iota
	agentSubmissionReplay
	agentSubmissionWait
	agentSubmissionConflict
	// agentSubmissionExpired means the exact submission has a retained
	// compact identity earlier in this stream, but its detailed response has
	// aged out of the bounded cache. The caller must never dispatch it again;
	// it reconciles exact turn proof when available and otherwise answers a
	// safe unknown without falsely claiming acceptance.
	agentSubmissionExpired
)

func (s *agentSubmissionStore) acquire(scope agentSubmissionScope, id string, fingerprint [32]byte) (*agentSubmissionRecord, agentSubmissionRole) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions == nil {
		s.sessions = map[agentSubmissionScope]*agentSubmissionSession{}
	}
	if session := s.sessions[scope]; session != nil {
		if existing := session.records[id]; existing != nil {
			if existing.fingerprint != fingerprint {
				return nil, agentSubmissionConflict
			}
			if existing.complete {
				return existing, agentSubmissionReplay
			}
			return existing, agentSubmissionWait
		}
	}
	if accepted := s.accepted[scope]; accepted != nil {
		if identity, ok := accepted[id]; ok {
			if identity.fingerprint != fingerprint {
				return nil, agentSubmissionConflict
			}
			return nil, agentSubmissionExpired
		}
	}
	if len(s.sessions) >= maxAgentSubmissionSessions {
		s.evictSessionLocked()
	}
	session := s.sessions[scope]
	if session == nil {
		session = &agentSubmissionSession{records: map[string]*agentSubmissionRecord{}}
		s.sessions[scope] = session
		s.order = append(s.order, scope)
	}
	for len(session.records) >= maxAgentSubmissionsPerSession {
		if !s.evictRecordLocked(session) {
			// Capacity is soft only for sends still in flight: keeping their
			// records is what lets duplicate waiters join the original send.
			break
		}
	}
	record := &agentSubmissionRecord{fingerprint: fingerprint, ready: make(chan struct{})}
	session.records[id] = record
	session.order = append(session.order, id)
	return record, agentSubmissionOwner
}

// evictRecordLocked removes the oldest completed detailed outcome while
// preserving every incomplete record in the eviction order.
func (s *agentSubmissionStore) evictRecordLocked(session *agentSubmissionSession) bool {
	for i := 0; i < len(session.order); {
		id := session.order[i]
		record := session.records[id]
		if record == nil {
			session.order = append(session.order[:i], session.order[i+1:]...)
			continue
		}
		if !record.complete {
			i++
			continue
		}
		delete(session.records, id)
		session.order = append(session.order[:i], session.order[i+1:]...)
		return true
	}
	return false
}

// evictSessionLocked clears the oldest detailed cache that has no in-flight
// sends. Compact accepted identities live in a separate map, so a live
// stream's accepted submissions survive activity in other conversations.
func (s *agentSubmissionStore) evictSessionLocked() {
	for i := 0; i < len(s.order); {
		scope := s.order[i]
		session := s.sessions[scope]
		if session == nil {
			s.order = append(s.order[:i], s.order[i+1:]...)
			continue
		}
		busy := false
		for _, record := range session.records {
			if !record.complete {
				busy = true
				break
			}
		}
		if busy {
			i++
			continue
		}
		delete(s.sessions, scope)
		s.order = append(s.order[:i], s.order[i+1:]...)
		return
	}
}

func (s *agentSubmissionStore) removeSessionRecordLocked(scope agentSubmissionScope, id string, record *agentSubmissionRecord) {
	session := s.sessions[scope]
	if session == nil || session.records[id] != record {
		return
	}
	delete(session.records, id)
	for i, existing := range session.order {
		if existing == id {
			session.order = append(session.order[:i], session.order[i+1:]...)
			break
		}
	}
	if len(session.records) != 0 {
		return
	}
	delete(s.sessions, scope)
	for i, existing := range s.order {
		if existing == scope {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
}

func (s *agentSubmissionStore) complete(scope agentSubmissionScope, id string, record *agentSubmissionRecord, result bufferedAgentResponse, turnID string, retain bool) {
	body := append([]byte(nil), result.body.Bytes()...)
	header := result.header.Clone()
	s.mu.Lock()
	record.status = result.status
	record.header = header
	record.body = body
	record.turnID = turnID
	record.complete = true
	if retain {
		if session := s.sessions[scope]; session != nil && session.records[id] == record {
			if s.accepted == nil {
				s.accepted = map[agentSubmissionScope]map[string]agentSubmissionAccepted{}
			}
			accepted := s.accepted[scope]
			if accepted == nil {
				accepted = map[string]agentSubmissionAccepted{}
				s.accepted[scope] = accepted
			}
			accepted[id] = agentSubmissionAccepted{
				fingerprint: record.fingerprint,
				turnID:      turnID,
				uncertain:   result.status >= http.StatusBadRequest,
			}
		}
	}
	close(record.ready)
	if !retain {
		// Waiters already hold record and read its snapshot after ready closes;
		// removing it from the session lets a later intentional retry with the
		// same submission_id start fresh after a definitive refusal.
		s.removeSessionRecordLocked(scope, id, record)
	}
	s.mu.Unlock()
}

func (s *agentSubmissionStore) abandon(scope agentSubmissionScope, id string, record *agentSubmissionRecord) {
	s.mu.Lock()
	s.removeSessionRecordLocked(scope, id, record)
	close(record.ready)
	s.mu.Unlock()
}

// acceptedSubmission looks up the compact identity retained after a detailed
// accepted outcome has expired from the bounded cache.
func (s *agentSubmissionStore) acceptedSubmission(scope agentSubmissionScope, id string) (agentSubmissionAccepted, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	identity, ok := s.accepted[scope][id]
	return identity, ok
}

// forget drops every detailed and compact record for one stream. Called when
// the stream closes so dead conversations cannot retain accepted identities.
func (s *agentSubmissionStore) forget(scope agentSubmissionScope) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[scope]; ok {
		delete(s.sessions, scope)
		for i, existing := range s.order {
			if existing == scope {
				s.order = append(s.order[:i], s.order[i+1:]...)
				break
			}
		}
	}
	delete(s.accepted, scope)
}

// prune drops every record whose stream is no longer live, keeping bounded
// memory as conversations close or are reaped without an API close call.
func (s *agentSubmissionStore) prune(live func(agentSubmissionScope) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sessions) > 0 {
		keptOrder := s.order[:0]
		for _, scope := range s.order {
			if _, ok := s.sessions[scope]; !ok {
				continue
			}
			if live(scope) {
				keptOrder = append(keptOrder, scope)
				continue
			}
			delete(s.sessions, scope)
		}
		s.order = keptOrder
	}
	for scope := range s.accepted {
		if !live(scope) {
			delete(s.accepted, scope)
		}
	}
}

type agentSubmissionResult struct {
	response bufferedAgentResponse
	turnID   string
}

func (s *agentSubmissionStore) snapshot(record *agentSubmissionRecord) agentSubmissionResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out agentSubmissionResult
	out.response.status = record.status
	out.response.header = record.header.Clone()
	out.response.body.Write(record.body)
	out.turnID = record.turnID
	return out
}

type bufferedAgentResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *bufferedAgentResponse) Header() http.Header {
	if b.header == nil {
		b.header = make(http.Header)
	}
	return b.header
}

func (b *bufferedAgentResponse) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}

func (b *bufferedAgentResponse) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(p)
}

// agentSubmissionRetainsOutcome keeps accepted and genuinely uncertain
// deliveries for exact retries. A definitive refusal or a server failure
// before delivery could have occurred has no side effect to replay and must
// not poison a later intentional retry, so those are retired.
func agentSubmissionRetainsOutcome(status int, delivery agentPromptDelivery) bool {
	if status < http.StatusBadRequest {
		return true
	}
	if status < http.StatusInternalServerError {
		return false
	}
	return delivery.deliveryCouldHaveOccurred
}

func normalizeAgentAttachmentOutcome(outcome, runningTurnID string) (string, string) {
	switch outcome {
	case "running", "done", "failed", "stopped":
	default:
		outcome = "unknown"
	}
	return outcome, runningTurnID
}

func agentAttachmentTurnSnapshot(s *agent.Session, turnID string) (outcome string, runningTurnID string) {
	if s == nil {
		return "unknown", ""
	}
	outcome, runningTurnID = s.AttachmentTurnSnapshot(turnID)
	return normalizeAgentAttachmentOutcome(outcome, runningTurnID)
}

func writeAcceptedAgentSubmissionReplay(w http.ResponseWriter, turnID, outcome, runningTurnID string) {
	header := http.Header{"Content-Type": []string{"application/json"}}
	header.Set("X-Exhibit-Submission-Replayed", "true")
	writeJSONBody(w, http.StatusAccepted, header, map[string]any{
		"accepted": true, "turn_id": turnID,
		"turn_outcome": outcome, "running_turn_id": runningTurnID,
	})
}

// writeReplayedAgentSubmission answers a cached or waited idempotent retry.
// An accepted reply keeps its original turn identity and reports that exact
// turn's fresh runtime outcome; an unverifiable outcome stays "unknown".
// A retained uncertain server failure whose exact turn is now proven by the
// runtime reconciles to the accepted outcome instead of replaying the fault.
func (ro *Router) writeReplayedAgentSubmission(w http.ResponseWriter, r *http.Request, s *agent.Session, result agentSubmissionResult) {
	response := result.response
	outcome, runningTurnID := agentAttachmentTurnSnapshot(s, result.turnID)
	if result.turnID != "" {
		if response.status >= http.StatusInternalServerError && outcome != "unknown" {
			// Delivery was uncertain when the original request failed, but the
			// exact turn is now proven by the runtime. Reconcile it to the
			// accepted outcome instead of replaying the transient fault.
			writeAcceptedAgentSubmissionReplay(w, result.turnID, outcome, runningTurnID)
			return
		}
	}
	if merged, ok := agentSubmissionReplayWithTurn(response, result.turnID, outcome, runningTurnID); ok {
		writeBufferedAgentResponse(w, merged)
		return
	}
	if response.status == http.StatusAccepted {
		writeReplayedAgentSubmission(w, response)
		return
	}
	writeBufferedAgentResponse(w, response)
}

// writeExpiredAgentSubmission answers an exact retry whose compact identity
// is still known for this live stream but whose detailed response aged out of
// the bounded cache. It never dispatches again. An uncertain identity is
// reconciled only by exact turn proof; without it, the safe unknown response
// keeps the replay header the page expects but does not claim acceptance.
func (ro *Router) writeExpiredAgentSubmission(w http.ResponseWriter, r *http.Request, s *agent.Session, identity agentSubmissionAccepted) {
	outcome, runningTurnID := agentAttachmentTurnSnapshot(s, identity.turnID)
	if identity.uncertain && outcome != "unknown" {
		writeAcceptedAgentSubmissionReplay(w, identity.turnID, outcome, runningTurnID)
		return
	}
	header := http.Header{"Content-Type": []string{"application/json"}}
	header.Set("X-Exhibit-Submission-Replayed", "true")
	body := map[string]any{
		"accepted": !identity.uncertain, "turn_outcome": "unknown", "running_turn_id": runningTurnID,
	}
	if identity.turnID != "" {
		body["turn_id"] = identity.turnID
	}
	writeJSONBody(w, http.StatusAccepted, header, body)
}

func agentSubmissionReplayWithTurn(response bufferedAgentResponse, turnID, outcome, runningTurnID string) (bufferedAgentResponse, bool) {
	var body map[string]any
	if json.Unmarshal(response.body.Bytes(), &body) != nil || body == nil {
		return bufferedAgentResponse{}, false
	}
	if response.status == http.StatusAccepted {
		body["accepted"] = true
	}
	if turnID != "" {
		body["turn_id"] = turnID
	}
	body["turn_outcome"] = outcome
	body["running_turn_id"] = runningTurnID
	encoded, err := json.Marshal(body)
	if err != nil {
		return bufferedAgentResponse{}, false
	}
	header := response.header.Clone()
	if header == nil {
		header = make(http.Header)
	}
	if header.Get("Content-Type") == "" {
		header.Set("Content-Type", "application/json")
	}
	if response.status == http.StatusAccepted {
		header.Set("X-Exhibit-Submission-Replayed", "true")
	}
	return bufferedAgentResponse{status: response.status, header: header, body: *bytes.NewBuffer(encoded)}, true
}

func writeJSONBody(w http.ResponseWriter, status int, header http.Header, body map[string]any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		writeJSON(w, status, body)
		return
	}
	writeBufferedAgentResponse(w, bufferedAgentResponse{status: status, header: header, body: *bytes.NewBuffer(encoded)})
}

// writeReplayedAgentSubmission answers a replay without turn identity
// (legacy JSON submissions that supplied a submission_id but no attachments).
func writeReplayedAgentSubmission(w http.ResponseWriter, response bufferedAgentResponse) {
	if response.status == http.StatusAccepted {
		w.Header().Set("X-Exhibit-Submission-Replayed", "true")
	}
	writeBufferedAgentResponse(w, response)
}

func writeBufferedAgentResponse(w http.ResponseWriter, response bufferedAgentResponse) {
	for key, values := range response.header {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	status := response.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write(response.body.Bytes())
}

// pruneDeadAgentSubmissions drops idempotency records for streams that are no
// longer live (closed, reaped, or replaced by a resumed process with a new
// streamID). It keeps compact accepted identities only for the lifetime of
// their live stream.
func (ro *Router) pruneDeadAgentSubmissions() {
	if ro.cfg.Agent == nil {
		return
	}
	ro.agentSubmissions.prune(func(scope agentSubmissionScope) bool {
		s := ro.cfg.Agent.Get(scope.ownerID, scope.sessionID)
		return s != nil && s.StreamID == scope.streamID
	})
}

func (ro *Router) forgetAgentSubmissions(s *agent.Session) {
	if s == nil {
		return
	}
	ro.agentSubmissions.forget(agentSubmissionScope{
		ownerID: s.OwnerID, sessionID: s.ID, streamID: s.StreamID,
	})
}

func (ro *Router) serveIdempotentAgentPrompt(w http.ResponseWriter, r *http.Request, s *agent.Session, upload *agentPromptUpload, deliver func(http.ResponseWriter) agentPromptDelivery) {
	ro.pruneDeadAgentSubmissions()
	scope := agentSubmissionScope{ownerID: ownerIDFromCtx(r.Context()), sessionID: s.ID, streamID: s.StreamID}
	fingerprint := agentPromptUploadFingerprint(upload)
	record, role := ro.agentSubmissions.acquire(scope, upload.SubmissionID, fingerprint)
	switch role {
	case agentSubmissionConflict:
		ro.writeAgentUploadError(w, r, newAgentUploadError(
			http.StatusConflict, "submission_conflict",
			messages.Text(requestLocale(r), "server.api.agentUpload.submissionConflict"), nil))
		return
	case agentSubmissionExpired:
		identity, ok := ro.agentSubmissions.acceptedSubmission(scope, upload.SubmissionID)
		if !ok {
			ro.writeAgentUploadError(w, r, newAgentUploadError(
				http.StatusConflict, "submission_conflict",
				messages.Text(requestLocale(r), "server.api.agentUpload.submissionConflict"), nil))
			return
		}
		ro.writeExpiredAgentSubmission(w, r, s, identity)
		return
	case agentSubmissionReplay:
		ro.writeReplayedAgentSubmission(w, r, s, ro.agentSubmissions.snapshot(record))
		return
	case agentSubmissionWait:
		select {
		case <-record.ready:
			result := ro.agentSubmissions.snapshot(record)
			if result.response.status == 0 {
				writeJSON(w, http.StatusInternalServerError, map[string]string{
					"error": messages.Text(requestLocale(r), "server.api.agentUpload.submissionFailed"),
					"code":  "submission_failed",
				})
				return
			}
			ro.writeReplayedAgentSubmission(w, r, s, result)
		case <-r.Context().Done():
		}
		return
	}

	capture := &bufferedAgentResponse{header: make(http.Header)}
	completed := false
	defer func() {
		if !completed {
			ro.agentSubmissions.abandon(scope, upload.SubmissionID, record)
		}
	}()
	delivery := deliver(capture)
	if capture.status == 0 {
		capture.status = http.StatusOK
	}
	ro.agentSubmissions.complete(scope, upload.SubmissionID, record, *capture, delivery.turnID, agentSubmissionRetainsOutcome(capture.status, delivery))
	completed = true
	writeBufferedAgentResponse(w, *capture)
}

func agentPromptUploadFingerprint(upload *agentPromptUpload) [32]byte {
	hash := sha256.New()
	encode := func(value any) {
		_ = json.NewEncoder(hash).Encode(value)
	}
	encode(struct {
		Multipart              bool
		Request                agentPromptRequest
		SubmissionID           string
		AttachmentRevision     int64
		AttachmentRevisionSet  bool
		AttachmentIDsSpecified bool
		AttachmentIDs          []string
	}{
		Multipart:              upload.Multipart,
		Request:                upload.Request,
		SubmissionID:           upload.SubmissionID,
		AttachmentRevision:     upload.AttachmentRevision,
		AttachmentRevisionSet:  upload.AttachmentRevisionSet,
		AttachmentIDsSpecified: upload.Selection.Specified,
		AttachmentIDs:          upload.Selection.IDs,
	})
	for _, file := range upload.Files {
		sum := sha256.Sum256(file.Data)
		encode(struct {
			Name     string
			MIMEType string
			Size     int64
			IsImage  bool
			Hash     [32]byte
		}{file.Name, file.MIMEType, file.Size, file.IsImage, sum})
	}
	var out [32]byte
	copy(out[:], hash.Sum(nil))
	return out
}
