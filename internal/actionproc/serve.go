package actionproc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/momja/Exhibit/internal/actionworker"
)

// WorkerSubcommand is the argument that puts a program into worker mode: it
// serves the protocol on stdin and stdout instead of doing its own job. Both
// entry points accept it — cmd/server as a subcommand, cmd/actionworker as its
// first argument — so a worker binary means one thing however it is named in
// Config.Executable. cmd/server dispatches it before any of its own setup,
// because a subcommand that configured the server's logger would write to the
// stream the protocol owns.
const WorkerSubcommand = "action-worker"

// DefaultMaxTimeout caps the deadline one request may ask for. A caller that
// asks for more is held to this; the realm's own memory, stack and size bounds
// stay the actionworker defaults.
const DefaultMaxTimeout = 30 * time.Second

// ServeConfig configures the worker loop.
type ServeConfig struct {
	// MaxTimeout caps the deadline a request may ask for. Zero uses
	// DefaultMaxTimeout.
	MaxTimeout time.Duration
}

// Serve runs the worker side of the protocol: compile the engine, say so, then
// answer one request frame at a time until in ends or a frame cannot be read.
//
// It answers one invocation at a time on purpose. The protocol has no request
// ids and no out-of-order replies, so a caller that wants concurrency runs more
// workers — Runner does. Multiplexing several realms inside one process would
// put more than one artifact's code in one process for no gain the pool does not
// already have.
func Serve(in io.Reader, out io.Writer, config ServeConfig) error {
	if config.MaxTimeout <= 0 {
		config.MaxTimeout = DefaultMaxTimeout
	}
	runner := actionworker.NewRunner(actionworker.Config{
		// A request's own deadline is the per-invocation bound; this is the
		// ceiling it may not exceed.
		Limits: actionworker.Limits{Timeout: config.MaxTimeout},
	})
	defer runner.Close()

	// Compile before answering. The parent waits for the ready frame, so a
	// missing engine is a start failure with a reason rather than a first call
	// that times out.
	if err := runner.Warm(context.Background()); err != nil {
		return fmt.Errorf("actionproc: compile the action engine: %w", err)
	}
	if err := writeFrame(out, responseFrame{Ready: true}, maxResponseFrame); err != nil {
		return fmt.Errorf("actionproc: write ready frame: %w", err)
	}

	for {
		var frame requestFrame
		if err := readFrame(in, maxRequestFrame, &frame); err != nil {
			if errors.Is(err, io.EOF) {
				// The parent closed the pipe: the server is gone or the pool is
				// shutting down. Nothing to report.
				return nil
			}
			return fmt.Errorf("actionproc: read request: %w", err)
		}
		if err := writeFrame(out, answer(runner, frame, config.MaxTimeout), maxResponseFrame); err != nil {
			return fmt.Errorf("actionproc: write response: %w", err)
		}
	}
}

// answer runs one request. Every failure the runner can name becomes a response
// frame, so one artifact's refusal never ends the worker for the next caller.
func answer(runner *actionworker.Runner, frame requestFrame, maxTimeout time.Duration) responseFrame {
	ctx, cancel := context.WithTimeout(context.Background(), frame.deadline(maxTimeout))
	defer cancel()
	outcome, err := runner.Run(ctx, frame.request())
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			// This request's own bound, which is the deadline the caller asked
			// for. It is the format's timeout decision, not a broken worker: the
			// handler did not finish, so nothing may be committed.
			return responseFrame{Failure: actionworker.TimeoutFailure()}
		}
		return responseFrame{Error: err.Error()}
	}
	return responseFrame{State: outcome.State, Result: outcome.Result, Failure: outcome.Failure}
}

// deadline is the wall-clock limit this request runs under: what it asked for,
// never more than the worker's ceiling, and the runner's default when it asked
// for nothing.
func (f requestFrame) deadline(maxTimeout time.Duration) time.Duration {
	if f.TimeoutMS <= 0 {
		return actionworker.DefaultTimeout
	}
	asked := time.Duration(f.TimeoutMS) * time.Millisecond
	if asked > maxTimeout {
		return maxTimeout
	}
	return asked
}
