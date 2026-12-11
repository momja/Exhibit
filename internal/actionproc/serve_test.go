package actionproc

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/momja/Exhibit/internal/actionworker"
)

const sampleArtifactPath = "../../dev/samples/run-tracker/artifact.html"

func readSample(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile(sampleArtifactPath)
	if err != nil {
		t.Fatalf("read sample artifact: %v", err)
	}
	return string(body)
}

// serve runs the worker loop over buffers, so a test drives the protocol without
// a process: the frames in requests are answered into the returned buffer.
func serve(t *testing.T, config ServeConfig, requests ...requestFrame) ([]responseFrame, error) {
	t.Helper()
	var in bytes.Buffer
	for _, frame := range requests {
		if err := writeFrame(&in, frame, maxRequestFrame); err != nil {
			t.Fatalf("encode request frame: %v", err)
		}
	}
	var out bytes.Buffer
	err := Serve(&in, &out, config)

	var ready responseFrame
	if readErr := readFrame(&out, maxResponseFrame, &ready); readErr != nil {
		t.Fatalf("read ready frame: %v (serve: %v)", readErr, err)
	}
	if !ready.Ready {
		t.Fatalf("first frame is not the ready handshake: %+v", ready)
	}
	var responses []responseFrame
	for {
		var response responseFrame
		if readErr := readFrame(&out, maxResponseFrame, &response); readErr != nil {
			break
		}
		responses = append(responses, response)
	}
	return responses, err
}

func logRunFrame(t *testing.T, source, args string) requestFrame {
	t.Helper()
	return requestFrameOf(actionworker.Request{
		Source:        source,
		Action:        "log_run",
		ActionVersion: 1,
		Args:          json.RawMessage(args),
		State:         json.RawMessage(`{"runs":[]}`),
		OperationID:   "op-serve",
		Today:         "2026-08-02",
		Date:          "2026-08-01",
	}, time.Second)
}

func TestServeAnswersEveryRequestFrame(t *testing.T) {
	source := readSample(t)
	responses, err := serve(t, ServeConfig{},
		logRunFrame(t, source, `{"distance":5,"unit":"mi"}`),
		logRunFrame(t, source, `{"distance":3,"unit":"km"}`),
	)
	if err != nil {
		t.Fatalf("serve: %v", err)
	}
	if len(responses) != 2 {
		t.Fatalf("got %d responses, want one per request", len(responses))
	}
	for i, response := range responses {
		if response.Error != "" || response.Failure != nil {
			t.Fatalf("response %d = %+v, want a committed outcome", i, response)
		}
		if !bytes.Contains(response.State, []byte(`"runs"`)) {
			t.Fatalf("response %d state = %s, want the next state document", i, response.State)
		}
		if len(response.Result) == 0 {
			t.Fatalf("response %d has no result", i)
		}
	}
}

// A refusal is a response, not the end of the worker: the next caller must be
// answered by the same process.
func TestServeKeepsServingAfterARefusal(t *testing.T) {
	source := readSample(t)
	refused := logRunFrame(t, source, `{"distance":5,"unit":"mi"}`)
	refused.Action = "no_such_action"
	responses, err := serve(t, ServeConfig{},
		refused,
		logRunFrame(t, source, `{"distance":5,"unit":"mi"}`),
	)
	if err != nil {
		t.Fatalf("serve: %v", err)
	}
	if len(responses) != 2 {
		t.Fatalf("got %d responses, want 2", len(responses))
	}
	if responses[0].Failure == nil || responses[0].Failure.Code != actionworker.CodeUnknownAction {
		t.Fatalf("first response = %+v, want an unknown_action failure", responses[0])
	}
	if responses[1].Failure != nil || responses[1].Error != "" {
		t.Fatalf("second response = %+v, want the invocation to succeed", responses[1])
	}
}

func TestServeStopsAtEOF(t *testing.T) {
	var out bytes.Buffer
	if err := Serve(bytes.NewReader(nil), &out, ServeConfig{}); err != nil {
		t.Fatalf("serve: %v", err)
	}
	var ready responseFrame
	if err := readFrame(&out, maxResponseFrame, &ready); err != nil || !ready.Ready {
		t.Fatalf("ready = %+v err=%v", ready, err)
	}
	if out.Len() != 0 {
		t.Fatalf("%d bytes after the ready frame, want none", out.Len())
	}
}

// A frame that claims to be larger than any request may be is refused before it
// is allocated, so a peer cannot make the worker buffer an unbounded document.
func TestServeRefusesAnOverlongFrame(t *testing.T) {
	var in bytes.Buffer
	var header [frameHeaderBytes]byte
	binary.BigEndian.PutUint32(header[:], maxRequestFrame+1)
	in.Write(header[:])
	var out bytes.Buffer
	err := Serve(&in, &out, ServeConfig{})
	if err == nil || !strings.Contains(err.Error(), "frame length") {
		t.Fatalf("err = %v, want a frame length refusal", err)
	}
}

// A request may not buy more time than the worker's ceiling: the runner's realm
// bounds are the worker's to set, and a caller asking for an hour is held to the
// configured maximum.
func TestServeHoldsARequestToTheCeiling(t *testing.T) {
	source := syntheticSource(`{"runaway": {"version": 1, "exposed": true, "retry": "none", "input": {"type": "object"}, "result": {"type": "object"}}}`,
		`ExhibitPortable.define({actions: {runaway: function () { while (true) {} }}});`)
	frame := requestFrameOf(actionworker.Request{
		Source:      source,
		Action:      "runaway",
		Args:        json.RawMessage(`{}`),
		State:       json.RawMessage(`{}`),
		OperationID: "op-runaway",
		Today:       "2026-08-02",
	}, time.Hour)

	responses, err := serve(t, ServeConfig{MaxTimeout: 150 * time.Millisecond}, frame)
	if err != nil {
		t.Fatalf("serve: %v", err)
	}
	// A ceiling that was not applied would hold the handler for the hour the
	// request asked for, so this test would hang instead of failing fast.
	if len(responses) != 1 || responses[0].Failure == nil || responses[0].Failure.Code != actionworker.CodeTimeout {
		t.Fatalf("responses = %+v, want a timeout failure", responses)
	}
}

// syntheticSource is the smallest portable artifact that can declare an action:
// a manifest script and one app script.
func syntheticSource(actionsJSON, script string) string {
	manifest := `{"format":1,"name":"Probe","state":{"key":"actionproc.probe.v1"},"actions":` + actionsJSON + `}`
	return `<!doctype html><html><body>` +
		`<script type="application/json" id="exhibit-portable-manifest">` + manifest + `</script>` +
		`<script>` + script + `</script>` +
		`</body></html>`
}
