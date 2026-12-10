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

	// Read every miniature before its look is active on the surrounding page.
	b.run(chromedp.Navigate(app.URL + "/settings"))
	type sample struct{ gallery, artifact string }
	previews := map[string]map[string]sample{}
	for _, scheme := range []string{"light", "dark"} {
		setScheme(scheme)
		previews[scheme] = map[string]sample{}
		for _, look := range store.Looks() {
			preview := fmt.Sprintf(".theme-preview[data-gallery-theme=%q]", look)
			previews[scheme][look] = sample{
				gallery:  background("#appearance " + preview),
				artifact: background("#library-look " + preview),
			}
		}
	}

	for _, look := range store.Looks() {
		b.run(chromedp.Navigate(app.URL + "/settings"))
		selector := fmt.Sprintf("#appearance input[value=%q]", look)
		b.run(chromedp.Click(chromedp.CSS(selector)))
		b.wait(fmt.Sprintf("document.documentElement.dataset.galleryTheme === %q", look))
		var lightGround string
		for _, scheme := range []string{"light", "dark"} {
			setScheme(scheme)
			ground := background("body")
			require.Equal(t, ground, previews[scheme][look].gallery, "%s/%s gallery preview", look, scheme)
			if scheme == "light" {
				lightGround = ground
			} else {
				require.NotEqual(t, lightGround, ground, "%s gallery must follow OS appearance", look)
			}
			b.check("document.documentElement.scrollWidth <= innerWidth")
			failures, err := chromedp.Run(b.ctx, chromedp.Evaluate[[]string](readabilityContrastChecks))
			require.NoError(t, err)
			require.Empty(t, failures, "%s gallery in %s mode", look, scheme)
		}

		w := doJSON(t, ro, http.MethodPatch, "/api/artifacts/"+artifactID, map[string]any{"look": look})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		export := exportGet(t, ro, artifactID)
		require.Equal(t, http.StatusOK, export.Code)
		require.Contains(t, export.Body.String(), `data-look="`+look+`"`)
		path := filepath.Join(dir, look+".html")
		require.NoError(t, os.WriteFile(path, export.Body.Bytes(), 0600))
		file := url.URL{Scheme: "file", Path: path}
		b.run(chromedp.Navigate(file.String()))
		dark := background(".exhibit-ui-v1")
		require.Equal(t, dark, previews["dark"][look].artifact, "%s dark document preview", look)
		setScheme("light")
		light := background(".exhibit-ui-v1")
		require.Equal(t, light, previews["light"][look].artifact, "%s light document preview", look)
		require.NotEqual(t, dark, light, "%s export must repaint without a reload", look)
	}
}

// A component can opt itself in or inherit the opt-in from a container.
func TestPortableComponentRootBrowser(t *testing.T) {
	b := newModalBrowser(t, 320)
	body := `<!doctype html><meta charset=utf-8>
<main class="exhibit-ui-v1 ex-doc">Document</main>
<section class="exhibit-ui-v1 ex-widget">Widget</section>
<div class="exhibit-ui-v1"><main class="ex-doc">Document</main><section class="ex-widget">Widget</section></div>`
	path := filepath.Join(t.TempDir(), "components.html")
	require.NoError(t, os.WriteFile(path, []byte(portableui.Materialize(t.Context(), nil, &store.Artifact{Look: store.LookFolio}, body)), 0600))
	file := url.URL{Scheme: "file", Path: path}
	b.run(chromedp.Navigate(file.String()))
	b.check(`[...document.querySelectorAll('.ex-doc')].every(el => {
		const style = getComputedStyle(el);
		return style.maxWidth !== 'none' && style.paddingInlineStart === '12px';
	})`)
	b.check(`[...document.querySelectorAll('.ex-widget')].every(el => {
		const style = getComputedStyle(el);
		return style.display === 'flex' && style.backgroundColor === 'rgba(0, 0, 0, 0)';
	})`)
}
