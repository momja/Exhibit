package agentguidance

import (
	"strings"
	"testing"
	"text/template"

	"github.com/momja/Exhibit/internal/homewidget"
	"github.com/stretchr/testify/require"
)

// The agent and the no-model template should teach the same working
// definition, including its behavior before the first save.
func TestHomeWidgetExample(t *testing.T) {
	starter, err := homewidget.BuildStarter(homewidget.StarterInput{Kind: "daily"})
	require.NoError(t, err)
	var text strings.Builder
	prompt := template.Must(template.ParseFS(FS, "home_widget.tmpl"))
	require.NoError(t, prompt.Execute(&text, nil))
	for line := range strings.Lines(text.String()) {
		if strings.HasPrefix(line, "{") {
			require.JSONEq(t, starter.Document, line)
			return
		}
	}
	t.Fatal("missing Home Screen example")
}

type kind string

func TestParseAIKinds(t *testing.T) {
	for csv, want := range map[string]AI{
		"":                    {},
		" , ":                 {},
		"complete":            {Complete: true},
		"decide":              {Decide: true},
		" complete , decide ": {Complete: true, Decide: true},
		"complete,images":     {Complete: true, Images: true},
	} {
		kinds, err := ParseAIKinds(csv)
		if err != nil {
			t.Fatalf("%q: %v", csv, err)
		}
		got, err := AIFor(kinds)
		if err != nil || got != want {
			t.Errorf("%q: got %+v, %v; want %+v", csv, got, err, want)
		}
	}
	// images is a capability of complete and means nothing without it.
	for _, csv := range []string{"embed", "complete,Decide", "complete;decide", "images", "decide,images"} {
		if _, err := ParseAIKinds(csv); err == nil {
			t.Errorf("%q: accepted", csv)
		}
	}
}

func TestKindNamesConvertsTypedKinds(t *testing.T) {
	names := KindNames([]kind{"complete", "decide"})
	if len(names) != 2 || names[0] != KindComplete || names[1] != KindDecide {
		t.Fatalf("got %v", names)
	}
	if KindNames([]kind(nil)) != nil {
		t.Fatal("empty input must give nil")
	}
}

// barOptInNames are the names the artifact bar's render preamble reads and
// sets (internal/render barScript, Exh-i8q4). The guidance teaches the same
// strings, and render_test.go asserts them in the served preamble, so prompt
// and implementation cannot drift apart. The Pi prompt and the MCP
// instructions pin them in their own renderings (internal/agent,
// internal/mcpserver).
var barOptInNames = []string{
	"exhibit-bar",
	`<meta name="exhibit-bar" content="overlay">`,
	"var(--exhibit-bar, 0px)",
}

func TestArtifactFormatTeachesTheBarOptIn(t *testing.T) {
	tmpl := template.Must(template.ParseFS(FS, "artifact_format.tmpl"))
	var out strings.Builder
	if err := tmpl.Execute(&out, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range barOptInNames {
		if !strings.Contains(out.String(), name) {
			t.Errorf("artifact_format.tmpl is missing %q", name)
		}
	}
}

// Exh-xqxl: hosted handlers run in a bare QuickJS worker, not a browser.
// Authoring agents must keep browser and Web APIs out of business logic.
func TestActionsGuideForbidsBrowserAPIs(t *testing.T) {
	tmpl := template.Must(template.ParseFS(FS, "actions.tmpl"))
	var out strings.Builder
	if err := tmpl.Execute(&out, nil); err != nil {
		t.Fatal(err)
	}
	for _, phrase := range []string{
		"Do not use browser or Web APIs in a handler",
		"DOM (window, document)",
		"fetch or XMLHttpRequest",
		"timers (setTimeout, setInterval)",
		"localStorage or sessionStorage",
		"crypto, TextEncoder or TextDecoder, atob or btoa",
		"URL, console or Intl",
		"async functions or Promises",
		"Pass dates and other context as explicit arguments",
	} {
		if !strings.Contains(out.String(), phrase) {
			t.Errorf("actions.tmpl is missing %q", phrase)
		}
	}
}

// Exh-1axc: Exhibit pushes saved-data changes into an open artifact as storage
// events, which only matters if the artifact the agent writes redraws on them.
func TestArtifactFormatTeachesLiveRedraw(t *testing.T) {
	tmpl := template.Must(template.ParseFS(FS, "artifact_format.tmpl"))
	var out strings.Builder
	if err := tmpl.Execute(&out, nil); err != nil {
		t.Fatal(err)
	}
	for _, phrase := range []string{
		"window.addEventListener('storage'",
		"never clear a field the user is typing in",
		"read the current value from localStorage right before writing it back",
		"exported and opened on its own",
	} {
		if !strings.Contains(out.String(), phrase) {
			t.Errorf("artifact_format.tmpl is missing %q", phrase)
		}
	}
}
