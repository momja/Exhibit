package api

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

func TestSharedThemeOnGalleryPages(t *testing.T) {
	in := newTwoOwnerInstance(t)
	req := httptest.NewRequest(http.MethodPost, "/api/library/look", strings.NewReader("library-look=iris"))
	req.AddCookie(in.cookieTwo)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	in.ro.ServeHTTP(w, req)
	require.Equal(t, http.StatusSeeOther, w.Code)
	cookieOne := sessionCookieFor(t, in.ro.cfg.Store, in.ownerOne, "theme-owner-one")
	for _, path := range []string{"/", "/search", "/activity", "/shared", "/settings"} {
		for _, tc := range []struct {
			session *http.Cookie
			theme   string
		}{{in.cookieTwo, "iris"}, {cookieOne, "folio"}} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.AddCookie(tc.session)
			req.AddCookie(&http.Cookie{Name: "exhibit_gallery_theme", Value: "studio"})
			w := httptest.NewRecorder()
			in.ro.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code)
			assert.Contains(t, w.Body.String(), `<html lang="en" data-gallery-theme="`+tc.theme+`">`, path)
		}
	}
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
