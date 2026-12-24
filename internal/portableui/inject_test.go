package portableui

import (
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/store"
)

func TestHasUIDetectsTheExactToken(t *testing.T) {
	marked := []string{
		`<section class="jigsmith-ui-v1">x</section>`,
		`<body class="lede jigsmith-ui-v1">x</body>`,
		`<html><head></head><body class="jigsmith-ui-v1"><p>hi</p></body></html>`,
		`<div CLASS="jigsmith-ui-v1">attr names are case-insensitive</div>`,
		`<div class='jigsmith-ui-v1'>single quotes</div>`,
		`<div class=jigsmith-ui-v1>unquoted</div>`,
		`<div class="a&#32;jigsmith-ui-v1">entity-decoded space</div>`,
		"<div\n\tclass=\"jigsmith-ui-v1\">whitespace around name</div>",
		`<figure class="jigsmith-ui-v1"/>self-closing`,
	}
	for _, body := range marked {
		if !HasUI(body) {
			t.Errorf("HasUI(%q) = false, want true", body)
		}
	}
}

func TestHasUIIgnoresNonOptIns(t *testing.T) {
	unmarked := []string{
		`<section class="jigsmith-ui-v2">unknown versions pass through</section>`,
		`<section class="my-jigsmith-ui-v1">longer tokens are not the token</section>`,
		`<section class="jigsmith-ui-v10">prefixes are not the token</section>`,
		`<!-- <div class="jigsmith-ui-v1"> -->a comment is not markup</section>`,
		`<script>var s = '<div class="jigsmith-ui-v1">';</script>a string is not markup`,
		`<style>.jigsmith-ui-v1 { color: red; }</style>a selector is not markup`,
		`<header class="jigsmith-ui-v1x">nope</header>`,
		`<p>jigsmith-ui-v1 as bare text is not markup</p>`,
		`<p class="">empty</p>`,
		`<p>no class at all</p>`,
		``,
	}
	for _, body := range unmarked {
		if HasUI(body) {
			t.Errorf("HasUI(%q) = true, want false", body)
		}
	}
}

func TestInjectAddsExactlyOneStyleElement(t *testing.T) {
	const css = ":root{--ex-ink:#111}"
	body := `<!DOCTYPE html><html><head><meta charset="utf-8"><style>.author{color:blue}</style></head><body class="jigsmith-ui-v1"><p>hi</p></body></html>`
	got := Inject(body, LookStudio, css)
	if !strings.Contains(got, `<style data-jigsmith-ui="v1" data-look="studio">`+"\n"+css+"\n</style>") {
		t.Fatalf("injected element missing or malformed:\n%s", got)
	}
	// Everything else is preserved: strip the one element and the body is back.
	stripped := strings.Replace(got, `<style data-jigsmith-ui="v1" data-look="studio">`+"\n"+css+"\n</style>\n", "", 1)
	if stripped != body {
		t.Fatalf("injection rewrote author bytes:\n%s", stripped)
	}
}

func TestInjectOrdersStyleBeforeAuthorStyles(t *testing.T) {
	const css = ":root{}"
	body := `<html><head><style>.author{color:blue}</style><link rel="stylesheet" href="/a.css"></head><body class="jigsmith-ui-v1">x</body></html>`
	got := Inject(body, LookFolio, css)
	styleAt := strings.Index(got, "data-jigsmith-ui")
	authorAt := strings.Index(got, ".author")
	linkAt := strings.Index(got, "<link")
	if styleAt < 0 || !(styleAt < authorAt && styleAt < linkAt) {
		t.Fatalf("portable style must precede author styles so they win ties:\n%s", got)
	}
}

func TestInjectKeepsTheDoctypeFirst(t *testing.T) {
	const css = ":root{}"
	for _, body := range []string{
		`<!DOCTYPE html><html><body class="jigsmith-ui-v1">x</body></html>`,
		"<!DOCTYPE html>\n<html><head></head><body><section class=\"jigsmith-ui-v1\">x</section></body></html>",
	} {
		got := Inject(body, LookFolio, css)
		if !strings.HasPrefix(got, "<!DOCTYPE html>") {
			t.Fatalf("doctype must stay first (quirks mode otherwise):\n%s", got)
		}
		if !strings.Contains(got, "data-jigsmith-ui") {
			t.Fatalf("style element missing:\n%s", got)
		}
	}
}

func TestInjectHandlesHeadlessDocuments(t *testing.T) {
	const css = ":root{}"
	// A fragment with no document declaration: prepend is safe.
	frag := `<section class="jigsmith-ui-v1">x</section>`
	if got := Inject(frag, LookFolio, css); !strings.HasPrefix(got, "<style data-jigsmith-ui") {
		t.Fatalf("fragment injection must prepend:\n%s", got)
	}
	// An explicit </head> with no <head>: insert before the end tag.
	weird := `<html></head><body class="jigsmith-ui-v1">x</body></html>`
	if got := Inject(weird, LookFolio, css); !strings.Contains(got, "<style data-jigsmith-ui") {
		t.Fatalf("headless injection lost the element:\n%s", got)
	}
}

func TestInjectLeavesUnmarkedDocumentsByteIdentical(t *testing.T) {
	bodies := []string{
		`<!DOCTYPE html><html><head><script>var s = "jigsmith-ui-v1";</script></head><body><p>legacy</p></body></html>`,
		`<html><head></head><body class="jigsmith-ui-v2">next version</body></html>`,
		`<html><head></head><body>plain</body></html>`,
		``,
	}
	for _, body := range bodies {
		if got := Inject(body, LookStudio, ":root{}"); got != body {
			t.Errorf("unmarked document must be byte-identical, got:\n%s", got)
		}
		if got := Apply(body, LookStudio, LookStudio); got != body {
			t.Errorf("Apply on unmarked document must be byte-identical, got:\n%s", got)
		}
	}
}

func TestInjectWithEmptyCSSIsANoOp(t *testing.T) {
	body := `<html><head></head><body class="jigsmith-ui-v1">x</body></html>`
	if got := Inject(body, LookFolio, ""); got != body {
		t.Fatalf("empty css must not add markup:\n%s", got)
	}
}

func TestApplyResolvesLookThenInjects(t *testing.T) {
	body := `<html><head></head><body class="jigsmith-ui-v1">x</body></html>`
	// Styles resolves unknown to folio, so resolution is observable through
	// the data-look marker and the embedded tokens.
	if got := Apply(body, "studio", "folio"); !strings.Contains(got, `data-look="studio"`) {
		t.Fatalf("artifact override must win:\n%s", got)
	}
	if got := Apply(body, "", "studio"); !strings.Contains(got, `data-look="studio"`) {
		t.Fatalf("library default must fill an empty override:\n%s", got)
	}
	if got := Apply(body, "", ""); !strings.Contains(got, `data-look="folio"`) {
		t.Fatalf("empty settings must inherit folio:\n%s", got)
	}
	if got, want := Apply(body, "studio", "folio"), Styles("studio"); !strings.Contains(got, want) {
		t.Fatalf("Apply must embed the resolved look's stylesheet")
	}
}

func HasUI(body string) bool { _, _, marked, _ := scanDocument(body); return marked }
func Inject(body, look, css string) string {
	if css == "" {
		return body
	}
	return rewrite(body, func() string { return styleElement(look, css) })
}
func Apply(body, artifactLook, libraryLook string) string {
	look := store.ResolveLook(artifactLook, libraryLook)
	return Inject(body, look, Styles(look))
}
