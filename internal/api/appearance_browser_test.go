package api

import (
	"net/http/httptest"
	"testing"

	"github.com/chromedp/chromedp"
)

// Both controls offer Studio. Each choice must survive navigation while
// leaving the other control alone, including on a narrow Settings page.
func TestIndependentAppearanceSettingsBrowser(t *testing.T) {
	ro := newTestRouter(t)
	app := httptest.NewServer(ro)
	defer app.Close()
	ro.cfg.AppOrigin = app.URL
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/settings"))
	b.wait(`document.querySelector('#appearance input[value=studio]')`)
	b.eval(`document.querySelector('#appearance input[value=studio]').click()`)
	b.wait(`document.documentElement.dataset.galleryTheme === "studio"`)
	b.check(`document.querySelector('#library-look input:checked').value === ''`)
	b.wait(`document.querySelector('#library-look input[value=folio]')`)
	b.eval(`document.querySelector('#library-look input[value=folio]').click()`)
	b.wait(`document.getElementById("library-look-status").textContent.includes("saved")`)
	// The controller optimistically checks the new value, then htmx swaps in
	// the server-rendered #library-look-body fragment from
	// /partials/library-look. Waiting for the swapped checked default proves
	// the refresh landed on the persisted value, not just the optimistic one.
	b.wait(`document.querySelector('#library-look input[value=folio]').defaultChecked`)
	b.run(chromedp.Navigate(app.URL + "/search"))
	b.check(`document.documentElement.dataset.galleryTheme === "studio"`)
	b.run(chromedp.Navigate(app.URL + "/settings"))
	// Persistence: a fresh server render must still show the saved default.
	b.wait(`document.querySelector('#library-look input:checked') && document.querySelector('#library-look input:checked').value === "folio"`)
}
