package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/stretchr/testify/require"
)

func TestSharedAppearanceSettingsBrowser(t *testing.T) {
	ro := newTestRouter(t)
	// Hold each partial response so clicks can exercise the in-flight state.
	partialStatus := make(chan int, 1)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/partials/library-look" {
			select {
			case code := <-partialStatus:
				if code == http.StatusUnauthorized {
					w.Header().Set("HX-Refresh", "true")
				}
				if code >= 400 {
					http.Error(w, http.StatusText(code), code)
					return
				}
			case <-r.Context().Done():
				return
			}
		}
		ro.ServeHTTP(w, r)
	}))
	defer app.Close()
	defer close(partialStatus)
	ro.cfg.AppOrigin = app.URL
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/settings"))
	b.wait(`document.querySelector('#appearance input[value=studio]')`)
	// Each choice has one native radio, a matching thumbnail and its visible name.

	b.check(`document.querySelectorAll('#appearance input[type=radio]').length === 6`)
	b.check(`(() => {
			const strip = document.querySelector('#appearance .appearance-strip');
			const cards = [...strip.querySelectorAll('label')];
			strip.scrollLeft = strip.scrollWidth;
			const last = cards.at(-1).getBoundingClientRect();
			const reachable = strip.scrollLeft > 0 && last.right <= strip.getBoundingClientRect().right;
			strip.scrollLeft = 0;
			return reachable && cards.every(card => card.getBoundingClientRect().top === last.top)
				&& document.documentElement.scrollWidth <= innerWidth;
		})()`)
	for _, choice := range themeChoices() {
		b.check(fmt.Sprintf(`(() => {
				const label = document.querySelector('#appearance input[value=%q]')?.closest('label');
				return !!label?.querySelector('.theme-preview[data-gallery-theme=%q][aria-hidden=true]') &&
					label.querySelector('strong').textContent === %q;
			})()`, choice.ID, choice.ID, choice.Name))
	}
	// The radios stay native, visible controls under full-card labels, and the
	// picker sheet ships on the page after the theme sheet it extends.
	b.check(`[...document.querySelectorAll('#appearance input')].every(el => el.offsetParent !== null)`)
	b.check(`!!document.querySelector('link[href*="theme-picker.css"]')`)
	b.eval(`window.originalLook = document.querySelector('#appearance input[value=studio]'); document.querySelector('#appearance input:checked').focus()`)
	b.run(chromedp.KeyEvent(kb.ArrowRight))
	b.wait(`document.getElementById("library-look-status").textContent.includes("saved")`)
	b.check(`originalLook.matches(':disabled')`)
	b.eval(`document.querySelector('#appearance input[value=folio]').click()`)
	b.check(`originalLook.checked && document.documentElement.dataset.galleryTheme === "studio"`)
	partialStatus <- http.StatusOK
	b.wait(`!originalLook.isConnected && document.activeElement.matches('#appearance input[value=studio]:enabled:checked')`)

	partialStatus <- http.StatusOK
	b.run(chromedp.KeyEvent(kb.ArrowRight))
	b.wait(`document.activeElement.matches('#appearance input[value=grove]:enabled:checked') && document.activeElement.defaultChecked`)

	// A failed refresh preserves the saved choice and releases the controls.
	for _, tc := range []struct {
		status int
		look   string
	}{
		{http.StatusServiceUnavailable, "folio"},
		{http.StatusForbidden, "studio"},
	} {
		partialStatus <- tc.status
		selector := fmt.Sprintf("#appearance input[value=%q]", tc.look)
		b.run(chromedp.Click(chromedp.CSS(selector)))
		b.wait(`document.getElementById('library-look-status').textContent.includes('Reload')`)
		b.check(fmt.Sprintf("document.querySelector(%q).matches(':enabled:checked')", selector))
	}

	// htmx must still honor a session-expiry refresh from the server.
	partialStatus <- http.StatusUnauthorized
	response, err := chromedp.RunResponse(b.ctx, chromedp.Click(chromedp.CSS("#appearance input[value=folio]")))
	require.NoError(t, err)
	require.Equal(t, app.URL+"/settings", response.URL)
	b.check(`document.querySelector('#appearance input[value=folio]').defaultChecked`)
	b.run(chromedp.Navigate(app.URL + "/search"))
	b.check(`document.documentElement.dataset.galleryTheme === "folio"`)
	b.run(chromedp.Navigate(app.URL + "/settings"))
	// Persistence: a fresh server render must still show the saved default.
	b.wait(`document.querySelector('#appearance input:checked') && document.querySelector('#appearance input:checked').value === "folio"`)
}
