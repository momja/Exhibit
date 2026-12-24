package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/momja/Jigsmith/internal/messages"
)

// get404 issues a GET and returns the recorder without asserting a status, so
// the callers below can assert on the status themselves — the point of most of
// these tests is that a 404 stayed a 404 while its body became a page.
func get404(t *testing.T, r *Router, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// Every app-origin HTML route that can 404 renders the same page, and none of
// them softened the status to 200 on the way (a styled 404 that answers 200 is
// worse than the bare text it replaced: it lies to crawlers and clients).
func TestHTMLRoutesRenderStyled404(t *testing.T) {
	r := newTestRouter(t)

	tests := []struct {
		name string
		path string
	}{
		{"unrouted path", "/nowhere"},
		{"missing artifact detail", "/artifacts/does-not-exist"},
		{"missing artifact edit", "/artifacts/does-not-exist/edit"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := get404(t, r, tc.path)
			require.Equal(t, http.StatusNotFound, w.Code)
			assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))

			page := w.Body.String()
			assert.Contains(t, page, `class="jigsmith-404__mark"`,
				"the 404 hero is the brand mark")
			assert.Contains(t, page, "Page not found")
			assert.Contains(t, page, `<link rel="stylesheet" href="`+assetURL("gallery/notfound.css")+`">`)
			// The way out is the app's real controls, not decoration: the
			// gallery link and a GET form the index already answers via ?q=.
			assert.Contains(t, page, `<form class="jigsmith-404__find" action="/" method="get">`)
			assert.Contains(t, page, `<a class="btn" href="/">`)
			// Whatever was asked for is echoed back so the reader can see the
			// typo they arrived with.
			assert.Contains(t, page, `<code>`+tc.path+`</code>`)
		})
	}
}

// The hero is an image, so its styles and filter id stay out of the page, and it
// is the page's only motion.
func TestNotFoundHeroIsTheAnimatedMarkAsAnImage(t *testing.T) {
	page, err := renderNotFoundPage(messages.EnglishUS, "/nowhere", "folio")
	require.NoError(t, err)

	// html/template escapes the data URI's '+' as &#43; in the attribute, same
	// as it already does for the favicon link — the browser decodes it back.
	hero := strings.ReplaceAll(animatedMarkDataURI, "+", "&#43;")
	assert.Contains(t, page, `<img class="jigsmith-404__mark" src="`+hero+`"`)
	assert.NotContains(t, page, "@keyframes")
	assert.Contains(t, animatedMarkSVG, "@media (prefers-reduced-motion: reduce)")
	assert.NotContains(t, galleryAsset(t, newTestRouter(t), "/assets/gallery/notfound.css"), "animation")
}

// The requested path is attacker-controlled URL text. It reaches the template
// as a value, so html/template escapes it; this pins that it is never emitted
// raw, whatever a future edit does to the markup around it.
func TestNotFoundEscapesRequestedPath(t *testing.T) {
	r := newTestRouter(t)

	w := get404(t, r, "/%3Cscript%3Ealert(1)%3C/script%3E")
	require.Equal(t, http.StatusNotFound, w.Code)

	page := w.Body.String()
	assert.NotContains(t, page, "<script>alert(1)</script>")
	assert.Contains(t, page, "&lt;script&gt;alert(1)&lt;/script&gt;")
}

// /api/* has JSON and text clients; a page in the body would be a breaking
// change for them. chi copies the not-found handler into every subrouter, so
// this covers both a bad top-level API path and one under a registered route.
func TestAPI404sStayPlain(t *testing.T) {
	r := newTestRouter(t)

	for _, path := range []string{"/api/nope", "/api/artifacts/abc/nope"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest("GET", path, nil)
			req.Header.Set("Authorization", authHeader())
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, http.StatusNotFound, w.Code)
			assert.Equal(t, "404 page not found\n", w.Body.String())
			assert.NotContains(t, w.Body.String(), "jigsmith-404")
		})
	}
}
