package portableactions

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestSampleHandlersInNode runs the run tracker's own portable handlers and
// renderers the way a browser and a headless worker do: the real runtime, the
// artifact's real app script, no DOM.
//
// It belongs in `go test ./...` for the reason internal/api's gallery suite
// exists: a Go test can assert that the manifest parses and that the sample
// declares the right actions, and it cannot assert that `log_run` converts
// miles, rounds the way the tracker always has, or replays idempotently. Those
// are exactly the behaviours the format promises an agent.
//
// Node is skipped, not failed, when absent: a machine without node cannot build
// the app's embedded assets either, so it is already not the machine this
// suite's other tests succeed on.
func TestSampleHandlersInNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed; the portable handler suite needs it")
	}
	dir := filepath.Join("..", "..", "dev", "samples", "run-tracker")
	for _, name := range []string{"portable.test.mjs", "host-bridge.test.mjs"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("sample test file missing: %v", err)
		}
	}
	cmd := exec.Command(node, "--test", "portable.test.mjs", "host-bridge.test.mjs")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("portable sample suite failed: %v\n%s", err, out)
	}
	// node --test exits 0 when it matched nothing at all, which would turn a
	// renamed file into a green test.
	if !strings.Contains(string(out), "pass") {
		t.Fatalf("node --test ran no tests:\n%s", out)
	}
}
