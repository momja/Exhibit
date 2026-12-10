package api

// Browser gallery appearance pilot (mct-4egj): the host-only cookie, the
// Settings endpoint, the server prepaint, and Studio contrast.
import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/momja/Exhibit/internal/tile"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseGalleryTheme(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		want   galleryTheme
	}{
		{"absent is Folio", nil, "folio"},
		{"folio", &http.Cookie{Name: galleryThemeCookieName, Value: "folio"}, "folio"},
		{"studio", &http.Cookie{Name: galleryThemeCookieName, Value: "studio"}, "studio"},
		{"unknown is Folio", &http.Cookie{Name: galleryThemeCookieName, Value: "poster"}, "folio"},
		{"case-insensitive cookie", &http.Cookie{Name: galleryThemeCookieName, Value: "IRIS"}, "iris"},
		{"empty is Folio", &http.Cookie{Name: galleryThemeCookieName, Value: ""}, "folio"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.cookie != nil {
				req.AddCookie(tc.cookie)
			}
			assert.Equal(t, tc.want, parseGalleryTheme(req))
		})
	}
}

// The endpoint stores the viewer's choice and nothing else: a preference, not
// a credential. The server reads it on navigation and scopes it to the app host.
func TestSetGalleryThemeEndpoint(t *testing.T) {
	in := newTwoOwnerInstance(t)

	post := func(body, contentType string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/gallery-theme", strings.NewReader(body))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		in.ro.ServeHTTP(w, req)
		return w
	}
	cookiesOf := func(w *httptest.ResponseRecorder) map[string]*http.Cookie {
		out := map[string]*http.Cookie{}
		for _, c := range w.Result().Cookies() {
			out[c.Name] = c
		}
		return out
	}

	w := post(`{"theme":"studio"}`, "application/json", in.cookieTwo)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	set, ok := cookiesOf(w)[galleryThemeCookieName]
	require.True(t, ok, "the endpoint must set the theme cookie")
	assert.Equal(t, "studio", set.Value)
	assert.Equal(t, "/", set.Path)
	assert.Empty(t, set.Domain, "host-only: never scoped widely enough to reach the render origin")
	assert.True(t, set.HttpOnly)
	assert.Equal(t, http.SameSiteLaxMode, set.SameSite)
	assert.Positive(t, set.MaxAge)

	w = post(`{"theme":"poster"}`, "application/json", in.cookieTwo)
	assert.Equal(t, http.StatusBadRequest, w.Code, "unknown values are refused, not folded")

	w = post(`{"theme":"folio"}`, "application/json", in.cookieTwo)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	assert.Equal(t, "folio", cookiesOf(w)[galleryThemeCookieName].Value)

	w = post(`{"theme":"studio"}`, "application/json", nil)
	assert.Equal(t, http.StatusUnauthorized, w.Code, "a preference write still takes a resolved viewer")

	// The no-script path: a form post stores the choice and lands back on
	// Settings, where the server-rendered radios show it.
	w = post("theme=studio", "application/x-www-form-urlencoded", in.cookieTwo)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	assert.Equal(t, "/settings", w.Header().Get("Location"))
	assert.Equal(t, "studio", cookiesOf(w)[galleryThemeCookieName].Value)
}

// The server paints the gallery and Settings with the theme from the cookie.
func TestGalleryPagesPrepaintViewerTheme(t *testing.T) {
	ro := newTestRouter(t)
	seedGalleryArtifacts(t, ro, 1)

	get := func(path string, themeCookie *string) string {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if themeCookie != nil {
			req.AddCookie(&http.Cookie{Name: galleryThemeCookieName, Value: *themeCookie})
		}
		w := httptest.NewRecorder()
		ro.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, path)
		return w.Body.String()
	}
	studio := "studio"

	for _, path := range []string{"/", "/search", "/shared", "/activity", "/settings"} {
		pageSheet := "gallery/index.css"
		if path == "/settings" {
			pageSheet = "gallery/settings.css"
		}
		folio := get(path, nil)
		assert.Contains(t, folio, `<html lang="en" data-gallery-theme="folio">`, path)
		assert.Contains(t, folio, `href="`+assetURL("gallery/themes.css")+`"`, path)
		assert.NotContains(t, folio, "document.cookie", path)
		assert.Contains(t, folio, `href="`+assetURL(pageSheet)+`"`, path)

		themed := get(path, &studio)
		assert.Contains(t, themed, `<html lang="en" data-gallery-theme="studio">`, path)
		assert.Contains(t, themed, `href="`+assetURL("gallery/themes.css")+`"`, path)
	}

	// Unknown cookie values never select a missing look.
	poster := "poster"
	assert.Contains(t, get("/", &poster), `<html lang="en" data-gallery-theme="folio">`)

	// Scope pin: the pilot stops at gallery pages and Settings.
	assert.NotContains(t, getPage(t, ro, "/new"), "gallery/themes.css")
}

// Settings renders a native radio for each gallery theme and a live save status.
func TestSettingsAppearanceControl(t *testing.T) {
	ro := newTestRouter(t)
	page := getPage(t, ro, "/settings")
	assert.Contains(t, page, `data-controller="gallery-theme"`)
	assert.Contains(t, page, `name="theme" value="folio" checked`)
	for _, choice := range themeChoices() {
		assert.Contains(t, page, `name="theme" value="`+choice.ID+`"`)
	}
	assert.Contains(t, page, `data-gallery-theme-target="option" data-action="change->gallery-theme#change"`)
	assert.Contains(t, page, `data-gallery-theme-target="status"`)
	assert.Contains(t, page, "Enable JavaScript to save appearance")
	assert.NotContains(t, page, ">Save appearance</button>")

	in := newTwoOwnerInstance(t)
	req := httptest.NewRequest(http.MethodGet, "/settings", nil)
	req.AddCookie(in.cookieTwo)
	w := httptest.NewRecorder()
	in.ro.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), ">Save appearance</button>")
	assert.NotContains(t, w.Body.String(), "Enable JavaScript to save appearance")
}

// Resolve each theme's light declarations over the base tokens, then apply its
// dark overrides. The browser test checks that switching schemes activates them.
func galleryPalette(t *testing.T, css, look string) (map[string]string, map[string]string) {
	t.Helper()
	light, dark := parseTokens(t)
	if look == "folio" {
		return light, dark
	}
	selector := regexp.QuoteMeta(`:root[data-gallery-theme="` + look + `"]`)
	rule := regexp.MustCompile(selector + `[^{}]*\{([^{}]*)\}`)
	blocks := rule.FindAllStringSubmatch(css, -1)
	require.Len(t, blocks, 2, "light and dark palettes for %s", look)
	for _, decl := range tokenDecl.FindAllStringSubmatch(blocks[0][1], -1) {
		light[decl[1]] = strings.TrimSpace(decl[2])
		dark[decl[1]] = light[decl[1]]
	}
	for _, decl := range tokenDecl.FindAllStringSubmatch(blocks[1][1], -1) {
		dark[decl[1]] = strings.TrimSpace(decl[2])
	}
	return light, dark
}

func TestGalleryThemeContrast(t *testing.T) {
	raw, err := os.ReadFile("../../web/gallery/themes.css")
	require.NoError(t, err)
	css := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(raw), "")
	for _, choice := range themeChoices() {
		light, dark := galleryPalette(t, css, choice.ID)
		for mode, tokens := range map[string]map[string]string{"light": light, "dark": dark} {
			t.Run(choice.ID+"/"+mode, func(t *testing.T) {
				for _, pair := range paletteTextPairs {
					ratio := contrastRatio(resolveToken(t, tokens, pair.ink), resolveToken(t, tokens, pair.surface))
					assert.GreaterOrEqual(t, ratio, pair.min, "%s on %s", pair.ink, pair.surface)
				}
				hover := contrastRatio(resolveToken(t, tokens, "brand-blue"), resolveToken(t, tokens, "brand-blue-hover"))
				assert.GreaterOrEqual(t, hover, minHoverStep, "primary action hover")
				inkS, inkL := tileSL(t, tokens, "tile-mono-ink")
				fillS, fillL := tileSL(t, tokens, "tile-mono-fill")
				for _, hue := range tile.Palette {
					ratio := contrastRatio(hslToLinearRGB(float64(hue), inkS, inkL), hslToLinearRGB(float64(hue), fillS, fillL))
					assert.GreaterOrEqual(t, ratio, 4.8, "tile hue %d", hue)
				}
			})
		}
	}
}
