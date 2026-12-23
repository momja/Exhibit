package api

import (
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/portableui"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/momja/Jigsmith/internal/tile"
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
			req.AddCookie(&http.Cookie{Name: "jigsmith_gallery_theme", Value: "studio"})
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

// themesCSS returns the gallery theme sheet without its comments.
func themesCSS(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../../web/gallery/themes.css")
	require.NoError(t, err)
	return regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(raw), "")
}

func TestGalleryThemeContrast(t *testing.T) {
	css := themesCSS(t)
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

// An artifact fills most of the window with the app's chrome around it, so its
// surfaces must read as the same palette. Looks may lift them by a small step.
func TestArtifactSurfacesMatchGallery(t *testing.T) {
	const maxDistance = .045
	css := themesCSS(t)
	for _, look := range store.Looks() {
		light, dark := galleryPalette(t, css, look)
		rules := regexp.MustCompile(`:where\(\.jigsmith-ui-v1\)\{([^{}]*)\}`).FindAllStringSubmatch(portableui.LookTokens(look), -1)
		require.Len(t, rules, 2, "light and dark artifact palettes for %s", look)
		for i, gallery := range []map[string]string{light, dark} {
			artifact := map[string]string{}
			for _, decl := range tokenDecl.FindAllStringSubmatch(rules[i][1]+";", -1) {
				artifact[decl[1]] = decl[2]
			}
			for _, pair := range [][2]string{{"color-ground", "ex-surface"}, {"color-panel", "ex-surface-2"}} {
				distance := oklabDistance(resolveToken(t, gallery, pair[0]), resolveToken(t, artifact, pair[1]))
				assert.LessOrEqual(t, distance, maxDistance, "%s/%s: %s vs %s", look, []string{"light", "dark"}[i], pair[0], pair[1])
			}
		}
	}
}

// oklabDistance measures how different two linear RGB colors look, counting hue
// as well as lightness. Black and white are 1 apart.
func oklabDistance(a, b [3]float64) float64 {
	oklab := func(c [3]float64) [3]float64 {
		l := math.Cbrt(.4122214708*c[0] + .5363325363*c[1] + .0514459929*c[2])
		m := math.Cbrt(.2119034982*c[0] + .6806995451*c[1] + .1073969566*c[2])
		s := math.Cbrt(.0883024619*c[0] + .2817188376*c[1] + .6299787005*c[2])
		return [3]float64{
			.2104542553*l + .7936177850*m - .0040720468*s,
			1.9779984951*l - 2.4285922050*m + .4505937099*s,
			.0259040371*l + .7827717662*m - .8086757660*s,
		}
	}
	x, y := oklab(a), oklab(b)
	return math.Hypot(math.Hypot(x[0]-y[0], x[1]-y[1]), x[2]-y[2])
}

// The picker shows both appearances at once, so it copies a few palette values.
func TestThemePreviewsMatchPalettes(t *testing.T) {
	raw, err := os.ReadFile("../../web/gallery/theme-picker.css")
	require.NoError(t, err)
	css := themesCSS(t)
	for _, look := range store.Looks() {
		light, dark := galleryPalette(t, css, look)
		rule := regexp.MustCompile(`\.theme-preview\[data-gallery-theme="` + look + `"\]\{([^{}]*)\}`).FindStringSubmatch(string(raw))
		require.NotNil(t, rule, "%s preview", look)
		samples := map[string]string{}
		for _, decl := range tokenDecl.FindAllStringSubmatch(rule[1]+";", -1) {
			samples[decl[1]] = strings.TrimSpace(decl[2])
		}
		want := map[string]string{"--sample-paper": "--color-ground", "--sample-ink": "--color-ink", "--sample-accent": "--brand-blue", "--sample-secondary": "--color-muted"}
		if look == store.LookNightshade {
			want["--sample-secondary"], want["--sample-tertiary"] = "--color-label", "--color-link"
		}
		for sample, token := range want {
			assert.Equal(t, "light-dark("+light[token]+","+dark[token]+")", samples[sample], "%s %s", look, sample)
		}
		assert.Equal(t, light["--font-display"], samples["--sample-type"], "%s type", look)
	}
}
