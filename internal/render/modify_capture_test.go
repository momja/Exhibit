package render

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/momja/Exhibit/internal/rendertoken"
)

// The modify-mark bridge (Exh-64uv, docs/designs/modify-mode.md §3, §5 B) rides
// in the snippet script the picker already uses. These tests pin the two halves
// that matter outside a browser: which renders carry it at all, and the message
// names both sides agree on. The capture logic itself is exercised in
// web/gallery/modify-marks.test.mjs against the shipped host module and this
// same message vocabulary.
//
// The gate is the security-relevant half. A document that carries the branch can
// answer point and region queries about its own DOM; a grant recipient, an
// anonymous visitor, a widget tile, a version view and a public share must not,
// because none of them has Modify UI, an owner's authenticated host, or a head
// sequence to mark against.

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
		grantee  bool // authenticated, but not the artifact's owner
		noHost   bool
		share    bool
		wantPick bool // the old picker stays wherever it is today
	}{
		{name: "widget", widget: true},
		{name: "anonymous", anon: true, wantPick: true},
		{name: "version view", version: true, wantPick: true},
		// A grant recipient has an authenticated host and the old picker, but
		// no owner controls, so nothing on their page could ever query.
		{name: "grant recipient", grantee: true, wantPick: true},
		{name: "public share in a frame", noHost: true, share: true},
		{name: "public share without attribution", share: true, wantPick: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := injectPreambleWithHostMode("<head></head>", "abc", "https://app.test", nil, originPolicy{},
				tc.widget, tc.anon, tc.version, !tc.grantee, nil, tc.noHost, tc.share, "", 4)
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

// The same gate at the surface that decides it: a grant recipient renders the
// artifact with an authenticated viewer claim whose viewer is not the owner. The
// old picker still ships there; nothing on their page could ask a capture
// question, so nothing there should be able to answer one.
func TestModifyCaptureIsWithheldFromAGrantRecipient(t *testing.T) {
	rd, st := newTestRenderer(t, "abc", "<html><head></head><body>shared</body></html>")
	ctx := context.Background()
	// The fixture's artifact belongs to user 1, which is also the id a store's
	// first user gets; this one comes second so the two principals really are
	// different and the claim carries a viewer at all.
	if _, err := st.UpsertUser(ctx, "sub-1", "first@example.test"); err != nil {
		t.Fatal(err)
	}
	recipient, err := st.UpsertUser(ctx, "sub-recipient", "recipient@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if recipient.ID == 1 {
		t.Fatalf("the recipient must not be the artifact's owner, got id %d", recipient.ID)
	}
	if _, err := st.CreateGrant(ctx, 1, "abc", recipient.ID); err != nil {
		t.Fatal(err)
	}

	token := testTokens.MintViewer("abc", 1, recipient.ID)
	w := httptest.NewRecorder()
	rd.ServeArtifact(w, rawRequest("/a/abc?"+rendertoken.Param+"="+token, "abc"))
	if w.Code != 200 {
		t.Fatalf("a grant recipient must render the artifact, got %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, name := range modifyMessages {
		if strings.Contains(body, name) {
			t.Fatalf("a grant recipient's render must not carry %q", name)
		}
	}
	if strings.Contains(body, "function answerQuery(data)") {
		t.Fatal("a grant recipient's render must carry no capture code at all")
	}
	if !strings.Contains(body, "e.data.__exSnippet === 'activate'") {
		t.Fatal("the old picker still ships to a grant recipient")
	}
}

// A point or region reply carries a bounded picture of the mark's main element
// (Exh-xj41, docs/designs/remove-agent-page.md §0 item 3, package E). The frame
// draws the element the reply already ranks first, the picker's way, and keeps
// the result small enough to ride one prompt.
func TestModifyCaptureCarriesABoundedMarkPicture(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil, 5)
	for _, want := range []string{
		"function pictureOf(elm)",
		"function drawPicture(source, picture, scale)",
		"function rasterizeMark(node, done)",
		"var MAX_IMAGE_BASE64 = 1500000;",
		"answerWith(node, reply)",
		"answerWith(nodes.length ? hits[0].node : null, reply)",
		"reply.image = image;",
		"mimeType: 'image/png'",
		"var PICTURE_TIMEOUT_MS = 400;",
	} {
		if !strings.Contains(doc, want) {
			t.Fatalf("a mark's reply must be able to carry a picture, missing %q", want)
		}
	}
	// Only the element a reply already names is drawn, and only for point and
	// region queries: the version probe and the highlight messages are unchanged.
	if strings.Count(doc, "rasterizeMark(") != 2 { // definition plus its one caller
		t.Fatalf("only a mark answer may rasterize: %s", doc)
	}
	capture := doc[strings.Index(doc, "var MODIFY_VERSION_SEQ"):]
	for _, unwanted := range []string{"image/jpeg", "image/webp", "image/gif"} {
		if strings.Contains(capture, unwanted) {
			t.Fatalf("the capture bridge must carry only a PNG of the element it named, found %q: %s", unwanted, capture)
		}
	}
}

// The picture is a shared budget, not a free one: the rasterizer keeps its
// long-standing 2,000px-a-side cap, and the modify path downscales until the
// encoded PNG fits rather than sending a large one.
func TestModifyCaptureBoundsThePicture(t *testing.T) {
	doc := injectPreamble("<head></head>", "abc", "https://app.test", nil, originPolicy{}, false, false, false, nil, 5)
	drawable := doc[strings.Index(doc, "function pictureOf(elm)"):]
	if !strings.Contains(doc, "var MAX_PICTURE_PX = 2000;") {
		t.Fatalf("a picture keeps the rasterizer's 2,000px-a-side cap: %s", drawable)
	}
	if !strings.Contains(drawable, "if (w > MAX_PICTURE_PX || h > MAX_PICTURE_PX) return null;") {
		t.Fatalf("a picture must skip an element past that cap: %s", drawable)
	}
	picture := doc[strings.Index(doc, "function rasterizeMark(node, done)"):]
	if !strings.Contains(picture, "scale = scale / 2") {
		t.Fatalf("a picture that does not fit must be attempted smaller: %s", picture)
	}
	if !strings.Contains(picture, "if (image && image.data.length <= MAX_IMAGE_BASE64)") {
		t.Fatalf("a picture must be measured before it is sent: %s", picture)
	}
	if !strings.Contains(picture, "done(null)") {
		t.Fatalf("a picture that fails or never fits is dropped, not forced: %s", picture)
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
