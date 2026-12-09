// Package actionproc executes portable action handlers outside the server
// process.
//
// internal/actionworker is the executor: QuickJS-NG compiled to WASI and run by
// wazero, with no host functions, no DOM, no network and no filesystem. This
// package is the transport that keeps that executor out of Core, which is where
// docs/designs/portable-artifact-actions.md §4 puts it. Core resolves
// authorization, the effective date and the command identity, and owns the
// revision-checked commit; a worker only runs an artifact's handler and hands
// back the state and result it produced. Nothing about the request survives the
// worker, and nothing the worker says is trusted beyond being an input to a
// commit Core decides to make.
//
// # Shape
//
// One Runner owns a small pool of worker processes (two by default). A call
// takes a free worker, writes one length-bounded JSON request frame to its
// stdin and reads one length-bounded JSON response frame from its stdout. A
// worker runs one invocation at a time, so the pool size is the concurrency
// bound, and a worker is reused for the next call: its compiled engine stays
// warm, which is the difference between paying the one-time WASM compilation
// (one to two seconds) on the first action and roughly fifty milliseconds on
// every action after it. Compiling per request would cost that second again for
// every click and every agent turn, so the pool exists for exactly that reason.
//
// The worker is the running program by default — the same binary started with
// the action-worker subcommand (WorkerSubcommand) — so `make build`, `make run`,
// `go run ./cmd/server` and the container image need no second binary, no path
// configuration and no build step, and a worker can never be a different
// revision from the server it serves. EXHIBIT_ACTIONWORKER, or Config.Executable,
// points the pool at cmd/actionworker's binary instead, which accepts the same
// argument (WorkerSubcommand).
//
// # Supervision
//
//   - A worker starts with an empty environment. It is given no HOME, no PATH,
//     no credentials and no configuration: the only thing it can do with the
//     request it is handed is run the handler inside its WASM sandbox.
//   - A worker's stdin and stdout are the protocol and nothing else. Its stderr
//     is not inherited and not logged; the last few KiB are quoted only in the
//     error a failed start or a broken exchange returns.
//   - Every call has a deadline. A worker that has not answered by then is
//     killed and dropped rather than trusted, and the next call starts a fresh
//     one, so a wedged worker can never hold a pool slot forever.
//   - A call that fails is reported, never silently retried. Retrying would run
//     an artifact's handler twice for one command, which is the one thing an
//     action must never do implicitly.
//   - A worker ends when the server does: the parent holds the write end of the
//     worker's stdin, so a server that dies is EOF to the worker.
//
// A Runner implements the server's ActionRunner interface, so the API does not
// know where an action runs:
//
//	runner := actionproc.NewRunner(actionproc.Config{})
//	defer runner.Close()
//	outcome, err := runner.Run(ctx, actionworker.Request{ /* … */ })
package actionproc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/momja/Exhibit/internal/actionworker"
)

// Defaults for Config.
const (
	// DefaultProcesses is how many workers run at once. Two covers the
	// concurrency an artifact's actions actually see — a person and an agent
	// acting at the same moment — while keeping the idle cost of a warm pool
	// (a compiled engine and a Go runtime per worker) small. A pool that is
	// busy queues; it does not fail.
	DefaultProcesses = 2
	// DefaultStartTimeout bounds starting one worker, which includes compiling
	// the QuickJS reactor. It is generous because a cold, contended machine
	// compiles several times slower than a laptop.
	DefaultStartTimeout = 30 * time.Second
	// callGrace is added to a call's own deadline before the parent kills a
	// worker. The worker enforces the deadline itself; this covers the frame
	// round trip, so the kill is a backstop for a wedged worker rather than the
	// normal path.
	callGrace = 2 * time.Second
	// stderrTailBytes bounds what is kept of a worker's stderr.
	stderrTailBytes = 4 << 10
	// workerExecutableEnv names a worker binary to use instead of the running
	// executable's subcommand.
	workerExecutableEnv = "EXHIBIT_ACTIONWORKER"
)

// Config configures a Runner.
type Config struct {
	// Executable is the worker binary, which must accept WorkerSubcommand
	// (cmd/actionworker does). Empty uses EXHIBIT_ACTIONWORKER if it is set, and
	// otherwise the running executable's WorkerSubcommand.
	Executable string
	// Processes bounds how many workers run at once. Zero uses
	// DefaultProcesses.
	Processes int
	// Timeout is the wall-clock limit a call asks the worker for. Zero uses
	// actionworker.DefaultTimeout. The worker stops a handler at this bound;
	// the parent kills a worker that has not answered shortly after it.
	Timeout time.Duration
	// StartTimeout bounds starting one worker. Zero uses DefaultStartTimeout.
	StartTimeout time.Duration
}

// errClosed is returned by a Runner that has been closed.
var errClosed = errors.New("actionproc: runner is closed")

// Runner executes portable actions in worker processes. It is safe for
// concurrent use and needs no background goroutine; Close releases the pool.
type Runner struct {
	config Config
	exe    string
	args   []string
	// resolveErr is a failure to decide which program serves the protocol,
	// reported by the first call rather than by NewRunner, which the API calls
	// without an error path.
	resolveErr error

	// slots holds one token per running-or-startable worker: taking a token is
	// permission to occupy one, so the pool can never exceed config.Processes.
	slots chan struct{}

	mu     sync.Mutex
	idle   []*process
	live   map[*process]struct{}
	starts int
	closed bool
}

// NewRunner returns a Runner. It starts no process: the pool grows on first use
// (or all at once, through Warm), so a server that never runs an action never
// pays for one.
func NewRunner(config Config) *Runner {
	if config.Processes <= 0 {
		config.Processes = DefaultProcesses
	}
	if config.StartTimeout <= 0 {
		config.StartTimeout = DefaultStartTimeout
	}
	if config.Timeout <= 0 {
		config.Timeout = actionworker.DefaultTimeout
	}
	exe, args, err := resolveWorker(config.Executable)
	return &Runner{
		config:     config,
		exe:        exe,
		args:       args,
		resolveErr: err,
		slots:      make(chan struct{}, config.Processes),
		live:       make(map[*process]struct{}),
	}
}

// resolveWorker decides which program serves the protocol. The default is the
// running executable, so the worker is always the server's own revision and no
// build or deployment step has to place a second binary; an explicit path, or
// EXHIBIT_ACTIONWORKER, names cmd/actionworker's binary instead.
func resolveWorker(explicit string) (exe string, args []string, err error) {
	if explicit == "" {
		explicit = os.Getenv(workerExecutableEnv)
	}
	if explicit != "" {
		return explicit, []string{WorkerSubcommand}, nil
	}
	self, err := os.Executable()
	if err != nil {
		return "", nil, fmt.Errorf("actionproc: locate the server executable: %w", err)
	}
	return self, []string{WorkerSubcommand}, nil
}

// Run executes one action in a worker. A nil error with Outcome.Failure set is
// a decision about the invocation; a non-nil error means the worker could not
// decide, and nothing may be committed.
func (r *Runner) Run(ctx context.Context, request actionworker.Request) (actionworker.Outcome, error) {
	worker, err := r.acquire(ctx)
	if err != nil {
		return actionworker.Outcome{}, err
	}
	defer r.freeSlot()
	// The worker bounds the handler itself; this bound also covers a worker that
	// stops reading or answering, which is why it is the worker's deadline plus
	// a round trip rather than the deadline alone.
	callCtx, cancel := context.WithTimeout(ctx, r.config.Timeout+callGrace)
	defer cancel()
	response, err := worker.call(callCtx, requestFrameOf(request, r.config.Timeout))
	if err != nil {
		// A worker that could not answer is not reused: its pipes may be out of
		// step with the frames, and the next call deserves a fresh process.
		r.retire(worker)
		return actionworker.Outcome{}, err
	}
	r.keep(worker)
	return response.outcome()
}

// Warm starts every worker in the pool now, so the first action does not pay for
// compiling the engine. It returns the first start failure; workers that failed
// are not left in the pool.
func (r *Runner) Warm(ctx context.Context) error {
	errs := make(chan error, r.config.Processes)
	var wg sync.WaitGroup
	for i := 0; i < r.config.Processes; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			worker, err := r.acquire(ctx)
			if err != nil {
				errs <- err
				return
			}
			r.keep(worker)
			r.freeSlot()
		}()
	}
	wg.Wait()
	close(errs)
	var first error
	for err := range errs {
		if first == nil {
			first = err
		}
	}
	return first
}

// Close stops the pool. Workers in flight are killed — their calls report an
// error — and later calls fail. It is safe to call more than once.
func (r *Runner) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	live := make([]*process, 0, len(r.live))
	for worker := range r.live {
		live = append(live, worker)
	}
	r.live = make(map[*process]struct{})
	r.idle = nil
	r.mu.Unlock()
	for _, worker := range live {
		worker.kill()
		// Waiting keeps shutdown deterministic: no worker outlives the Close
		// that killed it, and a test can assert on the pool being empty.
		<-worker.exited
	}
	return nil
}

// acquire takes a worker: a warm idle one if the pool has one, otherwise a new
// process. Waiting is bounded by ctx, so a full pool queues rather than fails.
func (r *Runner) acquire(ctx context.Context) (*process, error) {
	if r.resolveErr != nil {
		return nil, r.resolveErr
	}
	select {
	case r.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	for {
		worker := r.takeIdle()
		if worker == nil {
			break
		}
		if !worker.dead() {
			return worker, nil
		}
		// A worker can die while it is idle: killed from outside, or by the
		// kernel under memory pressure. Drop it and look for another.
		r.retire(worker)
	}
	if r.isClosed() {
		r.freeSlot()
		return nil, errClosed
	}
	worker, err := r.start(ctx)
	if err != nil {
		r.freeSlot()
		return nil, err
	}
	return worker, nil
}

// takeIdle removes the most recently used worker from the pool, which keeps one
// worker warm rather than rotating through all of them.
func (r *Runner) takeIdle() *process {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := len(r.idle); n > 0 {
		worker := r.idle[n-1]
		r.idle = r.idle[:n-1]
		return worker
	}
	return nil
}

// keep returns a healthy worker to the pool for the next call.
func (r *Runner) keep(worker *process) {
	r.mu.Lock()
	drop := r.closed || worker.dead()
	if drop {
		delete(r.live, worker)
	} else {
		r.idle = append(r.idle, worker)
	}
	r.mu.Unlock()
	if drop {
		worker.kill()
	}
}

// retire drops a worker for good. The pool starts a fresh one when the next call
// needs it. It waits for the process to be reaped so a caller that quotes the
// worker's stderr is quoting all of it.
func (r *Runner) retire(worker *process) {
	r.mu.Lock()
	delete(r.live, worker)
	r.mu.Unlock()
	worker.kill()
	<-worker.exited
}

func (r *Runner) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

// freeSlot releases permission to occupy a worker.
func (r *Runner) freeSlot() {
	<-r.slots
}

// command is the worker's process. It is separate from start so a test can pin
// what a worker is handed, which is a security property and not a detail.
func (r *Runner) command() *exec.Cmd {
	cmd := exec.Command(r.exe, r.args...)
	// An empty environment. The worker needs no HOME, no PATH (it is started by
	// absolute path), no credentials and no configuration; whatever it inherited
	// would be a capability it has no use for.
	cmd.Env = []string{}
	return cmd
}

// start launches one worker and waits for it to say its engine is compiled.
func (r *Runner) start(ctx context.Context) (*process, error) {
	cmd := r.command()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("actionproc: worker stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("actionproc: worker stdout: %w", err)
	}
	stderr := &workerStderr{limit: stderrTailBytes}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("actionproc: start worker %s: %w", r.exe, err)
	}
	worker := &process{cmd: cmd, stdin: stdin, stdout: stdout, stderr: stderr, exited: make(chan struct{})}
	go worker.reap()

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		worker.kill()
		<-worker.exited
		return nil, errClosed
	}
	r.live[worker] = struct{}{}
	r.starts++
	r.mu.Unlock()

	// A worker compiles its engine before it answers, so a broken worker is a
	// start failure with a reason rather than a first call that times out.
	startCtx, cancel := context.WithTimeout(ctx, r.config.StartTimeout)
	defer cancel()
	stop := worker.guard(startCtx)
	var ready responseFrame
	err = readFrame(worker.stdout, maxResponseFrame, &ready)
	stop()
	if err != nil {
		r.retire(worker)
		if ctxErr := startCtx.Err(); ctxErr != nil {
			return nil, worker.explain(fmt.Errorf("actionproc: worker did not become ready: %w", ctxErr))
		}
		return nil, worker.explain(fmt.Errorf("actionproc: worker did not become ready: %w", err))
	}
	if !ready.Ready {
		r.retire(worker)
		return nil, fmt.Errorf("actionproc: worker answered the start handshake with an invocation response")
	}
	return worker, nil
}
