package render

import (
	"strings"
	"testing"
)

// The modify-mark bridge (Exh-64uv, docs/designs/modify-mode.md §3, §5 B) rides
// in the snippet script the picker already uses. These tests pin the two halves
// that matter outside a browser: which renders carry it at all, and the message
// names both sides agree on. The capture logic itself is exercised in
// web/gallery/modify-marks.test.mjs against the shipped host module and this
// same message vocabulary.
//
// The gate is the security-relevant half. A document that carries the branch can
// answer point and region queries about its own DOM; recipients of a share, an
// anonymous visitor, a widget tile and a version view must not, because none of
// them has Modify UI, an authenticated host, or a head sequence to mark against.

// modifyMessages are the names the host module and this script must agree on.
// The host sends the first three, the frame replies with the last three; a typo
// on either side is a mark that silently never resolves.
var modifyMessages = []string{
	"modify-query",
	"modify-highlight",
	"modify-result",
	"modify-detached",
}

func TestModifyCaptureGateOwnsPreviewOnly(t *testing.T) {
	owner := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)
	for _, name := range modifyMessages {
		if !strings.Contains(owner, name) {
			t.Fatalf("an owner's preview render must carry the %q message: %s", name, owner)
		}
	}
	if !strings.Contains(owner, "function answerQuery(data)") {
		t.Fatalf("an owner's preview render must carry the capture branch: %s", owner)
	}

	cases := []struct {
		name     string
		widget   bool
		anon     bool
		version  bool
		noHost   bool
		share    bool
		wantPick bool // the old picker stays wherever it is today
	}{
		{name: "widget", widget: true},
		{name: "anonymous", anon: true, wantPick: true},
		{name: "version view", version: true, wantPick: true},
		{name: "public share in a frame", noHost: true, share: true},
		{name: "public share without attribution", share: true, wantPick: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := injectPreambleWithHostMode("<head></head>", "abc", "https://app.test", nil, originPolicy{},
				tc.widget, tc.anon, tc.version, nil, tc.noHost, tc.share, "", 4)
			for _, name := range modifyMessages {
				if strings.Contains(doc, name) {
					t.Fatalf("a %s render must not carry %q", tc.name, name)
				}
			}
			if strings.Contains(doc, "function answerQuery(data)") {
				t.Fatalf("a %s render must carry no capture code at all", tc.name)
			}
			// The old picker is unchanged by this feature: where it shipped
			// before, it still ships.
			if hasPicker := strings.Contains(doc, "e.data.__exSnippet === 'activate'"); hasPicker != tc.wantPick {
				t.Fatalf("a %s render: picker present = %v, want %v", tc.name, hasPicker, tc.wantPick)
			}
		})
	}
}

// The old picker's own cases are untouched: activate, deactivate and the
// screenshot capture still exist beside the new branch, and the new branch does
// not take over the message router.
func TestModifyCaptureKeepsThePickerIntact(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)
	for _, want := range []string{
		"e.data.__exSnippet === 'activate'",
		"__exSnippet === 'deactivate'",
		"__exSnippet: 'captured'",
		"function descriptorFor(elm)",
		"function rasterize(elm, done)",
	} {
		if !strings.Contains(doc, want) {
			t.Fatalf("the element picker must keep %q: %s", want, doc)
		}
	}
	// The capture branch answers only what it is asked and never synthesizes an
	// artifact interaction.
	capture := doc[strings.Index(doc, "var MODIFY_VERSION_SEQ"):]
	for _, unwanted := range []string{"dispatchEvent(new MouseEvent", ".click(", "scrollTo(", ".focus("} {
		if strings.Contains(capture, unwanted) {
			t.Fatalf("the capture bridge must not synthesize artifact interaction (%q): %s", unwanted, capture)
		}
	}
}

// A reply reports the document's own sequence, so the host can tell a mark made
// against the head it is about to edit from one made against a stale render.
// A render with no sequence says null rather than a version that does not exist.
func TestModifyCaptureReportsVersionSequence(t *testing.T) {
	current := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil, 12)
	if !strings.Contains(current, "var MODIFY_VERSION_SEQ = 12;") {
		t.Fatalf("a render must tell the bridge its sequence: %s", current)
	}
	if !strings.Contains(current, "versionSeq: MODIFY_VERSION_SEQ };") {
		t.Fatalf("a reply must carry the sequence it was rendered at: %s", current)
	}
	unknown := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil)
	if !strings.Contains(unknown, "var MODIFY_VERSION_SEQ = null;") {
		t.Fatalf("a render without a sequence must report null: %s", unknown)
	}
	if strings.Contains(unknown, "var MODIFY_VERSION_SEQ = 0;") {
		t.Fatalf("sequence 0 is not a version and must not be reported as one: %s", unknown)
	}
}

// Both halves of message authentication are stated where a reader will look for
// them: the app origin and the framing window. A forged message from another
// frame, or one that reached the document another way, is dropped.
func TestModifyCaptureAuthenticatesQueries(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil, 3)
	if !strings.Contains(doc, "if (e.origin !== APP_ORIGIN || !e.data || !e.data.__exSnippet) return;") {
		t.Fatalf("the preamble must keep the app-origin check on every message: %s", doc)
	}
	if !strings.Contains(doc, "if (e.origin !== APP_ORIGIN || e.source !== window.parent) return;") {
		t.Fatalf("the capture branch must answer only the framing window: %s", doc)
	}
	if !strings.Contains(doc, "if (window.parent === window) return;") {
		t.Fatalf("a top-level document has no host to answer: %s", doc)
	}
	// The bridge is read-only: it must never post a state write, a capability
	// call or anything the host would treat as a save.
	capture := doc[strings.Index(doc, "var MODIFY_VERSION_SEQ"):]
	for _, unwanted := range []string{"__avState", "__avRequire", "__avSend"} {
		if strings.Contains(capture, unwanted) {
			t.Fatalf("the capture bridge must not post %q: %s", unwanted, doc)
		}
	}
}
