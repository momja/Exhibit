package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/portableui"
	"github.com/momja/Exhibit/internal/store"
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
	for _, path := range []string{"/", "/search", "/activity", "/shared", "/settings", "/new", "/connections"} {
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
			assertThemedPage(t, w.Body.String(), tc.theme, path)
		}
	}
}

// A recipient uses their own theme in the gallery and the owner's theme
// inside the artifact. The owner gets the same palette when editing it.
func TestArtifactChromeResolvesOwnerTheme(t *testing.T) {
	in := newGrantedInstance(t)
	st := in.ro.cfg.Store
	require.NoError(t, st.SetLibraryLook(t.Context(), store.OwnerID(in.ownerOne), "grove"))
	require.NoError(t, st.SetLibraryLook(t.Context(), store.OwnerID(in.ownerTwo), "tide"))
	path := "/artifacts/" + in.granted
	marked := "marked-source"
	require.NoError(t, in.ro.cfg.Blob.Put(t.Context(), marked, strings.NewReader(portableMarkedExportBody)))
	for _, tc := range []struct{ source, override, effective string }{
		{"", "iris", "grove"}, // The original source doesn't support themes.
		{marked, "iris", "iris"},
		{"", "", "grove"},
	} {
		if tc.source != "" {
			_, err := st.CommitVersion(t.Context(), in.ownerOne, in.granted, store.VersionChange{BodyBlobID: &tc.source})
			require.NoError(t, err)
		}
		require.NoError(t, st.UpdateArtifact(t.Context(), in.ownerOne, in.granted, map[string]any{"look": tc.override}))
		for _, page := range []struct {
			path   string
			cookie *http.Cookie
		}{{path, in.cookieOne}, {path, in.cookieTwo}, {path + "/edit", in.cookieOne}} {
			w := in.get(t, page.path, page.cookie)
			require.Equal(t, http.StatusOK, w.Code)
			assertThemedPage(t, w.Body.String(), tc.effective, page.path)
		}
	}
}

func TestNotFoundUsesViewerTheme(t *testing.T) {
	in := newTwoOwnerInstance(t)
	require.NoError(t, in.ro.cfg.Store.SetLibraryLook(t.Context(), store.OwnerID(in.ownerTwo), "tide"))
	for _, path := range []string{"/no-such-page", "/artifacts/" + in.artifactOne} {
		w := in.get(t, path, in.cookieTwo)
		require.Equal(t, http.StatusNotFound, w.Code)
		assertThemedPage(t, w.Body.String(), "tide", path)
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
	blocks = slices.DeleteFunc(blocks, func(block []string) bool { return !strings.Contains(block[1], "--color-ground:") })
	require.Len(t, blocks, 2, "light and dark color palettes for %s", look)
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
	for _, choice := range themeChoices(messages.EnglishUS) {
		light, dark := galleryPalette(t, css, choice.ID)
		chrome := portableui.Chrome(choice.ID)
		assert.Equal(t, light["--color-ground"], chrome.Light)
		assert.Equal(t, dark["--color-ground"], chrome.Dark)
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
