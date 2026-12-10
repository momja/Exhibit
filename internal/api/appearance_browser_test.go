package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"
)

// Both controls offer Studio. Each choice must survive navigation while
// leaving the other control alone, including on a narrow Settings page.
func TestIndependentAppearanceSettingsBrowser(t *testing.T) {
	ro := newTestRouter(t)
	// Hold each partial response so clicks can exercise the in-flight state.
	partialStatus := make(chan int, 1)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/partials/library-look" {
			select {
			case code := <-partialStatus:
				if code == http.StatusUnauthorized {
					w.Header().Set("HX-Refresh", "true")
					w.WriteHeader(code)
					return
				}
				if code != http.StatusOK {
					http.Error(w, "refresh unavailable", http.StatusServiceUnavailable)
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
	b.eval(`document.querySelector('#appearance input[value=studio]').click()`)
	b.wait(`document.documentElement.dataset.galleryTheme === "studio"`)
	b.check(`document.querySelector('#library-look input:checked').value === ''`)
	b.eval(`window.originalLook = document.querySelector('#library-look input[value=folio]'); window.originalLook.click()`)
	b.wait(`document.getElementById("library-look-status").textContent.includes("saved")`)
	b.check(`originalLook.matches(':disabled')`)
	b.eval(`document.querySelector('#library-look input[value=studio]').click()`)
	b.check(`originalLook.checked`)
	partialStatus <- http.StatusOK
	b.wait(`!originalLook.isConnected && document.querySelector('#library-look input[value=folio]:enabled')?.defaultChecked`)

	// A failed refresh preserves the saved choice and releases the controls.
	partialStatus <- http.StatusServiceUnavailable
	b.eval(`document.querySelector('#library-look input[value=""]').click()`)
	b.wait(`document.getElementById('library-look-status').textContent.includes('Reload')`)
	b.check(`document.querySelector('#library-look input[value=""]:enabled').checked`)
	// htmx must still honor a session-expiry refresh from the server.
	partialStatus <- http.StatusUnauthorized
	response, err := chromedp.RunResponse(b.ctx, chromedp.Click(chromedp.CSS("#library-look input[value=folio]")))
	require.NoError(t, err)
	require.Equal(t, app.URL+"/settings", response.URL)
	b.check(`document.querySelector('#library-look input[value=folio]').defaultChecked`)
	b.run(chromedp.Navigate(app.URL + "/search"))
	b.check(`document.documentElement.dataset.galleryTheme === "studio"`)
	b.run(chromedp.Navigate(app.URL + "/settings"))
	// Persistence: a fresh server render must still show the saved default.
	b.wait(`document.querySelector('#library-look input:checked') && document.querySelector('#library-look input:checked').value === "folio"`)
}
