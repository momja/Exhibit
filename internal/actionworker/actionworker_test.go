package actionworker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/momja/Exhibit/internal/portableactions"
)

const sampleArtifactPath = "../../dev/samples/run-tracker/artifact.html"

var (
	engineOnce sync.Once
	engineFor  *engine
	engineErr  error
)

// testEngine compiles the reactor once for the whole suite. Compilation is a
// one-time second; every test still gets its own realm, which is the property
// under test.
func testEngine(t *testing.T) *engine {
	t.Helper()
	engineOnce.Do(func() {
		limits := Limits{}.withDefaults()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		engineFor, engineErr = newEngine(ctx, limits)
	})
	if engineErr != nil {
		t.Fatalf("compile QuickJS: %v", engineErr)
	}
	return engineFor
}

func TestMain(m *testing.M) {
	code := m.Run()
	if engineFor != nil {
		_ = engineFor.close()
	}
	os.Exit(code)
}

// testRunner returns a Runner that shares the suite's compiled engine, so a
// test can vary limits without paying for another compilation.
func testRunner(t *testing.T, limits Limits) *Runner {
	t.Helper()
	r := NewRunner(Config{Limits: limits, MaxConcurrent: 8})
	r.engine = testEngine(t)
	return r
}

func readSample(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile(sampleArtifactPath)
	if err != nil {
		t.Fatalf("read sample artifact: %v", err)
	}
	return string(body)
}

/* ==========================================================================
 * Parity with the browser fixtures
 * ======================================================================== */

type fixtureFile struct {
	Description string `json:"description"`
	StateKey    string `json:"stateKey"`
	Ctx         struct {
		Today string `json:"today"`
	} `json:"ctx"`
	Cases []fixtureCase `json:"cases"`
}

type fixtureCase struct {
	Name   string          `json:"name"`
	Action string          `json:"action"`
	State  json.RawMessage `json:"state"`
	Args   json.RawMessage `json:"args"`
	Ctx    struct {
		OperationID string `json:"operationId"`
		Today       string `json:"today"`
		Date        string `json:"date"`
	} `json:"ctx"`
	Want struct {
		State       json.RawMessage `json:"state"`
		Result      json.RawMessage `json:"result"`
		SchemaError bool            `json:"schemaError"`
		Error       string          `json:"error"`
		Field       string          `json:"field"`
	} `json:"want"`
}

// TestRunTrackerFixturesParity is the headless half of the fixture suite
// (portable-format.md §9): the same list internal/portableactions validates and
// dev/samples/run-tracker/portable.test.mjs executes against the browser
// runtime. A headless worker that disagrees here is a second implementation of
// the format, which is exactly what the shared runtime entry points exist to
// prevent.
func TestRunTrackerFixturesParity(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "portableactions", "testdata", "run-tracker-actions.json"))
	if err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	var fixtures fixtureFile
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatalf("parse fixtures: %v", err)
	}
	source := readSample(t)
	runner := testRunner(t, Limits{})

	for _, tc := range fixtures.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			today := tc.Ctx.Today
			if today == "" {
				today = fixtures.Ctx.Today
			}
			date := tc.Ctx.Date
			outcome, err := runner.Run(context.Background(), Request{
				Source:        source,
				Action:        tc.Action,
				ActionVersion: 1,
				Args:          tc.Args,
				State:         tc.State,
				OperationID:   tc.Ctx.OperationID,
				Today:         today,
				Date:          date,
			})
			if err != nil {
				t.Fatalf("run: %v", err)
			}

			switch {
			case tc.Want.SchemaError || tc.Want.Error != "":
				if outcome.Failure == nil {
					t.Fatalf("expected a refusal, got state %s", outcome.State)
				}
				if outcome.Failure.Code != CodeInvalidArgs {
					t.Errorf("code = %q, want %q (message: %s)", outcome.Failure.Code, CodeInvalidArgs, outcome.Failure.Message)
				}
				if outcome.Failure.Field != tc.Want.Field {
					t.Errorf("field = %q, want %q", outcome.Failure.Field, tc.Want.Field)
				}
				if tc.Want.Error != "" && outcome.Failure.Message != tc.Want.Error {
					t.Errorf("message = %q, want %q", outcome.Failure.Message, tc.Want.Error)
				}
				if outcome.Failure.Message == "" {
					t.Error("a refusal must carry a message")
				}
			default:
				if outcome.Failure != nil {
					t.Fatalf("unexpected refusal: %v", outcome.Failure)
				}
				assertJSONEqual(t, "state", outcome.State, tc.Want.State)
				assertResultSubset(t, outcome.Result, tc.Want.Result)
			}
		})
	}
}

// TestFiveMileRunThroughRunner is the acceptance example from
// portable-artifact-actions.md §4: "log a five-mile run" produces the recorded
// run id, distance and date, computed by the artifact's own handler.
func TestFiveMileRunThroughRunner(t *testing.T) {
	outcome, err := testRunner(t, Limits{}).Run(context.Background(), Request{
		Source:        readSample(t),
		Action:        "log_run",
		ActionVersion: 1,
		Args:          json.RawMessage(`{"distance":5,"unit":"mi"}`),
		State:         json.RawMessage(`{"runs":[{"id":"s1","date":"2026-07-30","km":6,"note":"old"}]}`),
		OperationID:   "op-five-mile",
		Today:         "2026-08-02",
		ExposedOnly:   true,
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if outcome.Failure != nil {
		t.Fatalf("unexpected refusal: %v", outcome.Failure)
	}
	assertJSONEqual(t, "result", outcome.Result,
		json.RawMessage(`{"run":{"id":"op-five-mile","date":"2026-08-02","km":8.05,"note":""},"totalKm":14.05}`))
	assertJSONEqual(t, "state", outcome.State, json.RawMessage(`{"runs":[
		{"id":"op-five-mile","date":"2026-08-02","km":8.05,"note":""},
		{"id":"s1","date":"2026-07-30","km":6,"note":"old"}]}`))

	// The same command replayed (a retry, a conflict rebase) is a no-op.
	replay, err := testRunner(t, Limits{}).Run(context.Background(), Request{
		Source:        readSample(t),
		Action:        "log_run",
		ActionVersion: 1,
		Args:          json.RawMessage(`{"distance":5,"unit":"mi"}`),
		State:         outcome.State,
		OperationID:   "op-five-mile",
		Today:         "2026-08-02",
	})
	if err != nil || replay.Failure != nil {
		t.Fatalf("replay = %+v err=%v", replay, err)
	}
	assertJSONEqual(t, "replayed state", replay.State, outcome.State)
}

// TestStandaloneExportRunsTheSameAction proves the runner consumes the file a
// reader actually downloads: the export carries the runtime, htmx and the
// bootstrap inline, and extraction has to skip those and find the app script.
func TestStandaloneExportRunsTheSameAction(t *testing.T) {
	standalone, found, err := portableactions.Inline(readSample(t), portableactions.InlineOptions{})
	if err != nil || !found {
		t.Fatalf("materialize standalone: found=%v err=%v", found, err)
	}
	if !strings.Contains(standalone, "var ExhibitPortable = (function") {
		t.Fatal("the standalone export must carry the runtime inline")
	}
	runner := testRunner(t, Limits{})
	outcome, err := runner.Run(context.Background(), Request{
		Source:        standalone,
		Action:        "log_run",
		ActionVersion: 1,
		Args:          json.RawMessage(`{"distance":5,"unit":"mi","date":"2026-08-01"}`),
		State:         json.RawMessage(`{"runs":[]}`),
		OperationID:   "op-standalone",
		Today:         "2026-08-02",
		ExposedOnly:   true,
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if outcome.Failure != nil {
		t.Fatalf("unexpected refusal: %v", outcome.Failure)
	}
	assertJSONEqual(t, "state", outcome.State, json.RawMessage(`{"runs":[{"id":"op-standalone","date":"2026-08-01","km":8.05,"note":""}]}`))
}

/* ==========================================================================
 * Isolation and bounds
 * ======================================================================== */

func TestRealmHasNoHostCapabilities(t *testing.T) {
	script := `
ExhibitPortable.define({
  actions: {
    probe: function (state, args, ctx) {
      var host = {};
      ['require', 'process', 'fetch', 'XMLHttpRequest', 'WebSocket', 'localStorage',
       'sessionStorage', 'indexedDB', 'Worker', 'importScripts', 'print', 'std', 'os',
       'module', 'Buffer', 'Deno', 'WebAssembly', 'setTimeout', 'setInterval',
       'clearTimeout', 'caches', 'navigator'].forEach(function (name) {
        host[name] = typeof globalThis[name];
      });
      var promise = import('qjs:std');
      host.importRequestType = typeof promise;
      host.windowIsGlobal = window === globalThis;
      host.documentReady = document.readyState;
      host.consoleLogType = typeof console.log;
      host.runtimeEntryPoints = typeof ExhibitPortable.definition + ',' + typeof ExhibitPortable.validateInput;
      return { state: state, result: host };
    }
  }
});
`
	runner := testRunner(t, Limits{})
	outcome := runProbe(t, runner, syntheticSource(t, probeManifest, script), nil)
	if outcome.Failure != nil {
		t.Fatalf("unexpected refusal: %v", outcome.Failure)
	}
	var seen map[string]interface{}
	if err := json.Unmarshal(outcome.Result, &seen); err != nil {
		t.Fatalf("decode result: %v", err)
	}

	for _, name := range []string{
		"require", "process", "fetch", "XMLHttpRequest", "WebSocket", "localStorage",
		"sessionStorage", "indexedDB", "Worker", "importScripts", "print", "std", "os",
		"module", "Buffer", "Deno", "WebAssembly", "setTimeout", "setInterval",
		"clearTimeout", "caches", "navigator",
	} {
		if got := seen[name]; got != "undefined" {
			t.Errorf("global %q is %v; the headless realm must not expose it", name, got)
		}
	}
	for name, want := range map[string]interface{}{
		"windowIsGlobal":     true,
		"documentReady":      "loading",
		"consoleLogType":     "function", // inert: never reaches a host stream
		"runtimeEntryPoints": "function,function",
		"importRequestType":  "object", // a promise, and nothing pumps its jobs
	} {
		if got := seen[name]; got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
}

// TestModulesAreRefused pins the engine-level fact the isolation claim rests
// on: the realm has no module loader, so `import('qjs:std')` rejects even if a
// host pumps its microtasks. Production never pumps them, which is why a
// handler cannot await one into existence either.
func TestModulesAreRefused(t *testing.T) {
	realm, err := testEngine(t).newRealm(context.Background(), Limits{}.withDefaults())
	if err != nil {
		t.Fatalf("new realm: %v", err)
	}
	defer realm.close()

	if _, err := realm.eval(`
globalThis.__probe = 'pending';
import('qjs:std').then(function (m) { globalThis.__probe = 'LEAK:' + Object.keys(m).join(','); },
                     function (e) { globalThis.__probe = 'refused:' + e; });
`, "probe.js"); err != nil {
		t.Fatalf("request module: %v", err)
	}
	pump := realm.mod.ExportedFunction("JS_ExecutePendingJob")
	runtimePtr, err := realm.call1("JS_GetRuntime", realm.ctxPtr)
	if err != nil {
		t.Fatalf("get runtime: %v", err)
	}
	for i := 0; i < 10; i++ {
		results, err := pump.Call(realm.ctx, runtimePtr, 0)
		if err != nil {
			t.Fatalf("pump jobs: %v", err)
		}
		if int32(results[0]) == 0 {
			break
		}
	}
	probe, err := realm.evalString("String(globalThis.__probe)", "probe-read.js")
	if err != nil {
		t.Fatalf("read probe: %v", err)
	}
	if !strings.HasPrefix(probe, "refused:") {
		t.Fatalf("module import resolved as %q; the realm must have no module loader", probe)
	}
}

func TestTimeoutStopsRunawayHandler(t *testing.T) {
	runner := testRunner(t, Limits{Timeout: 200 * time.Millisecond})
	source := syntheticSource(t, probeManifest, loopForeverScript)

	started := time.Now()
	outcome, err := runner.Run(context.Background(), Request{
		Source:        source,
		Action:        "probe",
		ActionVersion: 1,
		Args:          json.RawMessage(`{}`),
		State:         json.RawMessage(`{}`),
		OperationID:   "op-loop",
		Today:         "2026-08-02",
	})
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if outcome.Failure == nil || outcome.Failure.Code != CodeTimeout {
		t.Fatalf("outcome = %+v, want code %q", outcome, CodeTimeout)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("a runaway handler took %v; the timeout did not bound it", elapsed)
	}

	// The stop closes one WASM module instance, never the engine: the next
	// invocation gets a fresh realm and runs normally.
	outcome, err = runner.Run(context.Background(), Request{
		Source:        readSample(t),
		Action:        "log_run",
		ActionVersion: 1,
		Args:          json.RawMessage(`{"distance":5,"date":"2026-08-01"}`),
		State:         json.RawMessage(`{"runs":[]}`),
		OperationID:   "op-after-timeout",
		Today:         "2026-08-02",
	})
	if err != nil {
		t.Fatalf("run after timeout: %v", err)
	}
	if outcome.Failure != nil {
		t.Fatalf("run after timeout was refused: %v", outcome.Failure)
	}
}

func TestMemoryLimitStopsRunawayAllocation(t *testing.T) {
	runner := testRunner(t, Limits{Timeout: 10 * time.Second, HeapBytes: 4 << 20})
	source := syntheticSource(t, probeManifest, `
ExhibitPortable.define({
  actions: {
    probe: function (state, args, ctx) {
      var rows = [];
      for (;;) { rows.push({ note: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' }); }
    }
  }
});
`)
	started := time.Now()
	outcome, err := runner.Run(context.Background(), Request{
		Source:        source,
		Action:        "probe",
		ActionVersion: 1,
		Args:          json.RawMessage(`{}`),
		State:         json.RawMessage(`{}`),
		OperationID:   "op-alloc",
		Today:         "2026-08-02",
	})
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if outcome.Failure == nil {
		t.Fatal("unbounded allocation must not succeed")
	}
	// A QuickJS heap limit and the WASM linear-memory cap both stop this; which
	// one fires first depends on the allocation shape, and both are the
	// documented resource_limit verdict.
	if outcome.Failure.Code != CodeResourceLimit && outcome.Failure.Code != CodeTimeout {
		t.Fatalf("code = %q, want %q or %q", outcome.Failure.Code, CodeResourceLimit, CodeTimeout)
	}
	if elapsed > 15*time.Second {
		t.Fatalf("allocation ran for %v; it was not bounded", elapsed)
	}
}

func TestResultSizeIsBounded(t *testing.T) {
	runner := testRunner(t, Limits{MaxResultBytes: 1024})
	source := syntheticSource(t, probeManifest, `
ExhibitPortable.define({
  actions: {
    probe: function (state, args, ctx) {
      return { state: state, result: { blob: Array(5000).join('x') } };
    }
  }
});
`)
	outcome := runProbe(t, runner, source, nil)
	if outcome.Failure == nil || outcome.Failure.Code != CodeResourceLimit {
		t.Fatalf("outcome = %+v, want %q", outcome, CodeResourceLimit)
	}
}

func TestStateSizeIsBounded(t *testing.T) {
	runner := testRunner(t, Limits{MaxStateBytes: 256})
	source := syntheticSource(t, probeManifest, `
ExhibitPortable.define({
  actions: {
    probe: function (state) {
      return { state: { blob: Array(2000).join('x') }, result: { ok: true } };
    }
  }
});
`)
	outcome := runProbe(t, runner, source, nil)
	if outcome.Failure == nil || outcome.Failure.Code != CodeResourceLimit {
		t.Fatalf("outcome = %+v, want %q", outcome, CodeResourceLimit)
	}
}

/* ==========================================================================
 * Refusals
 * ======================================================================== */

func TestArtifactsThatCannotRunAreReported(t *testing.T) {
	runner := testRunner(t, Limits{})
	cases := map[string]string{
		"no manifest":       `<html><body><p>plain</p></body></html>`,
		"invalid manifest":  `<html><body><script type="application/json" id="exhibit-portable-manifest">{"format":99}</script></body></html>`,
		"no app script":     syntheticSource(t, probeManifest, ``),
		"script throws":     syntheticSource(t, probeManifest, `throw new Error('boom at load');`),
		"missing handler":   syntheticSourceWithHandler(t, probeManifest, `ExhibitPortable.define({actions: {other: function () { return { state: {}, result: {} }; }}});`),
		"handler is not fn": syntheticSourceWithHandler(t, probeManifest, `ExhibitPortable.define({actions: {probe: 42}});`),
	}
	for name, source := range cases {
		t.Run(name, func(t *testing.T) {
			outcome := runProbe(t, runner, source, nil)
			if outcome.Failure == nil {
				t.Fatalf("outcome = %+v, want a refusal", outcome)
			}
			if outcome.Failure.Code != CodeArtifactUnusable {
				t.Fatalf("code = %q, want %q (message: %s)", outcome.Failure.Code, CodeArtifactUnusable, outcome.Failure.Message)
			}
			if outcome.Failure.Message == "" {
				t.Error("a refusal must explain itself")
			}
		})
	}
}

// An artifact may run browser-only code at load time — a mount call, a form
// listener — after it registers its handlers. The worker refuses the browser
// code but still runs the handler, because the handler is what it was asked
// for, and it refuses only when no handler registered.
func TestBrowserOnlyCodeAfterDefineDoesNotBlockHandlers(t *testing.T) {
	runner := testRunner(t, Limits{})
	source := syntheticSourceWithHandler(t, probeManifest, `
ExhibitPortable.define({
  actions: {
    probe: function (state) { return { state: state, result: { ok: true } }; }
  }
});
document.body.appendChild(document.createElement('div'));
`)
	outcome := runProbe(t, runner, source, nil)
	if outcome.Failure != nil {
		t.Fatalf("unexpected refusal: %v", outcome.Failure)
	}
	assertJSONEqual(t, "result", outcome.Result, json.RawMessage(`{"ok":true}`))
}

func TestVersionExposureAndUnknownAction(t *testing.T) {
	runner := testRunner(t, Limits{})
	source := readSample(t)

	outcome, err := runner.Run(context.Background(), Request{
		Source: source, Action: "log_run", ActionVersion: 2,
		Args: json.RawMessage(`{"distance":5}`), State: json.RawMessage(`{"runs":[]}`),
		OperationID: "op-v", Today: "2026-08-02",
	})
	if err != nil || outcome.Failure == nil || outcome.Failure.Code != CodeActionVersionMismatch {
		t.Fatalf("version mismatch outcome = %+v err=%v", outcome, err)
	}

	outcome, err = runner.Run(context.Background(), Request{
		Source: source, Action: "import_state", ActionVersion: 1, ExposedOnly: true,
		Args: json.RawMessage(`{"runs":[]}`), State: json.RawMessage(`{"runs":[]}`),
		OperationID: "op-import", Today: "2026-08-02",
	})
	if err != nil || outcome.Failure == nil || outcome.Failure.Code != CodeNotExposed {
		t.Fatalf("not-exposed outcome = %+v err=%v", outcome, err)
	}

	outcome, err = runner.Run(context.Background(), Request{
		Source: source, Action: "delete_everything", ActionVersion: 1,
		Args: json.RawMessage(`{}`), State: json.RawMessage(`{"runs":[]}`),
		OperationID: "op-unknown", Today: "2026-08-02",
	})
	if err != nil || outcome.Failure == nil || outcome.Failure.Code != CodeUnknownAction {
		t.Fatalf("unknown action outcome = %+v err=%v", outcome, err)
	}
}

func TestHandlerFailuresAreClassified(t *testing.T) {
	runner := testRunner(t, Limits{})

	throwing := syntheticSourceWithHandler(t, probeManifest, `
ExhibitPortable.define({actions: {probe: function () { throw new Error('a bug'); }}});
`)
	outcome := runProbe(t, runner, throwing, nil)
	if outcome.Failure == nil || outcome.Failure.Code != CodeHandlerThrew {
		t.Fatalf("throwing outcome = %+v, want %q", outcome, CodeHandlerThrew)
	}

	malformed := syntheticSourceWithHandler(t, probeManifest, `
ExhibitPortable.define({actions: {probe: function (state) { return { state: state }; }}});
`)
	outcome = runProbe(t, runner, malformed, nil)
	if outcome.Failure == nil || outcome.Failure.Code != CodeInvalidResult {
		t.Fatalf("malformed outcome = %+v, want %q", outcome, CodeInvalidResult)
	}

	refusing := syntheticSourceWithHandler(t, probeManifest, `
ExhibitPortable.define({actions: {probe: function () { throw ExhibitPortable.error('Nope.', {field: 'n'}); }}});
`)
	outcome = runProbe(t, runner, refusing, nil)
	if outcome.Failure == nil || outcome.Failure.Code != CodeInvalidArgs || outcome.Failure.Field != "n" || outcome.Failure.Message != "Nope." {
		t.Fatalf("refusing outcome = %+v", outcome)
	}
}

func TestRequestFieldsAreBounded(t *testing.T) {
	runner := testRunner(t, Limits{MaxStateBytes: 64, MaxArgsBytes: 32})
	source := readSample(t)
	cases := map[string]Request{
		"no operation id": {Action: "log_run", ActionVersion: 1, Today: "2026-08-02"},
		"bad today":       {OperationID: "op", Action: "log_run", ActionVersion: 1, Today: "2026-02-30"},
		"bad date":        {OperationID: "op", Action: "log_run", ActionVersion: 1, Today: "2026-08-02", Date: "yesterday"},
		"state too large": {OperationID: "op", Action: "log_run", ActionVersion: 1, Today: "2026-08-02",
			State: json.RawMessage(`{"runs":[` + strings.Repeat(`{"id":"s1"},`, 20) + `]}`)},
		"args too large": {OperationID: "op", Action: "log_run", ActionVersion: 1, Today: "2026-08-02",
			Args: json.RawMessage(`{"note":"` + strings.Repeat("x", 64) + `"}`)},
		"state not object": {OperationID: "op", Action: "log_run", ActionVersion: 1, Today: "2026-08-02",
			State: json.RawMessage(`[]`)},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			req.Source = source
			outcome, err := runner.Run(context.Background(), req)
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if outcome.Failure == nil {
				t.Fatalf("outcome = %+v, want a refusal", outcome)
			}
			if outcome.Failure.Code != CodeInvalidArgs && outcome.Failure.Code != CodeResourceLimit {
				t.Fatalf("code = %q, want a refusal code", outcome.Failure.Code)
			}
		})
	}
}

func TestEffectiveDateResolution(t *testing.T) {
	runner := testRunner(t, Limits{})
	source := readSample(t)

	// An admitted date is the command's effective date when the arguments do
	// not carry one; an explicit argument date wins, exactly as in a form post.
	outcome, err := runner.Run(context.Background(), Request{
		Source: source, Action: "log_run", ActionVersion: 1,
		Args: json.RawMessage(`{"distance":5}`), State: json.RawMessage(`{"runs":[]}`),
		OperationID: "op-admitted", Today: "2026-08-02", Date: "2026-07-15",
	})
	if err != nil || outcome.Failure != nil {
		t.Fatalf("outcome = %+v err=%v", outcome, err)
	}
	assertJSONEqual(t, "state", outcome.State, json.RawMessage(`{"runs":[{"id":"op-admitted","date":"2026-07-15","km":5,"note":""}]}`))

	outcome, err = runner.Run(context.Background(), Request{
		Source: source, Action: "log_run", ActionVersion: 1,
		Args: json.RawMessage(`{"distance":5,"date":"2026-07-20"}`), State: json.RawMessage(`{"runs":[]}`),
		OperationID: "op-explicit", Today: "2026-08-02", Date: "2026-07-15",
	})
	if err != nil || outcome.Failure != nil {
		t.Fatalf("outcome = %+v err=%v", outcome, err)
	}
	assertJSONEqual(t, "state", outcome.State, json.RawMessage(`{"runs":[{"id":"op-explicit","date":"2026-07-20","km":5,"note":""}]}`))
}

func TestStackOverflowIsBounded(t *testing.T) {
	runner := testRunner(t, Limits{Timeout: 5 * time.Second})
	source := syntheticSource(t, probeManifest, `
ExhibitPortable.define({
  actions: {
    probe: function recurse(n) {
      var pad = [n, n + 1, n + 2, n + 3];
      return recurse(n + pad.length) + 1;
    }
  }
});
`)
	started := time.Now()
	outcome := runProbe(t, runner, source, nil)
	elapsed := time.Since(started)
	if outcome.Failure == nil {
		t.Fatal("unbounded recursion must not succeed")
	}
	if outcome.Failure.Code != CodeResourceLimit && outcome.Failure.Code != CodeHandlerThrew {
		t.Fatalf("code = %q, want a resource or handler refusal", outcome.Failure.Code)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("recursion ran for %v; it was not bounded", elapsed)
	}
}

func TestManifestJSONIsTheShippedDocument(t *testing.T) {
	raw, err := ManifestJSON(readSample(t))
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	var manifest struct {
		Format int `json:"format"`
		State  struct {
			Key string `json:"key"`
		} `json:"state"`
		Actions map[string]json.RawMessage `json:"actions"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if manifest.Format != 1 || manifest.State.Key != "exhibit.run-tracker.v1" {
		t.Fatalf("manifest = %+v", manifest)
	}
	if _, ok := manifest.Actions["log_run"]; !ok {
		t.Fatal("manifest must carry the raw action declarations")
	}
	if _, err := ManifestJSON(`<html><body>plain</body></html>`); err == nil {
		t.Fatal("a non-portable artifact has no manifest")
	}
}

func TestActionsListsDeclarations(t *testing.T) {
	actions, err := Actions(readSample(t))
	if err != nil {
		t.Fatalf("actions: %v", err)
	}
	var ids []string
	exposed := map[string]bool{}
	for _, action := range actions {
		ids = append(ids, action.ID)
		exposed[action.ID] = action.Exposed
	}
	want := []string{"import_state", "log_run", "remove_run"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("actions = %v, want %v", ids, want)
	}
	if !exposed["log_run"] || !exposed["remove_run"] || exposed["import_state"] {
		t.Fatalf("exposure = %v", exposed)
	}
	if _, err := Actions(`<html><body>plain</body></html>`); err == nil {
		t.Fatal("a non-portable artifact must not report actions")
	}
}

/* ==========================================================================
 * Concurrency, extraction, lifecycle
 * ======================================================================== */

func TestConcurrentRunsUseIsolatedRealms(t *testing.T) {
	runner := testRunner(t, Limits{})
	source := readSample(t)
	const runs = 12

	var wg sync.WaitGroup
	errs := make(chan error, runs)
	for i := 0; i < runs; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("op-%d", i)
			outcome, err := runner.Run(context.Background(), Request{
				Source: source, Action: "log_run", ActionVersion: 1,
				Args:        json.RawMessage(`{"distance":5,"date":"2026-08-01"}`),
				State:       json.RawMessage(`{"runs":[]}`),
				OperationID: id, Today: "2026-08-02",
			})
			if err != nil {
				errs <- err
				return
			}
			if outcome.Failure != nil {
				errs <- fmt.Errorf("%s: %v", id, outcome.Failure)
				return
			}
			var state struct {
				Runs []struct{ ID string } `json:"runs"`
			}
			if err := json.Unmarshal(outcome.State, &state); err != nil {
				errs <- err
				return
			}
			if len(state.Runs) != 1 || state.Runs[0].ID != id {
				errs <- fmt.Errorf("%s: state leaked between realms: %s", id, outcome.State)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestExtractAppScriptsSelectsOnlyArtifactCode(t *testing.T) {
	bundle := portableactions.Bundle()
	source := `<html><head>
<script>` + string(bundle.HTMX) + `</script>
<script>` + string(bundle.Runtime) + `</script>
<script>window.ExhibitPortableBootstrap={"mode":"local","standalone":true};</script>
</head><body>
<script type="application/json" id="exhibit-portable-manifest">{"format":1,"state":{"key":"k.v1"}}</script>
<script type="application/json" id="data">{"not":"code"}</script>
<script type="text/template"><div>inert</div></script>
<script src="https://cdn.example/app.js"></script>
<script type="module">import './elsewhere.js';</script>
<template><script>never();</script></template>
<script>window.ExhibitPortable.define({actions: {}, regions: {}});</script>
<script type="text/javascript; charset=utf-8">window.secondApp = true;</script>
</body></html>`
	scripts, failure := extractAppScripts(source, Limits{}.withDefaults())
	if failure != nil {
		t.Fatalf("extract: %v", failure)
	}
	want := []string{
		`window.ExhibitPortable.define({actions: {}, regions: {}});`,
		`window.secondApp = true;`,
	}
	if !reflect.DeepEqual(scripts, want) {
		t.Fatalf("scripts = %q, want %q", scripts, want)
	}
}

func TestWarmCompilesOnceForARealRunner(t *testing.T) {
	runner := NewRunner(Config{})
	defer runner.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := runner.Warm(ctx); err != nil {
		t.Fatalf("warm: %v", err)
	}
	outcome, err := runner.Run(context.Background(), Request{
		Source: readSample(t), Action: "log_run", ActionVersion: 1,
		Args: json.RawMessage(`{"distance":5,"date":"2026-08-01"}`), State: json.RawMessage(`{"runs":[]}`),
		OperationID: "op-warm", Today: "2026-08-02",
	})
	if err != nil || outcome.Failure != nil {
		t.Fatalf("outcome = %+v err=%v", outcome, err)
	}
}

func TestClosedRunnerRefusesWork(t *testing.T) {
	runner := NewRunner(Config{})
	if err := runner.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := runner.Run(context.Background(), Request{
		Source: readSample(t), Action: "log_run", ActionVersion: 1,
		Args: json.RawMessage(`{"distance":5}`), State: json.RawMessage(`{"runs":[]}`),
		OperationID: "op", Today: "2026-08-02",
	}); err == nil {
		t.Fatal("a closed runner must refuse a run")
	}
}

/* ==========================================================================
 * Helpers
 * ======================================================================== */

const probeManifest = `{"probe": {
  "title": "Probe",
  "description": "Report the headless environment.",
  "version": 1,
  "exposed": true,
  "retry": "replay",
  "input": {"type": "object", "properties": {}, "additionalProperties": false},
  "result": {"type": "object"}
}}`

const loopForeverScript = `
ExhibitPortable.define({
  actions: {
    probe: function () { var n = 0; while (true) { n = n + 1; } }
  }
});
`

func syntheticSource(t *testing.T, actionsJSON, script string) string {
	t.Helper()
	return syntheticSourceWithHandler(t, actionsJSON, script)
}

func syntheticSourceWithHandler(t *testing.T, actionsJSON, script string) string {
	t.Helper()
	manifest := `{"format":1,"name":"Probe","state":{"key":"actionworker.probe.v1"},` +
		`"actions":` + actionsJSON + `}`
	source := `<!doctype html><html><head><title>Probe</title></head><body>` +
		`<script type="application/json" id="exhibit-portable-manifest">` + manifest + `</script>`
	if script != "" {
		source += `<script>` + script + `</script>`
	}
	return source + `</body></html>`
}

func runProbe(t *testing.T, runner *Runner, source string, args json.RawMessage) Outcome {
	t.Helper()
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	outcome, err := runner.Run(context.Background(), Request{
		Source:        source,
		Action:        "probe",
		ActionVersion: 1,
		Args:          args,
		State:         json.RawMessage(`{}`),
		OperationID:   "op-probe",
		Today:         "2026-08-02",
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	return outcome
}

func assertJSONEqual(t *testing.T, label string, got, want json.RawMessage) {
	t.Helper()
	var gotValue, wantValue interface{}
	if err := json.Unmarshal(got, &gotValue); err != nil {
		t.Fatalf("%s: decode got: %v", label, err)
	}
	if err := json.Unmarshal(want, &wantValue); err != nil {
		t.Fatalf("%s: decode want: %v", label, err)
	}
	if !reflect.DeepEqual(gotValue, wantValue) {
		t.Fatalf("%s = %s, want %s", label, got, want)
	}
}

// assertResultSubset mirrors the browser fixture suite: a case pins the fields
// an agent relies on and leaves incidental ones to the state assertion.
func assertResultSubset(t *testing.T, got, want json.RawMessage) {
	t.Helper()
	var gotObject, wantObject map[string]interface{}
	if err := json.Unmarshal(got, &gotObject); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if err := json.Unmarshal(want, &wantObject); err != nil {
		t.Fatalf("decode expected result: %v", err)
	}
	for key, wantValue := range wantObject {
		gotValue, ok := gotObject[key]
		if !ok {
			t.Fatalf("result.%s is missing (result: %s)", key, got)
		}
		if !reflect.DeepEqual(gotValue, wantValue) {
			t.Fatalf("result.%s = %v, want %v", key, gotValue, wantValue)
		}
	}
}
