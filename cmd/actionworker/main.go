// Command actionworker runs one portable artifact action outside the app.
//
// It is the local-development and operations face of internal/actionworker:
// the same runner the server uses, reachable from a shell. Two jobs:
//
//   - Iterate on a portable artifact's handler without a browser, a preview
//     frame or an agent turn:
//
//     go run ./cmd/actionworker \
//     -artifact dev/samples/run-tracker/artifact.html \
//     -action log_run -args '{"distance":5,"unit":"mi","date":"2026-08-01"}' \
//     -state-file dev/samples/run-tracker/state.json -today 2026-08-02
//
//   - Reproduce a headless invocation inside a deployed image, where the
//     binary is copied next to the server as /exhibit-actionworker:
//
//     docker exec <container> /exhibit-actionworker -artifact /tmp/a.html ...
//
//   - Serve the server's process transport as `actionworker action-worker`: a
//     private, length-framed protocol on stdin and stdout that
//     internal/actionproc starts workers with. The server uses its own
//     executable for that by default, so this mode exists for a deployment that
//     would rather run the executor as a separate binary
//     (EXHIBIT_ACTIONWORKER). It is not an interactive mode: stdout carries
//     frames, so nothing here writes to it.
//
// It is not a service: one invocation, one process, no state. A refusal by the
// artifact or the arguments exits 0 with an {ok:false} outcome, because that is
// a result; a runner failure exits 1.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/momja/Exhibit/internal/actionproc"
	"github.com/momja/Exhibit/internal/actionworker"
	"github.com/momja/Exhibit/internal/portableactions"
)

func main() {
	artifactPath := flag.String("artifact", "", "artifact HTML file, or - for stdin")
	statePath := flag.String("state-file", "", "JSON file holding a state document, or Exhibit's {\"<state key>\": <document>} export shape")
	action := flag.String("action", "", "action id to invoke")
	list := flag.Bool("list", false, "list the artifact's declared actions and exit")
	argsJSON := flag.String("args", "{}", "JSON argument object")
	stateJSON := flag.String("state", "", "JSON state document (overrides -state-file)")
	operationID := flag.String("operation-id", "op-cli", "operation id the handler may derive ids from")
	today := flag.String("today", time.Now().Format("2006-01-02"), "viewer's local date at admission (YYYY-MM-DD)")
	date := flag.String("date", "", "effective date for this command (YYYY-MM-DD)")
	version := flag.Int("version", 0, "action version the caller approved; 0 uses the artifact's current version")
	exposedOnly := flag.Bool("exposed-only", true, "refuse actions declared exposed:false")
	timeout := flag.Duration("timeout", actionworker.DefaultTimeout, "wall-clock limit for the invocation")
	flag.Parse()

	// Worker mode is the same argument the server dispatches: this binary is an
	// alternative to it for a deployment that would rather run the executor
	// separately (EXHIBIT_ACTIONWORKER).
	if flag.Arg(0) == actionproc.WorkerSubcommand {
		// stdout is the protocol: a failure goes to stderr, where the parent
		// quotes it, and nothing else is printed.
		if err := actionproc.Serve(os.Stdin, os.Stdout, actionproc.ServeConfig{}); err != nil {
			fmt.Fprintf(os.Stderr, "actionworker: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if *artifactPath == "" {
		fail("missing -artifact")
	}
	source, err := readArtifact(*artifactPath)
	if err != nil {
		fail("read artifact: %v", err)
	}

	if *list {
		if err := listActions(source); err != nil {
			fail("list actions: %v", err)
		}
		return
	}
	if *action == "" {
		fail("missing -action (or -list)")
	}

	state := json.RawMessage(*stateJSON)
	if len(state) == 0 && *statePath != "" {
		state, err = readState(*statePath, source)
		if err != nil {
			fail("read state: %v", err)
		}
	}

	runner := actionworker.NewRunner(actionworker.Config{
		Limits: actionworker.Limits{Timeout: *timeout},
	})
	defer runner.Close()

	outcome, err := runner.Run(context.Background(), actionworker.Request{
		Source:        source,
		Action:        *action,
		ActionVersion: *version,
		Args:          json.RawMessage(*argsJSON),
		State:         state,
		OperationID:   *operationID,
		Today:         *today,
		Date:          *date,
		ExposedOnly:   *exposedOnly,
	})
	if err != nil {
		fail("run: %v", err)
	}
	writeJSON(struct {
		OK      bool                  `json:"ok"`
		State   json.RawMessage       `json:"state,omitempty"`
		Result  json.RawMessage       `json:"result,omitempty"`
		Failure *actionworker.Failure `json:"failure,omitempty"`
	}{
		OK:      outcome.Failure == nil,
		State:   outcome.State,
		Result:  outcome.Result,
		Failure: outcome.Failure,
	})
}

// listActions prints the declarations as the artifact wrote them. It is a data
// read: no artifact code runs, which is the same way the app's discovery
// surface reads a manifest.
func listActions(source string) error {
	raw, err := actionworker.ManifestJSON(source)
	if err != nil {
		return err
	}
	var manifest struct {
		State struct {
			Key string `json:"key"`
		} `json:"state"`
		Actions map[string]json.RawMessage `json:"actions"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return err
	}
	writeJSON(struct {
		StateKey string                     `json:"stateKey"`
		Actions  map[string]json.RawMessage `json:"actions"`
	}{StateKey: manifest.State.Key, Actions: manifest.Actions})
	return nil
}

func readArtifact(path string) (string, error) {
	if path == "-" {
		body, err := io.ReadAll(os.Stdin)
		return string(body), err
	}
	body, err := os.ReadFile(path)
	return string(body), err
}

// readState accepts both documents a developer plausibly has: a bare state
// document, and the shape Exhibit's state export writes (state key → document
// JSON string).
func readState(path, source string) (json.RawMessage, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, fmt.Errorf("%s is not a JSON object", path)
	}
	manifest, found, err := portableactions.Parse(source)
	if err == nil && found {
		if entry, ok := object[manifest.State.Key]; ok {
			return unwrapStateEntry(entry)
		}
	}
	return json.RawMessage(raw), nil
}

func unwrapStateEntry(entry json.RawMessage) (json.RawMessage, error) {
	var str string
	if err := json.Unmarshal(entry, &str); err == nil {
		if !json.Valid([]byte(str)) {
			return nil, fmt.Errorf("state entry is not valid JSON")
		}
		return json.RawMessage(str), nil
	}
	return entry, nil
}

func writeJSON(value any) {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		fail("encode output: %v", err)
	}
	fmt.Println(string(encoded))
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
