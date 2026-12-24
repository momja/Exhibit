package api

import (
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/momja/Jigsmith/internal/agent"

	"github.com/chromedp/chromedp"
)

// Settings → Agent (Exh-mwgn) over the real page: the Stimulus controller loads
// what the server holds, refuses a save with no key in it, saves, and removes.
// The browser is what proves the controller is registered and its targets match
// the partial, which the Node suite cannot (it drives the module, not the
// template).
func TestAgentSettingsBrowser(t *testing.T) {
	for _, width := range []int64{1280, 390} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			ro := newTestRouter(t)
			ro.cfg.Agent = &agent.Manager{}
			ro.cfg.MockEnabled = true
			app := httptest.NewServer(ro)
			defer app.Close()
			ro.cfg.AppOrigin = app.URL
			b := newModalBrowser(t, width)
			b.run(chromedp.Navigate(app.URL + "/settings#agent"))

			// Nothing stored yet: the section says so and offers no removal. It
			// also lands in view, which is what every "/settings#agent" link on
			// the other pages promises.
			b.wait(`document.getElementById('agent-current')?.hidden === false`)
			b.check(`(() => {
				const box = document.getElementById('agent').getBoundingClientRect();
				return box.top >= document.querySelector('.app-header').getBoundingClientRect().bottom &&
					box.top <= innerHeight && document.documentElement.scrollWidth <= innerWidth;
			})()`)
			b.check(`/No API key saved yet/.test(document.getElementById('agent-current').textContent)`)
			b.check(`document.getElementById('agent-remove').hidden`)
			b.check(`document.getElementById('agent-replace').hidden`)
			// The status region is empty, not missing: hidden or inserted in the
			// same step as its text is what stops a live region being announced.
			b.check(`document.getElementById('agent-status').hidden === false &&
				document.getElementById('agent-status').classList.contains('is-empty')`)

			// Picking a provider suggests its models; a save with no key is
			// refused in place, without a request leaving the page.
			b.eval(`const p=document.getElementById('agent-provider');p.value='anthropic';p.dispatchEvent(new Event('change'))`)
			b.check(`document.getElementById('agent-model').value === 'claude-sonnet-4-5'`)
			b.check(`document.getElementById('agent-model-suggestions').options.length === 3`)
			b.eval(`document.querySelector('.agent-settings-form').requestSubmit()`)
			b.wait(`document.getElementById('agent-status').textContent === 'Enter the API key for Anthropic.'`)

			// Saving takes the key out of the field and puts the masked one in.
			b.eval(`document.getElementById('agent-secret').value='sk-ant-browser-fixture';` +
				`document.getElementById('agent-thinking').value='low';` +
				`document.querySelector('.agent-settings-form').requestSubmit()`)
			b.wait(`document.getElementById('agent-secret').value === '••••••••'`)
			b.check(`/Saved for Anthropic: claude-sonnet-4-5, key sk-…/.test(document.getElementById('agent-current').textContent)`)
			b.check(`!document.getElementById('agent-remove').hidden`)
			b.check(`document.getElementById('agent-save').disabled === false`)
			b.check(`!document.getElementById('agent-status').classList.contains('is-empty')`)
			// Replace key is how a stored key is replaced on a phone, where the
			// read-only stand-in opens no keyboard, so it is a full-size target.
			b.check(`(() => {
				const replace = document.getElementById('agent-replace');
				const box = replace.getBoundingClientRect();
				return !replace.hidden && box.height >= 44 && box.width >= 44 && box.right <= innerWidth;
			})()`)
			b.capture("Exh-mwgn/agent-settings-saved", width)

			// A reload proves the summary is read back from the server.
			b.run(chromedp.Navigate(app.URL + "/settings"))
			b.wait(`document.getElementById('agent-secret')?.value === '••••••••'`)
			b.check(`document.getElementById('agent-secret').readOnly`)
			b.check(`document.getElementById('agent-thinking').value === 'low'`)

			// A server refusal is shown, and the working copy stays put. The key is
			// replaced the way a person replaces it: the stand-in has to be cleared
			// first, or the save would carry "keep the stored key" instead of one.
			b.eval(`window.savedFetch=window.fetch;window.refusedBody=null;` +
				`window.fetch=(url,options)=>options?.method==='PUT'` +
				`? (window.refusedBody=options.body,` +
				`Promise.resolve(new Response('{"error":"Provider unavailable."}',{status:503,headers:{'Content-Type':'application/json'}})))` +
				`: savedFetch(url,options);` +
				`document.getElementById('agent-replace').click()`)
			b.check(`document.getElementById('agent-secret').readOnly === false &&
				document.getElementById('agent-secret').value === ''`)
			b.eval(`document.getElementById('agent-secret').value='sk-ant-other-fixture';` +
				`document.querySelector('.agent-settings-form').requestSubmit()`)
			// What left the page was the key that was typed, not the masked
			// field's "keep the stored one" — the whole point of replacing.
			b.check(`/sk-ant-other-fixture/.test(window.refusedBody || '')`)
			b.wait(`document.getElementById('agent-status').textContent === 'Provider unavailable.'`)
			b.check(`document.getElementById('agent-status').classList.contains('is-error')`)
			b.check(`document.getElementById('agent-secret').value === 'sk-ant-other-fixture'`)
			b.capture("Exh-mwgn/agent-settings-error", width)
			b.eval(`window.fetch=window.savedFetch`)

			// Removing returns the section to its empty state.
			b.eval(`window.confirm=()=>true;document.getElementById('agent-remove').click()`)
			b.wait(`/No API key saved yet/.test(document.getElementById('agent-current').textContent)`)
			b.check(`document.getElementById('agent-remove').hidden`)
			b.check(`document.getElementById('agent-secret').value === ''`)
			b.check(`document.getElementById('agent-secret').readOnly === false`)
		})
	}
}
