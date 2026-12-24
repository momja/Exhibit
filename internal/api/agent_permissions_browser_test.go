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

	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/momja/Jigsmith/internal/egress"
	"github.com/momja/Jigsmith/internal/store"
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
	page.run(chromedp.Evaluate[chromedp.Void](`window.savedPermissions = [];
		document.addEventListener('jigsmith:permission-saved', event => savedPermissions.push(event.detail.permission))`))
	send := func(prompt, kind string) {
		t.Helper()
		submitPermissionPrompt(page, prompt, kind)
		stable()
	}
	controls := func() {
		t.Helper()
		wait(`document.querySelector('#modify-conversation-status').textContent === 'Review' &&
			document.querySelector('#modify-conversation-status').scrollWidth <= document.querySelector('#modify-conversation-status').clientWidth`)
		// The floating preview must step aside for the disclosure itself,
		// even when the buttons were never obstructed.
		wait(`[...document.querySelectorAll('form[data-permission] :is(h3, p:not(:empty))')].every(el => {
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
	help := func(kind string, width int64, escape bool) {
		t.Helper()
		const trigger = "form[data-permission] .help-tip-btn"
		page.run(chromedp.Focus(chromedp.CSS(trigger)), chromedp.KeyEvent(kb.Enter))
		wait(`(() => {
			const tip = document.getElementById("modify-permission-help");
			return tip?.open && tip.matches(":modal") && !tip.closest("#modify-conversation") &&
				document.activeElement === tip.querySelector("h2") && tip.querySelectorAll("button").length === 1 &&
				tip.querySelector(".help-tip-points dd").innerText.trim() &&
				tip.scrollWidth <= tip.clientWidth && tip.scrollHeight <= tip.clientHeight;
		})()`)
		if kind != "sharing" {
			wait(`document.querySelectorAll("#modify-permission-help .permission-flow span").length >= 2`)
		}
		if kind == "clipboard" && width == narrow {
			// Exercise the real htmx replacement while help is open. Closing
			// should put focus on the new info button, never on Allow.
			page.run(chromedp.Evaluate[chromedp.Void](`(() => {
				const card = document.querySelector('[data-interaction-id][data-pending=true]');
				window.previousCard = card;
				document.dispatchEvent(new CustomEvent('jigsmith:agent-event', {detail:{
					sessionId:card.dataset.sessionId, event:{type:'jigsmith_interaction', requestId:card.dataset.interactionId}
				}}));
			})()`))
			wait(`!window.previousCard.isConnected && document.querySelector('#modify-permission-help[open] h2') === document.activeElement`)
		}
		stable()
		page.capture("permission-help-"+kind, width)
		if escape {
			page.run(chromedp.KeyEvent(kb.Escape))
		} else {
			page.run(chromedp.Click(chromedp.CSS("#modify-permission-help [data-modal-dismiss]")))
		}
		wait(`!document.getElementById('modify-permission-help') &&
			document.activeElement.matches('form[data-permission] .help-tip-btn') &&
			document.activeElement.closest('[data-pending=true]') !== null`)
	}
	outcome := func(kind, state string) {
		t.Helper()
		wait(fmt.Sprintf(`document.querySelector('[data-interaction-state="%s"] [data-permission="%s"] [role=status]') &&
			document.querySelector('#modify-mode').dataset.run === 'idle' && !document.querySelector('form[data-permission]')`, state, kind))
		stable()
	}

	send("Let me copy the shopping list.", "clipboard")
	controls()
	wait(`!document.querySelector('[data-permission-check].is-done')?.getClientRects().length`)
	page.capture("permission-request", narrow)
	help("clipboard", narrow, true)
	for _, width := range []int64{390, 1280} {
		page.viewport(width)
		page.run(chromedp.EmulateViewport(width, 844))
		stable()
		controls()
		page.capture("permission-request", width)
		help("clipboard", width, false)
	}
	page.run(chromedp.EmulateViewport(narrow, 640))
	stable()
	controls()
	// Activation requires an explicit choice, including from the keyboard.
	dropPermissionResponse(page)
	page.run(chromedp.Focus(chromedp.CSS(`form[data-permission] button[value="allow"]`)), chromedp.KeyEvent(kb.Enter))
	outcome("clipboard", "completed")
	page.wait(`window.droppedPermissionResponse && clipboardApproved && document.querySelector('#modify-mode').dataset.surface === 'artifact'`)
	page.run(chromedp.Click(chromedp.CSS("#modify-grabber")))
	wait(`document.querySelector('#modify-mode').dataset.surface === 'conversation' && document.querySelector('.request-saved')?.innerText.includes('Allowed')`)
	stable()
	page.capture("permission-allowed", narrow)

	send("Use the camera to scan a recipe.", "camera")
	controls()
	page.capture("permission-camera", narrow)
	help("camera", narrow, false)
	page.run(chromedp.Click(chromedp.CSS(`form[data-permission] button[value="decline"]`)))
	outcome("camera", "cancelled")
	page.capture("permission-declined", narrow)
	send("Look up recipes by ingredient.", "site")
	controls()
	page.capture("permission-site", narrow)
	help("site", narrow, true)
	page.run(chromedp.Click(chromedp.CSS("#modify-stop")))
	outcome("site", "expired")
	page.capture("permission-cancelled", narrow)

	send("Review sharing for my recipes.", "sharing")
	controls()
	page.capture("permission-handoff", narrow)
	help("sharing", narrow, false)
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
	editor.viewport(1280)
	editor.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "/edit#security-panel"))
	editor.wait(`document.body.dataset.currentSettingsSection === 'security-panel' && document.querySelector('#editor-save-status')?.dataset.state === 'saved'`)
	editor.run(chromedp.Evaluate[chromedp.Void](`(() => {
		const links = document.querySelector('#link-select');
		links.checked = true;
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
	help("downloads", narrow, true)
	other, err := ro.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, other.LinksApproved)
	require.False(t, other.DownloadsApproved)
	page.run(chromedp.Click(chromedp.CSS(`form[data-permission] button[value="allow"]`)))
	outcome("downloads", "completed")
	wait(`downloadsApproved && linksApproved`)

	// An editor opened before the approval must not revoke it when
	// saving an unrelated title, even though the source is unchanged.
	_, err = chromedp.Call(editorCtx, cdppage.BringToFront, cdp.Empty{})
	require.NoError(t, err)
	editor.run(chromedp.Evaluate[chromedp.Void](`(() => {
		const title = document.querySelector('#title');
		title.value = 'Spring recipes';
		title.dispatchEvent(new Event('input', { bubbles:true }));
	})()`))
	editor.wait(`!document.querySelector('[data-save-editor]').disabled`)
	editor.run(chromedp.Click(chromedp.CSS("[data-save-editor]")))
	editor.wait(`document.querySelector('#editor-save-status').dataset.state === 'saved'`)
	a, err := ro.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Equal(t, "Spring recipes", a.Title)
	require.True(t, a.DownloadsApproved, "a title edit must preserve the new approval")
	editor.wait(`document.querySelector('#dl-select').checked`)
	editor.run(chromedp.Evaluate[chromedp.Void](`document.querySelector('#security-panel').scrollIntoView({block:'center', behavior:'instant'})`))
	editor.capture("permission-editor", 1280)
	require.True(t, a.ClipboardApproved)
	require.True(t, a.LinksApproved)
	require.False(t, a.CameraApproved)
	require.Empty(t, a.NetworkAllowlist)
	require.False(t, a.SharePublicLink)
	require.Zero(t, a.ShareGrantCount)
	saved, err := chromedp.Run(ctx, chromedp.Evaluate[[]string](`savedPermissions`))
	require.NoError(t, err)
	require.Equal(t, []string{"clipboard", "downloads"}, saved, "refresh each committed permission once, including after a lost response")
	session, err := chromedp.Run(ctx, chromedp.Evaluate[string](`document.querySelector('[data-interaction-id]').dataset.sessionId`))
	require.NoError(t, err)
	ro.cfg.Agent.Close(defaultOwnerID, session)
}

// The server commits, delivers to Pi and publishes the interaction event.
// Lose only the browser's acknowledgment of the next successful owner reply.
func dropPermissionResponse(page connectionBrowser) {
	page.t.Helper()
	page.run(chromedp.Evaluate[chromedp.Void](`(() => {
		const fetch = window.apiFetch;
		window.apiFetch = async (path, options) => {
			const response = await fetch(path, options);
			if (options?.method === 'POST' && path.includes('/interactions/') && response.status === 204) {
				window.apiFetch = fetch;
				window.droppedPermissionResponse = true;
				throw new TypeError('Response lost');
			}
			return response;
		};
	})()`))
}

func submitPermissionPrompt(page connectionBrowser, prompt, kind string) {
	page.t.Helper()
	page.run(chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`(() => {
			const open = document.querySelector('#modify-mode').dataset.surface === 'conversation';
			const field = document.querySelector(open ? '#modify-reply-text' : '#modify-request');
			field.value = %q;
			field.dispatchEvent(new Event('input', { bubbles:true }));
			if (open) document.querySelector('#modify-reply').requestSubmit();
			else document.querySelector('#modify-send').click();
		})()`, prompt)))
	// Modify takes focus as it opens the card. Wait for that handoff
	// before interacting with a control from the keyboard.
	page.run(chromedp.Poll[chromedp.Void](fmt.Sprintf(`document.querySelector('#modify-mode').dataset.surface === 'conversation' &&
			document.querySelector('form[data-permission="%s"]')?.closest('[data-interaction-id]') === document.activeElement`, kind), chromedp.WithPollingTimeout(35*time.Second)))
}

// The sandbox can run in a separate Chromium process. Exercise the fixture's
// controls through a private reply port without evaluating JS inside the frame.
func permissionFixture(page connectionBrowser, action string) string {
	page.t.Helper()
	ctx, cancel := context.WithTimeout(page.ctx, 15*time.Second)
	defer cancel()
	reply, err := chromedp.Run(ctx, chromedp.Evaluate[string](fmt.Sprintf(`new Promise(resolve => {
		const channel = new MessageChannel();
		channel.port1.onmessage = ({ data }) => { channel.port1.close(); resolve(data); };
		document.querySelector('#live-artifact-frame').contentWindow.postMessage(%q, '*', [channel.port2]);
	})`, action), chromedp.EvalAwaitPromise))
	require.NoError(page.t, err, action)
	return reply
}

// The owner can approve the saved version before the preview switches to it.
// The old frame must not receive that grant. The new one must see it on first use.
func TestModifyPermissionAfterEditBrowser(t *testing.T) {
	h := newPiHarness(t)
	ro := h.router
	id := createArtifact(t, ro, map[string]any{
		"title": "Shopping list",
		"body": `<!doctype html><title>Shopping list</title>
			<style>body{padding:7rem 8%;background:#fff7e8;color:#34452b;font:18px system-ui}h1{font:600 2em Georgia}
			button{font:inherit;border:0;padding:.6em 1em;border-radius:.5em;background:#34452b;color:white}</style>
			<h1>Shopping list</h1><ul><li>Two lemons</li></ul><!-- copy -->
			<script>addEventListener('message', event => {
				if (event.source !== parent || event.data !== 'copy' || !event.ports[0]) return;
				const control = document.getElementById('copy');
				const observer = new MutationObserver(() => {
					observer.disconnect();
					event.ports[0].postMessage(control.textContent);
				});
				observer.observe(control, {childList: true});
				control.click();
			})</script>`,
	})
	app := serveInferenceBrowser(t, ro, 0)
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx := browserTab(t, browser)
	page := connectionBrowser{t, ctx}
	page.run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"))
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify'`)
	page.run(chromedp.Evaluate[chromedp.Void](`(() => {
		window.copies = [];
		Object.defineProperty(navigator, 'clipboard', {value:{writeText:async text => copies.push(text)}});
		window.originalRevision = document.querySelector('#live-artifact-frame').dataset.sourceRevision;
		document.addEventListener('jigsmith:preview-reloaded', () => {
			window.loadedRevision = document.querySelector('#live-artifact-frame').dataset.sourceRevision;
		});
	})()`))
	submitPermissionPrompt(page, "Add a button to copy the shopping list.", "clipboard")
	// Hold preview renewal until the permission read has completed. This
	// fixes the response order without replacing either server response.
	page.run(chromedp.Evaluate[chromedp.Void](`(() => {
		const fetch = window.apiFetch;
		const artifact = '/api/artifacts/' + ID;
		const gate = new Promise(resolve => { window.releasePreview = resolve; });
		window.apiFetch = async (path, options) => {
			if (path === artifact + '/preview') await gate;
			const response = await fetch(path, options);
			if (path === artifact && response.ok) {
				const json = response.json.bind(response);
				response.json = async () => {
					const data = await json();
					window.approvalRead = data.clipboard_approved && data.source_revision !== originalRevision;
					return data;
				};
			}
			return response;
		};
	})()`))
	page.run(chromedp.Focus(chromedp.CSS(`form[data-permission="clipboard"] button[value="allow"]`)), chromedp.KeyEvent(kb.Enter))
	page.wait(`window.approvalRead === true`)
	page.wait(`clipboardApproved === false`)
	page.run(chromedp.Evaluate[chromedp.Void](`releasePreview()`))
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' &&
		window.loadedRevision && loadedRevision !== originalRevision && !document.activeViewTransition &&
		document.querySelector('#modify-mode').dataset.surface === 'artifact'`)
	require.Equal(t, "Copied", permissionFixture(page, "copy"))
	got, err := chromedp.Run(ctx, chromedp.Evaluate[[]string](`copies`))
	require.NoError(t, err)
	require.Equal(t, []string{"Two lemons"}, got, "new preview must use the approval without another prompt")
	page.wait(`!document.querySelector('#clip-modal').open && !document.activeViewTransition`)
	page.capture("permission-after-edit", 390)
}

// A permission changes policy, not the user's draft. Exercise an actual
// request through the still-running frame and a local TLS fixture.
func TestModifyPermissionPreservesDraftBrowser(t *testing.T) {
	h := newPiHarness(t)
	ro := h.router
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "Fresh basil")
	}))
	t.Cleanup(upstream.Close)
	ro.cfg.Relay = RelayConfig{Enabled: true, GateFactory: egress.NewForTests}
	id := createArtifact(t, ro, map[string]any{
		"title": "Recipe notes",
		"body": fmt.Sprintf(`<!doctype html><title>Recipe notes</title>
			<style>body{padding:7rem 1rem;background:#fff7e8;color:#34452b;font:18px system-ui}input{display:block;padding:8px;font:inherit}</style>
			<h1>Recipe notes</h1><label>My shopping list<input id="draft"></label><p id="ingredient"></p>
			<script>addEventListener('message', async event => {
				if (event.source !== parent || !event.ports[0]) return;
				const draft = document.getElementById('draft');
				const ingredient = document.getElementById('ingredient');
				switch (event.data) {
				case 'type': draft.value = 'Two lemons'; break;
				case 'read': break;
				case 'search':
					ingredient.textContent = await (await fetch(%q)).text();
					event.ports[0].postMessage(ingredient.textContent);
					return;
				default: return;
				}
				event.ports[0].postMessage(draft.value);
			});
			parent.postMessage('recipe-ready', '*')</script>`, upstream.URL+"/recipes"),
	})
	require.NoError(t, ro.cfg.Store.SetOriginDecision(t.Context(), defaultOwnerID, id, upstream.URL, store.DecisionAllow, "test"))
	app := serveInferenceBrowser(t, ro, 0)
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx := browserTab(t, browser)
	page := connectionBrowser{t, ctx}
	// The lazy frame can become ready after Modify, including on a reload.
	_, err = chromedp.Call(ctx, cdppage.AddScriptToEvaluateOnNewDocument, cdppage.AddScriptToEvaluateOnNewDocumentParams{
		Source: `if (top === self) {
			window.recipeLoads = 0;
			addEventListener('message', event => {
				if (event.data === 'recipe-ready' && event.source === document.getElementById('live-artifact-frame')?.contentWindow) recipeLoads++;
			});
		}`,
	})
	require.NoError(t, err)
	page.run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"))
	page.wait(`window.recipeLoads === 1 && document.querySelector('#modify-mode')?.dataset.intent === 'modify'`)
	approve := func(kind, prompt string) {
		t.Helper()
		submitPermissionPrompt(page, prompt, kind)
		allow := fmt.Sprintf(`form[data-permission="%s"] button[value="allow"]`, kind)
		page.run(chromedp.Focus(chromedp.CSS(allow)), chromedp.KeyEvent(kb.Enter))
		page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' &&
			document.querySelector('#modify-mode').dataset.surface === 'artifact' &&
			document.querySelector('#modify-status').textContent === 'Permission saved'`)
	}
	require.Equal(t, "Two lemons", permissionFixture(page, "type"))
	approve("relay", "Use server requests for recipe search.")
	require.Equal(t, "Two lemons", permissionFixture(page, "read"))
	require.Equal(t, "Fresh basil", permissionFixture(page, "search"))
	page.wait(`document.querySelector('#site-reload-banner').hidden && !document.activeViewTransition`)
	page.capture("permission-relay-draft", 390)

	dropPermissionResponse(page)
	approve("site", "Look up recipes by ingredient.")
	page.wait(`window.droppedPermissionResponse && !document.querySelector('#site-reload-banner').hidden`)
	require.Equal(t, "Two lemons", permissionFixture(page, "read"))
	page.wait(`!document.activeViewTransition && !document.getAnimations().some(a => a.effect?.getTiming().iterations !== Infinity && a.playState === 'running')`)
	page.run(chromedp.Click(chromedp.CSS("#modify-dismiss")))
	page.wait(`document.querySelector('#modify-notice').hidden && !document.querySelector('#site-reload-banner').hidden`)
	page.capture("permission-site-draft", 390)
	page.run(chromedp.Click(chromedp.CSS("#site-reload")))
	page.wait(`window.recipeLoads === 2 && document.querySelector('#site-reload-banner').hidden && !document.querySelector('#al-status').textContent`)
	require.Empty(t, permissionFixture(page, "read"))
}
