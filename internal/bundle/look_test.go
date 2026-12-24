package bundle

// The standalone runners own their chrome: the relay toolbar and the local
// Connections form. A bundle names the look its page was exported with, and
// each runner themes that chrome from the canonical styles it ships, so the
// standalone UI follows one look, both system appearances, and no network.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/portableui"
	"github.com/stretchr/testify/require"
)

// runnerPage fetches one page from the Go runner, through the normal server
// entry point.
func runnerPage(t *testing.T, app *Bundle, path string) string {
	t.Helper()
	s, err := NewServer(app, ServerOptions{AllowedHosts: []string{"runner.example"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	fixture := httptest.NewServer(s)
	defer fixture.Close()
	response := localRequest(t, fixture.Client(), fixture.URL, "runner.example", "GET", path, "", "", "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("%s returned %d", path, response.StatusCode)
	}
	return bodyText(t, response)
}

func themedBundle(look string) *Bundle {
	app := New("Themed", "<!doctype html><html><head></head><body>Hello</body></html>", nil, nil, nil)
	app.Manifest.Look = look
	return app
}

// The look's tokens reach both runner pages, and both roots carry the class
// the canonical styles are scoped to.
func TestGoRunnerChromeWearsTheBundlesLook(t *testing.T) {
	for _, look := range portableui.Looks() {
		for _, path := range []string{"/", "/__jigsmith/connect"} {
			body := runnerPage(t, themedBundle(look), path)
			if !strings.Contains(body, `<html lang="en-US" class="jigsmith-ui-v1">`) {
				t.Errorf("%s %s: runner root is missing the canonical class", look, path)
			}
			if !strings.Contains(body, portableui.LookTokens(look)) {
				t.Errorf("%s %s: runner chrome is missing the look's tokens", look, path)
			}
			for _, variable := range []string{"var(--ex-surface)", "var(--ex-ink)", "var(--ex-accent)", "var(--ex-border)"} {
				if !strings.Contains(body, variable) {
					t.Errorf("%s %s: chrome does not use %s", look, path, variable)
				}
			}
		}
	}
}

// Legacy documents can set black text on a transparent canvas. Runner chrome
// can switch to dark mode while their original white backing stays legible.
func TestGoRunnerPreservesLegacyFrameBacking(t *testing.T) {
	body := runnerPage(t, themedBundle(portableui.LookGrove), "/")
	if !strings.Contains(body, "iframe{border:0;width:100%;flex:1;background:white}") {
		t.Error("the artifact frame lost its neutral backing")
	}
}

// A bundle exported before looks were recorded has none, and its runner must
// still come up themed with the default look.
func TestGoRunnerDefaultsToFolioWithoutALook(t *testing.T) {
	body := runnerPage(t, themedBundle(""), "/__jigsmith/connect")
	if !strings.Contains(body, portableui.LookTokens(portableui.LookFolio)) {
		t.Error("a bundle without a look did not fall back to the default look")
	}
}

// The ZIP carries the look ID and the same CSS baked into the Node runner as
// one local constant, so neither runner reads styles from bundle metadata.
func TestZIPBakesTheLookAndItsTrustedCSS(t *testing.T) {
	dir := unpack(t, themedBundle(portableui.LookStudio))
	manifest, err := os.ReadFile(filepath.Join(dir, "jigsmith.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(manifest), `"look": "studio"`) {
		t.Fatalf("manifest does not record the look:\n%s", manifest)
	}
	serve, err := os.ReadFile(filepath.Join(dir, "serve.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serve), themeCSSMarker) {
		t.Error("the Node runner kept its build-time placeholder")
	}
	if !strings.Contains(string(serve), "const themeCSS = "+jsonString(portableui.LookTokens(portableui.LookStudio))+";") {
		t.Error("the Node runner does not carry the look's canonical CSS as one JS constant")
	}
}

// A look is an ID from the canonical list. Style text, or any value the
// normalization would rewrite, cannot enter a bundle.
func TestBundleRejectsALookThatIsNotAnID(t *testing.T) {
	for _, look := range []string{"Studio", "noir", ":where(.jigsmith-ui-v1){--ex-ink:red}", "</style><script>"} {
		app := themedBundle(look)
		if _, err := app.Bytes("example"); err == nil {
			t.Errorf("accepted %q as a look", look)
		}
	}
}

func TestReadBundleWithUnknownLook(t *testing.T) {
	app := themedBundle(portableui.LookIris)
	dir := unpack(t, app)
	app.Manifest.Look = "newer-look"
	data, err := json.Marshal(app.Manifest)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "jigsmith.json"), data, 0600))

	got, err := Read(dir)
	require.NoError(t, err)
	require.Empty(t, got.Manifest.Look)
	require.Equal(t, app.Page, got.Page)
	require.Contains(t, runnerPage(t, got, "/"), portableui.LookTokens(portableui.LookFolio))
}
