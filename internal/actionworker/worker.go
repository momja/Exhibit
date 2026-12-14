// Package actionworker isolates each action in a new QuickJS/Wasm instance
// inside a supervised subprocess. Its protocol carries no application secrets,
// database handles, HTTP clients or credentials.
package actionworker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

const (
	Subcommand     = "action-worker"
	maxInput       = 1 << 20
	maxOutput      = 64 << 10
	executionLimit = 2 * time.Second
)

// Invocation contains only the selected code and a single record at most.
// The record ID is assigned by Core for append or selected by the caller.
type Invocation struct {
	Program   string          `json:"program"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Context   RecordContext   `json:"context"`
}

type RecordContext struct {
	ID     string          `json:"id"`
	Record json.RawMessage `json:"record,omitempty"`
}

type response struct {
	Proposal json.RawMessage `json:"proposal,omitempty"`
	Error    string          `json:"error,omitempty"`
}

// A Refusal is user-facing data. Internal engine and transport errors are not.
type Refusal string

func (e Refusal) Error() string { return string(e) }

func (e *engine) invoke(in Invocation) response {
	ctx, cancel := context.WithTimeout(context.Background(), executionLimit)
	defer cancel()
	r, err := e.newRealm(ctx)
	if err != nil {
		return response{Error: "The action could not start."}
	}
	defer r.close()
	// Parse arguments as JSON data, even special object keys. Never splice an
	// argument into executable code or load any UI scripts from the document.
	program := in.Program
	in.Program = ""
	payload, err := json.Marshal(in)
	if err != nil {
		return response{Error: "Invalid action input."}
	}
	literal, _ := json.Marshal(string(payload))
	if _, err = r.eval(program, "exhibit-handlers.js"); err == nil {
		var result string
		result, err = r.evalString(`(function(input) {
    const handlers = globalThis.exhibitActions;
    if (!handlers || !Object.hasOwn(handlers, input.name)) throw new Error('Missing action handler.');
    const value = handlers[input.name](input.arguments, input.context);
    if (!value || typeof value !== 'object' || typeof value.then === 'function')
      throw new Error('An action must return a synchronous change.');
    return JSON.stringify(value);
  })(JSON.parse(`+string(literal)+`))`, "invoke.js")
		if err == nil && json.Valid([]byte(result)) {
			return response{Proposal: json.RawMessage(result)}
		}
	}
	var js *jsError
	if ctx.Err() != nil {
		return response{Error: "The action exceeded its time limit."}
	}
	if errors.As(err, &js) && len(js.message) > 0 && len(js.message) <= 1024 {
		return response{Error: js.message}
	}
	return response{Error: "The action failed or exceeded its resource limits."}
}

// Serve runs only in the child. Both message readers have a fixed upper bound.
func Serve(in io.Reader, out io.Writer) error {
	e, err := newEngine(context.Background())
	if err != nil {
		return err
	}
	defer e.close()
	reader := bufio.NewReaderSize(in, maxInput)
	enc := json.NewEncoder(out)
	for {
		data, err := reader.ReadSlice('\n')
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var req Invocation
		if err := json.Unmarshal(data, &req); err != nil {
			return err
		}
		if err := enc.Encode(e.invoke(req)); err != nil {
			return err
		}
	}
}

// Runner starts one shared worker lazily. A bounded wait list limits memory
// under load. Every exit discards the child and never retries an invocation.
type Runner struct {
	queue     chan struct{}
	idleLimit time.Duration
	idle      *time.Timer
	slot      chan struct{}
	closed    chan struct{}
	once      sync.Once
	command   func() (*exec.Cmd, error)
	child     *exec.Cmd
	input     io.WriteCloser
	output    *bufio.Reader
}

func New() *Runner {
	return &Runner{
		queue:     make(chan struct{}, 16),
		slot:      make(chan struct{}, 1),
		closed:    make(chan struct{}),
		idleLimit: 5 * time.Minute,
		command: func() (*exec.Cmd, error) {
			path, err := os.Executable()
			if err != nil {
				return nil, err
			}
			return exec.Command(path, Subcommand), nil
		},
	}
}

func (r *Runner) start() error {
	cmd, err := r.command()
	if err != nil {
		return err
	}
	cmd.Env = []string{}
	writer, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	reader, err := cmd.StdoutPipe()
	if err != nil {
		writer.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		writer.Close()
		reader.Close()
		return err
	}
	r.child = cmd
	r.input = writer
	r.output = bufio.NewReaderSize(reader, maxOutput*6+1024)
	return nil
}

// The idle callback takes the same slot as a call. A timer that has
// already fired while another request was running cannot reap its child.
func (r *Runner) release() {
	if r.child != nil {
		if r.idle != nil {
			r.idle.Stop()
		}
		var timer *time.Timer
		timer = time.AfterFunc(r.idleLimit, func() {
			r.slot <- struct{}{}
			defer func() { <-r.slot }()
			if r.idle == timer {
				r.stop()
			}
		})
		r.idle = timer
	}
	<-r.slot
}

func (r *Runner) stop() {
	if r.idle != nil {
		r.idle.Stop()
		r.idle = nil
	}
	if r.child == nil {
		return
	}
	_ = r.input.Close()
	_ = r.child.Process.Kill()
	_ = r.child.Wait()
	r.child = nil
	r.input = nil
	r.output = nil
}

func (r *Runner) Close() {
	r.once.Do(func() {
		close(r.closed)
		r.slot <- struct{}{}
		defer func() { <-r.slot }()
		r.stop()
	})
}

var ErrBusy = errors.New("action worker busy")

func (r *Runner) Run(ctx context.Context, in Invocation) (json.RawMessage, error) {
	select {
	case r.queue <- struct{}{}:
	default:
		return nil, ErrBusy
	}
	defer func() { <-r.queue }()
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	select {
	case r.slot <- struct{}{}:
	case <-wait.Done():
		return nil, ErrBusy
	}
	defer r.release()
	select {
	case <-r.closed:
		return nil, errors.New("action worker closed")
	default:
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := json.Marshal(in)
	if err != nil || len(data) >= maxInput {
		return nil, Refusal("Action input is too large or invalid.")
	}
	limit := executionLimit + 2*time.Second
	if r.child == nil {
		if err := r.start(); err != nil {
			return nil, err
		}
		limit += 20 * time.Second // cold Wasm compilation
	}
	call, done := context.WithTimeout(ctx, limit)
	defer done()
	// Killing the worker unblocks either pipe. Never hand a child to the next
	// caller while this invocation's cancellation could still terminate it.
	child := r.child
	killed := make(chan struct{})
	stop := context.AfterFunc(call, func() { _ = child.Process.Kill(); close(killed) })
	var reply response
	if _, err = r.input.Write(append(data, '\n')); err == nil {
		var line []byte
		if line, err = r.output.ReadSlice('\n'); err == nil {
			err = json.Unmarshal(line, &reply)
		}
	}
	if !stop() {
		<-killed
		err = call.Err()
	}
	if err != nil {
		r.stop()
		return nil, fmt.Errorf("action worker exchange: %w", err)
	}
	if reply.Error != "" {
		return nil, Refusal(reply.Error)
	}
	if len(reply.Proposal) == 0 || len(reply.Proposal) > maxOutput {
		return nil, Refusal("Invalid action output.")
	}
	return reply.Proposal, nil
}
