package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/agentscope"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// A2: a confirmed version restore locks the page (editing and Save
// unavailable, a live "Restoring version N...") until it lands, and
// unlocks on failure with the server's reason.
func TestVersionRestoreLocksPageBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{
		"title": "Restore subject", "body": "<html><body><p>restore v1</p></body></html>",
	})
	patch := doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{
		"body": "<html><body><p>restore v2</p></body></html>",
	})
	require.Equal(t, 200, patch.Code, patch.Body.String())

	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#versions-panel")))
	page.wait(`!!document.querySelector('[data-action="restore"]')`)
	page.eval(`
		window.confirm = () => true;
		window.__restoreMode = 'fail';
		window.__releaseRestore = null;
		const original = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			if (String(url).includes('/versions/') && String(url).includes('/restore')) {
				if (window.__restoreMode === 'fail') {
					return new Promise(resolve => setTimeout(() => resolve(new Response(
						JSON.stringify({ error: 'restore refused by server' }),
						{ status: 503, headers: { 'Content-Type': 'application/json' } })), 300));
				}
				return new Promise(resolve => { window.__releaseRestore = () => resolve(original(url, opts)); });
			}
			return original(url, opts);
		};
	`)
	// First attempt fails: the reason shows and every control is back
	// in its correct state (unfrozen, restore available again, the
	// running header notice gone, Save still off because nothing is dirty).
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="restore"]`))))
	page.wait(`document.querySelector('.versions-restore-failure:not([hidden])')?.textContent.includes('restore refused by server')`)
	page.wait(`!document.querySelector('main').inert && !document.getElementById('title').disabled &&
		!document.querySelector('[data-action="restore"]').disabled &&
		document.getElementById('save-button').disabled === true &&
		!(document.querySelector('.editor-save-message')?.textContent || '').includes('Restoring version')`)
	require.Contains(t, getArtifactBody(t, r, id), "restore v2", "the failed restore changed nothing")

	// Second attempt is gated in flight: the page locks while it runs.
	page.eval(`window.__restoreMode = 'gate'`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="restore"]`))))
	page.wait(`document.getElementById('versions-status').textContent.includes('Restoring version')`)
	page.wait(`document.querySelector('main').inert === true && document.getElementById('save-button').disabled === true`)
	// The running message also rides the header notice outside <main>.
	page.wait(`document.querySelector('.editor-save-message')?.textContent?.includes('Restoring version')`)
	// A real typing attempt (focus + insertText), not a programmatic
	// value set: an inert field takes neither.
	page.eval(`(() => { const t = document.getElementById('title'); t.focus(); document.execCommand('insertText', false, 'TYPED'); })()`)
	typedValue, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.getElementById('title').value`))
	require.NoError(t, err)
	require.Equal(t, "Restore subject", typedValue, "typing after confirming a restore is unavailable, not silently lost on reload")
	page.eval(`window.__releaseRestore && window.__releaseRestore()`)
	// The successful restore reloads the page; poll through the reload.
	require.Eventually(t, func() bool {
		v, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.getElementById('body')?.value || ''`))
		return err == nil && strings.Contains(v, "restore v1")
	}, 15*time.Second, 200*time.Millisecond, "the restored source lands after reload")
	require.Contains(t, getArtifactBody(t, r, id), "restore v1")
	typed, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.getElementById('title').value`))
	require.NoError(t, err)
	require.Equal(t, "Restore subject", typed, "the typed-after-confirm text is nowhere: it was never accepted")
}

// 5B-1/4: generation holds only Save. While a glance or Home Screen
// generation runs (up to minutes), the owner can navigate to another
// section and type; Save stays disabled, the page is not frozen, and
// text typed meanwhile is still here, unsaved, when the run finishes.
func TestGenerationDoesNotFreezePageBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	// Generation buttons render only when an agent manager and a key
	// exist; the runs themselves are stubbed client-side below, so no
	// agent process is ever spawned.
	mgr, err := agent.New(agent.Config{WorkRoot: t.TempDir(), Credentials: agentscope.NewRegistry()}, r.cfg.Store)
	require.NoError(t, err)
	r.cfg.Agent = mgr
	require.NoError(t, r.cfg.Store.SetAgentKey(t.Context(), &store.AgentKey{
		OwnerID: defaultOwnerID, Provider: "anthropic", KeyCiphertext: "sealed"}))
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}

	fakeGeneration := func() {
		page.eval(`
			window.__fakeSources = [];
			window.apiEventSource = () => {
				const src = { onmessage: null, onerror: null, close() {} };
				window.__fakeSources.push(src);
				return src;
			};
			const original = window.fetch.bind(window);
			window.fetch = (url, opts = {}) => {
				if (String(url).includes('/generate')) {
					return Promise.resolve(new Response(JSON.stringify({ session_id: 'gsess', stream_id: 'gstream', sse_ticket: 'gticket' }),
						{ status: 200, headers: { 'Content-Type': 'application/json' } }));
				}
				return original(url, opts);
			};
		`)
	}
	// Glance generation.
	id := createArtifact(t, r, map[string]any{"title": "Gen glance", "body": "<html><body>hi</body></html>"})
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#widget-panel")))
	page.wait(`!!document.getElementById('widget-src')`)
	fakeGeneration()
	page.eval(`document.getElementById('widget-generate').click()`)
	page.wait(`window.__fakeSources.length >= 1`)
	page.wait(`!document.querySelector('main').inert && document.getElementById('save-button').disabled === true`)
	// Type a title on the index, and newer glance HTML, during the run.
	page.eval(`document.querySelector('.app-header-back').click()`)
	page.wait(`document.querySelector('.settings-index').checkVisibility()`)
	page.eval(`(() => { const t = document.getElementById('title'); t.focus(); document.execCommand('insertText', false, 'TYPED'); })()`)
	page.eval(`document.querySelector('[data-settings-row="widget-panel"]').click()`)
	page.eval(`(() => { const t = document.getElementById('widget-src'); t.value = '<p>typed during generation</p>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	page.eval(`window.__fakeSources[0].onmessage({ data: JSON.stringify({ type: 'jigsmith_widget_saved' }) })`)
	page.wait(`document.getElementById('widget-status').textContent.includes('generated')`)
	page.wait(`!document.getElementById('save-button').disabled && !document.querySelector('main').inert`)
	title, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.getElementById('title').value`))
	require.NoError(t, err)
	require.Contains(t, title, "TYPED", "the title typed during glance generation is still here")
	widget, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.getElementById('widget-src').value`))
	require.NoError(t, err)
	require.Contains(t, widget, "typed during generation", "newer glance text survives the generation")
	require.Equal(t, "Unsaved", page.text(`[data-unsaved-changes-target="status"]`))

	// Home Screen generation.
	id2 := createArtifact(t, r, map[string]any{"title": "Gen home", "body": "<html><body>hi</body></html>"})
	// The typed title is still unsaved: leave through the editor-exit
	// allowance instead of hanging on its beforeunload prompt.
	page.eval(`document.body.dispatchEvent(new CustomEvent('jigsmith:editor-exit'))`)
	require.NoError(t, chromedp.Do(tab, chromedp.Navigate(appURL+"/artifacts/"+id2+"/edit#home-screen")))
	page.wait(`!!document.querySelector('[data-action="home-editor#chooseLayout"]') &&
		!document.querySelector('[data-home-editor-target="generate"]').disabled`)
	fakeGeneration()
	page.eval(`document.querySelector('[data-home-editor-target="choices"] [data-home-editor-target="generate"]').click()`)
	page.wait(`window.__fakeSources.length >= 1`)
	page.wait(`!document.querySelector('main').inert && document.getElementById('save-button').disabled === true &&
		!document.querySelector('[data-home-editor-target="cancel"]').hidden`)
	page.eval(`document.querySelector('.app-header-back').click()`)
	page.wait(`document.querySelector('.settings-index').checkVisibility()`)
	page.eval(`(() => { const t = document.getElementById('title'); t.focus(); document.execCommand('insertText', false, 'TYPED'); })()`)
	page.eval(`window.__fakeSources[0].onmessage({ data: JSON.stringify({ type: 'jigsmith_home_widget_saved', artifactId: ` + jsQuote(id2) + ` }), lastEventId: '1' })`)
	page.wait(`document.querySelector('[data-home-editor-target="cancel"]').hidden && !document.querySelector('main').inert`)
	title, err = chromedp.Run(tab, chromedp.Evaluate[string](`document.getElementById('title').value`))
	require.NoError(t, err)
	require.Contains(t, title, "TYPED", "the title typed during Home generation is still here")
	require.Equal(t, "Unsaved", page.text(`[data-unsaved-changes-target="status"]`))
}

// A2: text typed through the end of a glance generation keeps focus
// and its text, and exactly one generate POST is made. A successful
// Check and preview still returns focus to Check.
func TestGenerationFinishDoesNotStealFocusBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	mgr, err := agent.New(agent.Config{WorkRoot: t.TempDir(), Credentials: agentscope.NewRegistry()}, r.cfg.Store)
	require.NoError(t, err)
	r.cfg.Agent = mgr
	require.NoError(t, r.cfg.Store.SetAgentKey(t.Context(), &store.AgentKey{
		OwnerID: defaultOwnerID, Provider: "anthropic", KeyCiphertext: "sealed"}))
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}

	id := createArtifact(t, r, map[string]any{"title": "Focus glance", "body": "<html><body>hi</body></html>"})
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#widget-panel")))
	page.wait(`!!document.getElementById('widget-src') && !document.getElementById('widget-generate').disabled`)
	page.eval(`
		window.__genPosts = 0;
		window.__fakeSources = [];
		window.apiEventSource = () => {
			const src = { onmessage: null, onerror: null, close() {} };
			window.__fakeSources.push(src);
			return src;
		};
		const original = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			if (String(url).includes('/widget/generate')) {
				window.__genPosts++;
				return Promise.resolve(new Response(JSON.stringify({ session_id: 'gsess', stream_id: 'gstream', sse_ticket: 'gticket' }),
					{ status: 200, headers: { 'Content-Type': 'application/json' } }));
			}
			return original(url, opts);
		};
		document.getElementById('widget-generate').click();
	`)
	page.wait(`window.__fakeSources.length >= 1`)
	// Type in the title through the end of the run.
	page.eval(`(() => { const t = document.getElementById('title'); t.focus(); document.execCommand('insertText', false, 'TYPED'); })()`)
	page.eval(`window.__fakeSources[0].onmessage({ data: JSON.stringify({ type: 'jigsmith_widget_saved' }) })`)
	page.wait(`document.getElementById('widget-status').textContent.includes('generated')`)
	focused, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.activeElement?.id || ''`))
	require.NoError(t, err)
	require.Equal(t, "title", focused, "the finishing glance generation did not steal focus from typing")
	posts, err := chromedp.Run(tab, chromedp.Evaluate[int](`window.__genPosts`))
	require.NoError(t, err)
	require.Equal(t, 1, posts, "a stray Space must not become a second paid generation")
	title, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.getElementById('title').value`))
	require.NoError(t, err)
	require.Contains(t, title, "TYPED")

	// Successful Check and preview returns focus to Check (it had it).
	id2 := createArtifact(t, r, map[string]any{"title": "Check focus", "body": "<html><body>hi</body></html>"})
	putHomeWidget(t, r, id2)
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900)))
	page.eval(`document.body.dispatchEvent(new CustomEvent('jigsmith:editor-exit'))`)
	require.NoError(t, chromedp.Do(tab, chromedp.Navigate(appURL+"/artifacts/"+id2+"/edit#home-screen")))
	page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-home-editor-target="preview"]`))))
	page.wait(`document.querySelector('[data-home-editor-target="status"]').textContent === 'Preview ready.'`)
	focused2, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.activeElement?.dataset?.homeEditorTarget || ''`))
	require.NoError(t, err)
	require.Equal(t, "preview", focused2, "focus returns to Check when it was on Check")
}

// B9+B10: a malformed export says it could not be read and returns
// focus to Export; a failed Export returns focus to its button.
func TestStateExportMalformedAndFocusBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Export read", "body": "<html><body>hi</body></html>"})
	require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id,
		map[string]string{"demo": `"v1"`}, true))
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#state-panel")))
	page.wait(`!!document.querySelector('#state-add-btn:not([disabled])')`)
	page.eval(`
		window.__exportMode = 'malformed';
		const original = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			if (String(url).includes('/state') && (!opts.method || opts.method.toUpperCase() === 'GET') && !String(url).includes('?')) {
				if (window.__exportMode === 'malformed') {
					return Promise.resolve(new Response('this is not json', { status: 200, headers: { 'Content-Type': 'application/json' } }));
				}
				if (window.__exportMode === 'fail') return Promise.reject(new TypeError('Failed to fetch'));
			}
			return original(url, opts);
		};
	`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#state-export"))))
	page.wait(`document.getElementById('state-export-status').textContent === "Couldn't read the saved data. No file was downloaded."`)
	focused, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.activeElement?.id || ''`))
	require.NoError(t, err)
	require.Equal(t, "state-export", focused, "the failed export returns focus to its button")
	page.eval(`window.__exportMode = 'fail'`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#state-export"))))
	page.wait(`document.getElementById('state-export-status').textContent === "Couldn't reach Jigsmith to export saved data. Try again."`)
	focused2, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.activeElement?.id || ''`))
	require.NoError(t, err)
	require.Equal(t, "state-export", focused2)
}

// B6: a failed restore while the owner is on the index is reported in
// the header; the leave dialog names the frozen change, not a generation.
func TestFailedRestoreOnIndexAndLeaveFrozenTextBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Restore index", "body": "<html><body><p>r1</p></body></html>"})
	require.Equal(t, 200, doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"body": "<html><body><p>r2</p></body></html>"}).Code)
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#versions-panel")))
	page.wait(`!!document.querySelector('[data-action="restore"]')`)
	page.eval(`
		window.confirm = () => true;
		window.__release = null;
		const original = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			if (String(url).includes('/restore')) {
				window.__restoreSeen = true;
				return new Promise(resolve => { window.__release = () => resolve(new Response(
					JSON.stringify({ error: 'restore refused by server' }),
					{ status: 503, headers: { 'Content-Type': 'application/json' } })); });
			}
			return original(url, opts);
		};
	`)
	// Dirty the page so the leave dialog is in play, then restore.
	page.eval(`(() => { const t = document.getElementById('title'); t.value += 'x'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="restore"]`))))
	page.wait(`window.__restoreSeen === true && document.querySelector('main').inert === true`)
	// The leave dialog, while the freeze (not a generation) holds:
	page.eval(`document.querySelector('.app-header-actions a')?.click()`)
	page.wait(`!!document.querySelector('dialog[open]')`)
	page.eval(`document.querySelector('[data-action="unsaved-changes#saveAndLeave"]').click()`)
	page.wait(`document.querySelector('[data-unsaved-changes-target="leaveStatus"]').textContent === 'Wait for the current change to finish, then save.'`)
	page.eval(`document.querySelector('[data-modal-dismiss]')?.click()`)
	// Back to the index (the header control is outside the frozen main),
	// then let the restore fail.
	page.eval(`document.querySelector('.app-header-back').click()`)
	page.wait(`document.querySelector('.settings-index').checkVisibility()`)
	page.eval(`window.__release()`)
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't restore: restore refused by server")`)
	require.Contains(t, getArtifactBody(t, r, id), "r2", "the failed restore changed nothing")
}

// B10: a failed state import returns focus to the Import button.
func TestFailedImportReturnsFocusBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Import focus", "body": "<html><body>hi</body></html>"})
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#state-panel")))
	page.wait(`!!document.querySelector('#state-add-btn:not([disabled])')`)
	page.eval(`
		const original = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			if (String(url).includes('/state/import')) return Promise.reject(new TypeError('Failed to fetch'));
			return original(url, opts);
		};
		const dt = new DataTransfer();
		dt.items.add(new File(['{}'], 'x.json', { type: 'application/json' }));
		const input = document.getElementById('state-import-file');
		input.files = dt.files;
		input.dispatchEvent(new Event('change', { bubbles: true }));
	`)
	page.wait(`document.getElementById('state-import-status').textContent === "Couldn't reach Jigsmith to import saved data. Try again."`)
	focused, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.activeElement?.id || ''`))
	require.NoError(t, err)
	require.Equal(t, "state-import", focused, "the failed import returns focus to its button")
}

func TestCompletionKeepsFocusAndSectionBrowser(t *testing.T) {
	focusTitle := func(page settingsPage) { typeTitle(page, "Unfinished") }

	t.Run("header Save failing for Home", func(t *testing.T) {
		r, _ := newScopedTestRouter(t)
		id := createArtifact(t, r, map[string]any{"title": "Held home", "body": "<html><body>hi</body></html>"})
		putHomeWidget(t, r, id)
		tab, appURL := settingsTab(t, r)
		page := settingsPage{t, tab}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(320, 640), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#home-screen")))
		page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
		editDefinition(page, "Open items", "Held items")
		page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
		installGate(page, "/home-widget", "PUT", "hold503")
		require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
		page.wait(`window.__gated === true`)
		goIndex(page)
		focusTitle(page)
		page.eval(`window.__releaseGate()`)
		page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't save Home Screen")`)
		finishTyping(t, page, "")
		require.True(t, page.evalBool(`!!document.querySelector('[data-unsaved-changes-target="showIssue"]:not([hidden])')`), "the report waits behind Show")
		page.eval(`document.querySelector('[data-unsaved-changes-target="showIssue"]').click()`)
		page.wait(`document.body.dataset.currentSettingsSection === 'home-screen'`)
		require.NoError(t, chromedp.Do(tab, chromedp.Sleep(350*time.Millisecond)))
		require.Equal(t, 1, writeCount(page, "/home-widget", "PUT"), "the typed space sent no second write")
	})

	t.Run("header Save failing for saved data", func(t *testing.T) {
		r, _ := newScopedTestRouter(t)
		id := createArtifact(t, r, map[string]any{"title": "Held data", "body": "<html><body>hi</body></html>"})
		require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"v1"`}, true))
		tab, appURL := settingsTab(t, r)
		page := settingsPage{t, tab}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(320, 640), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#state-panel")))
		page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
		page.eval(`(() => { const i = document.querySelector('.state-row input'); i.value = 'LOCAL'; i.dispatchEvent(new Event('input', { bubbles: true })); })()`)
		installGate(page, "/state", "PUT", "hold503")
		require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
		page.wait(`window.__gated === true`)
		goIndex(page)
		focusTitle(page)
		page.eval(`window.__releaseGate()`)
		page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't save \"note\"")`)
		finishTyping(t, page, "")
		require.NoError(t, chromedp.Do(tab, chromedp.Sleep(350*time.Millisecond)))
		require.Equal(t, 1, writeCount(page, "/state", "PUT"))
	})

	t.Run("header Save failing for the artifact", func(t *testing.T) {
		r, _ := newScopedTestRouter(t)
		id := createArtifact(t, r, map[string]any{"title": "Held source", "body": "<html><body>one</body></html>"})
		tab, appURL := settingsTab(t, r)
		page := settingsPage{t, tab}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(320, 640), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#source-panel")))
		page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><body>local edit</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
		installGate(page, "/api/artifacts/", "PATCH", "hold503")
		require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
		page.wait(`window.__gated === true`)
		goIndex(page)
		focusTitle(page)
		page.eval(`window.__releaseGate()`)
		page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't save") && document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('held failure')`)
		finishTyping(t, page, "")
		require.NoError(t, chromedp.Do(tab, chromedp.Sleep(350*time.Millisecond)))
		require.Equal(t, 1, writeCount(page, "/api/artifacts/", "PATCH"))
	})

	t.Run("header Save failing, pressed without focusing Save (Safari)", func(t *testing.T) {
		r, _ := newScopedTestRouter(t)
		id := createArtifact(t, r, map[string]any{"title": "Safari press", "body": "<html><body>one</body></html>"})
		tab, appURL := settingsTab(t, r)
		page := settingsPage{t, tab}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(320, 640), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#source-panel")))
		page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><body>local edit</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
		installGate(page, "/api/artifacts/", "PATCH", "hold503")
		// The Safari shape: the tap starts the save but focus never leaves
		// the field being typed in. element.click() models the press
		// without a focus move; Title then keeps focus through the flight.
		page.eval(`document.getElementById('save-button').click()`)
		page.wait(`window.__gated === true`)
		goIndex(page)
		focusTitle(page)
		page.eval(`window.__releaseGate()`)
		page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't save")`)
		finishTyping(t, page, "")
		require.True(t, page.evalBool(`!!document.querySelector('[data-unsaved-changes-target="showIssue"]:not([hidden])')`), "the report waits behind Show, not over the typist")
		require.NoError(t, chromedp.Do(tab, chromedp.Sleep(350*time.Millisecond)))
		require.Equal(t, 1, writeCount(page, "/api/artifacts/", "PATCH"))
	})

	t.Run("Actions Retry by script click while typing in Title", func(t *testing.T) {
		for _, width := range []int{320, 1280} {
			t.Run(fmt.Sprint(width), func(t *testing.T) {
				r, _ := newScopedTestRouter(t)
				id := hostedTracker(t, r)
				tab, appURL := settingsTab(t, r)
				page := settingsPage{t, tab}
				height := 640
				if width == 1280 {
					height = 800
				}
				require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(int64(width), int64(height)), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#actions-panel")))
				page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
				page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
				// An ordinary refresh failure (no approval confirmation in
				// flight): a title save whose policy refresh answers 503.
				installGate(page, "edit-actions", "GET", "hold503")
				page.eval(`(() => { const t = document.getElementById('title'); t.value = 'Refresh me'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
				require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`window.__gated === true`)
				page.eval(`window.__releaseGate()`)
				page.wait(`!document.querySelector('[data-action-settings-target="retry"]').hidden`)
				wantSection := "actions-panel"
				if width == 320 {
					goIndex(page)
					wantSection = ""
				}
				focusTitle(page)
				page.eval(`window.__gateSub = '__never__'`)
				// Safari shape: the tap starts the re-read but focus never leaves
				// the field being typed in. Completion must not take it.
				page.eval(`document.querySelector('[data-action-settings-target="retry"]').click()`)
				page.wait(`document.querySelector('[data-action-settings-target="retry"]').hidden && document.querySelector('#actions-panel input[name="modify"]').checked`)
				finishTyping(t, page, wantSection)
			})
		}
	})

	t.Run("network review arrival", func(t *testing.T) {
		r, _ := newScopedTestRouter(t)
		id := createArtifact(t, r, map[string]any{"title": "Held review", "body": "<html><body>hi</body></html>"})
		tab, appURL := settingsTab(t, r)
		page := settingsPage{t, tab}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(320, 640), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#source-panel")))
		page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><head><script src="https://held.example.com/x.js"></script></head><body>hi</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
		installGate(page, "network-approval", "GET", "hold200")
		require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
		page.wait(`window.__gated === true`)
		goIndex(page)
		focusTitle(page)
		page.eval(`window.__releaseGate()`)
		page.wait(`!!document.querySelector('[data-network-review-heading]')`)
		finishTyping(t, page, "")
		require.Equal(t, 1, writeCount(page, "/api/artifacts/", "PATCH"), "only the save itself was written")
	})

	t.Run("Save Home Screen widget with its automatic check", func(t *testing.T) {
		r, _ := newScopedTestRouter(t)
		id := createArtifact(t, r, map[string]any{"title": "Held widget", "body": "<html><body>hi</body></html>"})
		putHomeWidget(t, r, id)
		tab, appURL := settingsTab(t, r)
		page := settingsPage{t, tab}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(1280, 900), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#home-screen")))
		page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
		editDefinition(page, "Open items", "Held items")
		page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
		installGate(page, "/home-widget", "PUT", "hold200")
		require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-home-editor-target="save"]`))))
		page.wait(`window.__gated === true`)
		focusTitle(page)
		page.eval(`window.__releaseGate()`)
		page.wait(`document.querySelector('[data-home-editor-target="saveStatus"]').textContent.includes('saved')`)
		page.wait(`document.querySelector('[data-home-editor-target="status"]').textContent === 'Preview ready.'`)
		finishTyping(t, page, "home-screen")
		require.NoError(t, chromedp.Do(tab, chromedp.Sleep(350*time.Millisecond)))
		require.Equal(t, 1, writeCount(page, "/home-widget", "PUT"))
	})

	t.Run("Allow selected sites", func(t *testing.T) {
		r, _ := newScopedTestRouter(t)
		id := createArtifact(t, r, map[string]any{"title": "Held allow", "body": "<html><body>hi</body></html>"})
		tab, appURL := settingsTab(t, r)
		page := settingsPage{t, tab}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(1280, 900), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#source-panel")))
		page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><head><script src="https://allowed.example.com/x.js"></script></head><body>hi</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
		require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
		page.wait(`!!document.querySelector('[data-network-review-heading]')`)
		// The page freezes for an approval, so Title cannot be typed into
		// mid-flight: type before the press and prove it survives.
		page.eval(`(() => { const t = document.getElementById('title'); t.value += ' Draft'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
		installGate(page, "/api/artifacts/", "PATCH", "hold200")
		before := writeCount(page, "/api/artifacts/", "PATCH")
		require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`button[onclick*="approveOrigins"]`))))
		page.wait(`window.__gated === true`)
		require.True(t, page.evalBool(`document.querySelector('main').inert`), "no decision can be made under the approval")
		page.eval(`window.__releaseGate()`)
		page.wait(`document.getElementById('scan-result').style.display === 'none'`)
		require.False(t, page.evalBool(`document.querySelector('main').inert`))
		require.Equal(t, "Held allow Draft", titleValue(page))
		require.Equal(t, "source-panel", currentSection(page))
		require.Equal(t, "source-panel-title", activeID(page), "focus recovered to the section that started it")
		require.Equal(t, before+1, writeCount(page, "/api/artifacts/", "PATCH"), "only the allow write was sent")
	})

	t.Run("restored failure keeps the typed title", func(t *testing.T) {
		r, _ := newScopedTestRouter(t)
		id := createArtifact(t, r, map[string]any{"title": "Restore held", "body": "<html><body>r1</body></html>"})
		require.Equal(t, 200, doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"body": "<html><body>r2</body></html>"}).Code)
		tab, appURL := settingsTab(t, r)
		page := settingsPage{t, tab}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(320, 640), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#versions-panel")))
		page.wait(`!!document.querySelector('[data-action="restore"]')`)
		// The page freezes for a restore, so Title cannot be typed into
		// mid-flight: type before the press and prove it survives.
		page.eval(`(() => { const t = document.getElementById('title'); t.value += ' Draft'; t.dispatchEvent(new Event('input', { bubbles: true })); window.confirm = () => true; })()`)
		installGate(page, "/restore", "POST", "holdAbort")
		require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="restore"]`))))
		page.wait(`window.__gated === true`)
		page.eval(`window.__releaseGate()`)
		page.wait(`document.querySelector('.versions-restore-failure:not([hidden])')?.textContent.includes("Couldn't reach Jigsmith to restore this version. Try again.")`)
		require.Contains(t, titleValue(page), "Restore held Draft")
		require.Equal(t, "versions-panel", currentSection(page))
		require.Equal(t, "restore", activeID(page), "focus recovered to the Restore button that started it")
		require.Equal(t, 1, writeCount(page, "/restore", "POST"))
	})

	t.Run("tag creation failure", func(t *testing.T) {
		r, _ := newScopedTestRouter(t)
		id := createArtifact(t, r, map[string]any{"title": "Tag held", "body": "<html><body>hi</body></html>"})
		tab, appURL := settingsTab(t, r)
		page := settingsPage{t, tab}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(1280, 900), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#tags-panel")))
		page.eval(`(() => { document.getElementById('tag-create-details').open = true; const n = document.getElementById('tag-add-name'); n.value = 'HeldTag'; n.dispatchEvent(new Event('input', { bubbles: true })); })()`)
		page.wait(`!document.getElementById('tag-create-confirm').disabled`)
		installGate(page, "/api/tags", "POST", "hold503")
		require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#tag-create-confirm"))))
		page.wait(`window.__gated === true`)
		focusTitle(page)
		page.eval(`window.__releaseGate()`)
		page.wait(`!document.getElementById('tag-create-error').hidden`)
		finishTyping(t, page, "tags-panel")
		require.NoError(t, chromedp.Do(tab, chromedp.Sleep(350*time.Millisecond)))
		require.Equal(t, 1, writeCount(page, "/api/tags", "POST"))
	})
}

// Rule 6: the result and its control stay fully on screen together at
// 320x640, and at 1280 the header notice leaves no empty band.
func TestRevealKeepsCompanionVisibleBrowser(t *testing.T) {
	type box struct {
		Top, Bottom float64
	}
	type view struct {
		HeaderBottom float64 `json:"headerBottom"`
		InnerHeight  float64 `json:"innerHeight"`
		A            *box    `json:"a"`
		B            *box    `json:"b"`
		PaddingTop   float64 `json:"paddingTop"`
	}
	measure := func(page settingsPage, aSel, bSel string) view {
		page.t.Helper()
		js := `(() => { const q = s => { const r = s ? document.querySelector(s)?.getBoundingClientRect() : null; return r ? { Top: r.top, Bottom: r.bottom } : null; }; return {
			headerBottom: document.querySelector('.app-header')?.getBoundingClientRect().bottom || 0,
			innerHeight: window.innerHeight,
			a: q(` + jsQuote(aSel) + `),
			b: q(` + jsQuote(bSel) + `),
			paddingTop: parseFloat(getComputedStyle(document.querySelector('main')).paddingTop) || 0,
		}; })()`
		v, err := chromedp.Run(page.page, chromedp.Evaluate[view](js))
		require.NoError(t, err)
		return v
	}
	fullyVisible := func(v view) {
		require.NotNil(t, v.A)
		require.NotNil(t, v.B)
		top := min(v.A.Top, v.B.Top)
		bottom := max(v.A.Bottom, v.B.Bottom)
		require.GreaterOrEqual(t, top, v.HeaderBottom-1, "both start below the pinned header")
		require.LessOrEqual(t, bottom, v.InnerHeight, "both end inside the viewport")
	}

	t.Run("consent checkbox with its whole label", func(t *testing.T) {
		r, _ := newScopedTestRouter(t)
		id := createArtifact(t, r, map[string]any{"title": "Reveal consent", "body": "<html><body>v1</body></html>"})
		putHomeWidget(t, r, id)
		require.Equal(t, 200, doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"body": "<html><body>v2</body></html>"}).Code)
		tab, appURL := settingsTab(t, r)
		page := settingsPage{t, tab}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(320, 640), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#home-screen")))
		page.wait(`!document.querySelector('[data-home-editor-target="compatibility"]').hidden`)
		editDefinition(page, "Open items", "Reveal items")
		require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
		page.wait(`document.activeElement?.dataset?.homeEditorTarget === 'confirm'`)
		fullyVisible(measure(page, `[data-home-editor-target="confirm"]`, `[data-home-editor-target="compatibility"]`))
	})

	t.Run("Check with Preview ready", func(t *testing.T) {
		r, _ := newScopedTestRouter(t)
		id := createArtifact(t, r, map[string]any{"title": "Reveal check", "body": "<html><body>hi</body></html>"})
		putHomeWidget(t, r, id)
		tab, appURL := settingsTab(t, r)
		page := settingsPage{t, tab}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(320, 640), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#home-screen")))
		page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
		page.wait(`!document.querySelector('[data-home-editor-target="preview"]').disabled`)
		page.eval(`document.querySelector('[data-home-editor-target="preview"]').focus()`)
		page.eval(`document.querySelector('[data-home-editor-target="preview"]').click()`)
		page.wait(`document.querySelector('[data-home-editor-target="status"]').textContent === 'Preview ready.'`)
		page.wait(`document.activeElement?.dataset?.homeEditorTarget === 'preview'`)
		fullyVisible(measure(page, `[data-home-editor-target="preview"]`, `[data-home-editor-target="status"]`))
	})

	t.Run("failed refresh with Retry", func(t *testing.T) {
		r, _ := newScopedTestRouter(t)
		id := hostedTracker(t, r)
		tab, appURL := settingsTab(t, r)
		page := settingsPage{t, tab}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(320, 640), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#actions-panel")))
		page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
		page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
		installRefreshMode(page, "503")
		require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
		page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent.includes('Select Retry')`)
		page.wait(`document.querySelector('[data-action-settings-target="retry"]') && !document.querySelector('[data-action-settings-target="retry"]').hidden && document.activeElement?.dataset?.actionSettingsTarget === 'retry'`)
		fullyVisible(measure(page, `[data-action-settings-target="status"]`, `[data-action-settings-target="retry"]`))
	})

	t.Run("no empty band at 1280", func(t *testing.T) {
		r, _ := newScopedTestRouter(t)
		id := createArtifact(t, r, map[string]any{"title": "Wide band", "body": "<html><body>hi</body></html>"})
		tab, appURL := settingsTab(t, r)
		page := settingsPage{t, tab}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(1280, 800), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit")))
		before := measure(page, "", "").PaddingTop
		page.eval(`(() => { const t = document.getElementById('title'); t.value += 'x'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
		installGate(page, "/api/artifacts/", "PATCH", "now503")
		require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
		page.wait(`!!document.querySelector('.editor-save-message:not([hidden])')`)
		after := measure(page, "", "").PaddingTop
		require.Equal(t, before, after, "the wide header notice adds no band above the page")
	})
}

// A failed restore reports beside its own row, in view with the button.
func TestRestoreFailureBesideRowAt320Browser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Many versions", "body": "<html><body>v1</body></html>"})
	for i := 2; i <= 11; i++ {
		res := doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"body": fmt.Sprintf("<html><body>v%d</body></html>", i)})
		require.Equal(t, 200, res.Code, res.Body.String())
	}
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	openEdit(t, tab, appURL, id, "#versions-panel", 320)
	page.wait(`document.querySelectorAll('[data-action="restore"]').length >= 10`)
	page.eval(`window.confirm = () => true`)
	installGate(page, "/restore", "POST", "nowAbort")
	page.eval(`document.querySelector('[data-action="restore"]').click()`)
	page.wait(`!!document.querySelector('.versions-restore-failure:not([hidden])')`)
	rects, err := chromedp.Run(tab, chromedp.Evaluate[string](`(() => {
		const note = document.querySelector('.versions-restore-failure:not([hidden])').getBoundingClientRect();
		const btn = document.querySelector('[data-action="restore"]').getBoundingClientRect();
		return [Math.round(note.top), Math.round(note.bottom), Math.round(btn.top), Math.round(btn.bottom)].join(',');
	})()`))
	require.NoError(t, err)
	var top, bottom, btnTop, btnBottom int
	_, err = fmt.Sscanf(rects, "%d,%d,%d,%d", &top, &bottom, &btnTop, &btnBottom)
	require.NoError(t, err)
	require.GreaterOrEqual(t, top, 0)
	require.LessOrEqual(t, bottom, 640, "the failure is visible in the 320x640 viewport")
	require.GreaterOrEqual(t, top, btnTop-4, "the failure sits beside its button, not at the list end")
}

// A8: View brings the preview into view and focuses what it is, even
// though htmx 4 reports the swap on the triggering button; closing
// returns focus to that row's View button.
func TestVersionViewerFocusBrowser(t *testing.T) {
	ro := newTestRouter(t)
	id := createArtifact(t, ro, map[string]any{"title": "Viewer tool", "body": "<h1>One</h1>"})
	require.Equal(t, http.StatusOK, doJSON(t, ro, "PATCH", "/api/artifacts/"+id, map[string]any{"body": "<h1>Two</h1>"}).Code)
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
	ctx, cancel = context.WithTimeout(ctx, 300*time.Second)
	defer cancel()
	_, err = chromedp.Call(ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 390, Height: 900, DeviceScaleFactor: 1})
	require.NoError(t, err)
	eval := func(js string) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](js)))
	}
	wait := func(js string) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(15*time.Second))), js)
	}

	require.NoError(t, chromedp.Do(ctx, chromedp.Navigate(app.URL+"/artifacts/"+id+"/edit#versions-panel")))
	wait(`document.querySelectorAll('#versions-rows [data-action="view"]').length >= 1`)
	eval(`document.querySelector('#versions-rows [data-action="view"]').click()`)
	wait(`document.querySelector('.version-viewer-what') && document.activeElement?.classList.contains('version-viewer-what')`)
	eval(`document.querySelector('[data-action="close-version-viewer"]').click()`)
	wait(`!document.querySelector('#version-viewer-slot .version-viewer') && document.activeElement?.dataset?.action === 'view'`)
}

// Desktop Back to the default (fragmentless) entry lands on the
// source section: focus stranded in the section being hidden is
// rescued to its heading, while a person typing in a control that
// stays visible keeps their place.
func TestDesktopBackToDefaultFocusesHeadingBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Back focus", "body": "<html><body><p>x</p></body></html>"})
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	openEdit(t, tab, appURL, id, "", 1280)
	page.wait(`document.body.dataset.currentSettingsSection === 'source-panel'`)
	page.eval(`document.querySelector('[data-settings-row="state-panel"]').click()`)
	page.wait(`document.body.dataset.currentSettingsSection === 'state-panel'`)
	page.eval(`document.getElementById('state-add-key').focus()`)
	page.eval(`history.back()`)
	page.wait(`document.body.dataset.currentSettingsSection === 'source-panel' && document.activeElement?.id === 'source-panel-title'`)
	// Typing in the title (visible at this width) is not stolen from.
	page.eval(`document.querySelector('[data-settings-row="state-panel"]').click()`)
	page.wait(`document.body.dataset.currentSettingsSection === 'state-panel'`)
	page.eval(`document.getElementById('title').focus()`)
	page.eval(`history.back()`)
	page.wait(`document.body.dataset.currentSettingsSection === 'source-panel'`)
	require.Equal(t, "title", page.evalString(`document.activeElement?.id || ''`), "focus stays with the typist")
}

// At 320px the version preview title wraps whole rather than
// truncating, and the Restore button stays on one line.
func TestVersionViewerAt320Browser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Viewer 320", "body": "<html><body><p>v1</p></body></html>"})
	bumped := doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"body": "<html><body><p>v2</p></body></html>"})
	require.Equal(t, 200, bumped.Code, bumped.Body.String())
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	openEdit(t, tab, appURL, id, "#versions-panel", 320)
	page.wait(`!!document.querySelector('#versions-rows [data-action="view"]')`)
	page.eval(`document.querySelector('#versions-rows [data-action="view"]').click()`)
	page.wait(`!!document.querySelector('.version-viewer-what')`)
	page.eval(`document.querySelector('.version-viewer-what').textContent = 'Viewing v1 · A long version label with a long message about many changes · Jan 1, 2026'`)
	require.True(t, page.evalBool(`(() => { const h = document.querySelector('.version-viewer-what'); return h.scrollWidth <= h.clientWidth + 2; })()`),
		"the title wraps instead of truncating")
	require.True(t, page.evalBool(`(() => { const b = document.querySelector('.version-viewer-actions [data-action="restore"]');
		return b && b.getBoundingClientRect().height < 48 && getComputedStyle(b).whiteSpace === 'nowrap'; })()`),
		"Restore stays on one line")
	require.LessOrEqual(t, page.evalString(`String(document.documentElement.scrollWidth)`), "320", "no horizontal overflow at 320")
}
