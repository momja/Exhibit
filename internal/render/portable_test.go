package render

import (
	"os"
	"strings"
	"testing"

	"github.com/momja/Exhibit/internal/portableactions"
)

func sampleArtifactBody(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile("../../dev/samples/run-tracker/artifact.html")
	if err != nil {
		t.Fatalf("read sample artifact: %v", err)
	}
	return string(body)
}

// A portable artifact's render carries the shared runtime and htmx, inlined
// ahead of its own scripts. This is the preview's half of "the same bytes go
// into the export" (internal/export's TestMaterializeInlinesThePortableRuntime
// is the other half).
func TestPortableDocumentInlinesTheRuntime(t *testing.T) {
	out, ok := portableDocument(sampleArtifactBody(t), "art-1", "https://app.example", "", "")
	if !ok {
		t.Fatal("the sample declares a manifest; the render must carry the runtime")
	}

	for _, needle := range []string{
		"var ExhibitPortable = (function ()",
		"htmx",
		`"mode":"hosted"`,
		`"artifactId":"art-1"`,
		`"apiOrigin":"https://app.example"`,
	} {
		if !strings.Contains(out, needle) {
			t.Errorf("render is missing %q", needle)
		}
	}

	runtimeAt := strings.Index(out, "var ExhibitPortable = (function ()")
	appAt := strings.Index(out, "ExhibitPortable.define")
	if runtimeAt < 0 || appAt < 0 || runtimeAt > appAt {
		t.Fatalf("the runtime must precede the artifact's own define() call (runtime=%d app=%d)", runtimeAt, appAt)
	}

	// A hosted render inlines no state: the shim already put the viewer's rows
	// in localStorage, and a second copy in the preamble is one that can go
	// stale the moment the host sends a snapshot.
	if strings.Contains(out, `"state":{`) || strings.Contains(out, `"standalone":true`) {
		t.Error("a hosted render must not seed state or claim to be standalone")
	}

	// The artifact's manifest is still the document's, untouched.
	if !strings.Contains(out, `"exhibit.run-tracker.v1"`) {
		t.Error("the manifest must survive the render")
	}
}

// A hosted portable document carries the channel the host will demand as proof
// of identity (§5.6). A render with no channel — an anonymous or share frame —
// must not carry one: it stays in local mode instead of claiming a proof no
// host offered.
func TestPortableDocumentPinsTheFrameChannel(t *testing.T) {
	out, ok := portableDocument(sampleArtifactBody(t), "art-1", "https://app.example", "viewer-channel", "source-1")
	if !ok {
		t.Fatal("the sample declares a manifest")
	}
	if !strings.Contains(out, `"channel":"viewer-channel"`) {
		t.Error("a verifiable hosted render must carry its channel")
	}
	none, ok := portableDocument(sampleArtifactBody(t), "art-1", "https://app.example", "", "")
	if !ok {
		t.Fatal("the sample declares a manifest")
	}
	if strings.Contains(none, `"channel":`) {
		t.Error("a render with no channel must not name one")
	}
	if !strings.Contains(out, `"sourceRevision":"source-1"`) {
		t.Error("a verifiable hosted render must pin the source its commits came from")
	}
	if strings.Contains(none, `"sourceRevision":`) {
		t.Error("a render no host can verify has no commits to pin")
	}
}

func TestPortableDocumentReplacesAStandaloneBlockOnReimport(t *testing.T) {
	// A stored body created from a downloaded export already carries a local
	// runtime and bootstrap. The render must switch it to hosted and keep one
	// copy of each script; two runtimes would be two state documents and two
	// host listeners over one frame.
	exported, found, err := portableactions.Inline(sampleArtifactBody(t), portableactions.InlineOptions{})
	if err != nil || !found {
		t.Fatalf("Inline: found=%v err=%v", found, err)
	}
	out, ok := portableDocument(exported, "art-1", "https://app.example", "", "")
	if !ok {
		t.Fatal("the reimported export still declares a manifest")
	}
	for _, marker := range []string{
		"var ExhibitPortable = (function ()",
		"window.ExhibitPortableBootstrap=",
		"var htmx=(()=>{",
	} {
		if got := strings.Count(out, marker); got != 1 {
			t.Errorf("%q appears %d times", marker, got)
		}
	}
	if !strings.Contains(out, `"mode":"hosted"`) || strings.Contains(out, `"mode":"local"`) {
		t.Error("the render must boot the reimported file in hosted mode")
	}
}

func TestPortableDocumentLeavesLegacyArtifactsAlone(t *testing.T) {
	body := "<!doctype html><html><head><title>x</title></head><body><p>hi</p></body></html>"
	out, ok := portableDocument(body, "art-1", "https://app.example", "", "")
	if ok {
		t.Fatal("a document with no manifest must not be reported as portable")
	}
	if out != body {
		t.Fatal("a legacy render must be byte-identical")
	}
}

func TestPortableDocumentLeavesAnUnreadableManifestAlone(t *testing.T) {
	body := `<html><head></head><body><script type="application/json" id="exhibit-portable-manifest">{"format":99}</script></body></html>`
	out, ok := portableDocument(body, "art-1", "https://app.example", "", "")
	if ok {
		t.Fatal("a manifest this build cannot read must not be acted on")
	}
	if out != body {
		t.Fatal("the artifact must render exactly as it is")
	}
}
