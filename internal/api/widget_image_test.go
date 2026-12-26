package api

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/momja/Jigsmith/internal/render"
	"github.com/momja/Jigsmith/internal/rendertoken"
	"github.com/momja/Jigsmith/internal/store"
)

func TestGalleryWidgetImage(t *testing.T) {
	ro := newTestRouter(t)
	id := createTestArtifact(t, ro, "Calculator")
	const body = "<p>Static &amp; local</p>"
	require.Equal(t, http.StatusOK, putWidgetReq(t, ro, id, body).Code)
	require.NoError(t, ro.cfg.Store.SetState(context.Background(), 1, id, 1, "key", "PRIVATE-STATE"))
	page := getPage(t, ro, "/search")
	src := regexp.MustCompile(`class="card-widget-image" src="([^"]+)"`).FindStringSubmatch(page)
	require.Len(t, src, 2)
	src[1] = html.UnescapeString(src[1])
	assert.Contains(t, src[1], "&r=")
	assert.NotContains(t, page, "Static &amp; local")
	assert.NotContains(t, page, "card-widget-frame")
	webkit := httptest.NewRequest("GET", "/search", nil)
	webkit.Header.Set("User-Agent", "Mozilla/5.0 AppleWebKit/605.1.15 Version/18.0 Safari/605.1.15")
	response := httptest.NewRecorder()
	ro.ServeHTTP(response, webkit)
	assert.Contains(t, response.Body.String(), "card-widget-frame")
	assert.Contains(t, getPage(t, ro, "/partials/card-widget?artifact="+id), "card-widget-frame")

	request := func(target, dest, referrer string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", target, nil)
		r.Header.Set("Sec-Fetch-Dest", dest)
		r.Header.Set("Referer", referrer)
		w := httptest.NewRecorder()
		ro.RenderHandler(testRenderStore(ro)).ServeHTTP(w, r)
		return w
	}
	ref := ro.cfg.AppOrigin + "/"
	w := request(src[1], "image", ref)
	require.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), body)
	for _, forbidden := range []string{"PRIVATE-STATE", "<script", "localStorage", "postMessage"} {
		assert.NotContains(t, w.Body.String(), forbidden)
	}
	assert.Equal(t, "image/svg+xml; charset=utf-8", w.Header().Get("Content-Type"))
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Equal(t, "no-referrer", w.Header().Get("Referrer-Policy"))
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.Empty(t, w.Header().Get("Set-Cookie"))
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
	assert.Contains(t, w.Header().Get("Permissions-Policy"), "camera=()")
	assert.Equal(t, "sandbox; default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'", w.Header().Get("Content-Security-Policy"))
	for _, dest := range []string{"", "document", "iframe", "empty"} {
		assert.Equal(t, 403, request(src[1], dest, ref).Code)
	}
	for _, origin := range []string{"", "https://other.test/", ro.cfg.RenderOrigin + "/"} {
		assert.Equal(t, 403, request(src[1], "image", origin).Code)
	}
	prefix := "/w/" + id
	assert.Equal(t, 404, renderGet(t, ro, strings.Replace(src[1], "/image?", "?", 1)).Code)
	for _, token := range []string{"", ro.tokens.Mint(id, defaultOwnerID), ro.tokens.MintFor(rendertoken.WidgetImageScope(id), defaultOwnerID, -time.Minute)} {
		assert.Equal(t, 404, request(prefix+"/image?t="+token, "image", ref).Code)
	}

	// A process restart forgets the hint. The next normal render learns it
	// without a separate gallery blob read.
	ro.widgetImages = render.WidgetImages{}
	assert.Contains(t, getPage(t, ro, "/search"), "card-widget-frame")
	assert.Equal(t, 200, renderGet(t, ro, prefix+"?t="+ro.tokens.Mint(id, defaultOwnerID)).Code)
	assert.Contains(t, getPage(t, ro, "/search"), "card-widget-image")

	// The token was minted before this edit. It cannot turn new script into
	// an image or cause the render origin to reply with executable HTML.
	require.Equal(t, 200, putWidgetReq(t, ro, id, "<p>New</p><script>void 0</script>").Code)
	w = request(src[1], "image", ref)
	assert.Equal(t, 406, w.Code)
	assert.Empty(t, w.Body.String())
	assert.Contains(t, getPage(t, ro, "/search"), "card-widget-frame")
}

func TestSharedGalleryImageRefresh(t *testing.T) {
	in := newGrantedInstance(t)
	ro := in.ro
	_, err := ro.storeVersionContent(t.Context(), in.ownerOne, in.granted, "<p>Shared</p>", true,
		store.VersionChange{Provenance: store.Provenance{Origin: store.VersionEdit}})
	require.NoError(t, err)
	// A first, ordinary frame render learns the static classification.
	initial := in.get(t, "/shared", in.cookieTwo)
	credentials := renderCredentialsIn(initial.Body.String())
	require.Len(t, credentials, 1)
	require.Equal(t, 200, renderGet(t, ro, credentials[0].url).Code)
	page := in.get(t, "/shared", in.cookieTwo)
	require.Contains(t, page.Body.String(), "card-widget-image")

	refresh := func(site string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/artifacts/"+in.granted+"/widget/viewer/open", nil)
		req.AddCookie(in.cookieTwo)
		req.Header.Set("Sec-Fetch-Dest", "image")
		req.Header.Set("Sec-Fetch-Site", site)
		w := httptest.NewRecorder()
		ro.ServeHTTP(w, req)
		return w
	}
	assert.Equal(t, 403, refresh("cross-site").Code)
	w := refresh("same-origin")
	require.Equal(t, 302, w.Code)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	location, err := w.Result().Location()
	require.NoError(t, err)
	assert.Equal(t, "/w/"+in.granted+"/image", location.Path)
	claims, err := ro.tokens.Verify(location.Query().Get(rendertoken.Param), rendertoken.WidgetImageScope(in.granted))
	require.NoError(t, err)
	assert.Equal(t, in.ownerOne, claims.OwnerID)
	assert.Equal(t, in.ownerTwo, claims.ViewerID)
	require.NoError(t, ro.cfg.Store.DeleteGrant(context.Background(), in.ownerOne, in.granted, in.ownerTwo))
	assert.Equal(t, 404, refresh("same-origin").Code)
}

func TestPortableGlancesKeepTheirThemeRenderer(t *testing.T) {
	in := newGrantedInstance(t)
	const body = `<main class="jigsmith-ui-v1"><p>Shared</p></main>`
	version, err := in.ro.storeVersionContent(t.Context(), in.ownerOne, in.granted, body, true,
		store.VersionChange{Provenance: store.Provenance{Origin: store.VersionEdit}})
	require.NoError(t, err)
	in.ro.widgetImages.Observe(version.WidgetBlobID, []byte(body))
	for _, tc := range []struct {
		path   string
		cookie *http.Cookie
	}{{"/search", in.cookieOne}, {"/shared", in.cookieTwo}} {
		page := in.get(t, tc.path, tc.cookie)
		require.Contains(t, page.Body.String(), "card-widget-frame")
		credentials := renderCredentialsIn(page.Body.String())
		require.Len(t, credentials, 1)
		doc := renderGet(t, in.ro, credentials[0].url)
		require.Contains(t, doc.Body.String(), `data-jigsmith-ui="v1"`)
	}
}

func TestGalleryImageFallbackAfterAccessEnds(t *testing.T) {
	in := newGrantedInstance(t)
	require.NoError(t, in.ro.cfg.Store.DeleteGrant(t.Context(), in.ownerOne, in.granted, in.ownerTwo))
	check := func(suffix string, cookie *http.Cookie) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/artifacts/"+in.granted+suffix, nil)
		r.Header.Set("HX-Request", "true")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		in.ro.ServeHTTP(w, r)
		require.Equal(t, http.StatusNotFound, w.Code)
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		assert.Contains(t, w.Body.String(), `class="frag-error"`)
		assert.NotContains(t, w.Body.String(), "<html")
	}
	check("/widget/viewer/open", in.cookieTwo)
	_, err := in.ro.cfg.Store.DeleteArtifact(t.Context(), in.ownerOne, in.granted)
	require.NoError(t, err)
	check("/widget/open", in.cookieOne)
}
