// Package actionworker executes a portable artifact's action handlers in an
// isolated JavaScript realm that has no browser, no DOM and no host
// capabilities.
//
// The runner is the hosted, headless half of docs/designs/portable-format.md
// §3.1 and the "resource-limited worker outside Core" of
// docs/designs/portable-artifact-actions.md §4. An artifact's handler is pure:
// it receives the state document, schema-validated arguments and an explicit
// context, and returns the next state and a structured result. This package
// supplies exactly that and nothing else — persistence, authorization,
// idempotency and revision checks belong to the caller.
//
// # Isolation
//
// Handlers run in QuickJS-NG, compiled to WASI and executed by wazero. Every
// invocation gets a fresh WASM module instance and a fresh JavaScript context:
//
//   - No host functions are registered; the only import is WASI preview 1,
//     which has no sockets and is configured with no filesystem, no
//     environment, no arguments and closed stdio.
//   - The realm is created bare (JS_NewRuntime/JS_NewContext), never through
//     qjs_init, so no std/os module loader exists: `import()` is refused and
//     there is no print/console helper from the C library.
//   - There is no DOM, no storage, no timers, no fetch and no require. The
//     harness supplies inert stand-ins for the few browser globals a script may
//     touch while registering handlers; none of them reaches a host resource.
//   - Memory is capped twice (QuickJS's own heap limit and the WASM linear
//     memory limit) and wall-clock time is capped with a context the WASM
//     runtime observes, so a runaway handler is stopped.
//
// A realm is discarded after one invocation, so no artifact can observe or
// influence another artifact's globals.
//
// # Validation parity
//
// Arguments are validated by the artifact runtime's own validateInput (loaded
// from internal/portableactions' embedded bytes) and the handler is looked up
// through definition(), exactly as the browser runtime and the sample test do.
// A headless invocation and a form submit therefore cannot disagree about what
// an argument means.
//
// # Example
//
//	runner := actionworker.NewRunner(actionworker.Config{})
//	defer runner.Close()
//	out, err := runner.Run(ctx, actionworker.Request{
//		Source:      artifactBody,
//		Action:      "log_run",
//		ActionVersion: 1,
//		Args:        json.RawMessage(`{"distance":5,"unit":"mi"}`),
//		State:       json.RawMessage(`{"runs":[]}`),
//		OperationID: "op-abc",
//		Today:       "2026-08-02",
//		ExposedOnly: true,
//	})
//	if err != nil { /* the runner could not decide; not the artifact's fault */ }
//	if out.Failure != nil { /* the artifact or the arguments refused */ }
//	// out.State and out.Result are the committed values to hand to the store.
package actionworker

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/momja/Exhibit/internal/portableactions"
)

// Failure codes. The first group is the format's own vocabulary (spec §5.1);
// the rest describe a headless invocation that never produced a result.
const (
	// CodeInvalidArgs means the arguments failed the action's input schema, or
	// the handler refused them with a user-facing PortableActionError.
	CodeInvalidArgs = "invalid_args"
	// CodeHandlerThrew means the handler raised an unexpected exception. The
	// artifact is buggy; nothing may be committed.
	CodeHandlerThrew = "handler_threw"
	// CodeUnknownAction means the artifact has no such action at this version.
	CodeUnknownAction = "unknown_action"
	// CodeActionVersionMismatch means the caller approved a different version
	// of the action than the artifact now declares. The command is held, never
	// replayed (spec §6.4).
	CodeActionVersionMismatch = "action_version_mismatch"
	// CodeNotExposed means the action is browser-only (`exposed: false`).
	CodeNotExposed = "not_exposed"
	// CodeInvalidResult means the handler returned something other than the
	// format's {state, result} pair.
	CodeInvalidResult = "invalid_result"
	// CodeArtifactUnusable means the artifact's manifest or app script could
	// not be loaded, so no handler ran.
	CodeArtifactUnusable = "artifact_unusable"
	// CodeTimeout means the invocation exceeded its wall-clock limit.
	CodeTimeout = "timeout"
	// CodeResourceLimit means the invocation exceeded a memory or size limit.
	CodeResourceLimit = "resource_limit"
)

// Defaults for Config and Limits. They are generous for a real artifact — the
// run tracker's whole state is kilobytes — and small enough that a hostile one
// cannot make an invocation expensive.
const (
	DefaultTimeout          = 2 * time.Second
	DefaultCompileTimeout   = 60 * time.Second
	DefaultMaxConcurrent    = 4
	DefaultHeapBytes        = 32 << 20
	DefaultStackBytes       = 256 << 10
	DefaultWasmMemoryPages  = 1024 // 64 MiB
	DefaultMaxArtifactBytes = 4 << 20
	DefaultMaxScriptBytes   = 256 << 10
	DefaultMaxStateBytes    = 1 << 20
	DefaultMaxArgsBytes     = 64 << 10
	DefaultMaxResultBytes   = 1 << 20
)

// maxOperationIDBytes bounds the opaque command identity a caller supplies. It
// is persisted and compared, never parsed.
const maxOperationIDBytes = 200

// Config configures a Runner.
type Config struct {
	// Limits bounds a single invocation.
	Limits Limits
	// MaxConcurrent bounds how many realms may be alive at once. Zero uses
	// DefaultMaxConcurrent.
	MaxConcurrent int
	// CompileTimeout bounds the one-time WASM compilation. Zero uses
	// DefaultCompileTimeout.
	CompileTimeout time.Duration
}

// Limits bounds one invocation. A zero field takes its default; a runner that
// wants a tighter bound sets it explicitly. Limits are applied by the Go host
// except for HeapBytes, StackBytes and WasmMemoryPages, which the engine
// enforces inside the WASM module.
type Limits struct {
	// Timeout bounds the whole invocation: loading the artifact's scripts,
	// validating arguments, and running the handler.
	Timeout time.Duration
	// HeapBytes caps the QuickJS heap.
	HeapBytes uint32
	// StackBytes caps the JavaScript call stack.
	StackBytes uint32
	// WasmMemoryPages caps the module's linear memory (64 KiB pages).
	WasmMemoryPages uint32
	// MaxArtifactBytes caps the artifact body the caller hands over.
	MaxArtifactBytes int
	// MaxScriptBytes caps the total size of the artifact's app scripts.
	MaxScriptBytes int
	// MaxStateBytes caps the state document.
	MaxStateBytes int
	// MaxArgsBytes caps the JSON arguments.
	MaxArgsBytes int
	// MaxStateBytes also caps the state the handler returns; MaxResultBytes
	// caps the structured result. Together with a small envelope they bound the
	// JSON the realm hands back.
	MaxResultBytes int
}

// Request is one headless invocation. The caller resolves authorization, the
// effective date and the command identity before calling; this package only
// runs code and reports what it produced.
type Request struct {
	// Source is the artifact body. A portable artifact is one file; the runner
	// reads its manifest and app scripts and executes no artifact code until it
	// has a realm to throw away.
	Source string
	// Action is the declared action id.
	Action string
	// ActionVersion is the version the caller approved. Zero skips the check
	// (used only by tooling that runs an artifact's head); production callers
	// pass the version they authorized.
	ActionVersion int
	// Args is the JSON argument object.
	Args json.RawMessage
	// State is the state document the handler is applied to.
	State json.RawMessage
	// OperationID is the command's stable identity, reused by a retry so a
	// handler that derives ids from it replays identically.
	OperationID string
	// Today is the viewer's local date at admission (YYYY-MM-DD). Required.
	Today string
	// Date is the effective date for this command (YYYY-MM-DD), resolved by
	// the caller. Empty falls back to an explicit argument date, then Today.
	Date string
	// ExposedOnly refuses actions declared `exposed: false`, which is what an
	// agent surface asks for.
	ExposedOnly bool
}

// Outcome is what one invocation produced. Exactly one of Failure and the
// State/Result pair is set.
type Outcome struct {
	// State is the complete state document after the action.
	State json.RawMessage
	// Result is the action's structured result.
	Result json.RawMessage
	// Failure reports a refusal or a runtime bound. Nothing may be committed.
	Failure *Failure
}

// Failure is a classified invocation failure. Its code is stable enough for an
// API to map onto a user-facing message; Message and Field are already
// user-facing (a handler's own refusal, or the runtime's generic text).
type Failure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Field   string `json:"field,omitempty"`
}

// TimeoutFailure is the decision a runner reports when an invocation exceeds its
// wall-clock bound. A caller that enforces the deadline itself — the process
// worker does, because the bound travels with the request — reports the same
// decision rather than inventing a second vocabulary for the same outcome.
func TimeoutFailure() *Failure {
	return &Failure{Code: CodeTimeout, Message: "The action took too long to run and was stopped."}
}

// artifactFailure classifies a structural problem with the artifact body.
func artifactFailure(message string) *Failure {
	return &Failure{Code: CodeArtifactUnusable, Message: message}
}

// resourceFailure classifies a request or artifact that exceeds a size bound.
func resourceFailure(message string) *Failure {
	return &Failure{Code: CodeResourceLimit, Message: message}
}

func (f *Failure) Error() string {
	if f.Field != "" {
		return f.Code + ": " + f.Message + " (" + f.Field + ")"
	}
	return f.Code + ": " + f.Message
}

// Actions returns an artifact's declared actions, ordered by id, without
// executing any artifact code. A discovery surface (list_actions) needs the
// declarations and their input schemas; a call surface needs Run.
func Actions(source string) ([]portableactions.Action, error) {
	prog, failure := loadProgram(source, Limits{}.withDefaults())
	if failure != nil {
		return nil, failure
	}
	ids := make([]string, 0, len(prog.manifest.Actions))
	for id := range prog.manifest.Actions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	actions := make([]portableactions.Action, 0, len(ids))
	for _, id := range ids {
		actions = append(actions, prog.manifest.Actions[id])
	}
	return actions, nil
}

// ManifestJSON returns the artifact's validated manifest exactly as the
// artifact shipped it. A discovery surface hands these declarations (titles,
// descriptions, input schemas) to an agent; nothing is executed.
func ManifestJSON(source string) (json.RawMessage, error) {
	prog, failure := loadProgram(source, Limits{}.withDefaults())
	if failure != nil {
		return nil, failure
	}
	return json.RawMessage(prog.manifestJSON), nil
}

// Runner executes portable actions. Its zero value is not usable; call
// NewRunner. A Runner is safe for concurrent use and does not require a
// background goroutine.
type Runner struct {
	config Config
	sem    chan struct{}
	// ops keeps Close from tearing down an engine a run is still using.
	ops sync.RWMutex

	mu     sync.Mutex
	engine *engine
	closed bool
	err    error
}

// NewRunner returns a Runner. The QuickJS engine is compiled on first use, so
// constructing a Runner is cheap and a server that never runs an action never
// pays for the engine.
func NewRunner(config Config) *Runner {
	config.Limits = config.Limits.withDefaults()
	if config.MaxConcurrent <= 0 {
		config.MaxConcurrent = DefaultMaxConcurrent
	}
	if config.CompileTimeout <= 0 {
		config.CompileTimeout = DefaultCompileTimeout
	}
	return &Runner{config: config, sem: make(chan struct{}, config.MaxConcurrent)}
}

func (l Limits) withDefaults() Limits {
	if l.Timeout <= 0 {
		l.Timeout = DefaultTimeout
	}
	if l.HeapBytes == 0 {
		l.HeapBytes = DefaultHeapBytes
	}
	if l.StackBytes == 0 {
		l.StackBytes = DefaultStackBytes
	}
	if l.WasmMemoryPages == 0 {
		l.WasmMemoryPages = DefaultWasmMemoryPages
	}
	if l.MaxArtifactBytes <= 0 {
		l.MaxArtifactBytes = DefaultMaxArtifactBytes
	}
	if l.MaxScriptBytes <= 0 {
		l.MaxScriptBytes = DefaultMaxScriptBytes
	}
	if l.MaxStateBytes <= 0 {
		l.MaxStateBytes = DefaultMaxStateBytes
	}
	if l.MaxArgsBytes <= 0 {
		l.MaxArgsBytes = DefaultMaxArgsBytes
	}
	if l.MaxResultBytes <= 0 {
		l.MaxResultBytes = DefaultMaxResultBytes
	}
	// The reactor needs room for its own data segments (37 pages before any
	// artifact code runs) plus whatever heap limit the caller set.
	if l.WasmMemoryPages < 128 {
		l.WasmMemoryPages = 128
	}
	return l
}

// Warm compiles the engine now instead of on the first Run. A deployment can
// call it once after startup to fail fast (and to keep the first user-visible
// action from paying the one-time compilation).
func (r *Runner) Warm(ctx context.Context) error {
	_, err := r.engineFor(ctx)
	return err
}

// Close releases the compiled engine. In-flight runs finish; later runs fail.
func (r *Runner) Close() error {
	r.ops.Lock()
	defer r.ops.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	if r.engine != nil {
		err := r.engine.close()
		r.engine = nil
		return err
	}
	return nil
}

// Run executes one action. A nil error with Outcome.Failure set is a decision
// about the invocation; a non-nil error means the runner itself could not
// decide (cancelled context, closed runner, an engine bug), and the caller must
// not treat it as an artifact rejection.
func (r *Runner) Run(ctx context.Context, request Request) (Outcome, error) {
	if r.sem == nil {
		return Outcome{}, errors.New("actionworker: Runner must be created with NewRunner")
	}
	r.ops.RLock()
	defer r.ops.RUnlock()
	select {
	case r.sem <- struct{}{}:
		defer func() { <-r.sem }()
	case <-ctx.Done():
		return Outcome{}, ctx.Err()
	}

	limits := r.config.Limits
	if failure := request.normalize(limits); failure != nil {
		return Outcome{Failure: failure}, nil
	}
	prog, failure := loadProgram(request.Source, limits)
	if failure != nil {
		return Outcome{Failure: failure}, nil
	}

	action, ok := prog.manifest.Actions[request.Action]
	if !ok {
		return Outcome{Failure: &Failure{
			Code:    CodeUnknownAction,
			Message: fmt.Sprintf("The artifact does not declare an action named %q.", request.Action),
		}}, nil
	}
	if request.ActionVersion > 0 && request.ActionVersion != action.Version {
		return Outcome{Failure: &Failure{
			Code:    CodeActionVersionMismatch,
			Message: "The artifact action has changed since it was approved; the pending change was not applied.",
		}}, nil
	}
	if request.ExposedOnly && !action.Exposed {
		return Outcome{Failure: &Failure{
			Code:    CodeNotExposed,
			Message: "That action is not available to agents.",
		}}, nil
	}

	eng, err := r.engineFor(ctx)
	if err != nil {
		return Outcome{}, err
	}
	response, err := eng.run(ctx, prog, action.Handler, harnessRequest{
		Manifest:         prog.manifestJSON,
		Action:           request.Action,
		ActionVersion:    request.ActionVersion,
		RequireExposed:   request.ExposedOnly,
		Args:             request.Args,
		State:            request.State,
		OperationID:      request.OperationID,
		Today:            request.Today,
		Date:             request.Date,
		MaxResponseBytes: maxResponseBytes(limits),
	}, limits)
	if err != nil {
		var failure *Failure
		if errors.As(err, &failure) {
			return Outcome{Failure: failure}, nil
		}
		return Outcome{}, err
	}
	return response.outcome(limits)
}

func (r *Runner) engineFor(ctx context.Context) (*engine, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, errors.New("actionworker: runner is closed")
	}
	if r.engine != nil {
		return r.engine, nil
	}
	if r.err != nil {
		return nil, r.err
	}
	compileCtx, cancel := context.WithTimeout(ctx, r.config.CompileTimeout)
	defer cancel()
	eng, err := newEngine(compileCtx, r.config.Limits)
	if err != nil {
		if compileCtx.Err() != nil {
			// Do not cache a timeout: a later call may succeed.
			return nil, fmt.Errorf("actionworker: compile QuickJS: %w", err)
		}
		r.err = fmt.Errorf("actionworker: compile QuickJS: %w", err)
		return nil, r.err
	}
	r.engine = eng
	return eng, nil
}

// normalize checks the request fields that are the runner's to police: bounds,
// identifiers, and the two JSON documents it hands to JavaScript. Field-level
// argument validation stays in the artifact's own schema (spec §3.2).
func (req *Request) normalize(limits Limits) *Failure {
	if req.Action == "" || len(req.Action) > 64 {
		return &Failure{Code: CodeUnknownAction, Message: "The artifact does not declare that action."}
	}
	if req.OperationID == "" || len(req.OperationID) > maxOperationIDBytes || !printable(req.OperationID) {
		return &Failure{Code: CodeInvalidArgs, Message: "The command has no valid operation id.", Field: "operationId"}
	}
	if !isISODate(req.Today) {
		return &Failure{Code: CodeInvalidArgs, Message: "The command has no valid admission date.", Field: "today"}
	}
	if req.Date != "" && !isISODate(req.Date) {
		return &Failure{Code: CodeInvalidArgs, Message: "The command has no valid effective date.", Field: "date"}
	}
	state, failure := normalizeJSONObject(req.State, limits.MaxStateBytes, "state")
	if failure != nil {
		return failure
	}
	req.State = state
	args, failure := normalizeJSONObject(req.Args, limits.MaxArgsBytes, "arguments")
	if failure != nil {
		return failure
	}
	req.Args = args
	return nil
}

func normalizeJSONObject(raw json.RawMessage, limit int, field string) (json.RawMessage, *Failure) {
	if len(raw) == 0 {
		return json.RawMessage("{}"), nil
	}
	if len(raw) > limit {
		return nil, &Failure{Code: CodeResourceLimit, Message: "The " + field + " is too large to run.", Field: field}
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return nil, &Failure{Code: CodeInvalidArgs, Message: "The " + field + " must be a JSON object.", Field: field}
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil {
		return nil, &Failure{Code: CodeInvalidArgs, Message: "The " + field + " must be a JSON object.", Field: field}
	}
	return trimmed, nil
}

func isISODate(value string) bool {
	if len(value) != len("2006-01-02") {
		return false
	}
	_, err := time.Parse("2006-01-02", value)
	return err == nil
}

func printable(value string) bool {
	if !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

/* ==========================================================================
 * The request/response wire
 * ======================================================================== */

// harnessRequest is what harness.js sees. Field names are the JS contract.
type harnessRequest struct {
	Manifest         string          `json:"manifest"`
	Action           string          `json:"action"`
	ActionVersion    int             `json:"actionVersion"`
	RequireExposed   bool            `json:"requireExposed"`
	Args             json.RawMessage `json:"args"`
	State            json.RawMessage `json:"state"`
	OperationID      string          `json:"operationId"`
	Today            string          `json:"today"`
	Date             string          `json:"date"`
	MaxResponseBytes int             `json:"maxResponseBytes"`
}

// harnessResponse is what harness.js returns: either a state/result pair or a
// classified failure.
type harnessResponse struct {
	OK      bool            `json:"ok"`
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Field   string          `json:"field"`
	State   json.RawMessage `json:"state"`
	Result  json.RawMessage `json:"result"`
}

// maxResponseBytes bounds the JSON a realm may hand back: the largest state and
// result the limits allow, plus room for the response envelope.
func maxResponseBytes(limits Limits) int {
	return limits.MaxStateBytes + limits.MaxResultBytes + 64<<10
}

//go:embed harness.js
var harnessJS []byte

const harnessFilename = "exhibit-actionworker-harness.js"

// run loads the artifact into a fresh realm and invokes the action there.
func (e *engine) run(parent context.Context, prog *program, handler string, request harnessRequest, limits Limits) (harnessResponse, error) {
	runCtx, cancel := context.WithTimeout(parent, limits.Timeout)
	defer cancel()

	response, err := e.runInRealm(runCtx, prog, handler, request, limits)
	if err == nil {
		return response, nil
	}
	// The caller's own cancellation is not an artifact verdict.
	if parent.Err() != nil {
		return harnessResponse{}, parent.Err()
	}
	if runCtx.Err() != nil {
		return harnessResponse{}, TimeoutFailure()
	}
	var failure *Failure
	if errors.As(err, &failure) {
		return harnessResponse{}, failure
	}
	// An exception QuickJS could not stringify is its uncatchable out-of-memory
	// error; no other failure in this worker produces an empty message.
	var jsErr *jsError
	if errors.As(err, &jsErr) && jsErr.message == "" {
		return harnessResponse{}, &Failure{
			Code:    CodeResourceLimit,
			Message: "The action used more memory than it is allowed to.",
		}
	}
	var scriptErr errScriptLoad
	if errors.As(err, &scriptErr) {
		// Loading is the artifact's own code failing, not an argument or a
		// request bound, so the caller's fix is to edit the artifact.
		message := "The artifact's script could not be loaded."
		var jsErr *jsError
		if errors.As(err, &jsErr) && jsErr.message != "" {
			message = "The artifact's script could not be loaded: " + jsErr.message
		}
		return harnessResponse{}, &Failure{Code: CodeArtifactUnusable, Message: message}
	}
	if isResourceError(err) {
		return harnessResponse{}, &Failure{
			Code:    CodeResourceLimit,
			Message: "The action used more than its share of memory or stack.",
		}
	}
	return harnessResponse{}, fmt.Errorf("actionworker: %w", err)
}

func (e *engine) runInRealm(ctx context.Context, prog *program, handler string, request harnessRequest, limits Limits) (harnessResponse, error) {
	realm, err := e.newRealm(ctx, limits)
	if err != nil {
		return harnessResponse{}, err
	}
	defer realm.close()

	if _, err := realm.eval(string(harnessJS), harnessFilename); err != nil {
		return harnessResponse{}, fmt.Errorf("load worker harness: %w", err)
	}
	runtimeJS := string(portableactions.Bundle().Runtime)
	if _, err := realm.eval(runtimeJS, "exhibit-portable-runtime.js"); err != nil {
		return harnessResponse{}, fmt.Errorf("load portable runtime: %w", err)
	}
	// Evaluate every app script, remembering the first failure. An artifact may
	// run browser-only code at load time (a mount call, a form listener); if the
	// requested handler still registered, that code is not this invocation's
	// business, and failing here would refuse an action the browser runs. If no
	// handler registered, the load failure is the artifact's answer.
	var loadErr error
	for i, script := range prog.scripts {
		if _, err := realm.eval(script, fmt.Sprintf("artifact-script-%d.js", i+1)); err != nil && loadErr == nil {
			loadErr = errScriptLoad{err: err}
		}
	}
	if loadErr != nil {
		defined, probeErr := realm.hasHandler(handler)
		if probeErr != nil {
			return harnessResponse{}, probeErr
		}
		if !defined {
			return harnessResponse{}, loadErr
		}
	}

	encoded, err := json.Marshal(request)
	if err != nil {
		return harnessResponse{}, fmt.Errorf("encode request: %w", err)
	}
	// The request travels as a JSON string literal so no artifact- or
	// caller-supplied text is ever interpolated as JavaScript source.
	literal, err := json.Marshal(string(encoded))
	if err != nil {
		return harnessResponse{}, fmt.Errorf("encode request literal: %w", err)
	}
	raw, err := realm.evalString("__exhibitAction("+string(literal)+")", "exhibit-actionworker-request.js")
	if err != nil {
		return harnessResponse{}, err
	}
	if len(raw) > maxResponseBytes(limits) {
		return harnessResponse{}, &Failure{
			Code:    CodeResourceLimit,
			Message: "The action result is too large to return.",
		}
	}
	var response harnessResponse
	if err := json.Unmarshal([]byte(raw), &response); err != nil {
		return harnessResponse{}, fmt.Errorf("decode worker response: %w", err)
	}
	return response, nil
}

// outcome turns a validated harness response into the public result.
func (response harnessResponse) outcome(limits Limits) (Outcome, error) {
	if !response.OK {
		if response.Code == "" {
			return Outcome{}, errors.New("actionworker: harness returned a failure with no code")
		}
		return Outcome{Failure: &Failure{
			Code:    response.Code,
			Message: response.Message,
			Field:   response.Field,
		}}, nil
	}
	if len(response.State) == 0 || len(response.Result) == 0 || !json.Valid(response.State) || !json.Valid(response.Result) {
		return Outcome{}, errors.New("actionworker: harness returned an incomplete success")
	}
	state := bytes.TrimSpace(response.State)
	if len(state) == 0 || state[0] != '{' {
		return Outcome{}, errors.New("actionworker: harness returned a non-object state")
	}
	if len(state) > limits.MaxStateBytes {
		return Outcome{Failure: &Failure{
			Code:    CodeResourceLimit,
			Message: "The action produced a state document that is too large.",
		}}, nil
	}
	result := bytes.TrimSpace(response.Result)
	if len(result) > limits.MaxResultBytes {
		return Outcome{Failure: &Failure{
			Code:    CodeResourceLimit,
			Message: "The action result is too large to return.",
		}}, nil
	}
	return Outcome{State: state, Result: result}, nil
}
