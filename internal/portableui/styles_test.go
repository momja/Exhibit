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
	if len(byLook) != len(Looks()) {
		t.Fatal("look names must be unique")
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
		if !strings.Contains(css, "@layer jigsmith-ui") {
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
		{" Nightshade ", LookNightshade},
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

func TestLookTokensCarryOnlyThePalette(t *testing.T) {
	for _, look := range Looks() {
		tokens := LookTokens(look)
		if !strings.Contains(tokens, Class) {
			t.Fatalf("%s: tokens must stay scoped to the look class", look)
		}
		if !strings.Contains(tokens, "--ex-surface:") {
			t.Fatalf("%s: tokens are missing the visual API", look)
		}
		if strings.Contains(tokens, "--ex-space-1") {
			t.Fatalf("%s: LookTokens must not include the structural vocabulary", look)
		}
		if !strings.HasSuffix(Styles(look), tokens) {
			t.Fatalf("%s: Styles must be the vocabulary followed by LookTokens", look)
		}
	}
	if LookTokens("") != LookTokens(LookFolio) || LookTokens("noir") != LookTokens(LookFolio) {
		t.Error("empty and unknown looks must resolve to Folio")
	}
}

func TestExamplesUseRuntimeLook(t *testing.T) {
	for _, file := range []string{"reading.html", "data.html", "widget.html"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "examples", "portable-ui", file))
		if err != nil {
			t.Fatal(err)
		}
		if !HasUI(string(raw)) || strings.Contains(string(raw), "@layer jigsmith-ui") {
			t.Errorf("%s should declare the contract and inherit its look", file)
		}
	}
}
