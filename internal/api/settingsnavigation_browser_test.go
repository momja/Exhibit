package api

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/require"
)

// The settings shell's navigation contract: the index opens sections by
// URL fragment, history walks them, focus lands on the section heading
// (and back on the row when returning), the phone header back control
// alternates between the return destination and the index, drafts survive
// moving around, and a wide screen keeps the index beside the section.
func TestSettingsNavigationBrowser(t *testing.T) {
	for _, width := range []int64{390, 1280} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			ro := newTestRouter(t)
			id := createArtifact(t, ro, map[string]any{"title": "Navigation sample", "body": "<h1>Sample</h1>"})
			app := httptest.NewServer(ro)
			defer app.Close()
			ro.cfg.AppOrigin = app.URL
			render := httptest.NewServer(ro.RenderHandler(testRenderStore(ro)))
			defer render.Close()
			ro.cfg.RenderOrigin = render.URL

			browser, err := chromium.New(chromiumtest.Start(t))
			require.NoError(t, err)
			ctx, cancel, err := browser.Tab(context.Background())
			require.NoError(t, err)
			defer cancel()
			ctx, cancel = context.WithTimeout(ctx, 120*time.Second)
			defer cancel()
			_, err = chromedp.Call(ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: width, Height: 900, DeviceScaleFactor: 1})
			require.NoError(t, err)

			wait := func(js string) {
				t.Helper()
				var err error
				for range 30 {
					err = chromedp.Do(ctx, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(2*time.Second)))
					if err == nil {
						return
					}
					if ctx.Err() != nil {
						break
					}
				}
				require.NoError(t, err, js)
			}
			check := func(js, message string) {
				t.Helper()
				ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool](js))
				require.NoError(t, err)
				require.True(t, ok, "%s: %s", message, js)
			}
			eval := func(js string) {
				t.Helper()
				require.NoError(t, chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](js)))
			}
			back := func() {
				t.Helper()
				history, err := chromedp.Run(ctx, chromedp.NavigationEntries())
				require.NoError(t, err)
				require.Greater(t, history.CurrentIndex, int64(0))
				_, err = chromedp.Call(ctx, page.NavigateToHistoryEntry, page.NavigateToHistoryEntryParams{EntryID: history.Entries[history.CurrentIndex-1].ID})
				require.NoError(t, err)
			}
			shown := func(id string) string {
				return fmt.Sprintf(`!document.getElementById(%q).hidden`, id)
			}
			indexShown := `!document.querySelector('.settings-index').hidden`

			require.NoError(t, chromedp.Do(ctx, chromedp.Navigate(app.URL+"/artifacts/"+id+"/edit")))
			if width < 860 {
				wait(indexShown)
				check(`document.getElementById('source-panel').hidden && document.querySelector('.app-header-back-label').textContent.includes('Search')`,
					"phone opens on the index with the return label in the header")
			} else {
				wait(shown("source-panel"))
				check(`!document.querySelector('.settings-index').hidden && document.querySelector('[data-settings-row="source-panel"]').getAttribute('aria-current') === 'true'`,
					"wide opens on the source beside the persistent index")
			}

			// A draft typed on the index survives opening a section and back.
			eval(`document.getElementById('title').value = 'Draft survives'; document.getElementById('title').dispatchEvent(new Event('input', {bubbles: true}))`)
			eval(`document.querySelector('[data-settings-row="tags-panel"]').click()`)
			wait(shown("tags-panel"))
			check(`location.hash === '#tags-panel' && document.activeElement.id === 'tags-panel-title'`,
				"opening a section pushes its fragment and focuses its heading")
			if width < 860 {
				check(`document.querySelector('.settings-index').hidden && document.querySelector('.app-header-back-label').textContent === 'Settings'`,
					"phone shows one section at a time under a Settings back control")
			}

			// Browser Back returns to the index (phone) or the source (wide);
			// the title draft is still there.
			back()
			if width < 860 {
				wait(indexShown)
				check(`document.activeElement.dataset.settingsRow === 'tags-panel' && document.getElementById('title').value === 'Draft survives'`,
					"Back returns focus to the row and keeps the draft")
				// Forward reopens the section.
				forward := func() {
					history, err := chromedp.Run(ctx, chromedp.NavigationEntries())
					require.NoError(t, err)
					if history.CurrentIndex+1 >= int64(len(history.Entries)) {
						return
					}
					_, err = chromedp.Call(ctx, page.NavigateToHistoryEntry, page.NavigateToHistoryEntryParams{EntryID: history.Entries[history.CurrentIndex+1].ID})
					require.NoError(t, err)
				}
				forward()
				wait(shown("tags-panel"))
				// The section was opened from the index, so the Settings
				// back control goes back in history: Forward reopens it.
				eval(`document.querySelector('.app-header-back').click()`)
				wait(indexShown)
				forward()
				wait(shown("tags-panel"))
			} else {
				wait(shown("source-panel"))
			}

			// A direct deep link opens its section, and the phone Settings
			// back control returns to the index without leaving the page.
			// Arrive from another page so the deep link is a fresh load,
			// as a bookmark or shared link would be. The title draft is
			// reset first: leaving with it typed would (correctly) trip
			// the unsaved-changes guard.
			eval(`document.getElementById('title').value = 'Navigation sample'; document.getElementById('title').dispatchEvent(new Event('input', {bubbles: true}))`)
			require.NoError(t, chromedp.Do(ctx, chromedp.Navigate(app.URL+"/search")))
			require.NoError(t, chromedp.Do(ctx, chromedp.Navigate(app.URL+"/artifacts/"+id+"/edit#security-panel")))
			wait(shown("security-panel"))
			if width < 860 {
				eval(`document.querySelector('.app-header-back').click()`)
				wait(indexShown)
				check(`location.pathname.endsWith('/edit') && document.body.dataset.currentSettingsSection === '' && location.hash === ''`,
					"Settings back on a direct link stays on the page, on the index")
				// The deep-link entry was replaced, so browser Back leaves
				// the editor instead of reopening the section.
				back()
				wait(`location.pathname === '/search'`)
			}
		})
	}
}
