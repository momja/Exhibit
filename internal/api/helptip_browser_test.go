package api

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/stretchr/testify/require"

	"github.com/momja/Exhibit/internal/agent"
)

// Help tips on their real pages (Exh-esty): the markup, the link and the
// first-use memory are shared, so this follows one of each through Chromium.

func TestModifyHelpTipsBrowser(t *testing.T) {
	for _, width := range []int64{1280, 390, 320} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			ro := newTestRouter(t)
			enablePlatformMode(ro)
			ro.cfg.Agent = &agent.Manager{}
			id := createTestArtifact(t, ro, "Reading list")
			app := serveInferenceBrowser(t, ro, 0)
			b := newModalBrowser(t, width)
			penLink := `document.querySelector('[data-help-tip-dialog-value=modify-pen-help]')`
			load := func() {
				b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "?modify=1"))
				b.wait(`document.getElementById('modify-mode')?.dataset.intent === 'modify'`)
			}

			load()
			b.check(`!document.querySelector('.help-tip[open]') && ` + penLink + `.getClientRects().length === 0`)
			b.eval(`document.getElementById('modify-pen-toggle').click()`)
			b.check(`document.getElementById('modify-pen-help').open && document.getElementById('modify-mode').dataset.pen === 'on'`)
			b.check(`document.activeElement.id === 'modify-pen-help-title'`)
			checkHelpTipFits(b, "modify-pen-help")
			captureHelpTip(b, "pen", width)
			b.run(chromedp.KeyEvent(kb.Escape))
			b.check(`!document.querySelector('.help-tip[open]') && document.activeElement.id === 'modify-pen-toggle'`)

			// The link stands above the bar while there is nothing marked.
			b.check(penLink + `.getClientRects().length > 0`)
			captureHelpTip(b, "pen-link", width)
			b.eval(penLink + `.focus();` + penLink + `.click()`)
			b.check(`document.getElementById('modify-pen-help').open`)
			b.run(chromedp.KeyEvent(kb.Escape))
			b.check(`document.activeElement === ` + penLink)
			b.eval(`document.getElementById('modify-pen-toggle').click()`)
			b.check(penLink + `.getClientRects().length === 0`)

			// This browser has seen the pen's tip, and not yet private mode's.
			load()
			b.eval(`document.getElementById('modify-pen-toggle').click()`)
			b.check(`!document.querySelector('.help-tip[open]')`)
			b.eval(`document.getElementById('modify-private-toggle').click()`)
			b.check(`document.getElementById('modify-private-help').open`)
			checkHelpTipFits(b, "modify-private-help")
			captureHelpTip(b, "private", width)

			// An artifact private by default says so in the conversation, with
			// the same tip behind its link.
			patchArtifact(t, ro, id, map[string]any{"agent_state_private": true})
			load()
			noteLink := `document.querySelector('#modify-private-note .help-tip-link')`
			b.eval(`[...document.querySelectorAll('#modify-conversation-open, #modify-grabber')].find(e => e.getClientRects().length).click()`)
			b.wait(`document.getElementById('modify-mode').dataset.surface === 'conversation' && ` + noteLink + `.getClientRects().length > 0`)
			captureHelpTip(b, "private-link", width)
			b.wait(`(() => { ` + noteLink + `.focus(); ` + noteLink + `.click(); return document.getElementById('modify-private-help').open; })()`)
			b.run(chromedp.KeyEvent(kb.Escape))
			b.check(`document.activeElement === ` + noteLink)
		})
	}
}

func TestEditHelpTipsBrowser(t *testing.T) {
	for _, width := range []int64{1280, 390, 320} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			ro := newTestRouter(t)
			id := hostedTracker(t, ro)
			app := serveInferenceBrowser(t, ro, 0)
			b := newModalBrowser(t, width)
			b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "/edit"))
			b.wait(`window.Stimulus || document.querySelector('#permissions-help')`)

			open := func(panel, tip string) {
				link := `document.querySelector('#` + panel + ` .help-tip-link')`
				b.eval(`document.getElementById('` + panel + `').open = true; ` + link + `.scrollIntoView({block:'center'})`)
				b.check(`!document.querySelector('.help-tip[open]')`)
				captureHelpTip(b, tip+"-link", width)
				// The controller may still be connecting on the first press.
				b.wait(`(() => { ` + link + `.focus(); ` + link + `.click(); return document.getElementById('` + tip + `').open; })()`)
				checkHelpTipFits(b, tip)
				captureHelpTip(b, tip, width)
				b.eval(`document.querySelector('#` + tip + ` [data-modal-dismiss]').click()`)
				b.check(`!document.querySelector('.help-tip[open]') && document.activeElement === ` + link)
			}
			open("security-panel", "permissions-help")
			b.check(`(() => {
				const summary = document.getElementById('security-summary'), box = summary.getBoundingClientRect();
				const link = document.querySelector('#security-panel .help-tip-link').getBoundingClientRect();
				return summary.contains(document.elementFromPoint(link.left + 10, box.bottom - 1));
			})()`)
			open("actions-panel", "actions-help")

			// A refreshed panel brings a new link to the same tip.
			b.eval(`window.oldLink = document.querySelector('#actions-panel .help-tip-link');
				document.body.dispatchEvent(new CustomEvent('exhibit:action-policy-changed'))`)
			b.wait(`!oldLink.isConnected && !!document.querySelector('#actions-panel .help-tip-link')`)
			open("actions-panel", "actions-help")

			// Refreshed behind an open tip, the panel still gets focus back.
			b.eval(`window.oldLink = document.querySelector('#actions-panel .help-tip-link'); oldLink.focus(); oldLink.click();
				document.body.dispatchEvent(new CustomEvent('exhibit:action-policy-changed'))`)
			b.wait(`!oldLink.isConnected && !!document.querySelector('#actions-panel .help-tip-link')`)
			b.check(`document.getElementById('actions-help').open`)
			b.run(chromedp.KeyEvent(kb.Escape))
			b.check(`document.activeElement === document.querySelector('#actions-panel .help-tip-link')`)
		})
	}
}

// checkHelpTipFits holds a tip inside the window with its way out in reach.
func checkHelpTipFits(b modalBrowser, id string) {
	b.t.Helper()
	b.check(`(() => {
		const tip = document.getElementById('` + id + `'), box = tip.getBoundingClientRect();
		tip.querySelector('[data-modal-dismiss]').scrollIntoView({block:'end'});
		const done = tip.querySelector('[data-modal-dismiss]').getBoundingClientRect();
		tip.scrollTop = 0;
		return getComputedStyle(tip.querySelector('h2')).outlineStyle === 'none' &&
			tip.scrollWidth <= tip.clientWidth && box.left >= 0 && box.right <= innerWidth &&
			box.top >= 0 && box.bottom <= innerHeight && done.bottom <= innerHeight && done.height >= 30;
	})()`)
}

func captureHelpTip(b modalBrowser, name string, width int64) {
	b.t.Helper()
	dir := os.Getenv("EXHIBIT_REVIEW_DIR")
	if dir == "" {
		return
	}
	require.NoError(b.t, os.MkdirAll(dir, 0755))
	shot, err := chromedp.Run(b.ctx, chromedp.CaptureScreenshot())
	require.NoError(b.t, err)
	require.NoError(b.t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%d.png", name, width)), shot, 0644))
}
