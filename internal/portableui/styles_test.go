package portableui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tokens are the visual API: structural CSS may use them but never define
// their values, and each look file must define every one.
var tokens = []string{
	"--ex-surface", "--ex-surface-2", "--ex-ink", "--ex-muted",
	"--ex-accent", "--ex-on-accent", "--ex-border", "--ex-focus",
	"--ex-space-1", "--ex-space-2", "--ex-space-3",
	"--ex-space-4", "--ex-space-5", "--ex-space-6",
	"--ex-font-body", "--ex-font-display", "--ex-font-mono",
	"--ex-measure",
}

func TestStylesContract(t *testing.T) {
	byLook := map[string]string{}
	for _, look := range Looks() {
		byLook[look] = Styles(look)
	}
	if len(byLook) != 6 {
		t.Fatalf("six looks must ship, got %d", len(byLook))
	}
	seen := map[string]string{}
	for look, css := range byLook {
		if prev, dup := seen[css]; dup {
			t.Fatalf("looks %s and %s must differ", prev, look)
		}
		seen[css] = look
		if len(css) > 8*1024 {
			t.Errorf("%s: %d bytes exceeds the 8 KB per-document budget", look, len(css))
		}
		if !strings.Contains(css, "@layer exhibit-ui") {
			t.Errorf("%s: missing the named CSS layer", look)
		}
		if !strings.Contains(css, Class) {
			t.Errorf("%s: not scoped to the opt-in class", look)
		}
		if !strings.Contains(css, "color-scheme:light dark") {
			t.Errorf("%s: must declare both color schemes", look)
		}
		if !strings.Contains(css, "prefers-color-scheme:dark") {
			t.Errorf("%s: must follow the OS dark preference", look)
		}
		if !strings.Contains(css, "prefers-reduced-motion") {
			t.Errorf("%s: must respect reduced motion", look)
		}
		for _, tok := range tokens {
			if !strings.Contains(css, tok+":") {
				t.Errorf("%s: missing token %s", look, tok)
			}
		}
	}
	// Folio is the built-in default: empty and unknown resolve to it.
	if def := Styles(""); def != byLook[LookFolio] {
		t.Error("empty look must resolve to Folio")
	}
	if unknown := Styles("noir"); unknown != byLook[LookFolio] {
		t.Error("unknown look must resolve to Folio")
	}
	for _, tc := range []struct{ in, want string }{
		{"  STUDIO ", LookStudio},
		{"Grove", LookGrove},
		{" tide\t", LookTide},
		{"KILN", LookKiln},
		{"iris", LookIris},
	} {
		if got := Styles(tc.in); got != byLook[tc.want] {
			t.Errorf("look names must match case-insensitively with whitespace trimmed (%q)", tc.in)
		}
	}
	// The vocabulary is one structural stylesheet: no color or font literals
	// outside var() references, so theme differences stay in variables.
	for _, lit := range []string{"#", "Georgia", "Roboto", "serif", "sans-serif"} {
		if strings.Contains(vocabulary, lit) {
			t.Errorf("vocabulary.css must not carry theme values (found %q)", lit)
		}
	}
}

// PreviewStyles carries the actual per-look palettes under the thumbnail
// scope, without the vocabulary and without the opt-in class.
func TestPreviewStylesContract(t *testing.T) {
	css := PreviewStyles()
	if len(css) == 0 {
		t.Fatal("PreviewStyles must not be empty")
	}
	if len(css) > 16*1024 {
		t.Errorf("PreviewStyles is %d bytes, over the 16 KB thumbnail budget", len(css))
	}
	if strings.Contains(css, "exhibit-ui-v1") {
		t.Error("PreviewStyles must not carry the opt-in class")
	}
	// No vocabulary selectors: thumbnails paint tokens only.
	for _, sel := range []string{".ex-doc", ".ex-widget", ".ex-table-wrap", ".ex-controls", ".ex-btn"} {
		if strings.Contains(css, sel) {
			t.Errorf("PreviewStyles must exclude vocabulary layout (found %q)", sel)
		}
	}
	if !strings.Contains(css, "prefers-color-scheme:dark") {
		t.Error("PreviewStyles must retain the OS dark preference")
	}
	for _, look := range Looks() {
		scope := `.theme-preview-document[data-gallery-theme="` + look + `"]`
		if n := strings.Count(css, scope); n != 2 {
			t.Errorf("PreviewStyles must scope %s in both schemes (found %d)", look, n)
		}
		palette := lookTokens(look)
		for _, tok := range []string{"--ex-surface:", "--ex-accent:", "--ex-font-display:"} {
			i := strings.Index(palette, tok)
			if i < 0 {
				t.Fatalf("%s: palette missing %s", look, tok)
			}
			val := palette[i+len(tok):]
			if end := strings.IndexAny(val, ";}"); end >= 0 {
				val = val[:end]
			}
			if !strings.Contains(css, tok+val) {
				t.Errorf("PreviewStyles must carry the actual %s value for %s (%q)", tok, look, val)
			}
		}
	}
}

// Authoring examples exercise the same injection boundary as new documents.
func TestExamplesUseRuntimeLook(t *testing.T) {
	for _, file := range []string{"reading.html", "data.html", "widget.html"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "examples", "portable-ui", file))
		if err != nil {
			t.Fatal(err)
		}
		if !HasUI(string(raw)) || strings.Contains(string(raw), "@layer exhibit-ui") {
			t.Errorf("%s should declare the contract and inherit its look", file)
		}
	}
}
