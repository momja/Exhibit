package api

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestGalleryPageScriptSuite runs web/gallery's own tests as part of `go test
// ./...`, so the client half of a feature is verified by the same command that
// verifies the server half (av-kmwj).
//
// The gallery's page scripts are served verbatim, including native modules.
// Tests load them into a small DOM (web/gallery/testdom.mjs) and drive them.
// The Go tests in this
// package can assert that an id is in the rendered markup and that a substring
// is in the shipped asset; they cannot assert that clicking Allow writes a
// decision and reloads the frame. That gap is what let a whole feature reach a
// merged PR and never reach main.
//
// Node is already a build-time dependency — `make build` cannot produce the
// embedded assets these tests read without it — so this adds no new class of
// requirement. It is skipped rather than failed when node is genuinely absent,
// since a machine with no node has no built assets either and would already be
// failing the tests around this one.
func TestGalleryPageScriptSuite(t *testing.T) {
	// Named explicitly rather than by a --test directory walk, so a file added
	// with a typo'd name is a missing test rather than a silent no-op.
	suites := []string{
		"access-review-controller.test.mjs",
		"connections-controller.test.mjs",
		"direct-open.test.mjs",
		"detail.net.test.mjs",
		"detail.navigation.test.mjs",
		"detail.refetch.test.mjs",
		"detail.recipient.test.mjs",
		"api.session.test.mjs",
		"api-module.test.mjs",
		"clerk-client.test.mjs",
		"detail.statesync.test.mjs",
		"state-feed.test.mjs",
		"detail.geolocation.test.mjs",
		"edit.origins.test.mjs",
		"edit.concurrency.test.mjs",
		"home-generation.test.mjs",
		"home-editor-controller.test.mjs",
		"action-settings.test.mjs",
		"editor-session.test.mjs",
		"unknown-outcome.test.mjs",
		"edit.network.test.mjs",
		"edit.permissions.test.mjs",
		"focus-reveal.test.mjs",
		"edit.versions.test.mjs",
		"state-export.test.mjs",
		"assets-export.test.mjs",
		"storage-import.test.mjs",
		"state-import.test.mjs",
		"share.test.mjs",
		"agent-grants.test.mjs",
		"tags.test.mjs",
		"modal.test.mjs",
		"help-tip.test.mjs",
		"session-preparation.test.mjs",
		"agent-interactions.test.mjs",
		"agent-questions.test.mjs",
		"message-actions.test.mjs",
		// Modify mode on the artifact page (Exh-64uv), which is where the
		// conversation lives now that the agent workspace page is gone
		// (Exh-xj41): the shell and its entry contract, the pen, the composer,
		// the session and the outcome, History and the build handoff from /new.
		"modify-shell.test.mjs",
		"modify-marks.test.mjs",
		"modify-gestures.test.mjs",
		// Runs the frame's half of the pen, lifted out of snippet.go.
		"modify-capture.test.mjs",
		"modify-diagnostics.test.mjs",
		"modify-composer.test.mjs",
		"modify-session.test.mjs",
		"modify-outcome.test.mjs",
		"modify-history.test.mjs",
		"modify-build.test.mjs",
		"modify-services.test.mjs",
		"components.popover.test.mjs",
		"components.versionviewer.test.mjs",
		"components.widgethealth.test.mjs",
		"gallery-widgets.test.mjs",
		"pip-placement.test.mjs",
		"image-metadata.test.mjs",
		"complete-payload.test.mjs",
		"inference-host.test.mjs",
		"relay-host-controller.test.mjs",
		"pip.test.mjs",
		"index.search.test.mjs",
		"scroll-chrome.test.mjs",
		"duplicate.test.mjs",
		// Not a page script: render.shim.test.mjs runs the render preamble,
		// which is a Go string literal it lifts out of render.go. It belongs
		// here anyway, for the reason this suite exists — a Go test can assert
		// that the shim's bytes contain a substring and cannot assert that a
		// resync fires one storage event per changed key.
		"render.shim.test.mjs",
		// The same, for the geolocation gate's section of bridgeScript.
		"render.geolocation.test.mjs",
	}
	runNodeTestSuites(t, "gallery", suites...)
}

// runNodeTestSuites runs the named `node --test` files in web/<workspace>.
func runNodeTestSuites(t *testing.T, workspace string, suites ...string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; web/" + workspace + " tests need it (so does `make assets`)")
	}
	dir, err := filepath.Abs(filepath.Join("..", "..", "web", workspace))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, append([]string{"--experimental-vm-modules", "--test"}, suites...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("web/%s tests failed: %v\n%s", workspace, err, out)
	}
	// `node --test` exits 0 when it matched no files at all, which would make
	// this a test that passes by running nothing.
	if !strings.Contains(string(out), "# pass ") && !strings.Contains(string(out), "pass ") {
		t.Fatalf("no web/%s tests appear to have run:\n%s", workspace, out)
	}
}
