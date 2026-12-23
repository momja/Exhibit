package api

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

	"github.com/momja/Exhibit/internal/store"
)

// Round-7: completion never takes focus or section from someone working
// elsewhere, an accepted approval's choices are the confirmed ones, Home
// compatibility is a server fact, and a message dies with its cause.

// installGate holds or fails matching fetches and counts every non-GET
// write. Modes: hold503 (release answers 503), hold200 (release passes
// through), holdAbort (release rejects like a dropped connection),
// now503 / nowAbort answer at once.
func installGate(page round4Page, substr, method, mode string) {
	page.eval(`
		window.__writes = [];
		window.__gateSub = ` + jsQuote(substr) + `;
		window.__gateMethod = ` + jsQuote(method) + `;
		window.__gateMode = ` + jsQuote(mode) + `;
		const orig = window.fetch.bind(window);
		const fail503 = () => new Response(JSON.stringify({ error: 'held failure' }), { status: 503, headers: { 'Content-Type': 'application/json' } });
		window.fetch = (url, opts = {}) => {
			const u = String(url?.url ?? url);
			const m = (opts?.method || url?.method || 'GET').toUpperCase();
			if (m !== 'GET') window.__writes.push(m + ' ' + u);
			if (u.includes(window.__gateSub) && m === window.__gateMethod) {
				window.__gated = true;
				if (window.__gateMode === 'now503') return Promise.resolve(fail503());
				if (window.__gateMode === 'nowAbort') return Promise.reject(new TypeError('Failed to fetch'));
				return new Promise(resolve => {
					window.__releaseGate = () => {
						if (window.__gateMode === 'hold503') resolve(fail503());
						else if (window.__gateMode === 'holdAbort') resolve(Promise.reject(new TypeError('Failed to fetch')));
						else resolve(orig(url, opts));
					};
				});
			}
			return orig(url, opts);
		};
	`)
}

func writeCount(page round4Page, substr, method string) int {
	page.t.Helper()
	n, err := chromedp.Run(page.page, chromedp.Evaluate[int](`window.__writes.filter(w => w.startsWith(`+jsQuote(method)+`) && w.includes(`+jsQuote(substr)+`)).length`))
	require.NoError(page.t, err)
	return n
}

func activeID(page round4Page) string {
	page.t.Helper()
	s, err := chromedp.Run(page.page, chromedp.Evaluate[string](`document.activeElement?.id || document.activeElement?.dataset?.homeEditorTarget || document.activeElement?.dataset?.action || ''`))
	require.NoError(page.t, err)
	return s
}

func currentSection(page round4Page) string {
	page.t.Helper()
	s, err := chromedp.Run(page.page, chromedp.Evaluate[string](`document.body.dataset.currentSettingsSection || ''`))
	require.NoError(page.t, err)
	return s
}

// typeTitle focuses the title field and types, as the owner moving to it
// mid-operation would.
func typeTitle(page round4Page, text string) {
	page.eval(`(() => { const t = document.getElementById('title'); t.focus(); document.execCommand('insertText', false, ` + jsQuote(text) + `); })()`)
}

// typeMore types without touching focus: whatever completion left focused
// receives the text (or turns a Space into a button press).
func typeMore(page round4Page, text string) {
	page.eval(`document.execCommand('insertText', false, ` + jsQuote(text) + `)`)
}

func titleValue(page round4Page) string {
	page.t.Helper()
	s, err := chromedp.Run(page.page, chromedp.Evaluate[string](`document.getElementById('title').value`))
	require.NoError(page.t, err)
	return s
}

func goIndex(page round4Page) {
	page.eval(`document.querySelector('.app-header-back')?.click()`)
	page.wait(`document.getElementById('title').checkVisibility()`)
}

// finishTyping asserts the shared completion contract, then types on.
func finishTyping(t *testing.T, page round4Page, wantSection string) {
	t.Helper()
	require.Equal(t, "title", activeID(page), "focus stayed in Title")
	require.Equal(t, wantSection, currentSection(page), "section unchanged")
	typeMore(page, " word")
	require.Contains(t, titleValue(page), "Unfinished word")
}

func editDefinition(page round4Page, from, to string) {
	page.eval(`(() => { const t = document.getElementById('home-definition'); t.value = t.value.replace(` + jsQuote(from) + `, ` + jsQuote(to) + `); t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
}

func TestCompletionKeepsFocusAndSectionBrowser(t *testing.T) {
	focusTitle := func(page round4Page) { typeTitle(page, "Unfinished") }

	t.Run("header Save failing for Home", func(t *testing.T) {
		r, _ := newScopedTestRouter(t)
		id := createArtifact(t, r, map[string]any{"title": "Held home", "body": "<html><body>hi</body></html>"})
		putHomeWidget(t, r, id)
		tab, appURL := round4Tab(t, r)
		page := round4Page{t, tab}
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
		tab, appURL := round4Tab(t, r)
		page := round4Page{t, tab}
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
		tab, appURL := round4Tab(t, r)
		page := round4Page{t, tab}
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
		tab, appURL := round4Tab(t, r)
		page := round4Page{t, tab}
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
				tab, appURL := round4Tab(t, r)
				page := round4Page{t, tab}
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
		tab, appURL := round4Tab(t, r)
		page := round4Page{t, tab}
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
		tab, appURL := round4Tab(t, r)
		page := round4Page{t, tab}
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
		tab, appURL := round4Tab(t, r)
		page := round4Page{t, tab}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(1280, 900), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#source-panel")))
		page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><head><script src="https://allowed.example.com/x.js"></script></head><body>hi</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
		require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
		page.wait(`!!document.querySelector('[data-network-review-heading]')`)
		installGate(page, "/api/artifacts/", "PATCH", "hold200")
		before := writeCount(page, "/api/artifacts/", "PATCH")
		require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`button[onclick*="approveOrigins"]`))))
		page.wait(`window.__gated === true`)
		focusTitle(page)
		page.eval(`window.__releaseGate()`)
		page.wait(`document.getElementById('scan-result').style.display === 'none'`)
		finishTyping(t, page, "source-panel")
		require.Equal(t, before+1, writeCount(page, "/api/artifacts/", "PATCH"), "only the allow write was sent")
	})

	t.Run("restored failure keeps the typed title", func(t *testing.T) {
		r, _ := newScopedTestRouter(t)
		id := createArtifact(t, r, map[string]any{"title": "Restore held", "body": "<html><body>r1</body></html>"})
		require.Equal(t, 200, doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"body": "<html><body>r2</body></html>"}).Code)
		tab, appURL := round4Tab(t, r)
		page := round4Page{t, tab}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(320, 640), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#versions-panel")))
		page.wait(`!!document.querySelector('[data-action="restore"]')`)
		// The page freezes for a restore, so Title cannot be typed into
		// mid-flight: type before the press and prove it survives.
		page.eval(`(() => { const t = document.getElementById('title'); t.value += ' Draft'; t.dispatchEvent(new Event('input', { bubbles: true })); window.confirm = () => true; })()`)
		installGate(page, "/restore", "POST", "holdAbort")
		require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="restore"]`))))
		page.wait(`window.__gated === true`)
		page.eval(`window.__releaseGate()`)
		page.wait(`document.querySelector('.versions-restore-failure')?.textContent.includes("Couldn't reach Exhibit to restore this version. Try again.")`)
		require.Contains(t, titleValue(page), "Restore held Draft")
		require.Equal(t, "versions-panel", currentSection(page))
		require.Equal(t, "restore", activeID(page), "focus recovered to the Restore button that started it")
		require.Equal(t, 1, writeCount(page, "/restore", "POST"))
	})

	t.Run("tag creation failure", func(t *testing.T) {
		r, _ := newScopedTestRouter(t)
		id := createArtifact(t, r, map[string]any{"title": "Tag held", "body": "<html><body>hi</body></html>"})
		tab, appURL := round4Tab(t, r)
		page := round4Page{t, tab}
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

// Rule 2: approve, fail the refresh, untick Modify — the untick is unsaved
// work that survives Retry and applies once the owner presses the button.
func TestActionsApprovalLostRevocationBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"demo": `"v"`}, true))
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#actions-panel")))
	page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
	page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
	installRefreshMode(page, "503")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
	page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent.includes('Actions approved. Select Retry')`)
	// Nothing still says the old state.
	require.Equal(t, "Approved", page.text(`[data-settings-row="actions-panel"] .settings-nav-value`))
	require.Contains(t, page.text(`[data-action-settings-target="summary"]`), "Approved")
	require.Equal(t, "Save access", strings.TrimSpace(page.text(`[data-action="action-settings#save"]`)))
	require.True(t, page.evalBool(`document.querySelector('[data-action="action-settings#save"]').disabled`), "no second submission from the stale generation")
	// Untick Modify: unsaved, pending, checkboxes editable.
	page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Unsaved'`)
	require.True(t, page.evalBool(`!document.querySelector('[data-action-settings-target="pending"]').hidden`), "the pending line shows")
	require.True(t, page.evalBool(`!document.querySelector('#actions-panel input[name="modify"]').disabled`))
	// Retry re-reads only; the untick is still there and still pending.
	page.eval(`window.__refreshMode = 'off'`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#retryRefresh"]`))))
	page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent === 'Actions approved.'`)
	require.False(t, page.evalBool(`document.querySelector('#actions-panel input[name="modify"]').checked`), "Modify is still unticked after Retry")
	require.True(t, page.evalBool(`!document.querySelector('[data-action-settings-target="pending"]').hidden`), "and still pending")
	require.False(t, page.evalBool(`document.querySelector('[data-action="action-settings#save"]').disabled`), "apply is offered again once the generation is known")
	// Pressing the button applies the untick exactly once.
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
	page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent.includes('Access saved.')`)
	policy, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.False(t, policy.Modify, "the server has Modify off")
	require.NotEmpty(t, policy.Approval)
}

// A lost approval response (a real commit whose answer is dropped)
// offers the re-read Retry, never a re-PUT: the server really holds
// the ticked choice, and the re-read settles against it.
func TestActionsLostApprovalResponseBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#actions-panel")))
	page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
	page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
	installDropAfterCommit(page, "/actions/approval", "PUT")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
	page.wait(`window.__dropped === 1 && document.querySelector('[data-action-settings-target="status"]').textContent.includes("Couldn't confirm your access changes. Select Retry")`)
	policy, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, policy.Modify, "the approval really committed before its answer was dropped")
	require.True(t, page.evalBool(`!document.querySelector('[data-action-settings-target="retry"]').hidden`), "Retry is offered")
	require.True(t, page.evalBool(`document.querySelector('[data-action="action-settings#save"]').disabled`), "apply stays disabled until the re-read")
	// Retry re-reads only: the ticked choice settles against the
	// server's landed state, with no second PUT (the approval
	// generation the server holds is the one the re-read shows).
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#retryRefresh"]`))))
	page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent === '' &&
		document.querySelector('#actions-panel input[name="modify"]').checked &&
		document.querySelector('[data-action-settings-target="pending"]').hidden`)
	generation, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.querySelector('[data-action-settings-target="summary"]').dataset.approval`))
	require.NoError(t, err)
	require.True(t, page.evalBool(`window.__dropped === 1`), "only the lost PUT was ever dropped; no re-PUT")
	require.Equal(t, policy.Approval, generation, "the re-read shows the landed generation")
}

// Rule 3: the Home Screen row is the server fact on first paint, after a
// source-only save, after Save and leave, and clears when confirmed.
func TestHomeCompatibilityRowIsServerFactBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)

	t.Run("first paint and source-only save", func(t *testing.T) {
		id := createArtifact(t, r, map[string]any{"title": "Fact row", "body": "<html><body>v1</body></html>"})
		putHomeWidget(t, r, id)
		// The source changes elsewhere: the saved widget no longer matches.
		require.Equal(t, 200, doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"body": "<html><body>v2 elsewhere</body></html>"}).Code)
		tab, appURL := round4Tab(t, r)
		page := round4Page{t, tab}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(320, 640), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit")))
		page.wait(`document.querySelector('[data-home-summary]').textContent === 'Needs review'`)
		require.True(t, page.evalBool(`document.querySelector('[data-settings-row="home-screen"]').classList.contains('is-attention')`))
	})
}

func homeRowValue(page round4Page) string {
	return page.text(`[data-settings-row="home-screen"] .settings-nav-value`)
}

func TestHomeSourceOnlySaveReadbackBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Source only", "body": "<html><body>s1</body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	// Open only the source: the Home section is never opened in this tab.
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(320, 640), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#source-panel")))
	page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><body>s2</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`document.querySelector('[data-home-summary]').textContent === 'Needs review'`)
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('Source saved. Check that the Home Screen widget still works.')`)
	// Reload: the server renders the same fact.
	require.NoError(t, chromedp.Do(tab, chromedp.Navigate(appURL+"/artifacts/"+id+"/edit")))
	page.wait(`document.querySelector('[data-home-summary]').textContent === 'Needs review'`)
	require.True(t, page.evalBool(`document.querySelector('[data-settings-row="home-screen"]').classList.contains('is-attention')`))
	_ = r
}

func TestHomeCombinedSaveLeaveAndConfirmBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Combined leave", "body": "<html><body>c1</body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#home-screen")))
	page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
	editDefinition(page, "Open items", "Combined items")
	page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
	page.eval(`document.querySelector('[data-settings-row="source-panel"]').click()`)
	page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><body><p>combined v2</p></body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('Source saved. Check that the Home Screen widget still works.')`)
	require.Equal(t, "Needs review", homeRowValue(page))
	// Save and leave: clean, so the header link leaves at once. Reopening
	// shows Needs review from the server, not Available.
	require.NoError(t, chromedp.Do(tab, chromedp.Navigate(appURL+"/")))
	page.wait(`!location.pathname.includes('/edit')`)
	require.NoError(t, chromedp.Do(tab, chromedp.Navigate(appURL+"/artifacts/"+id+"/edit")))
	page.wait(`document.querySelector('[data-home-summary]').textContent === 'Needs review'`)
	// Confirm locally: tick and save the widget; the header notice dies
	// and the row returns to Available.
	page.eval(`document.querySelector('[data-settings-row="home-screen"]').click()`)
	page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])') && !document.querySelector('[data-home-editor-target="compatibility"]').hidden`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-home-editor-target="confirm"]`))))
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-home-editor-target="save"]`))))
	page.wait(`document.querySelector('[data-home-editor-target="saveStatus"]').textContent === 'Home Screen widget saved.'`)
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent === ''`)
	require.Equal(t, "Available", homeRowValue(page))
	require.True(t, serverHomeCompatible(t, r, id))
}

func TestHomeReadbackFailureBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Readback fail", "body": "<html><body>f1</body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(320, 640), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#source-panel")))
	page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><body>f2</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	require.Equal(t, "Available", homeRowValue(page))
	installGate(page, "/home-widget", "GET", "now503")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Source saved. Reopen Home Screen to check the widget.")`)
	require.Equal(t, "Available", homeRowValue(page), "the row is unchanged when the read-back fails")
	require.Contains(t, getArtifactBody(t, r, id), "f2", "the source save itself landed")
}

func TestHomeLateTypingDuringSourceSaveBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Late typing", "body": "<html><body>l1</body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#home-screen")))
	page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
	editDefinition(page, "Open items", "Submitted items")
	page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
	page.eval(`document.querySelector('[data-settings-row="source-panel"]').click()`)
	page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><body>l2</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	installGate(page, "/api/artifacts/", "PATCH", "hold200")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`window.__gated === true`)
	// Newer Home typing while the source save is in flight.
	page.eval(`document.querySelector('[data-settings-row="home-screen"]').click()`)
	editDefinition(page, "Submitted items", "Newer items")
	page.eval(`window.__releaseGate()`)
	page.wait(`document.querySelector('[data-home-editor-target="status"]').textContent === 'The source changed. Check that your draft still works, then save.'`)
	v, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.getElementById('home-definition').value`))
	require.NoError(t, err)
	require.Contains(t, v, "Newer items", "the draft stays")
	require.Contains(t, serverHomeBody(t, r, id), "Submitted items", "the submitted text is what saved")
	require.Equal(t, "Needs review", homeRowValue(page))
}

// Rule 4: a failed restore outranks an older save issue in the header.
func TestRestoreFailureOutranksOlderSaveIssueBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Masked restore", "body": "<html><body>m1</body></html>"})
	require.Equal(t, 200, doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"body": "<html><body>m2</body></html>"}).Code)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(320, 640), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#versions-panel")))
	page.wait(`!!document.querySelector('[data-action="restore"]')`)
	// A failing title save first: its issue is the older report.
	page.eval(`(() => { const t = document.getElementById('title'); t.value += 'x'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	installGate(page, "/api/artifacts/", "PATCH", "now503")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't save")`)
	// The failed title save landed on the index; reopen Versions there.
	page.eval(`document.querySelector('[data-settings-row="versions-panel"]').click()`)
	page.wait(`document.body.dataset.currentSettingsSection === 'versions-panel'`)
	// Now fail a restore out of reach: the header shows the restore.
	page.eval(`window.__gateSub = '/restore'; window.__gateMethod = 'POST'; window.__gateMode = 'holdAbort'; window.confirm = () => true;`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="restore"]`))))
	page.wait(`window.__gated === true`)
	page.eval(`document.querySelector('.app-header-back').click()`)
	page.wait(`document.querySelector('.settings-index').checkVisibility()`)
	page.eval(`window.__releaseGate()`)
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't reach Exhibit to restore this version. Try again.")`)
	require.Contains(t, page.text("#versions-status"), "Couldn't reach Exhibit to restore this version. Try again.", "Versions keeps its own status too")
}

// Rule 4: protection arriving over a failed saved-data write
// replaces the conflict as the one report (in the header under a
// shared Save, not repeated beside the rows).
func TestProtectionArrivalReplacesSaveFailureBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"CONFIRMED"`}, true))
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(320, 640), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#state-panel")))
	page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
	page.eval(`(() => { const i = document.querySelector('.state-row input'); i.value = 'LOCAL CHANGE'; i.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	// Approve actions elsewhere; this page learns of it on refresh.
	approveTracker(t, r, id)
	page.eval(`(() => { const t = document.getElementById('title'); t.value = 'After approval'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	const want = "Saved data is now protected. Copy your edits, then discard them."
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent === ` + jsQuote(want))
	require.Equal(t, "", page.text("#state-status"), "the protection message appears once, in the header under a shared Save")
	require.NotContains(t, page.text(`[data-unsaved-changes-target="saveMessageText"]`), "Changed elsewhere")
	state, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	require.Equal(t, `"CONFIRMED"`, state["note"], "the server kept the confirmed value")
}

// Rule 5: with no agent, the server's explanation survives widget load.
func TestUnavailableAgentNoteStandsBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	empty := createArtifact(t, r, map[string]any{"title": "No agent empty", "body": "<html><body>hi</body></html>"})
	existing := createArtifact(t, r, map[string]any{"title": "No agent existing", "body": "<html><body>hi</body></html>"})
	putHomeWidget(t, r, existing)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	for _, tc := range []struct{ name, id string }{{"empty", empty}, {"existing", existing}} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900), chromedp.Navigate(appURL+"/artifacts/"+tc.id+"/edit#home-screen")))
			page.wait(`!!document.querySelector('[data-home-editor-target="generationNote"]') && (document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])') || document.querySelector('[data-home-editor-target="choices"]:not([hidden])'))`)
			note := page.text(`[data-home-editor-target="generationNote"]`)
			require.Contains(t, note, "The agent is unavailable.")
			require.Contains(t, note, "You can still write JSON or start from a layout.")
			require.NotContains(t, note, "allowance")
		})
	}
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
	measure := func(page round4Page, aSel, bSel string) view {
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
		tab, appURL := round4Tab(t, r)
		page := round4Page{t, tab}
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
		tab, appURL := round4Tab(t, r)
		page := round4Page{t, tab}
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
		tab, appURL := round4Tab(t, r)
		page := round4Page{t, tab}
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
		tab, appURL := round4Tab(t, r)
		page := round4Page{t, tab}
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
