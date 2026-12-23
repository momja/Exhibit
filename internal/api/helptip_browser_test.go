package api

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/stretchr/testify/require"

	"github.com/momja/Jigsmith/internal/agent"
)

// Help tips on their real pages (Exh-esty): the markup, the icon and the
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
			penInfo := `document.querySelector('[data-help-tip-dialog-value=modify-pen-help]')`
			load := func() {
				b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "?modify=1"))
				b.wait(`document.getElementById('modify-mode')?.dataset.intent === 'modify'`)
			}

			load()
			b.check(`!document.querySelector('.help-tip[open]') && ` + penInfo + `.getClientRects().length === 0`)
			b.eval(`document.getElementById('modify-pen-toggle').click()`)
			b.check(`document.getElementById('modify-pen-help').open && document.getElementById('modify-mode').dataset.pen === 'on'`)
			b.check(`document.activeElement.id === 'modify-pen-help-title'`)
			checkHelpTipFits(b, "modify-pen-help")
			captureHelpTip(b, "pen", width)
			b.run(chromedp.KeyEvent(kb.Escape))
			b.check(`!document.querySelector('.help-tip[open]') && document.activeElement.id === 'modify-pen-toggle'`)

			// The icon waits in the message field until there is a draft.
			b.check(penInfo + `.getClientRects().length > 0`)
			captureHelpTip(b, "pen-info", width)
			b.eval(penInfo + `.focus();` + penInfo + `.click()`)
			b.check(`document.getElementById('modify-pen-help').open`)
			b.run(chromedp.KeyEvent(kb.Escape))
			b.check(`document.activeElement === ` + penInfo)
			// A mark that lands behind the open tip takes the icon with it.
			b.eval(penInfo + `.focus();` + penInfo + `.click(); document.getElementById('modify-notes').hidden = false`)
			b.check(penInfo + `.getClientRects().length === 0`)
			b.run(chromedp.KeyEvent(kb.Escape))
			b.check(`!document.querySelector('.help-tip[open]') && document.activeElement.id === 'modify-pen-toggle'`)
			b.eval(`document.getElementById('modify-notes').hidden = true`)
			b.eval(`window.request = document.getElementById('modify-request'); request.value = 'Bigger'`)
			b.check(penInfo + `.getClientRects().length === 0`)
			b.eval(`request.value = ''`)
			b.check(penInfo + `.getClientRects().length > 0`)
			b.eval(`document.getElementById('modify-pen-toggle').click()`)
			b.check(penInfo + `.getClientRects().length === 0`)

			// This browser has seen the pen's tip, and not yet private mode's.
			load()
			b.eval(`document.getElementById('modify-pen-toggle').click()`)
			b.check(`!document.querySelector('.help-tip[open]')`)
			b.eval(`document.getElementById('modify-private-toggle').click()`)
			b.check(`document.getElementById('modify-private-help').open`)
			checkHelpTipFits(b, "modify-private-help")
			captureHelpTip(b, "private", width)

			// An artifact private by default says so in the conversation, with
			// the same tip behind its icon.
			patchArtifact(t, ro, id, map[string]any{"agent_state_private": true})
			load()
			noteInfo := `document.querySelector('#modify-private-note .help-tip-btn')`
			b.eval(`[...document.querySelectorAll('#modify-conversation-open, #modify-grabber')].find(e => e.getClientRects().length).click()`)
			b.wait(`document.getElementById('modify-mode').dataset.surface === 'conversation' && ` + noteInfo + `.getClientRects().length > 0`)
			captureHelpTip(b, "private-info", width)
			b.wait(`(() => { ` + noteInfo + `.focus(); ` + noteInfo + `.click(); return document.getElementById('modify-private-help').open; })()`)
			b.run(chromedp.KeyEvent(kb.Escape))
			b.check(`document.activeElement === ` + noteInfo)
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
				info := `document.querySelector('#` + panel + ` .help-tip-btn')`
				b.eval(`document.getElementById('` + panel + `').open = true; ` + info + `.scrollIntoView({block:'center'})`)
				b.check(`!document.querySelector('.help-tip[open]')`)
				captureHelpTip(b, tip+"-info", width)
				// The controller may still be connecting on the first press.
				b.wait(`(() => { ` + info + `.focus(); ` + info + `.click(); return document.getElementById('` + tip + `').open; })()`)
				checkHelpTipFits(b, tip)
				captureHelpTip(b, tip, width)
				b.eval(`document.querySelector('#` + tip + ` [data-modal-dismiss]').click()`)
				b.check(`!document.querySelector('.help-tip[open]') && document.activeElement === ` + info)
			}
			open("security-panel", "permissions-help")
			// The icon ends the header row without taking any of the title's.
			b.check(`(() => {
				const panel = document.getElementById('security-panel');
				const text = panel.querySelector('summary > span').getBoundingClientRect();
				const icon = panel.querySelector('.help-tip-btn').getBoundingClientRect();
				return icon.width >= 44 && icon.height >= 44 && text.right <= icon.left + 1 &&
					document.documentElement.scrollWidth <= innerWidth;
			})()`)
			open("actions-panel", "actions-help")

			// A refreshed panel brings a new button to the same tip.
			b.eval(`window.oldInfo = document.querySelector('#actions-panel .help-tip-btn');
				document.body.dispatchEvent(new CustomEvent('jigsmith:action-policy-changed'))`)
			b.wait(`!oldInfo.isConnected && !!document.querySelector('#actions-panel .help-tip-btn')`)
			open("actions-panel", "actions-help")

			// Refreshed behind an open tip, the panel still gets focus back.
			b.eval(`window.oldInfo = document.querySelector('#actions-panel .help-tip-btn'); oldInfo.focus(); oldInfo.click();
				document.body.dispatchEvent(new CustomEvent('jigsmith:action-policy-changed'))`)
			b.wait(`!oldInfo.isConnected && !!document.querySelector('#actions-panel .help-tip-btn')`)
			b.check(`document.getElementById('actions-help').open`)
			b.run(chromedp.KeyEvent(kb.Escape))
			b.check(`document.activeElement === document.querySelector('#actions-panel .help-tip-btn')`)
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
	dir := os.Getenv("JIGSMITH_REVIEW_DIR")
	if dir == "" {
		return
	}
	require.NoError(b.t, os.MkdirAll(dir, 0755))
	shot, err := chromedp.Run(b.ctx, chromedp.CaptureScreenshot())
	require.NoError(b.t, err)
	require.NoError(b.t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%d.png", name, width)), shot, 0644))
}
