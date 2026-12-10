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
		{"absent is Folio", nil, galleryThemeFolio},
		{"folio", &http.Cookie{Name: galleryThemeCookieName, Value: "folio"}, galleryThemeFolio},
		{"studio", &http.Cookie{Name: galleryThemeCookieName, Value: "studio"}, galleryThemeStudio},
		{"unknown is Folio", &http.Cookie{Name: galleryThemeCookieName, Value: "poster"}, galleryThemeFolio},
		{"empty is Folio", &http.Cookie{Name: galleryThemeCookieName, Value: ""}, galleryThemeFolio},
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

// The Settings appearance control is the pilot's only writer: two native
// radios naming the two looks, wired to the controller, with a live status.
func TestSettingsAppearanceControl(t *testing.T) {
	ro := newTestRouter(t)
	page := getPage(t, ro, "/settings")
	assert.Contains(t, page, `data-controller="gallery-theme"`)
	assert.Contains(t, page, `name="theme" value="folio" checked`)
	assert.Contains(t, page, `name="theme" value="studio"`)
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

// Studio's effective tokens are Folio's layered with the pilot sheet's
// overrides, in both schemes. Every pair the Folio test holds to AA must
// hold for Studio too — the sheet only redefines color and type tokens, so
// the same list is the same promise.
var studioRootDecl = regexp.MustCompile(`:root\[data-gallery-theme="studio"\]\{([^}]*)\}`)

func studioTokens(t *testing.T) (light, dark map[string]string) {
	t.Helper()
	light, dark = parseTokens(t)
	raw, err := os.ReadFile("../../web/gallery/themes.css")
	require.NoError(t, err)
	css := string(raw)
	at := strings.Index(css, "@media (prefers-color-scheme:dark){")
	require.Positive(t, at, "themes.css must keep its single dark block")
	comment := regexp.MustCompile(`(?s)/\*.*?\*/`)
	for _, loc := range studioRootDecl.FindAllStringSubmatchIndex(css, -1) {
		block := comment.ReplaceAllString(css[loc[2]:loc[3]], "")
		target := light
		if loc[0] > at {
			target = dark
		}
		for _, decl := range tokenDecl.FindAllStringSubmatch(block, -1) {
			target[decl[1]] = strings.TrimSpace(decl[2])
		}
	}
	require.Contains(t, light["--brand-blue"], "#1d4ed8", "the light Studio accent must apply")
	require.Contains(t, dark["--brand-blue"], "#7c9bf0", "the dark Studio accent must apply")
	return light, dark
}

func TestStudioPaletteContrastAA(t *testing.T) {
	light, dark := studioTokens(t)
	for mode, tokens := range map[string]map[string]string{"light": light, "dark": dark} {
		for _, p := range paletteTextPairs {
			ratio := contrastRatio(resolveToken(t, tokens, p.ink), resolveToken(t, tokens, p.surface))
			if ratio < p.min {
				t.Errorf("%s: %s on %s is %.2f:1, needs %.1f:1", mode, p.ink, p.surface, ratio, p.min)
			}
		}
	}
}

func TestStudioPrimaryHoverIsPerceptible(t *testing.T) {
	light, dark := studioTokens(t)
	for mode, tokens := range map[string]map[string]string{"light": light, "dark": dark} {
		ratio := contrastRatio(resolveToken(t, tokens, "brand-blue"), resolveToken(t, tokens, "brand-blue-hover"))
		if ratio < minHoverStep {
			t.Errorf("%s: studio hover fill is %.2f:1 from rest, needs %.1f:1", mode, ratio, minHoverStep)
		}
	}
}

// The monogram's letters hold AA on their plate for every palette hue in
// both Studio schemes, like Folio's. Studio keeps Folio's tile ramps, so
// this pins that the sheet never redefines them by accident.
func TestStudioTilePaletteKeepsTextContrast(t *testing.T) {
	light, dark := studioTokens(t)
	for mode, tokens := range map[string]map[string]string{"light": light, "dark": dark} {
		inkS, inkL := tileSL(t, tokens, "tile-mono-ink")
		fillS, fillL := tileSL(t, tokens, "tile-mono-fill")
		for _, hue := range tile.Palette {
			ratio := contrastRatio(hslToLinearRGB(float64(hue), inkS, inkL), hslToLinearRGB(float64(hue), fillS, fillL))
			if ratio < 4.8 {
				t.Errorf("%s: studio monogram on hue %d is %.2f:1, needs 4.8:1", mode, hue, ratio)
			}
		}
	}
}
