package portableui

import (
	"strings"

	"github.com/momja/Exhibit/internal/store"
	"golang.org/x/net/html"
)

// HasUI reports whether body opts into the design system: some element
// carries the exact Class token in its class attribute. The document is
// tokenized rather than searched, so Class inside a comment, a script or
// style string, or a longer token such as exhibit-ui-v2, is not an opt-in —
// unknown versions pass through untouched.
func HasUI(body string) bool {
	z := html.NewTokenizer(strings.NewReader(body))
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return false
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		more := true
		for more {
			var k, v []byte
			k, v, more = z.TagAttr()
			if strings.EqualFold(string(k), "class") {
				for _, field := range strings.Fields(string(v)) {
					if field == Class {
						return true
					}
				}
			}
		}
	}
}

// StyleElement wraps css in the single element Inject adds to a document.
// data-look names the resolved look for debugging and tests; data-exhibit-ui
// carries the vocabulary version so a future v2 can coexist with v1.
func StyleElement(look, css string) string {
	version := strings.TrimPrefix(Class, "exhibit-ui-")
	return `<style data-exhibit-ui="` + version + `" data-look="` + look + `">` + "\n" + css + "\n</style>"
}

// Inject returns body with the look's stylesheet applied, or body unchanged
// when it does not opt in or css is empty. The style element goes at the
// very top of <head> — ahead of the render preamble, the relay and manifest
// scripts, and any author styles — so the preamble keeps its first-script
// guarantee and equal-specificity author rules still win by order, with the
// stylesheet's own layer beneath unlayered author CSS either way.
//
// Only the one element is added; every other byte is preserved, so legacy
// documents and author markup survive untouched.
func Inject(body, look, css string) string {
	if css == "" || !HasUI(body) {
		return body
	}
	look = displayLook(look)
	element := StyleElement(look, css)
	if at, ok := headContentStart(body); ok {
		return body[:at] + element + "\n" + body[at:]
	}
	if at, ok := headEndStart(body); ok {
		return body[:at] + element + "\n" + body[at:]
	}
	return insertAboveBody(body, element)
}

// Apply detects the opt-in class and injects the resolved look's
// stylesheet: the artifact's override, then the owner's library default,
// then built-in Folio (store.ResolveLook). Unmarked documents come back
// byte-identical, whatever the settings hold.
//
// The stylesheet itself comes from Styles (one structural stylesheet whose
// variables carry the look, under 8 KB per document, scoped to the opt-in
// markup with color-scheme on document roots and the widget canvas left
// transparent).
func Apply(body, artifactLook, libraryLook string) string {
	if !HasUI(body) {
		return body
	}
	resolved := store.ResolveLook(artifactLook, libraryLook)
	return Inject(body, resolved, Styles(resolved))
}

// displayLook mirrors Styles' fallback for the data-look attribute, so the
// marker always names the stylesheet the document actually carries.
func displayLook(look string) string {
	if strings.EqualFold(strings.TrimSpace(look), LookStudio) {
		return LookStudio
	}
	return LookFolio
}

// headContentStart returns the offset just past the document's <head> start
// tag, attributes and all. A head start tag after the body has begun is
// ignored by browsers, and so is ignored here.
func headContentStart(body string) (int, bool) {
	z := html.NewTokenizer(strings.NewReader(body))
	offset := 0
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return 0, false
		}
		offset += len(z.Raw())
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		switch name, _ := z.TagName(); string(name) {
		case "head":
			return offset, true
		case "body":
			return 0, false
		}
	}
}

// headEndStart returns the offset at which the document's </head> end tag
// begins, for documents whose head was never opened explicitly.
func headEndStart(body string) (int, bool) {
	z := html.NewTokenizer(strings.NewReader(body))
	offset := 0
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return 0, false
		}
		raw := len(z.Raw())
		if tt == html.EndTagToken {
			if name, _ := z.TagName(); string(name) == "head" {
				return offset, true
			}
		}
		if tt == html.StartTagToken {
			if name, _ := z.TagName(); string(name) == "body" {
				return 0, false
			}
		}
		offset += raw
	}
}

// insertAboveBody places the style element where the parser opens an
// implicit head — past the doctype and the <html> start tag — or prepends
// it to a fragment with no document declaration at all. Never before the
// doctype, which would drop the document into quirks mode.
func insertAboveBody(body, element string) string {
	z := html.NewTokenizer(strings.NewReader(body))
	offset, insert := 0, -1
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		raw := len(z.Raw())
		switch tt {
		case html.DoctypeToken:
			insert = offset + raw
		case html.StartTagToken, html.SelfClosingTagToken:
			if name, _ := z.TagName(); string(name) == "html" {
				insert = offset + raw
			}
		}
		offset += raw
	}
	if insert < 0 {
		return element + "\n" + body
	}
	return body[:insert] + "\n" + element + body[insert:]
}
