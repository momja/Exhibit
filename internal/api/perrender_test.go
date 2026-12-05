package api

import "regexp"

// Two values on a rendered page are per-render by design: the cache-busting
// stamp and the minted render token. Tests that compare two renders of the same
// artifact — a gallery grid before and after a filter, a page against its own
// htmx fragment — blank both so the comparison is about markup.
//
// These lived in agent_preview_test.go, which went with the agent workspace page
// (Exh-xj41). They were never about that page: the stamp is av-6m3e's answer to a
// browser that never re-requests an unchanged iframe src, and the token is
// av-c5aq's render credential, and both are on the artifact page and the gallery
// grid. Moving them here keeps the comparisons that depend on them.
var (
	// The stamp trails the token in an href/src attribute, where html/template
	// escapes the separating '&' — so both spellings have to match.
	stampPattern = regexp.MustCompile(`(?:\?|&amp;|&)r=\d+`)
	// A render token is "o=<owner>.e=<exp>.<base64url mac>" (rendertoken), and
	// every part of it moves between renders. The whole parameter value is
	// blanked rather than its fields matched one by one: the claim set grows
	// (av-6axy), and a pattern widened claim by claim would quietly stop
	// matching one day — leaving two live tokens in the compared strings and a
	// test that passes or fails on the clock.
	tokenPattern = regexp.MustCompile(`(\?|&amp;|&)t=[^"'\s&]+`)
)

// stripToken blanks the render token so two URLs compare on everything else.
func stripToken(s string) string { return tokenPattern.ReplaceAllString(s, "${1}t=TOKEN") }

// normalizePerRender blanks both values that are per-render by design — the
// cache-busting stamp and the minted render token — so two renders of the same
// artifact compare equal on the markup that is supposed to be identical.
func normalizePerRender(s string) string {
	return stripToken(stampPattern.ReplaceAllString(s, "&r=STAMP"))
}
