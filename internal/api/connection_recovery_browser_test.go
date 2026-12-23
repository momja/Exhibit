package api

import (
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

func TestRemoveUnavailableConnectionBrowser(t *testing.T) {
	for _, width := range []int64{390, 320, 1280} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			ro := newTestRouter(t)
			enableCalendarConnections(ro)
			db := ro.cfg.Store.(*store.SQLiteStore)
			artifact := createOwnArtifact(t, ro)
			var original *store.ConnectionRecord
			for i, name := range []string{"GitHub", "Goatcounter", "Todoist"} {
				original = saveCalendarAccount(t, ro, fmt.Sprintf("account-%d", i), name)
				require.NoError(t, db.UpdateConnectionSecret(t.Context(), 1, original.ID, "legacy:unreadable"))
			}
			app := httptest.NewServer(ro)
			defer app.Close()
			ro.cfg.AppOrigin = app.URL
			b := newModalBrowser(t, width)
			journey := connectionBrowser{t, b.ctx}
			journey.viewport(width)
			b.run(chromedp.Navigate(app.URL + "/connections"))
			const trigger = `[aria-label="Remove connection for GitHub"]`
			const confirm = `dialog[open] .btn-danger`
			b.wait(`document.querySelectorAll('.connect-recovery-actions').length === 3`)
			b.check(`!document.querySelector('details[open]') && document.documentElement.scrollWidth <= innerWidth &&
				[...document.querySelectorAll('.connect-recovery-actions > :is(a, button)')].every(el => el.offsetHeight >= 44)`)
			journey.capture("unavailable", width)

			// The first action only asks. Escape and Cancel both leave the
			// account intact and return focus to the same visible control.
			b.run(chromedp.Click(chromedp.CSS(trigger)))
			b.wait(`document.activeElement.matches('dialog[open] [data-modal-dismiss]')`)
			b.check(`document.querySelector('dialog[open] h2').innerText.includes('GitHub') &&
				document.querySelector('dialog[open]').innerText.includes('provider’s settings') &&
				document.querySelector('dialog[open]').innerText.includes('Saved data')`)
			journey.capture("remove", width)
			b.run(chromedp.KeyEvent(kb.Escape))
			b.wait(`document.activeElement.matches('` + trigger + `')`)
			b.run(chromedp.KeyEvent(kb.Enter), chromedp.Click(chromedp.CSS("dialog[open] [data-modal-dismiss]")))
			b.wait(`document.activeElement.matches('` + trigger + `')`)
			_, err := db.GetConnection(t.Context(), 1, "account-0")
			require.NoError(t, err)

			b.run(chromedp.Click(chromedp.CSS(trigger)), chromedp.Click(chromedp.CSS(confirm)))
			b.wait(`!document.querySelector('` + trigger + `') && document.querySelectorAll('.connect-recovery-actions').length === 2 &&
				document.querySelector('.connect-feedback').innerText.includes('removed from Jigsmith')`)
			journey.capture("removed", width)

			// The refreshed rows still work. A recovered account must keep
			// its credential even if a stale removal dialog is already open.
			b.run(chromedp.Click(chromedp.CSS(`[aria-label="Remove connection for Todoist"]`)))
			require.NoError(t, db.UpdateConnectionSecret(t.Context(), 1, original.ID, original.EncryptedSecret))
			b.run(chromedp.Click(chromedp.CSS(confirm)))
			b.wait(`document.querySelector('dialog[open] .modal-error')?.innerText.includes('Disconnect')`)
			b.run(chromedp.KeyEvent(kb.Escape))

			// Removal through Get help returns to the right artifact.
			b.run(chromedp.Navigate(app.URL + "/connections?artifact=" + artifact))
			followConnectionStep(t, b.ctx, `[aria-label="Get help with Goatcounter"]`)
			b.wait(`document.readyState === 'complete' && !document.activeViewTransition && !!document.querySelector('#recovery-connection-id')`)
			journey.capture("help", width)
			b.run(chromedp.Click(chromedp.CSS(`[aria-label="Remove connection for Goatcounter"]`)))
			followConnectionStep(t, b.ctx, confirm)
			b.wait(`!!document.querySelector('[aria-label="Disconnect Todoist"]') && !document.querySelector('[data-action="connections#askRemove"]')`)
			b.check(fmt.Sprintf(`location.search === '?artifact=%s'`, artifact))
		})
	}
}
