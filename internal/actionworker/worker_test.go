package actionworker

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestChild(t *testing.T) {
	if len(os.Args) < 2 || os.Args[len(os.Args)-1] != Subcommand {
		return
	}
	if err := Serve(os.Stdin, os.Stdout); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func TestIsolatedWorker(t *testing.T) {
	r := New()
	defer r.Close()
	require.Nil(t, r.child)
	r.command = func() (*exec.Cmd, error) {
		return exec.Command(os.Args[0], "-test.run=^TestChild$", "--", Subcommand), nil
	}
	ctx := t.Context()
	in := Invocation{Name: "test", Arguments: json.RawMessage(`{"text":"a \"quoted\" string"}`), Context: RecordContext{ID: "x"}}
	invoke := func(program string) (json.RawMessage, error) {
		in.Program = "globalThis.jigsmithActions = { test(args,ctx) { " + program + " } };"
		return r.Run(ctx, in)
	}
	for range 2 {
		out, err := invoke(`const hadData = !!globalThis.secret; globalThis.secret=42;
 return {hadData, id:ctx.id, text:args.text, capabilities:[typeof fetch,typeof process,typeof require,typeof document,typeof std,typeof os]};`)
		require.NoError(t, err)
		require.JSONEq(t, `{"hadData":false,"id":"x","text":"a \"quoted\" string","capabilities":["undefined","undefined","undefined","undefined","undefined","undefined"]}`, string(out))
	}
	child := r.child
	_, err := invoke("throw new Error('Invalid distance')")
	require.ErrorContains(t, err, "Invalid distance")
	_, err = invoke("return Promise.resolve({})")
	require.ErrorContains(t, err, "synchronous")
	// Exceed even the pipe buffer. The guest result must be refused before
	// transport and the same worker must handle the next invocation.
	_, err = invoke("return {x:'x'.repeat(512 * 1024)}")
	var refusal Refusal
	require.ErrorAs(t, err, &refusal)
	require.Same(t, child, r.child)
	_, err = invoke("for (;;) {}")
	require.ErrorContains(t, err, "The action timed out.")
	out, err := invoke("return {ok:true}")
	require.NoError(t, err)
	require.JSONEq(t, `{"ok":true}`, string(out))
	// Artifacts from before the rename register under the old name (Exh-i55c).
	in.Program = "globalThis.exhibitActions = { test() { return {old:true} } };"
	out, err = r.Run(ctx, in)
	require.NoError(t, err)
	require.JSONEq(t, `{"old":true}`, string(out))
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	in.Program = "for(;;){}"
	_, err = r.Run(short, in)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Nil(t, r.child)
}

func TestIdleWorkerReleasesMemory(t *testing.T) {
	r := New()
	defer r.Close()
	r.idleLimit = 20 * time.Millisecond
	r.command = func() (*exec.Cmd, error) {
		return exec.Command(os.Args[0], "-test.run=^TestChild$", "--", Subcommand), nil
	}
	input := Invocation{Program: "globalThis.jigsmithActions = { test() {return {ok:true}} };", Name: "test", Arguments: json.RawMessage("{}")}
	_, err := r.Run(t.Context(), input)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		r.slot <- struct{}{}
		defer func() { <-r.slot }()
		return r.child == nil && r.idle == nil
	}, 5*time.Second, 10*time.Millisecond)
	_, err = r.Run(t.Context(), input)
	require.NoError(t, err, "a new invocation restarts the worker")
}
