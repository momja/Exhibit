package portableui

import (
	"strings"
	"testing"
)

// ASCII whitespace alone separates the opt-in token: NBSP (U+00A0) is not a
// separator per HTML, so strings.Fields over-detects. These are the cases
// the old splitter got wrong.
func TestHasUIUsesASCIIWhitespaceOnly(t *testing.T) {
	ascii := []string{
		`<div class="a jigsmith-ui-v1">space</div>`,
		"<div class=\"a\tjigsmith-ui-v1\">tab</div>",
		"<div class=\"a\njigsmith-ui-v1\">lf</div>",
		"<div class=\"a\rjigsmith-ui-v1\">cr</div>",
		"<div class=\"a\fjigsmith-ui-v1\">ff</div>",
		`<div class="  jigsmith-ui-v1  ">padded</div>`,
	}
	for _, body := range ascii {
		if !HasUI(body) {
			t.Errorf("HasUI(%q) = false, want true (ASCII whitespace separates)", body)
		}
	}
	nbsp := []string{
		"<div class=\"a\xc2\xa0jigsmith-ui-v1\">nbsp is not a separator</div>",
		"<div class=\"jigsmith-ui-v1\xc2\xa0\">trailing nbsp is part of the token</div>",
		"<div class=\"\xc2\xa0jigsmith-ui-v1\">leading nbsp is part of the token</div>",
	}
	for _, body := range nbsp {
		if HasUI(body) {
			t.Errorf("HasUI(%q) = true, want false (NBSP must not separate)", body)
		}
	}
}

// Reimporting a previously exported file must leave exactly one current
// generated style: stale data-jigsmith-ui blocks go, author CSS stays byte
// for byte, and the new look wins regardless of how many old blocks there
// were or which look they named.
func TestReimportKeepsExactlyOneCurrentStyle(t *testing.T) {
	const author = `.author{color:blue}`
	staleFolio := styleElement(LookFolio, "/* stale folio */")
	staleStudio := styleElement(LookStudio, "/* stale studio */")
	body := `<!DOCTYPE html><html><head><meta charset="utf-8">` + staleFolio + `<style>` + author + `</style>` + staleStudio + `</head><body><section class="jigsmith-ui-v1"><h1>hi</h1></section></body></html>`

	got := Apply(body, LookStudio, LookFolio)
	if n := strings.Count(got, "data-jigsmith-ui"); n != 1 {
		t.Fatalf("reimport must leave exactly one generated style, got %d:\n%s", n, got)
	}
	if !strings.Contains(got, `data-look="studio"`) {
		t.Fatalf("current look must win over stale blocks:\n%s", got)
	}
	if strings.Contains(got, "stale folio") || strings.Contains(got, "stale studio") {
		t.Fatalf("stale styles must be removed:\n%s", got)
	}
	if !strings.Contains(got, author) {
		t.Fatalf("author CSS must survive the reimport:\n%s", got)
	}
	if !strings.Contains(got, Styles(LookStudio)) {
		t.Fatalf("current stylesheet must be embedded:\n%s", got)
	}
	// Idempotent: exporting the export changes nothing but bytes already there.
	again := Apply(got, LookStudio, LookFolio)
	if strings.Count(again, "data-jigsmith-ui") != 1 {
		t.Fatalf("second apply must still leave one style:\n%s", again)
	}
	if again != got {
		t.Fatalf("re-apply with the same look must be stable:\n%s\n---\n%s", got, again)
	}
}

// The generated stylesheet is kilobytes; on file:// there is no Content-Type
// header, so a <meta charset> pushed past the first 1024 bytes mis-decodes.
// It must stay first: the element goes after the charset declaration, never
// ahead of it.
func TestGeneratedStyleStaysAfterCharset(t *testing.T) {
	for _, meta := range []string{
		`<meta charset="utf-8">`,
		`<meta CHARSET="UTF-8">`,
		`<meta http-equiv="Content-Type" content="text/html; charset=utf-8">`,
	} {
		body := `<!DOCTYPE html><html><head>` + meta + `<style>.author{color:blue}</style></head><body><section class="jigsmith-ui-v1">x</section></body></html>`
		got := Inject(body, LookFolio, ":root{}")
		metaAt := strings.Index(strings.ToLower(got), "charset")
		styleAt := strings.Index(got, "data-jigsmith-ui")
		if metaAt < 0 || styleAt < 0 || !(metaAt < styleAt) {
			t.Fatalf("style must follow the charset declaration (%q):\n%s", meta, got)
		}
		if metaAt > 1024 {
			t.Fatalf("charset declaration left the sniff window (%q at %d):\n%s", meta, metaAt, got)
		}
	}
}

// Author head content keeps its bytes and its order around the injected
// element: author styles still win ties through the cascade layer, and links
// are never rewritten.
func TestAuthorHeadSurvivesAroundTheInjection(t *testing.T) {
	const authorStyle = `<style>.author{color:blue}</style>`
	const authorLink = `<link rel="stylesheet" href="/a.css">`
	body := `<!DOCTYPE html><html><head><meta charset="utf-8">` + authorStyle + authorLink + `</head><body><section class="jigsmith-ui-v1">x</section></body></html>`
	got := Inject(body, LookFolio, ":root{}")
	if !strings.Contains(got, authorStyle) || !strings.Contains(got, authorLink) {
		t.Fatalf("author head must survive byte-for-byte:\n%s", got)
	}
	styleAt := strings.Index(got, "data-jigsmith-ui")
	authorAt := strings.Index(got, ".author")
	linkAt := strings.Index(got, "<link")
	if !(styleAt < authorAt && styleAt < linkAt) {
		t.Fatalf("generated style must precede author styles so they win ties:\n%s", got)
	}
}

func TestStylesheetStaysOutsideNestedHeadTemplates(t *testing.T) {
	const charset = `<meta charset="utf-8">`
	const templates = `<template><template><meta charset="utf-8"></template><meta http-equiv="content-type" content="text/html; charset=utf-8"></template>`
	body := `<html><head>` + charset + templates + `</head><body class="jigsmith-ui-v1"></body></html>`
	got := Inject(body, LookFolio, ":root{}")
	if !strings.Contains(got, charset+styleElement(LookFolio, ":root{}")+"\n"+templates) {
		t.Fatalf("stylesheet must follow the document charset and precede the inert templates: %s", got)
	}
}

func TestDocumentCharsetAfterTemplate(t *testing.T) {
	const charset = `<meta charset=utf-8>`
	for _, inert := range []string{
		`<template><svg><template/></svg></template>`,
		`<template><math><template/></math></template>`,
		`<template><svg><foreignObject><template/><meta charset=bogus></template></foreignObject></svg></template>`,
		`<template><template/><meta charset=bogus></template></template>`,
	} {
		body := "<!doctype html>" + inert + charset + `<body class=jigsmith-ui-v1>café`
		got := Inject(body, LookFolio, Styles(LookFolio))
		if !strings.HasPrefix(got, "<!doctype html>"+inert+charset+"<style ") {
			t.Errorf("stylesheet misplaced after %s", inert)
		}
	}
}
