package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	cdppage "github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/stretchr/testify/require"

	"github.com/momja/Exhibit/internal/chromium"
	"github.com/momja/Exhibit/internal/chromium/chromiumtest"
)

// Drive a real Modify turn through the shipped page and Pi. The provider
// alone is scripted. In particular the request and decision are not inserted
// into the DOM by the test, and the embedded artifact is served separately.
func TestModifyPermissionBrowser(t *testing.T) {
	h := newPiHarness(t)
	ro := h.router
	id := createArtifact(t, ro, map[string]any{
		"title": "Recipe book",
		"body": `<!doctype html><title>Recipe book</title><style>body{padding:6%;font:18px system-ui;background:#fff7e8;color:#34452b}h1{font:600 2em Georgia}li{margin:1em}</style>
		<h1>Spring pasta</h1><p>Shopping list · Serves two</p><ul><li>200 g spaghetti</li><li>1 lemon</li><li>Fresh basil</li></ul>`,
	})
	app := httptest.NewServer(ro)
	renderMux := http.NewServeMux()
	render := httptest.NewServer(renderMux)
	ro.cfg.AppOrigin, ro.cfg.RenderOrigin = app.URL, render.URL
	renderMux.Handle("/", ro.RenderHandler(testRenderStore(ro)))
	t.Cleanup(func() { app.CloseClientConnections(); app.Close(); render.Close() })
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, closeTab, err := browser.Tab(t.Context())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	page := connectionBrowser{t, ctx}
	wait := func(js string) {
		t.Helper()
		if err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(35*time.Second))); err != nil {
			state, _ := chromedp.Run(ctx, chromedp.Evaluate[string](`JSON.stringify({
				mode: document.querySelector('#modify-mode')?.dataset, text: document.body.innerText,
				active: document.activeElement.id, controls: [...document.querySelectorAll('#modify-stop, [data-controller="agent-permission"] button')].map(b=>[b.value,b.getBoundingClientRect()])})`))
			page.capture("permission-failure", 320)
			t.Fatalf("%v waiting for %s. Tools %v. State %s", err, js, h.llm.toolCallNames(), state)
		}
	}
	stable := func() {
		t.Helper()
		wait(`!document.activeViewTransition && !document.getAnimations().some(a => a.effect?.getTiming().iterations !== Infinity && a.playState === 'running')`)
	}
	const narrow = 320
	page.run(chromedp.EmulateViewport(narrow, 640), chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"))
	wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify'`)
	send := func(prompt, kind string) {
		t.Helper()
		page.run(chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`(() => {
			const open = document.querySelector('#modify-mode').dataset.surface === 'conversation';
			const field = document.querySelector(open ? '#modify-reply-text' : '#modify-request');
			field.value = %q;
			field.dispatchEvent(new Event('input', { bubbles:true }));
			if (open) document.querySelector('#modify-reply').requestSubmit();
			else document.querySelector('#modify-send').click();
		})()`, prompt)))
		wait(fmt.Sprintf(`document.querySelector('#modify-mode').dataset.surface === 'conversation' &&
			document.querySelector('form[data-permission="%s"]')?.closest('[data-interaction-id]') === document.activeElement`, kind))
		stable()
	}
	controls := func() {
		t.Helper()
		// The floating preview must step aside for the disclosure itself,
		// even when the buttons were never obstructed.
		wait(`[...document.querySelectorAll('form[data-permission] :is(.question-heading, h3, p:not(:empty))')].every(el => {
			const box = el.getBoundingClientRect();
			return box.top >= 0 && box.bottom <= innerHeight &&
				[box.left + 2, box.right - 2].every(x => el.contains(document.elementFromPoint(x, box.top + box.height/2)));
		})`)
		wait(`document.documentElement.scrollWidth <= innerWidth &&
			[...document.querySelectorAll('form[data-permission] button, form[data-permission] a, #modify-stop')].every(el => {
				const box = el.getBoundingClientRect();
				return box.height >= 44 && box.left >= 0 && box.right <= innerWidth && box.top >= 0 && box.bottom <= innerHeight &&
					el.contains(document.elementFromPoint(box.x + box.width/2, box.y + box.height/2));
			})`)
	}
	outcome := func(kind, state string) {
		t.Helper()
		wait(fmt.Sprintf(`document.querySelector('[data-interaction-state="%s"] [data-permission="%s"] [role=status]') &&
			document.querySelector('#modify-mode').dataset.run === 'idle' && !document.querySelector('form[data-permission]')`, state, kind))
		stable()
	}

	send("Let me copy the shopping list.", "clipboard")
	controls()
	page.capture("permission-request", narrow)
	for _, width := range []int64{390, 1280} {
		page.viewport(width)
		page.run(chromedp.EmulateViewport(width, 844))
		stable()
		controls()
		page.capture("permission-request", width)
	}
	page.run(chromedp.EmulateViewport(narrow, 640))
	stable()
	controls()
	// Activation requires an explicit choice, including from the keyboard.
	page.run(chromedp.Focus(chromedp.CSS(`form[data-permission] button[value="allow"]`)), chromedp.KeyEvent(kb.Enter))
	outcome("clipboard", "completed")
	wait(`clipboardApproved === true && document.querySelector('#modify-mode').dataset.surface === 'artifact'`)
	page.run(chromedp.Click(chromedp.CSS("#modify-grabber")))
	wait(`document.querySelector('#modify-mode').dataset.surface === 'conversation' && document.querySelector('.request-saved')?.innerText.includes('Allowed')`)
	stable()
	page.capture("permission-allowed", narrow)

	send("Use the camera to scan a recipe.", "camera")
	controls()
	page.capture("permission-camera", narrow)
	page.run(chromedp.Click(chromedp.CSS(`form[data-permission] button[value="decline"]`)))
	outcome("camera", "cancelled")
	page.capture("permission-declined", narrow)
	send("Look up recipes by ingredient.", "site")
	controls()
	page.capture("permission-site", narrow)
	page.run(chromedp.Click(chromedp.CSS("#modify-stop")))
	outcome("site", "expired")
	page.capture("permission-cancelled", narrow)

	send("Review sharing for my recipes.", "sharing")
	controls()
	page.run(chromedp.Click(chromedp.CSS(`[data-action="agent-permission#share"]`)))
	wait(`document.querySelector('#share-panel')?.open && !!document.querySelector('form[data-permission="sharing"]')`)
	stable()
	page.capture("permission-sharing", narrow)
	page.run(chromedp.KeyEvent(kb.Escape))
	wait(`!document.querySelector('#share-panel').open`)
	page.run(chromedp.Click(chromedp.CSS(`form[data-permission] button[value="continue"]`)))
	outcome("sharing", "completed")

	// Leave this disclosure open while another real owner tab saves a
	// changed setting. The stale button must refresh, never auto-retry.
	send("Let me download my recipes.", "downloads")
	controls()
	editorCtx, closeEditor := chromedp.NewContext(ctx)
	defer closeEditor()
	editor := connectionBrowser{t, editorCtx}
	editor.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "/edit#security-panel"))
	editor.wait(`document.querySelector('#security-panel')?.open && document.querySelector('#editor-save-status')?.dataset.state === 'saved'`)
	editor.run(chromedp.Evaluate[chromedp.Void](`(() => {
		const links = document.querySelector('#link-select');
		links.value = 'true';
		links.dispatchEvent(new Event('change', { bubbles:true }));
	})()`))
	editor.wait(`!document.querySelector('[data-save-editor]').disabled`)
	editor.run(chromedp.Click(chromedp.CSS("[data-save-editor]")))
	editor.wait(`document.querySelector('#editor-save-status').dataset.state === 'saved'`)
	_, err = chromedp.Call(ctx, cdppage.BringToFront, cdp.Empty{})
	require.NoError(t, err)
	page.run(chromedp.Click(chromedp.CSS(`form[data-permission] button[value="allow"]`)))
	wait(`document.querySelector('form[data-permission="downloads"] .interaction-status')?.textContent.includes('Access changed')`)
	wait(`!!document.querySelector('form[data-permission="downloads"] button[value="allow"]:enabled')`)
	stable()
	controls()
	page.capture("permission-refreshed", narrow)
	other, err := ro.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, other.LinksApproved)
	require.False(t, other.DownloadsApproved)
	page.run(chromedp.Click(chromedp.CSS(`form[data-permission] button[value="allow"]`)))
	outcome("downloads", "completed")
	wait(`downloadsApproved && linksApproved`)
	a, err := ro.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, a.ClipboardApproved)
	require.True(t, a.DownloadsApproved)
	require.True(t, a.LinksApproved)
	require.False(t, a.CameraApproved)
	require.Empty(t, a.NetworkAllowlist)
	require.False(t, a.SharePublicLink)
	require.Zero(t, a.ShareGrantCount)
	session, err := chromedp.Run(ctx, chromedp.Evaluate[string](`document.querySelector('[data-interaction-id]').dataset.sessionId`))
	require.NoError(t, err)
	ro.cfg.Agent.Close(defaultOwnerID, session)
}
