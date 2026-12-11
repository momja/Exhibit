package actionproc

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
)

// process is one worker: its pipes, its exit, and the tail of its stderr.
type process struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.Reader
	stderr *workerStderr

	exited   chan struct{}
	killOnce sync.Once
}

// reap collects the process, so a worker never lingers as a zombie. It is the
// only place that waits: Close, a failed call and a start failure all just kill,
// and this reaps whatever they killed.
func (p *process) reap() {
	_ = p.cmd.Wait()
	close(p.exited)
}

func (p *process) dead() bool {
	select {
	case <-p.exited:
		return true
	default:
		return false
	}
}

// kill ends the worker. It does not wait: reap owns that.
func (p *process) kill() {
	p.killOnce.Do(func() {
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		_ = p.stdin.Close()
	})
}

// call writes one request frame and reads the response frame it produces. Only
// one call may be in flight on a process; the pool guarantees that.
func (p *process) call(ctx context.Context, frame requestFrame) (responseFrame, error) {
	stop := p.guard(ctx)
	defer stop()
	if err := writeFrame(p.stdin, frame, maxRequestFrame); err != nil {
		return responseFrame{}, p.failure(ctx, "write request", err)
	}
	var response responseFrame
	if err := readFrame(p.stdout, maxResponseFrame, &response); err != nil {
		return responseFrame{}, p.failure(ctx, "read response", err)
	}
	return response, nil
}

// guard kills the worker if ctx ends before stop is called. A pipe has no
// deadline of its own, so ending the process is the only way to stop a worker
// that has stopped reading or answering.
//
// stop is what makes leaving a guard behind safe. Every caller stops the guard
// before it cancels the context, but the guard goroutine runs on its own
// schedule: without a record that the exchange finished, a guard that woke up
// after the cancellation would kill a worker that had already answered, and the
// next call would pay for a replacement process. The flag makes the order of
// those two events observable instead of a race.
func (p *process) guard(ctx context.Context) (stop func()) {
	var mu sync.Mutex
	finished := false
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			mu.Lock()
			defer mu.Unlock()
			if !finished {
				p.kill()
			}
		case <-done:
		}
	}()
	return func() {
		mu.Lock()
		finished = true
		mu.Unlock()
		close(done)
	}
}

// failure explains a broken exchange. A deadline is reported as itself: the pipe
// error that the kill caused is noise next to the reason.
func (p *process) failure(ctx context.Context, op string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("actionproc: worker %s: %w", op, ctxErr)
	}
	return p.explain(fmt.Errorf("actionproc: worker %s: %w", op, err))
}

// explain appends a worker's stderr tail to an error. A worker's stderr is not
// inherited and not logged, so this is the one place its own reason for failing
// can reach a reader.
func (p *process) explain(err error) error {
	if tail := p.stderr.tail(); tail != "" {
		return fmt.Errorf("%w: %s", err, tail)
	}
	return err
}

// workerStderr keeps the tail of a worker's stderr.
type workerStderr struct {
	limit int

	mu  sync.Mutex
	buf []byte
}

func (w *workerStderr) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	if over := len(w.buf) - w.limit; over > 0 {
		copy(w.buf, w.buf[over:])
		w.buf = w.buf[:len(w.buf)-over]
	}
	return len(p), nil
}

func (w *workerStderr) tail() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.TrimSpace(string(w.buf))
}
