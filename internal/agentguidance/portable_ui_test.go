package agentguidance

import (
	"strings"
	"testing"
	"text/template"

	"github.com/momja/Exhibit/internal/portableui"
)

// The portable-UI authoring reference must stay in agreement with the
// vocabulary it teaches: the opt-in class, every token, and both looks.
func TestPortableUITeachesTheVocabulary(t *testing.T) {
	tmpl := template.Must(template.ParseFS(FS, "portable_ui.tmpl"))
	var out strings.Builder
	if err := tmpl.Execute(&out, nil); err != nil {
		t.Fatal(err)
	}
	guidance := out.String()
	if !strings.Contains(guidance, portableui.Class) {
		t.Errorf("portable_ui.tmpl must name the opt-in class %q", portableui.Class)
	}
	for _, look := range portableui.Looks() {
		if !strings.Contains(strings.ToLower(guidance), look) {
			t.Errorf("portable_ui.tmpl must describe the %q look", look)
		}
	}
	for _, css := range []string{
		portableui.Styles(portableui.LookFolio),
		portableui.Styles(portableui.LookStudio),
	} {
		for _, tok := range tokenNames(css) {
			if !strings.Contains(guidance, tok) {
				t.Errorf("portable_ui.tmpl must teach token %s", tok)
			}
		}
	}
	for _, example := range []string{"reading.html", "data.html", "widget.html"} {
		if !strings.Contains(guidance, example) {
			t.Errorf("portable_ui.tmpl must point at docs/examples/portable-ui/%s", example)
		}
	}
}

// tokenNames lists the --ex-* custom properties a stylesheet defines.
func tokenNames(css string) []string {
	var toks []string
	for _, line := range strings.Split(css, ";") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "--ex-"); ok {
			name := "--ex-" + rest[:strings.Index(rest, ":")]
			if !contains(toks, name) {
				toks = append(toks, name)
			}
		}
	}
	return toks
}

func contains(ss []string, s string) bool {
	for _, v := range ss {
		if v == s {
			return true
		}
	}
	return false
}
