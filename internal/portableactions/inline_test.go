package portableactions

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestInlineMaterializesTheSample(t *testing.T) {
	body := sampleArtifact(t)
	out, found, err := Inline(body, InlineOptions{})
	if err != nil {
		t.Fatalf("Inline: %v", err)
	}
	if !found {
		t.Fatal("the sample declares a manifest; Inline must materialize it")
	}

	// Each of the three pieces is present exactly once. An export is a document,
	// not a bundle that appended itself twice.
	for _, marker := range []string{
		"var ExhibitPortable = (function ()",
		"window.ExhibitPortableBootstrap=",
		"<!-- htmx " + HTMXVersion + ", Zero-Clause BSD.",
	} {
		if got := strings.Count(out, marker); got != 1 {
			t.Errorf("%q appears %d times; the materialization must write each once", marker, got)
		}
	}
	if !strings.Contains(out, `"mode":"local"`) || !strings.Contains(out, `"standalone":true`) {
		t.Error("a materialized file bootstraps in local standalone mode")
	}
	if !strings.Contains(out, "var ExhibitPortable = (function ()") {
		t.Error("the runtime is inlined")
	}
	if !strings.Contains(out, "htmx") || !strings.Contains(out, HTMXVersion) {
		t.Error("htmx is inlined with its version")
	}
	if !strings.Contains(out, "Zero-Clause BSD") {
		t.Error("htmx's licence travels with its bytes")
	}

	// Order: htmx before the bootstrap and runtime, so the runtime registers
	// its extension against a live htmx; and all three before the artifact's
	// own script, which calls ExhibitPortable.define().
	htmxAt := strings.Index(out, "htmx "+HTMXVersion)
	bootstrapAt := strings.Index(out, "ExhibitPortableBootstrap=")
	runtimeAt := strings.Index(out, "var ExhibitPortable = (function ()")
	appAt := strings.Index(out, "ExhibitPortable.define")
	if htmxAt < 0 || bootstrapAt < 0 || runtimeAt < 0 || appAt < 0 {
		t.Fatalf("markers: htmx=%d bootstrap=%d runtime=%d app=%d", htmxAt, bootstrapAt, runtimeAt, appAt)
	}
	if !(htmxAt < bootstrapAt && bootstrapAt < runtimeAt && runtimeAt < appAt) {
		t.Errorf("script order wrong: htmx=%d bootstrap=%d runtime=%d app=%d", htmxAt, bootstrapAt, runtimeAt, appAt)
	}

	// The manifest itself is the artifact's, untouched.
	if !strings.Contains(out, `"exhibit.run-tracker.v1"`) {
		t.Error("the manifest must survive materialization")
	}
}

func TestInlineLeavesLegacyArtifactsAlone(t *testing.T) {
	body := "<!doctype html><html><body><p>hello</p></body></html>"
	out, found, err := Inline(body, InlineOptions{})
	if err != nil || found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if out != body {
		t.Fatal("a document with no manifest must come back byte-identical")
	}
}

func TestInlineLeavesAnUnreadableManifestAlone(t *testing.T) {
	body := `<html><body><script type="application/json" id="exhibit-portable-manifest">{"format":9}</script></body></html>`
	out, found, err := Inline(body, InlineOptions{})
	if err != nil || found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if out != body {
		t.Fatal("an unusable manifest must export exactly the stored bytes")
	}
}

func TestInlineSeedsStateOnlyWhenAsked(t *testing.T) {
	body := sampleArtifact(t)
	clean, _, err := Inline(body, InlineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(clean, `"state":{`) {
		t.Error("a default export carries no private history")
	}

	seeded, _, err := Inline(body, InlineOptions{State: json.RawMessage(`{"runs":[{"id":"s1","date":"2026-08-01","km":5,"note":""}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(seeded, `"runs":[{"id":"s1"`) {
		t.Error("an explicit seed is inlined into the bootstrap")
	}

	if _, _, err := Inline(body, InlineOptions{State: json.RawMessage(`{oops`)}); err == nil {
		t.Error("an invalid seed must be refused rather than inlined")
	}
}

func TestInlineAddsNoForeignURL(t *testing.T) {
	out, _, err := Inline(sampleArtifact(t), InlineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{`src="http`, `href="http`, "https://", "http://"} {
		if strings.Contains(out, needle) {
			t.Errorf("materialized file contains %q; a standalone artifact must not depend on an origin", needle)
		}
	}
}

func TestInlineIsIdempotentWhenAnExportIsReimported(t *testing.T) {
	first, found, err := Inline(sampleArtifact(t), InlineOptions{})
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	// A downloaded file imported back into Exhibit is a stored body that already
	// carries a runtime, htmx and a local bootstrap. Exporting it again must not
	// stack a second copy: one runtime is the difference between a working file
	// and a frame where every action runs twice.
	second, found, err := Inline(first, InlineOptions{})
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if second != first {
		t.Error("materializing a materialized document must be a no-op")
	}
	for _, marker := range []string{
		"var ExhibitPortable = (function ()",
		"window.ExhibitPortableBootstrap=",
		"<!-- htmx " + HTMXVersion + ", Zero-Clause BSD.",
	} {
		if got := strings.Count(second, marker); got != 1 {
			t.Errorf("%q appears %d times after a reimport", marker, got)
		}
	}
	if !strings.Contains(second, `"mode":"local"`) || !strings.Contains(second, `"standalone":true`) {
		t.Error("a reimported export is still a standalone file")
	}
}

func TestASeededExportLosesItsSeedOnTheNextRoundTrip(t *testing.T) {
	// The seeded export is the one file that carries private history. If it is
	// reimported and exported again, the clean default must win: the old bootstrap
	// (and the state inside it) is replaced, not duplicated beside a new one.
	seeded, found, err := Inline(sampleArtifact(t), InlineOptions{
		State: json.RawMessage(`{"runs":[{"id":"s1","date":"2026-08-01","km":5,"note":"private"}]}`),
	})
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if !strings.Contains(seeded, `"note":"private"`) {
		t.Fatal("the seed is expected in the first export")
	}

	clean, found, err := Inline(seeded, InlineOptions{})
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if strings.Contains(clean, `"note":"private"`) || strings.Contains(clean, `"state":{`) {
		t.Error("a re-export must not carry the previous export's private state")
	}
	if got := strings.Count(clean, "window.ExhibitPortableBootstrap="); got != 1 {
		t.Errorf("bootstrap appears %d times", got)
	}
}

func TestHostedReplacesAStandaloneBlockOnReimport(t *testing.T) {
	exported, found, err := Inline(sampleArtifact(t), InlineOptions{})
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	out, ok := Hosted(exported, "art-1", "https://app.example")
	if !ok {
		t.Fatal("the reimported export still declares a manifest; it must render hosted")
	}
	for _, marker := range []string{
		"var ExhibitPortable = (function ()",
		"window.ExhibitPortableBootstrap=",
		"var htmx=(()=>{",
	} {
		if got := strings.Count(out, marker); got != 1 {
			t.Errorf("%q appears %d times; the hosted render must replace the file's block", marker, got)
		}
	}
	if !strings.Contains(out, `"mode":"hosted"`) || strings.Contains(out, `"mode":"local"`) {
		t.Error("a reimported export rendered hosted must boot in hosted mode, not local")
	}
	if strings.Contains(out, `"standalone":true`) {
		t.Error("a hosted render is not a standalone file")
	}
}

func TestHostedIsIdempotent(t *testing.T) {
	first, ok := Hosted(sampleArtifact(t), "art-1", "https://app.example")
	if !ok {
		t.Fatal("the sample declares a manifest")
	}
	second, ok := Hosted(first, "art-1", "https://app.example")
	if !ok {
		t.Fatal("the first render still declares a manifest")
	}
	if second != first {
		t.Error("rendering a rendered document must be a no-op")
	}
	if got := strings.Count(second, "var ExhibitPortable = (function ()"); got != 1 {
		t.Errorf("runtime appears %d times", got)
	}
}

func TestStripInlineBlocksLeavesStrayMarkersAlone(t *testing.T) {
	// A stray begin marker without its end belongs to the artifact, not to a
	// previous materialization; truncating to end-of-document over it would
	// delete markup the author wrote.
	body := `<html><head><!--exhibit-portable:begin--><title>x</title></head><body>y</body></html>`
	if got := stripInlineBlocks(body); got != body {
		t.Fatalf("stray marker was removed:\n got %q\nwant %q", got, body)
	}
}

func TestInsertHeadPrefersTheRealHeadElement(t *testing.T) {
	const marker = "<script>marker</script>"
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "head with attributes",
			body: `<html><head lang="en"><script>var a=1</script></head><body></body></html>`,
			want: `<html><head lang="en">` + "\n" + marker + `<script>var a=1</script></head><body></body></html>`,
		},
		{
			name: "no head, only body",
			body: `<html><body><p>x</p></body></html>`,
			want: marker + "\n" + `<html><body><p>x</p></body></html>`,
		},
		{
			name: "head only inside a comment",
			body: `<!-- <head> --><html><body>x</body></html>`,
			want: marker + "\n" + `<!-- <head> --><html><body>x</body></html>`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := InsertHead(tc.body, marker); got != tc.want {
				t.Fatalf("InsertHead:\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestHostedMarkupPinsTheChannel(t *testing.T) {
	markup := HostedMarkup("art-1", "https://app.example")
	for _, needle := range []string{
		`"mode":"hosted"`,
		`"artifactId":"art-1"`,
		`"apiOrigin":"https://app.example"`,
		"var ExhibitPortable = (function ()",
	} {
		if !strings.Contains(markup, needle) {
			t.Errorf("hosted markup is missing %q", needle)
		}
	}
	if strings.Contains(markup, `"standalone":true`) || strings.Contains(markup, `"state"`) {
		t.Error("a hosted render inlines no state: the shim already did, and a second copy can go stale")
	}
}

// A hosted document proves which document it is before the host sends it saved
// data (spec §5.6). The proof is the channel, and the bootstrap is the only
// place the runtime can read it without trusting a global the artifact could
// forge — so it travels there, and only for a frame a host can verify.
func TestHostedMarkupCarriesTheFrameChannel(t *testing.T) {
	markup := HostedMarkupWithChannel("art-1", "https://app.example", "viewer-channel", "source-7")
	if !strings.Contains(markup, `"channel":"viewer-channel"`) {
		t.Error("a verifiable hosted render must carry the channel it will prove")
	}
	if strings.Contains(HostedMarkup("art-1", "https://app.example"), `"channel":`) {
		t.Error("a render with no channel must not name one: its runtime stays in local mode")
	}
}

// A commit is pinned to the source the frame's own code came from (spec §5.3),
// so the runtime has to be told which source that is. It belongs with the
// channel: both describe the document a host verified, and neither is meaningful
// for a document no host is driving.
func TestHostedMarkupCarriesTheSourceRevisionToPin(t *testing.T) {
	markup := HostedMarkupWithChannel("art-1", "https://app.example", "viewer-channel", "source-7")
	if !strings.Contains(markup, `"sourceRevision":"source-7"`) {
		t.Error("a verified hosted render must carry the source its commits are pinned to")
	}
	if strings.Contains(HostedMarkupWithChannel("art-1", "https://app.example", "", "source-7"), `"sourceRevision":`) {
		t.Error("a render with no channel has no commits to pin, so it names no source")
	}
}

func TestBootstrapEscapesScriptTerminators(t *testing.T) {
	script := Bootstrap{
		Mode:       "hosted",
		ArtifactID: "</script><script>alert(1)</script>",
		APIOrigin:  "https://app.example",
	}.Script()
	if strings.Contains(script, "</script><script>alert") {
		t.Fatalf("bootstrap did not escape its values: %s", script)
	}
}

// TestSampleArtifactMatchesPinnedContract guards the two halves of the sample
// that the export and the app both depend on: the manifest validates as this
// package reads it, and the sample still declares the data contract the widget
// and the pinned state.json use.
func TestSampleArtifactMatchesPinnedContract(t *testing.T) {
	body := sampleArtifact(t)
	m, found, err := Parse(body)
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	state, err := os.ReadFile("../../dev/samples/run-tracker/state.json")
	if err != nil {
		t.Fatal(err)
	}
	var seeds map[string]json.RawMessage
	if err := json.Unmarshal(state, &seeds); err != nil {
		t.Fatal(err)
	}
	if _, ok := seeds[m.State.Key]; !ok {
		t.Fatalf("state.json seeds %v, but the manifest declares %q", keys(seeds), m.State.Key)
	}
	widget, err := os.ReadFile("../../dev/samples/run-tracker/widget.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(widget), m.State.Key) {
		t.Errorf("the widget reads the same state key (%s); it does not", m.State.Key)
	}
}

func keys(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
