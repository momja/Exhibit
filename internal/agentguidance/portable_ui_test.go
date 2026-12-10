package agentguidance

import (
	"regexp"
	"slices"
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

// tokenNames lists each --ex-* declaration once, including rule-leading ones.
func tokenNames(css string) []string {
	var tokens []string
	declaration := regexp.MustCompile(`(?:^|[;{])\s*(--ex-[\w-]+)\s*:`)
	for _, match := range declaration.FindAllStringSubmatch(css, -1) {
		if !slices.Contains(tokens, match[1]) {
			tokens = append(tokens, match[1])
		}
	}
	return tokens
}
