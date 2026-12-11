# The portable action runner

`internal/actionworker` executes a portable artifact's action handlers on the
server, with no browser, no DOM and no network. It is the headless half of
[portable-format.md](designs/portable-format.md) §3.1 and the "resource-limited
worker outside Core" of [portable-artifact-actions.md](designs/portable-artifact-actions.md)
§4. The browser, the standalone download and this worker all call the *same*
handler through the *same* runtime entry points, so "the agent logged my run"
and "I clicked Log run" cannot disagree about what a run is.

It is also the production answer to "select a runner with no DOM or browser
dependency": there is no Chromium, no CDP endpoint, no Node process and no
`CHROMIUM_CDP_URL` in this path.

The server does not call this library in its own process. Actions run in worker
processes of their own, through `internal/actionproc` (§9): Core authorizes,
resolves the command and commits; the worker only runs the handler. The API
below is what that worker process runs, and what the CLI runs.

## 1. What it does, and what it does not

```go
runner := actionworker.NewRunner(actionworker.Config{})
defer runner.Close()

manifest, err := actionworker.ManifestJSON(artifactBody) // discovery, executes nothing
actions, err := actionworker.Actions(artifactBody)       // typed declarations
outcome, err := runner.Run(ctx, actionworker.Request{
    Source:        artifactBody,
    Action:        "log_run",
    ActionVersion: 1,                       // the version the caller approved
    Args:          json.RawMessage(`{"distance":5,"unit":"mi"}`),
    State:         json.RawMessage(`{"runs":[]}`),
    OperationID:   "op-7c1f…",              // stable across retries
    Today:         "2026-08-02",            // viewer's local date at admission
    Date:          "2026-08-01",            // effective date; optional
    ExposedOnly:   true,                    // agent surfaces refuse exposed:false
})
```

* `err != nil` means the **runner** could not decide (cancelled context, a
  closed runner, an engine bug). It is not an artifact verdict.
* `outcome.Failure != nil` is a decision: nothing may be committed. The code is
  one of the values in §5.
* Otherwise `outcome.State` is the complete next state document and
  `outcome.Result` is the handler's structured result.

The runner does **not** authorize, persist, deduplicate, resolve revisions or
notify anyone. Those belong to the caller: `internal/store`'s commit contract
owns the transaction and the operation receipt. A successful `Run` is an
input to that transaction, never a commit.

`Runner.Warm(ctx)` compiles the engine eagerly. Compilation takes one to two
seconds (one time per process, about 40–50 ms per invocation afterwards); a
deployment that wants to pay it at startup instead of on a user's first action
calls `Warm`.

## 2. Engine

| Piece | Version | Why |
| --- | --- | --- |
| QuickJS-NG | `v0.15.1`, WASI reactor build | real ES engine, small, deterministic |
| wazero | `v1.12.0` | pure-Go WASM runtime: no cgo, static binary |
| `internal/portableactions` runtime | the embedded `assets/runtime.js` bytes | one validator and one handler contract for browser and worker |

The WASM binary is embedded in the Go module
(`github.com/aperturerobotics/go-quickjs-wasi-reactor`), so the production image
is still a static Go binary with no new shared libraries, no Node and no
Chromium. The module versions are pinned in `go.mod`.

**Upgrading the engine** is a deliberate change: bump the dependency, run
`go test ./internal/actionworker/` (including the fixture parity suite), and
check that §4's bounds tests still hold. The fixture list is the compatibility
contract, not the engine version.

## 3. Isolation

Every invocation gets a **new WASM module instance and a new JavaScript
context**; nothing survives a run except the state the caller passed in.

* **No host functions.** The module imports WASI preview 1 only. There is no
  capability bridge to call, because no host module with functions is
  registered.
* **No filesystem, environment, arguments or stdio.** Each realm's WASI
  configuration has no preopened directory, no env, no argv, and closed
  stdin/stdout/stderr. WASI preview 1 has no sockets, so there is no network
  primitive at all.
* **No standard library or module loader.** The realm is created with
  `JS_NewRuntime`/`JS_NewContext` directly, never `qjs_init`/`qjs_init_argv`, so
  there is no `std`, `os`, `print`, `console` helper or module loader. Dynamic
  `import('qjs:std')` rejects with `could not load module`; the worker never
  pumps microtasks, so a promise cannot be turned into a capability either.
* **No browser.** No `window`/`document` implementation exists. The harness
  installs inert stand-ins (`document.getElementById` returns `null`,
  `addEventListener` does nothing, `console.log` is a no-op) so a script that
  touches a browser global while registering its handlers can still define
  them. The portable runtime's `boot()` therefore never paints, which is
  correct: the worker reads the manifest itself and only calls handlers.
* **No ambient time or randomness from the format.** `ctx.today`, `ctx.date`
  and `ctx.operationId` are supplied by the caller; the handler receives them
  explicitly. (`Date`/`Math.random` still exist as language built-ins; handlers
  are required by the format to use `ctx`, and the fixture suite pins the
  behaviours an agent relies on.)
* **Handlers only.** Region renderers are never invoked headlessly. They are
  display code and stay in the browser.
* **Browser-only load-time code is tolerated.** App scripts are evaluated in
  order; if one throws after the requested handler registered, the invocation
  still runs that handler, because the failure was code the browser would run
  and the worker has no business in. If no requested handler registered, the
  load failure is the artifact's answer (`artifact_unusable`).

`TestRealmHasNoHostCapabilities`, `TestModulesAreRefused` and
`TestConcurrentRunsUseIsolatedRealms` pin these claims.

## 4. Limits

Defaults are generous for a real artifact (the tracker's whole state is a few
kilobytes) and small enough that a hostile one cannot make an invocation
expensive.

| Limit | Default | Enforced by |
| --- | --- | --- |
| wall clock | 2 s | `context` observed by wazero; a runaway realm is closed mid-call |
| QuickJS heap | 32 MiB | `JS_SetMemoryLimit`; allocation throws `out of memory` |
| WASM linear memory | 64 MiB (1024 pages) | wazero `WithMemoryLimitPages`; growth fails hard |
| JavaScript stack | 256 KiB | `JS_SetMaxStackSize`; deep recursion is stopped (see below) |
| artifact body | 4 MiB | Go, before any parsing |
| app scripts | 256 KiB total, 32 scripts | Go, during extraction |
| state document | 1 MiB | Go, before the realm exists |
| arguments | 64 KiB | Go, before the realm exists |
| returned result | 1 MiB | harness (inside the realm) and Go |

Deep JavaScript recursion in this reactor build exhausts the WASM shadow stack
rather than raising QuickJS's catchable stack-overflow error; the runner maps
that trap to `resource_limit` instead of failing the request as an internal
error. A realm that dies (timeout, trap, out-of-memory) is discarded, and the
next invocation gets a fresh one — the engine is never poisoned by an artifact.

`TestTimeoutStopsRunawayHandler`, `TestMemoryLimitStopsRunawayAllocation`,
`TestStackOverflowIsBounded` and `TestResultSizeIsBounded` verify the bounds and
that the runner stays usable afterwards.

## 5. Failure codes

| Code | Meaning | Commit? |
| --- | --- | --- |
| `invalid_args` | schema refusal, or the handler's own `PortableActionError` (with `Field`) | no |
| `handler_threw` | unexpected exception in the handler | no |
| `invalid_result` | handler returned something other than `{state, result}` | no |
| `unknown_action` | the artifact declares no such action | no |
| `action_version_mismatch` | caller approved a different version than the artifact now declares | hold, never replay |
| `not_exposed` | action is declared `exposed: false` | no |
| `artifact_unusable` | manifest or app script could not be loaded, or the handler is missing | no |
| `timeout` | wall-clock limit reached | no |
| `resource_limit` | heap, stack, size bound, or a realm trap | no |

These line up with the frame/host vocabulary in portable-format.md §5.1
(`invalid_args`, `handler_threw`, `unknown_action`, `action_version_mismatch`),
so an API can surface a headless refusal the same way it surfaces a frame one.

## 6. Local development

Run the suite (it compiles the engine once, about 1.3 s, then runs each case in
its own realm):

```bash
go test ./internal/actionworker/ -v
go test -race ./internal/actionworker/
```

The fixture parity test reads `internal/portableactions/testdata/run-tracker-actions.json`
and `dev/samples/run-tracker/artifact.html` — the same fixture list the browser
sample suite (`dev/samples/run-tracker/portable.test.mjs`) and
`TestSampleHandlersInNode` use. A change to a handler, the runtime, or the
fixtures runs through all three.

Invoke the pinned tracker from a shell, with no app running:

```bash
go run ./cmd/actionworker \
  -artifact dev/samples/run-tracker/artifact.html \
  -action log_run \
  -args '{"distance":5,"unit":"mi"}' \
  -state-file dev/samples/run-tracker/state.json \
  -today 2026-08-02 -date 2026-08-01
```

`-state-file` accepts a bare state document or Exhibit's exported shape
(`{"<state key>": <document JSON>}`). `-list` prints the declared actions
without executing anything, `-exposed-only=false` allows browser-only actions,
and `-version N` simulates an approval bound to an older action version.

## 7. Deployment

No extra runtime dependency is required: `internal/actionworker` is pure Go plus
an embedded WASM binary, so the existing static `CGO_ENABLED=0` build carries
it. The `Dockerfile` also builds `cmd/actionworker` as
`/exhibit-actionworker` in the runtime image, which lets an operator reproduce
an invocation inside a deployed container (or a staging image) with the exact
binary revision:

```bash
docker exec <container> /exhibit-actionworker \
  -artifact /tmp/artifact.html -action log_run -args '{"distance":5}' -today 2026-08-02
```

Inside a worker, concurrency is bounded by `actionworker.Config.MaxConcurrent`
(default 4) and, in production, by the size of the process pool that owns the
worker (§9), so action execution cannot starve the HTTP server. Compilation is
lazy; call `Warm` once during startup if the first user-visible action should not
pay it.

## 8. Deliberate limitations

* **No `Intl`.** QuickJS does not implement it. A load-time formatter
  constructor succeeds but throws on use, which keeps the tracker's app script
  loadable and refuses a handler that tries to format. Formatting belongs to a
  renderer, which is browser-only.
* **Synchronous handlers only.** No timers, no microtask pumping, no
  `await` — the format's handler signature is synchronous.
* **Classic inline scripts only.** The extractor evaluates inline classic
  scripts and skips the embedded runtime, htmx, the bootstrap, the manifest,
  JSON data blocks, modules, external `src` scripts, and scripts inside
  `<template>`. A standalone export downloaded and re-imported works because
  the runtime is skipped by byte identity.
* **The result is not re-validated against the action's `result` schema.** The
  browser does not either; parity is the property worth keeping in this
  release.

## 9. Where the worker runs

`internal/actionworker` is the executor; `internal/actionproc` is the transport
that keeps it out of Core, which is where
[portable-artifact-actions.md](designs/portable-artifact-actions.md) §4 puts it.
Core authorizes the caller, resolves the artifact, the action version, the
effective date and the operation id, and owns the revision-checked commit. A
worker only runs the handler and hands back the state and result it produced, so
"the action ran" and "the change is saved" stay two decisions, and the second one
is Core's.

**Shape.** One `actionproc.Runner` owns a small pool of worker processes (two by
default). A call takes a free worker, writes one length-bounded JSON request
frame to its stdin and reads one length-bounded JSON response frame from its
stdout. A worker runs one invocation at a time, so the pool size is the
concurrency bound; a call beyond it queues instead of failing. Every frame is
preceded by a 4-byte big-endian length, so each side refuses an over-large
document before allocating it and the stream cannot desynchronize into running
the wrong artifact's code.

**The worker is the server binary.** By default the worker is the running
program started with the `action-worker` subcommand, which `cmd/server`
dispatches before any of its own setup. `make build`, `make run`,
`go run ./cmd/server` and the container image therefore need no second binary, no
path configuration and no extra build step — and a worker can never be a
different revision from the server it serves. `EXHIBIT_ACTIONWORKER` (or
`actionproc.Config.Executable`) points the pool at `cmd/actionworker` instead,
which accepts the same argument; that is the only configuration this path has.

**Supervision**, each of which a test in `internal/actionproc` pins:

* **No inherited environment.** A worker starts with an empty environment: no
  `HOME`, no `PATH` (it is started by absolute path), no credentials and no
  configuration. The only thing it can do with the request it is handed is run
  the handler inside its WASM sandbox.
* **The pipes are the protocol.** stdin and stdout carry frames and nothing else;
  stderr is not inherited or logged, and the last few KiB are quoted only in the
  error a failed start or a broken exchange returns.
* **Deadlines.** A request carries the wall-clock limit it asks for, which the
  worker holds to its own ceiling (`actionproc.DefaultMaxTimeout`, 30 s) and
  reports as the format's `timeout` decision. The parent also kills a worker
  that has not answered shortly after the deadline it asked for, so a wedged
  worker costs one failed call rather than a hung request.
* **No implicit retry.** A call that fails is reported. Running an artifact's
  handler twice for one command is the one thing an action must never do
  implicitly; a retry is a decision the caller makes with a stable operation id.
* **A worker ends with the server.** The parent holds the write end of the
  worker's stdin, so a server that dies is EOF to the worker; a worker killed by
  its deadline is replaced by the next call.

**What it costs.** The pool exists to avoid paying the QuickJS compilation once
per request:

| Step | Cost |
| --- | --- |
| first action after boot, or after a worker dies | ~1–2 s: process start plus the one-time WASM compilation |
| every action after that, on a warm worker | ~50 ms: frame round trip, fresh realm, handler |
| an idle worker | a Go runtime and a compiled module, roughly 20 MB RSS |

A fresh process per action would cost the first row every time. `Warm` compiles
the whole pool at startup for a deployment that would rather pay it then than on
a person's first click; the API does not call it, so a server that never runs an
action never starts a worker at all.

**No browser, unchanged.** Nothing on this path imports Chromium, CDP or Node
(a test reads the transitive import graph to keep it that way), and the sandbox
inside the worker is unchanged: the WASM module, the bare JavaScript
realm and the realm-per-invocation rule in §3 all still apply. The process
boundary is an addition to that isolation, not a replacement for it — a handler
that escapes its realm would still have to escape a process with no environment,
no filesystem and no network before it reached anything of the server's.

The transport's own suite is `go test ./internal/actionproc/`. It runs real
worker processes — the test binary serves the same protocol, which is the same
contract `cmd/server` implements — so it pays the engine compilation a few times.
Under `-race` that compilation is several times slower, which is the only reason
the suite is slow.
