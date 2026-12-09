package actionproc

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/momja/Exhibit/internal/actionworker"
)

// The wire between the server and a worker: a big-endian uint32 length, then
// that many bytes of JSON. Two properties are worth the four bytes. A length
// read before the payload is a bound the receiver enforces before it allocates
// anything, so neither side can be made to buffer an unbounded document by the
// other. And a frame is one atomic unit, so a request or a response can never be
// half-read and mistaken for the next one — which matters because a request
// carries an artifact's source, and a desynchronized stream would run the wrong
// code.
const (
	// maxRequestFrame fits the largest artifact body (4 MiB), state document
	// (1 MiB), argument object (64 KiB) and envelope the runner accepts.
	maxRequestFrame = 8 << 20
	// maxResponseFrame fits the largest state and result the runner may return
	// (1 MiB each) and the envelope around them.
	maxResponseFrame = 4 << 20
	// frameHeaderBytes is the size of the length prefix.
	frameHeaderBytes = 4
)

// requestFrame is one invocation on the wire. The field names are the protocol's
// and not Go's: the two sides are separate processes, and an explicit JSON
// contract is what lets the wire stay readable when the Go types move.
type requestFrame struct {
	Source        string          `json:"source"`
	Action        string          `json:"action"`
	ActionVersion int             `json:"actionVersion"`
	Args          json.RawMessage `json:"args,omitempty"`
	State         json.RawMessage `json:"state,omitempty"`
	OperationID   string          `json:"operationId"`
	Today         string          `json:"today"`
	Date          string          `json:"date,omitempty"`
	ExposedOnly   bool            `json:"exposedOnly,omitempty"`
	// TimeoutMS is the wall-clock limit the caller asks for. Zero means the
	// worker's own default, and a value above the worker's ceiling is held to
	// the ceiling.
	TimeoutMS int64 `json:"timeoutMs,omitempty"`
}

func requestFrameOf(request actionworker.Request, timeout time.Duration) requestFrame {
	return requestFrame{
		Source:        request.Source,
		Action:        request.Action,
		ActionVersion: request.ActionVersion,
		Args:          request.Args,
		State:         request.State,
		OperationID:   request.OperationID,
		Today:         request.Today,
		Date:          request.Date,
		ExposedOnly:   request.ExposedOnly,
		TimeoutMS:     timeout.Milliseconds(),
	}
}

func (f requestFrame) request() actionworker.Request {
	return actionworker.Request{
		Source:        f.Source,
		Action:        f.Action,
		ActionVersion: f.ActionVersion,
		Args:          f.Args,
		State:         f.State,
		OperationID:   f.OperationID,
		Today:         f.Today,
		Date:          f.Date,
		ExposedOnly:   f.ExposedOnly,
	}
}

// responseFrame is what a worker writes for one request, and what it writes once
// when it starts to say its engine is compiled and it is reading requests.
//
// Ready, Error, and the outcome are mutually exclusive, and each one means
// something different to the caller: Ready is a start handshake, Error is "the
// worker could not decide" (nothing ran to completion, nothing may be
// committed), and Failure is a decision about the invocation that the caller may
// show to a person.
type responseFrame struct {
	Ready   bool                  `json:"ready,omitempty"`
	Error   string                `json:"error,omitempty"`
	State   json.RawMessage       `json:"state,omitempty"`
	Result  json.RawMessage       `json:"result,omitempty"`
	Failure *actionworker.Failure `json:"failure,omitempty"`
}

// outcome turns a response into the runner's public result.
func (response responseFrame) outcome() (actionworker.Outcome, error) {
	if response.Error != "" {
		return actionworker.Outcome{}, errors.New(response.Error)
	}
	if response.Failure != nil {
		return actionworker.Outcome{Failure: response.Failure}, nil
	}
	// A success is a complete pair. Anything else is a worker this build cannot
	// read, and guessing at half of a commit is worse than refusing it.
	if len(response.State) == 0 || len(response.Result) == 0 {
		return actionworker.Outcome{}, errors.New("actionproc: worker returned neither a failure nor a complete result")
	}
	return actionworker.Outcome{State: response.State, Result: response.Result}, nil
}

// writeFrame writes one length-prefixed frame. The length is checked before
// anything goes out, so an over-large document is refused rather than truncated
// or streamed at the peer.
func writeFrame(w io.Writer, value any, limit int) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("actionproc: encode frame: %w", err)
	}
	if len(payload) > limit {
		return fmt.Errorf("actionproc: frame is %d bytes, over the %d-byte limit", len(payload), limit)
	}
	var header [frameHeaderBytes]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(payload)))
	if _, err := w.Write(header[:]); err != nil {
		return err
	}
	if _, err := w.Write(payload); err != nil {
		return err
	}
	return nil
}

// readFrame reads one length-prefixed frame, refusing an over-large length
// before allocating it.
func readFrame(r io.Reader, limit int, value any) error {
	var header [frameHeaderBytes]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size == 0 || size > uint32(limit) {
		return fmt.Errorf("actionproc: frame length %d is outside 1..%d", size, limit)
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(r, payload); err != nil {
		return err
	}
	return json.Unmarshal(payload, value)
}
