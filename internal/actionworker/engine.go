package actionworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	quickjswasi "github.com/aperturerobotics/go-quickjs-wasi-reactor"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

// engine owns the one compiled QuickJS WASM module a Runner reuses. Compiling
// the reactor takes about a second; instantiating a fresh realm from it takes
// a few milliseconds, which is why a Runner compiles lazily and then gives
// every invocation its own module instance.
//
// The module is the sandbox. It imports nothing but WASI, and every realm gets
// a WASI configuration with no filesystem, no environment, no arguments, and
// closed stdin/stdout/stderr. The JavaScript realm inside it is created bare:
// JS_NewRuntime and JS_NewContext directly, never qjs_init_argv, so there are
// no std/os modules, no print/console helpers and no module loader at all.
// There are no host functions to call because no host module is registered
// besides WASI, and WASI preview 1 has no sockets.
type engine struct {
	runtime  wazero.Runtime
	compiled wazero.CompiledModule
}

var realmCounter atomic.Uint64

// newEngine compiles the pinned reactor build. The returned engine is safe for
// concurrent realms: wazero compiles once and instantiates per invocation.
func newEngine(ctx context.Context, limits Limits) (*engine, error) {
	runtimeConfig := wazero.NewRuntimeConfig().
		// A hard ceiling on the WASM linear memory, so a runaway allocation
		// either trips QuickJS's own heap limit or fails to grow at all.
		WithMemoryLimitPages(limits.WasmMemoryPages).
		// Let a cancelled context interrupt guest execution. Without this a
		// handler with a loop and no host calls would never return.
		WithCloseOnContextDone(true).
		WithDebugInfoEnabled(false)
	runtime := wazero.NewRuntimeWithConfig(ctx, runtimeConfig)

	if _, err := wasi_snapshot_preview1.Instantiate(ctx, runtime); err != nil {
		_ = runtime.Close(context.Background())
		return nil, fmt.Errorf("instantiate WASI: %w", err)
	}
	compiled, err := runtime.CompileModule(ctx, quickjswasi.QuickJSWASM)
	if err != nil {
		_ = runtime.Close(context.Background())
		return nil, fmt.Errorf("compile QuickJS %s: %w", quickjswasi.Version, err)
	}
	return &engine{runtime: runtime, compiled: compiled}, nil
}

func (e *engine) close() error {
	return e.runtime.Close(context.Background())
}

// realm is one QuickJS context inside one thrown-away WASM module instance.
// Nothing survives a realm: not a global, not a compiled handler, not a byte of
// heap. The runner's request state is the only thing carried between calls.
type realm struct {
	ctx    context.Context
	mod    api.Module
	mem    api.Memory
	ctxPtr uint64

	malloc    api.Function
	free      api.Function
	evalFn    api.Function
	toCString api.Function
}

// errScriptLoad marks a failure while evaluating the artifact's own scripts,
// which is the artifact's fault, as opposed to a failure while evaluating the
// request, which is the runner's.
type errScriptLoad struct{ err error }

func (e errScriptLoad) Error() string { return e.err.Error() }
func (e errScriptLoad) Unwrap() error { return e.err }

// jsError is a JavaScript exception raised where the harness does not catch it
// (a script that fails to load, a memory limit, an interrupted run). Message is
// empty for QuickJS's uncatchable out-of-memory error in some builds.
type jsError struct{ message string }

func (e *jsError) Error() string { return "JavaScript exception: " + e.message }

func (e *engine) newRealm(ctx context.Context, limits Limits) (*realm, error) {
	name := fmt.Sprintf("quickjs-%d", realmCounter.Add(1))
	moduleConfig := wazero.NewModuleConfig().
		WithName(name).
		// No stdio, no arguments, no environment, no preopened directory. A
		// realm that somehow reached a WASI call can only get EOF or EBADF.
		WithStdout(nil).
		WithStderr(nil).
		WithStdin(nil)
	mod, err := e.runtime.InstantiateModule(ctx, e.compiled, moduleConfig)
	if err != nil {
		return nil, fmt.Errorf("instantiate QuickJS realm: %w", err)
	}
	if initialize := mod.ExportedFunction("_initialize"); initialize != nil {
		if _, err := initialize.Call(ctx); err != nil {
			_ = mod.Close(context.Background())
			return nil, fmt.Errorf("initialize QuickJS realm: %w", err)
		}
	}

	r := &realm{
		ctx:       ctx,
		mod:       mod,
		mem:       mod.Memory(),
		malloc:    mod.ExportedFunction("malloc"),
		free:      mod.ExportedFunction("free"),
		evalFn:    mod.ExportedFunction("JS_Eval"),
		toCString: mod.ExportedFunction("JS_ToCStringLen2"),
	}
	// A realm that fails to come up leaves nothing behind: the module holds the
	// realm's only heap, so closing it is the whole cleanup.
	fail := func(err error) (*realm, error) {
		_ = mod.Close(context.Background())
		return nil, err
	}

	rtPtr, err := r.call1("JS_NewRuntime")
	if err != nil {
		return fail(err)
	}
	if rtPtr == 0 {
		return fail(errors.New("JS_NewRuntime returned a null runtime"))
	}
	if err := r.callVoid("JS_SetMemoryLimit", rtPtr, uint64(limits.HeapBytes)); err != nil {
		return fail(err)
	}
	if err := r.callVoid("JS_SetMaxStackSize", rtPtr, uint64(limits.StackBytes)); err != nil {
		return fail(err)
	}
	ctxPtr, err := r.call1("JS_NewContext", rtPtr)
	if err != nil {
		return fail(err)
	}
	if ctxPtr == 0 {
		return fail(errors.New("JS_NewContext returned a null context"))
	}
	r.ctxPtr = ctxPtr
	return r, nil
}

func (r *realm) close() {
	_ = r.mod.Close(context.Background())
}

func (r *realm) call1(name string, args ...uint64) (uint64, error) {
	fn := r.mod.ExportedFunction(name)
	if fn == nil {
		return 0, fmt.Errorf("QuickJS reactor does not export %s", name)
	}
	results, err := fn.Call(r.ctx, args...)
	if err != nil {
		return 0, err
	}
	if len(results) == 0 {
		return 0, nil
	}
	return results[0], nil
}

func (r *realm) callVoid(name string, args ...uint64) error {
	fn := r.mod.ExportedFunction(name)
	if fn == nil {
		return fmt.Errorf("QuickJS reactor does not export %s", name)
	}
	_, err := fn.Call(r.ctx, args...)
	return err
}

// eval runs one script in global (classic) mode and returns the resulting
// value. A thrown value comes back as a *jsError carrying its string form.
func (r *realm) eval(code, filename string) (uint64, error) {
	codePtr, err := r.allocString(code)
	if err != nil {
		return 0, err
	}
	defer r.release(codePtr)
	namePtr, err := r.allocString(filename)
	if err != nil {
		return 0, err
	}
	defer r.release(namePtr)

	results, err := r.evalFn.Call(r.ctx, r.ctxPtr, uint64(codePtr), uint64(len(code)), uint64(namePtr), quickjswasi.JSEvalTypeGlobal)
	if err != nil {
		return 0, err
	}
	value := results[0]
	if jsTag(value) == quickjswasi.JSTagException {
		return 0, r.takeException()
	}
	return value, nil
}

// evalString evaluates code whose result must be a string.
func (r *realm) evalString(code, filename string) (string, error) {
	value, err := r.eval(code, filename)
	if err != nil {
		return "", err
	}
	return r.stringOf(value)
}

func (r *realm) takeException() error {
	value, err := r.call1("JS_GetException", r.ctxPtr)
	if err != nil {
		return err
	}
	message, err := r.stringOf(value)
	if err != nil || message == "" {
		return &jsError{}
	}
	return &jsError{message: message}
}

func jsTag(value uint64) int32 { return int32(value >> 32) }

func (r *realm) stringOf(value uint64) (string, error) {
	lengthPtr, err := r.alloc(8)
	if err != nil {
		return "", err
	}
	defer r.release(lengthPtr)
	results, err := r.toCString.Call(r.ctx, r.ctxPtr, uint64(lengthPtr), value, 0)
	if err != nil {
		return "", err
	}
	ptr := uint32(results[0])
	if ptr == 0 {
		return "", &jsError{}
	}
	defer r.callVoid("JS_FreeCString", r.ctxPtr, uint64(ptr))

	// size_t is four bytes in a 32-bit WASM memory.
	length, ok := r.mem.ReadUint32Le(uint32(lengthPtr))
	if !ok {
		return "", errors.New("read QuickJS string length")
	}
	text, ok := r.mem.Read(ptr, length)
	if !ok {
		return "", errors.New("read QuickJS string")
	}
	return string(text), nil
}

// hasHandler reports whether the artifact registered one action handler, even
// if a later statement in one of its scripts failed.
func (r *realm) hasHandler(name string) (bool, error) {
	literal, err := json.Marshal(name)
	if err != nil {
		return false, err
	}
	probe := `(function () {
  try {
    var portable = globalThis.ExhibitPortable;
    var definition = portable && portable.definition && portable.definition();
    return !!(definition && definition.actions && typeof definition.actions[` + string(literal) + `] === 'function');
  } catch (e) { return false; }
})()`
	value, err := r.eval(probe, "exhibit-actionworker-probe.js")
	if err != nil {
		return false, err
	}
	defined, err := r.stringOf(value)
	if err != nil {
		return false, err
	}
	return defined == "true", nil
}

func (r *realm) allocString(s string) (uint32, error) {
	ptr, err := r.alloc(uint64(len(s)) + 1)
	if err != nil {
		return 0, err
	}
	if !r.mem.WriteString(ptr, s) {
		return 0, errors.New("write QuickJS script")
	}
	r.mem.WriteByte(ptr+uint32(len(s)), 0)
	return ptr, nil
}

func (r *realm) alloc(size uint64) (uint32, error) {
	results, err := r.malloc.Call(r.ctx, size)
	if err != nil {
		return 0, err
	}
	ptr := uint32(results[0])
	if ptr == 0 {
		return 0, errors.New("QuickJS host allocation failed")
	}
	return ptr, nil
}

func (r *realm) release(ptr uint32) {
	_, _ = r.free.Call(r.ctx, uint64(ptr))
}

// isResourceError reports whether the engine failed because a realm hit one of
// its limits rather than because of a caller mistake.
//
// QuickJS turns its heap limit into an exception, but some limits surface as
// WASM traps instead: deep JavaScript recursion in this reactor build exhausts
// the WASM shadow stack rather than raising QuickJS's catchable stack-overflow
// error. A trap is still the realm hitting a wall, so it is reported as a
// resource bound — never as an internal runner failure the API would turn into
// a 500 for an artifact that merely recursed.
func isResourceError(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	for _, needle := range []string{
		"out of memory",
		"memory limit",
		"interrupted",
		"stack overflow",
		"out of bounds memory access",
		"call stack exhausted",
		"wasm error",
	} {
		if strings.Contains(message, needle) {
			return true
		}
	}
	return false
}
