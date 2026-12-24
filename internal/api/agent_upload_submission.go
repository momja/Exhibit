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

type agentSubmissionSession struct {
	records map[string]*agentSubmissionRecord
	order   []string
}

type agentSubmissionStore struct {
	mu       sync.Mutex
	sessions map[agentSubmissionScope]*agentSubmissionSession
	order    []agentSubmissionScope
}

type agentSubmissionRole int

const (
	agentSubmissionOwner agentSubmissionRole = iota
	agentSubmissionReplay
	agentSubmissionWait
	agentSubmissionConflict
)

func (s *agentSubmissionStore) acquire(scope agentSubmissionScope, id string, fingerprint [32]byte) (*agentSubmissionRecord, agentSubmissionRole) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions == nil {
		s.sessions = map[agentSubmissionScope]*agentSubmissionSession{}
	}
	session := s.sessions[scope]
	if session == nil {
		if len(s.order) >= maxAgentSubmissionSessions {
			s.evictSessionLocked()
		}
		session = &agentSubmissionSession{records: map[string]*agentSubmissionRecord{}}
		s.sessions[scope] = session
		s.order = append(s.order, scope)
	}
	if existing := session.records[id]; existing != nil {
		if existing.fingerprint != fingerprint {
			return nil, agentSubmissionConflict
		}
		if existing.complete {
			return existing, agentSubmissionReplay
		}
		return existing, agentSubmissionWait
	}
	if len(session.order) >= maxAgentSubmissionsPerSession {
		s.evictRecordLocked(session)
	}
	record := &agentSubmissionRecord{fingerprint: fingerprint, ready: make(chan struct{})}
	session.records[id] = record
	session.order = append(session.order, id)
	return record, agentSubmissionOwner
}

func (s *agentSubmissionStore) evictRecordLocked(session *agentSubmissionSession) {
	for len(session.order) > 0 {
		id := session.order[0]
		session.order = session.order[1:]
		record := session.records[id]
		if record == nil || !record.complete {
			continue
		}
		delete(session.records, id)
		return
	}
}

func (s *agentSubmissionStore) evictSessionLocked() {
	attempts := len(s.order)
	for i := 0; i < attempts && len(s.order) > 0; i++ {
		scope := s.order[0]
		s.order = s.order[1:]
		session := s.sessions[scope]
		if session == nil {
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
			// Keep active senders; the session cap is soft by at most the
			// number of conversations with a request currently in flight.
			s.order = append(s.order, scope)
			continue
		}
		delete(s.sessions, scope)
		return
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
	close(record.ready)
	if !retain {
		// Waiters already hold record and read its snapshot after ready closes;
		// removing it from the session lets a later intentional retry with the
		// same submission_id start fresh after a definitive refusal.
		if session := s.sessions[scope]; session != nil && session.records[id] == record {
			delete(session.records, id)
			for i, existing := range session.order {
				if existing == id {
					session.order = append(session.order[:i], session.order[i+1:]...)
					break
				}
			}
		}
	}
	s.mu.Unlock()
}

func (s *agentSubmissionStore) abandon(scope agentSubmissionScope, id string, record *agentSubmissionRecord) {
	s.mu.Lock()
	if session := s.sessions[scope]; session != nil && session.records[id] == record {
		delete(session.records, id)
		for i, existing := range session.order {
			if existing == id {
				session.order = append(session.order[:i], session.order[i+1:]...)
				break
			}
		}
	}
	close(record.ready)
	s.mu.Unlock()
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

func agentAttachmentTurnOutcome(s *agent.Session, turnID string) string {
	if s == nil || turnID == "" {
		return "unknown"
	}
	switch outcome := s.AttachmentTurnOutcome(turnID); outcome {
	case "running", "done", "failed", "stopped":
		return outcome
	default:
		return "unknown"
	}
}

// writeReplayedAgentSubmission answers a cached or waited idempotent retry.
// An accepted reply keeps its original turn identity and reports that exact
// turn's fresh runtime outcome; an unverifiable outcome stays "unknown".
// A retained uncertain server failure whose exact turn is now proven by the
// runtime reconciles to the accepted outcome instead of replaying the fault.
func (ro *Router) writeReplayedAgentSubmission(w http.ResponseWriter, r *http.Request, s *agent.Session, result agentSubmissionResult) {
	response := result.response
	outcome := agentAttachmentTurnOutcome(s, result.turnID)
	if result.turnID != "" {
		if response.status >= http.StatusInternalServerError && outcome != "unknown" {
			// Delivery was uncertain when the original request failed, but the
			// exact turn is now proven by the runtime. Reconcile it to the
			// accepted outcome instead of replaying the transient fault.
			header := http.Header{"Content-Type": []string{"application/json"}}
			header.Set("X-Exhibit-Submission-Replayed", "true")
			writeJSONBody(w, http.StatusAccepted, header, map[string]any{
				"accepted": true, "turn_id": result.turnID, "turn_outcome": outcome,
			})
			return
		}
		if merged, ok := agentSubmissionReplayWithTurn(response, result.turnID, outcome); ok {
			writeBufferedAgentResponse(w, merged)
			return
		}
	}
	if response.status == http.StatusAccepted {
		writeReplayedAgentSubmission(w, response)
		return
	}
	writeBufferedAgentResponse(w, response)
}

func agentSubmissionReplayWithTurn(response bufferedAgentResponse, turnID, outcome string) (bufferedAgentResponse, bool) {
	var body map[string]any
	if json.Unmarshal(response.body.Bytes(), &body) != nil || body == nil {
		return bufferedAgentResponse{}, false
	}
	if response.status == http.StatusAccepted {
		body["accepted"] = true
	}
	body["turn_id"] = turnID
	body["turn_outcome"] = outcome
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

func (ro *Router) serveIdempotentAgentPrompt(w http.ResponseWriter, r *http.Request, s *agent.Session, upload *agentPromptUpload, deliver func(http.ResponseWriter) agentPromptDelivery) {
	scope := agentSubmissionScope{ownerID: ownerIDFromCtx(r.Context()), sessionID: s.ID}
	fingerprint := agentPromptUploadFingerprint(upload)
	record, role := ro.agentSubmissions.acquire(scope, upload.SubmissionID, fingerprint)
	switch role {
	case agentSubmissionConflict:
		ro.writeAgentUploadError(w, r, newAgentUploadError(
			http.StatusConflict, "submission_conflict",
			messages.Text(requestLocale(r), "server.api.agentUpload.submissionConflict"), nil))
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
