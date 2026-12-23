package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/momja/Exhibit/internal/portableui"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/require"
)

// Read the browser's painted colors on a narrow Settings page and from the
// actual exported HTML. Switching OS appearance must repaint an open document.
func TestThemeSystemAppearanceBrowser(t *testing.T) {
	ro := newTestRouter(t)
	artifactID := postMarkedArtifact(t, ro)
	app := httptest.NewServer(ro)
	defer app.Close()
	ro.cfg.AppOrigin = app.URL
	b := newModalBrowser(t, 320)
	dir := t.TempDir()

	setScheme := func(mode string) {
		t.Helper()
		_, err := chromedp.Call(b.ctx, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
			Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: mode}},
		})
		require.NoError(t, err)
	}

	background := func(selector string) string {
		t.Helper()
		value, err := chromedp.Run(b.ctx, chromedp.Evaluate[string](fmt.Sprintf(
			"getComputedStyle(document.querySelector(%q)).backgroundColor", selector)))
		require.NoError(t, err)
		return value
	}

	elevation := func() []string {
		t.Helper()
		values, err := chromedp.Run(b.ctx, chromedp.Evaluate[[]string](`['shadow-header','shadow-card','shadow-card-hover','shadow-panel','shadow-modal','shadow-raised','shadow-sheet','overlay'].map(name => getComputedStyle(document.documentElement).getPropertyValue('--' + name).trim())`))
		require.NoError(t, err)
		return values
	}

	// Every miniature shows both appearances, whichever one the system uses.
	b.run(chromedp.Navigate(app.URL + "/settings"))
	previews := map[string]map[string]string{"light": {}, "dark": {}}
	for _, system := range []string{"light", "dark"} {
		setScheme(system)
		for _, look := range store.Looks() {
			for sample, colors := range previews {
				color := background(fmt.Sprintf("#appearance .theme-preview[data-gallery-theme=%q] .theme-sample-%s", look, sample))
				if system == "light" {
					colors[look] = color
				}
				require.Equal(t, colors[look], color, "%s %s preview must not follow the system", look, sample)
			}
		}
	}

	// The preview loop leaves the default Folio page in dark mode.
	folioDarkElevation := elevation()
	for _, look := range store.Looks() {
		b.run(chromedp.Navigate(app.URL + "/settings"))
		selector := fmt.Sprintf("#appearance input[value=%q]", look)
		b.run(chromedp.Click(chromedp.CSS(selector)))
		b.wait(fmt.Sprintf("document.documentElement.dataset.galleryTheme === %q", look))
		chrome := portableui.Chrome(look)
		b.check(fmt.Sprintf(`document.querySelector('meta[name="theme-color"][media*="light"]').content === %q`, chrome.Light))
		b.check(fmt.Sprintf(`document.querySelector('meta[name="theme-color"][media*="dark"]').content === %q`, chrome.Dark))
		var lightGround string
		for _, scheme := range []string{"light", "dark"} {
			setScheme(scheme)
			ground := background("body")
			require.Equal(t, ground, previews[scheme][look], "%s/%s gallery preview", look, scheme)
			if scheme == "light" {
				lightGround = ground
			} else {
				require.NotEqual(t, lightGround, ground, "%s gallery must follow OS appearance", look)
				require.Equal(t, folioDarkElevation, elevation(), "%s dark elevation", look)
			}
			b.check("document.documentElement.scrollWidth <= innerWidth")
			failures, err := chromedp.Run(b.ctx, chromedp.Evaluate[[]string](readabilityContrastChecks))
			require.NoError(t, err)
			require.Empty(t, failures, "%s gallery in %s mode", look, scheme)
		}

		export := exportGet(t, ro, artifactID)
		require.Equal(t, http.StatusOK, export.Code)
		require.Contains(t, export.Body.String(), `data-look="`+look+`"`)
		path := filepath.Join(dir, look+".html")
		require.NoError(t, os.WriteFile(path, export.Body.Bytes(), 0600))
		file := url.URL{Scheme: "file", Path: path}
		b.run(chromedp.Navigate(file.String()))
		dark := background(".exhibit-ui-v1")
		checkExportContrast(t, b, look, "dark")
		setScheme("light")
		checkExportContrast(t, b, look, "light")
		require.NotEqual(t, dark, background(".exhibit-ui-v1"), "%s export must repaint without a reload", look)
	}
}

// A downloaded file carries its own palette. The root of the opted-in
// section can be nested, so read its computed tokens directly.
func checkExportContrast(t *testing.T, b modalBrowser, look, scheme string) {
	t.Helper()
	tokens, err := chromedp.Run(b.ctx, chromedp.Evaluate[map[string]string](`(() => {
		const style = getComputedStyle(document.querySelector('.exhibit-ui-v1'));
		const names = ['surface', 'surface-2', 'ink', 'muted', 'accent', 'on-accent', 'focus'];
		return Object.fromEntries(names.map(name => ['--' + name, style.getPropertyValue('--ex-' + name).trim()]));
	})()`))
	require.NoError(t, err)
	check := func(ink, surface string, min float64) {
		t.Helper()
		ratio := contrastRatio(resolveToken(t, tokens, ink), resolveToken(t, tokens, surface))
		require.GreaterOrEqual(t, ratio, min, "%s/%s export: %s on %s", look, scheme, ink, surface)
	}
	for _, surface := range []string{"surface", "surface-2"} {
		check("ink", surface, 4.5)
		check("muted", surface, 4.5)
		check("accent", surface, 4.5)
		check("focus", surface, 3)
	}
	check("on-accent", "accent", 4.5)
}

// Exercise the phone toolbar separately from the document in its iframe.
func TestArtifactToolbarAppearanceBrowser(t *testing.T) {
	ro := newTestRouter(t)
	id := postMarkedArtifact(t, ro)
	require.NoError(t, ro.cfg.Store.SetLibraryLook(t.Context(), 1, "grove"))
	require.NoError(t, ro.cfg.Store.UpdateArtifact(t.Context(), 1, id, map[string]any{"look": "iris"}))
	app := httptest.NewServer(ro)
	defer app.Close()
	ro.cfg.AppOrigin = app.URL
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id))
	b.check(`document.documentElement.dataset.galleryTheme === 'iris'`)
	for _, tc := range []struct{ mode, ground, panel string }{
		{"light", "rgb(231, 228, 241)", "rgb(251, 250, 254)"},
		{"dark", "rgb(19, 16, 34)", "rgb(28, 24, 48)"},
	} {
		_, err := chromedp.Call(b.ctx, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
			Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: tc.mode}},
		})
		require.NoError(t, err)
		b.wait(fmt.Sprintf("getComputedStyle(document.body).backgroundColor === %q", tc.ground))
		b.check(fmt.Sprintf("getComputedStyle(document.querySelector('.pip-popup')).backgroundColor === %q", tc.panel))
		// Compare the bar's RGB to the panel color, independent of
		// whether it is expanded, compact or showing the solid overlay style.
		b.wait(fmt.Sprintf(`(() => {
			const paint = document.createElement('canvas').getContext('2d');
			paint.fillStyle = getComputedStyle(document.querySelector('.pip')).backgroundColor;
			paint.fillRect(0, 0, 1, 1);
			const bar = paint.getImageData(0, 0, 1, 1).data;
			paint.fillStyle = %q;
			paint.fillRect(0, 0, 1, 1);
			const panel = paint.getImageData(0, 0, 1, 1).data;
			return bar[3] > 0 && [0, 1, 2].every(i => Math.abs(bar[i] - panel[i]) <= 1);
		})()`, tc.panel))
		b.check(`getComputedStyle(document.querySelector('.pip-title')).color === getComputedStyle(document.body).color`)
	}
}

// A component can opt itself in or inherit the opt-in from a container.
func TestPortableComponentRootBrowser(t *testing.T) {
	b := newModalBrowser(t, 320)
	body := `<!doctype html><meta charset=utf-8>
<main class="exhibit-ui-v1 ex-doc">Document</main>
<section class="exhibit-ui-v1 ex-widget">Widget</section>
<div class="exhibit-ui-v1" style="height:120px"><section class="ex-widget" id="standalone">Widget</section></div>
<div class="exhibit-ui-v1"><main class="ex-doc" style="height:360px">
  <h1>Reading timer</h1>
  <section class="ex-widget"><strong class="ex-widget-figure">5</strong> minutes read</section>
  <button>Add 5 minutes</button>
</main></div>`
	path := filepath.Join(t.TempDir(), "components.html")
	require.NoError(t, os.WriteFile(path, []byte(portableui.Materialize(t.Context(), nil, &store.Artifact{Look: store.LookFolio}, body)), 0600))
	file := url.URL{Scheme: "file", Path: path}
	b.run(chromedp.Navigate(file.String()))
	b.check(`[...document.querySelectorAll('.ex-doc')].every(el => {
		const style = getComputedStyle(el);
		return style.maxWidth !== 'none' && style.paddingInlineStart === '12px';
	})`)
	// A gallery widget fills its tile. A summary in a document must leave
	// room for the surrounding content even in a fixed-height container.
	b.check(`document.querySelector('#standalone').offsetHeight === 120`)
	b.check(`(() => {
		const button = document.querySelector('.ex-doc button');
		return button.getBoundingClientRect().bottom <= button.closest('main').getBoundingClientRect().bottom;
	})()`)
	b.check(`[...document.querySelectorAll('.ex-widget')].every(el => {
		const style = getComputedStyle(el);
		return style.display === 'flex' && style.backgroundColor === 'rgba(0, 0, 0, 0)';
	})`)
}
