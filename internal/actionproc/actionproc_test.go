package actionproc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/momja/Exhibit/internal/actionworker"
)

// TestMain lets the test binary serve the worker protocol, so the transport is
// exercised end to end without building a second program. This is the same
// contract cmd/server implements: the default worker is the running executable
// started with WorkerSubcommand. Detection is by argument because a worker is
// started with an empty environment.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == WorkerSubcommand {
		if err := Serve(os.Stdin, os.Stdout, ServeConfig{}); err != nil {
			fmt.Fprintf(os.Stderr, "test worker: %v\n", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func sampleRequest(t *testing.T, distance string) actionworker.Request {
	t.Helper()
	return actionworker.Request{
		Source:        readSample(t),
		Action:        "log_run",
		ActionVersion: 1,
		Args:          json.RawMessage(`{"distance":` + distance + `,"unit":"mi"}`),
		State:         json.RawMessage(`{"runs":[]}`),
		OperationID:   "op-process-" + distance,
		Today:         "2026-08-02",
		Date:          "2026-08-01",
	}
}

// startedWorkers reports how many workers the pool has launched. It is the
// observable form of the claim this package exists for: a worker is started and
// compiled once, then reused, rather than recompiled for every action.
func startedWorkers(t *testing.T, runner *Runner) int {
	t.Helper()
	runner.mu.Lock()
	defer runner.mu.Unlock()
	return runner.starts
}

// TestWorkerRunsActionsInAReusedProcess walks the pool's whole lifecycle against
// a real worker process: run, reuse, refuse, replace.
func TestWorkerRunsActionsInAReusedProcess(t *testing.T) {
	runner := NewRunner(Config{Processes: 1})
	defer runner.Close()
	ctx := context.Background()

	t.Run("runs", func(t *testing.T) {
		outcome, err := runner.Run(ctx, sampleRequest(t, "5"))
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if outcome.Failure != nil {
			t.Fatalf("outcome = %+v, want a committed result", outcome.Failure)
		}
		if !strings.Contains(string(outcome.State), `"runs"`) {
			t.Fatalf("state = %s, want the next state document", outcome.State)
		}
		var result struct {
			Run struct {
				KM float64 `json:"km"`
			} `json:"run"`
		}
		if err := json.Unmarshal(outcome.Result, &result); err != nil || result.Run.KM != 8.05 {
			t.Fatalf("result = %s err=%v, want five miles as 8.05 km", outcome.Result, err)
		}
		if got := startedWorkers(t, runner); got != 1 {
			t.Fatalf("workers started = %d, want 1", got)
		}
	})

	t.Run("reuses", func(t *testing.T) {
		outcome, err := runner.Run(ctx, sampleRequest(t, "3"))
		if err != nil || outcome.Failure != nil {
			t.Fatalf("outcome = %+v err=%v", outcome, err)
		}
		if got := startedWorkers(t, runner); got != 1 {
			t.Fatalf("workers started = %d after a second call, want the first worker reused", got)
		}
	})

	t.Run("refuses without restarting", func(t *testing.T) {
		request := sampleRequest(t, "5")
		request.Action = "no_such_action"
		outcome, err := runner.Run(ctx, request)
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if outcome.Failure == nil || outcome.Failure.Code != actionworker.CodeUnknownAction {
			t.Fatalf("outcome = %+v, want an unknown_action failure", outcome)
		}
		if got := startedWorkers(t, runner); got != 1 {
			t.Fatalf("workers started = %d, want the refusing worker kept", got)
		}
	})

	t.Run("replaces a worker that died", func(t *testing.T) {
		runner.mu.Lock()
		idle := runner.idle[0]
		runner.mu.Unlock()
		idle.kill()
		<-idle.exited

		outcome, err := runner.Run(ctx, sampleRequest(t, "7"))
		if err != nil || outcome.Failure != nil {
			t.Fatalf("outcome = %+v err=%v", outcome, err)
		}
		if got := startedWorkers(t, runner); got != 2 {
			t.Fatalf("workers started = %d, want a replacement after the kill", got)
		}
	})
}

// TestPoolBoundsConcurrencyAndWarmsEagerly pins both halves of the pool's
// concurrency rule: Warm starts the whole pool, and calls beyond it queue on the
// same workers instead of starting more.
func TestPoolBoundsConcurrencyAndWarmsEagerly(t *testing.T) {
	runner := NewRunner(Config{Processes: 1})
	defer runner.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := runner.Warm(ctx); err != nil {
		t.Fatalf("warm: %v", err)
	}
	if got := startedWorkers(t, runner); got != 1 {
		t.Fatalf("workers started = %d after Warm, want the whole pool (1)", got)
	}

	var wg sync.WaitGroup
	results := make(chan error, 3)
	for i, distance := range []string{"1", "2", "3"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			outcome, err := runner.Run(ctx, sampleRequest(t, distance))
			switch {
			case err != nil:
				results <- err
			case outcome.Failure != nil:
				results <- fmt.Errorf("call %d: %s", i, outcome.Failure.Error())
			}
		}()
	}
	wg.Wait()
	close(results)
	for err := range results {
		t.Fatalf("concurrent call: %v", err)
	}
	if got := startedWorkers(t, runner); got != 1 {
		t.Fatalf("workers started = %d, want one worker serializing every call", got)
	}
}

func TestRunRefusesAfterClose(t *testing.T) {
	runner := NewRunner(Config{})
	if err := runner.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := runner.Run(context.Background(), sampleRequest(t, "5")); !errors.Is(err, errClosed) {
		t.Fatalf("err = %v, want errClosed", err)
	}
	// Closing twice is how a deferred Close meets an explicit one.
	if err := runner.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

// TestWorkerIsStartedWithNoEnvironment pins the supervision rule: a worker is
// the server's own executable with the worker argument and an empty
// environment. It inspects the command rather than running it, so the property
// holds even where a shell is not available to fake a worker.
func TestWorkerIsStartedWithNoEnvironment(t *testing.T) {
	runner := NewRunner(Config{})
	command := runner.command()
	if len(command.Env) != 0 {
		t.Fatalf("worker environment = %q, want none", command.Env)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("locate the test executable: %v", err)
	}
	if command.Path != self {
		t.Fatalf("worker path = %q, want the running executable %q", command.Path, self)
	}
	if len(command.Args) != 2 || command.Args[1] != WorkerSubcommand {
		t.Fatalf("worker args = %q, want [%q %q]", command.Args, self, WorkerSubcommand)
	}
}

func TestResolveWorkerChoosesTheProgram(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("locate the test executable: %v", err)
	}

	t.Run("self-exec is the default", func(t *testing.T) {
		t.Setenv(workerExecutableEnv, "")
		exe, args, err := resolveWorker("")
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if exe != self || len(args) != 1 || args[0] != WorkerSubcommand {
			t.Fatalf("resolved %q %q, want %q [%q]", exe, args, self, WorkerSubcommand)
		}
	})

	t.Run("the environment names a packaged worker", func(t *testing.T) {
		t.Setenv(workerExecutableEnv, "/opt/exhibit-actionworker")
		exe, args, err := resolveWorker("")
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if exe != "/opt/exhibit-actionworker" || len(args) != 1 || args[0] != WorkerSubcommand {
			t.Fatalf("resolved %q %q, want the packaged worker and %q", exe, args, WorkerSubcommand)
		}
	})

	t.Run("explicit configuration wins", func(t *testing.T) {
		t.Setenv(workerExecutableEnv, "/opt/from-environment")
		exe, _, err := resolveWorker("/opt/from-config")
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if exe != "/opt/from-config" {
			t.Fatalf("resolved %q, want the configured path", exe)
		}
	})
}

// TestStartFailureQuotesTheWorker explains a worker that never starts, which is
// the failure an operator actually meets: a missing or mismatched binary. The
// worker's stderr is the only place its reason can be.
func TestStartFailureQuotesTheWorker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake worker is a shell script")
	}
	script := writeScript(t, `#!/bin/sh
echo "no engine in this binary" >&2
exit 3
`)
	runner := NewRunner(Config{Executable: script, StartTimeout: 10 * time.Second})
	defer runner.Close()
	_, err := runner.Run(context.Background(), sampleRequest(t, "5"))
	if err == nil || !strings.Contains(err.Error(), "no engine in this binary") {
		t.Fatalf("err = %v, want the worker's own reason", err)
	}
}

// TestDeadlineKillsAWedgedWorker covers the supervision rule that a worker which
// stops answering cannot hold a slot: the call reports the deadline, the worker
// is killed, and the pool is still usable afterwards.
func TestDeadlineKillsAWedgedWorker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake worker is a shell script")
	}
	// The fake worker answers the handshake and then ignores its stdin. It must
	// not redirect stdout: that pipe is the protocol.
	script := writeScript(t, `#!/bin/sh
printf '\000\000\000\016{"ready":true}'
exec /bin/sleep 30
`)
	runner := NewRunner(Config{Executable: script})
	defer runner.Close()
	// The bound covers the handshake and the call, so it is loose enough not to
	// measure how loaded the machine is: the fake worker never answers, and the
	// deadline is what ends the call either way.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// A small request, so the write cannot fill the pipe the fake worker never
	// drains.
	request := actionworker.Request{
		Source: "artifact", Action: "log_run", Args: json.RawMessage(`{}`),
		State: json.RawMessage(`{}`), OperationID: "op-wedged", Today: "2026-08-02",
	}
	if _, err := runner.Run(ctx, request); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
	runner.mu.Lock()
	live := len(runner.live)
	runner.mu.Unlock()
	if live != 0 {
		t.Fatalf("%d workers still alive after a missed deadline, want none", live)
	}
}

// TestPackagedWorkerServesTheTransport builds cmd/actionworker and runs an
// action through it. This is the EXHIBIT_ACTIONWORKER path — a deployment that
// would rather run the executor as its own binary — and it is the only test that
// exercises that binary's own wiring rather than the contract the test binary
// implements above.
func TestPackagedWorkerServesTheTransport(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "exhibit-actionworker")
	build := exec.Command("go", "build", "-o", binary, "./cmd/actionworker")
	build.Dir = "../.."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build cmd/actionworker: %v\n%s", err, out)
	}

	runner := NewRunner(Config{Executable: binary, Processes: 1})
	defer runner.Close()
	outcome, err := runner.Run(context.Background(), sampleRequest(t, "5"))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if outcome.Failure != nil {
		t.Fatalf("outcome = %+v, want a committed result", outcome.Failure)
	}
	if started := startedWorkers(t, runner); started != 1 {
		t.Fatalf("workers started = %d, want 1", started)
	}
}

// TestWorkerHasNoBrowserDependency pins the deployment claim: the action path
// needs no Chromium, no CDP and no browser. It reads the transitive import graph
// rather than the source text, so an indirect dependency is caught too.
func TestWorkerHasNoBrowserDependency(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps",
		"github.com/momja/Exhibit/internal/actionproc",
		"github.com/momja/Exhibit/internal/actionworker").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "github.com/chromedp/") {
			t.Fatalf("the action path imports %s; it must not need a browser", line)
		}
	}
}

// writeScript writes an executable shell script into the test's temporary
// directory.
func writeScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "worker")
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	return path
}
