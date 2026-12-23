package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

	"github.com/momja/Exhibit/internal/store"
)

// Unknown outcomes, against real commits: each write below is forwarded
// to the server and only its answer is dropped in the page (or never
// sent), so what the server holds is the assertion — never just what
// the page claims. A lost answer may be settled only by asking the
// server again: nothing differing from base or submitted may read as
// Saved until that read, and a resend must never invent a conflict.

// installDropAfterCommit forwards matching requests to the server for
// real, then drops the answer in the page.
func installDropAfterCommit(page round4Page, substr, method string) {
	page.t.Helper()
	page.eval(`
		window.__gateSub = ` + jsQuote(substr) + `;
		window.__gateMethod = ` + jsQuote(method) + `;
		window.__dropped = 0;
		const orig = window.fetch.bind(window);
		window.fetch = async (url, opts = {}) => {
			const u = String(url?.url ?? url);
			const m = (opts?.method || url?.method || 'GET').toUpperCase();
			if (u.includes(window.__gateSub) && m === window.__gateMethod && window.__dropped === 0) {
				await orig(url, opts);
				window.__dropped++;
				throw new TypeError('Failed to fetch');
			}
			return orig(url, opts);
		};
	`)
}

// installHoldAll holds every matching request until released, then
// passes them all through (read-backs and policy refreshes).
func installHoldAll(page round4Page, substr, method string) {
	page.t.Helper()
	page.eval(`
		window.__holdSub = ` + jsQuote(substr) + `;
		window.__holdMethod = ` + jsQuote(method) + `;
		window.__held = [];
		const orig = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			const u = String(url?.url ?? url);
			const m = (opts?.method || url?.method || 'GET').toUpperCase();
			if (u.includes(window.__holdSub) && m === window.__holdMethod) {
				window.__gated = true;
				return new Promise(resolve => window.__held.push(() => resolve(orig(url, opts))));
			}
			return orig(url, opts);
		};
		window.__releaseAll = () => { for (const release of window.__held.splice(0)) release(); };
	`)
}

func openEdit(t *testing.T, tab context.Context, appURL, id, hash string, width int) {
	t.Helper()
	height := 800
	if width == 320 {
		height = 640
	}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(int64(width), int64(height)),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit"+hash)))
}

func headerStatus(page round4Page) string {
	return page.text(`[data-unsaved-changes-target="status"]`)
}

func headerMessage(page round4Page) string {
	return page.text(`[data-unsaved-changes-target="saveMessageText"]`)
}

func TestLostAnswerOutcomesBrowser(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T, r *Router, page round4Page, appURL string, width int)
	}{
		{
			name: "actions approve lost then untick",
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int) {
				id := hostedTracker(t, r)
				openEdit(t, page.page, appURL, id, "#actions-panel", width)
				page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
				page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
				page.wait(`document.querySelector('[data-settings-row="actions-panel"]')?.dataset.pending === '1'`)
				installDropAfterCommit(page, "/actions/approval", "PUT")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
				page.wait(`window.__dropped === 1 && !document.querySelector('[data-action-settings-target="retry"]').hidden`)
				policy, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
				require.NoError(t, err)
				require.True(t, policy.Modify, "the approval really landed on the server")
				// Untick while the outcome is unknown: still unsaved work.
				page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Unsaved'`)
				require.True(t, page.evalBool(`!document.querySelector('[data-action-settings-target="pending"]').hidden`), "the untick is pending, not nothing")
				// Retry re-reads only; the untick survives it.
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS(`[data-action-settings-target="retry"]`))))
				page.wait(`document.querySelector('[data-action-settings-target="retry"]').hidden && !document.querySelector('#actions-panel input[name="modify"]').checked`)
				require.True(t, page.evalBool(`!document.querySelector('[data-action-settings-target="pending"]').hidden`), "still pending against the landed state")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
				page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent === 'Access saved.'`)
				policy, err = r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
				require.NoError(t, err)
				require.False(t, policy.Modify, "applying the untick turns Modify off for real")
			},
		},
		{
			name: "source lost landed",
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int) {
				id := createArtifact(t, r, map[string]any{"title": "Lost source", "body": "<html><body>before</body></html>"})
				openEdit(t, page.page, appURL, id, "#source-panel", width)
				page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><body>after landed</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
				installDropAfterCommit(page, "/api/artifacts/", "PATCH")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`window.__dropped === 1 && document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't reach Exhibit to save the source")`)
				require.Contains(t, getArtifactBody(t, r, id), "after landed")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				require.Contains(t, getArtifactBody(t, r, id), "after landed")
			},
		},
		{
			name: "source lost never sent",
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int) {
				id := createArtifact(t, r, map[string]any{"title": "Lost source ns", "body": "<html><body>before</body></html>"})
				openEdit(t, page.page, appURL, id, "#source-panel", width)
				page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><body>after resend</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
				installGate(page, "/api/artifacts/", "PATCH", "nowAbort")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't reach Exhibit to save the source")`)
				require.Contains(t, getArtifactBody(t, r, id), "before")
				page.eval(`window.__gateSub = '__never__'`)
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				require.Contains(t, getArtifactBody(t, r, id), "after resend")
			},
		},
		{
			name: "source with new site lost landed offers review",
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int) {
				id := createArtifact(t, r, map[string]any{"title": "Lost site", "body": "<html><body>plain</body></html>"})
				openEdit(t, page.page, appURL, id, "#source-panel", width)
				page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><head><script src="https://new.example.com/x.js"></script></head><body>plain</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
				installDropAfterCommit(page, "/api/artifacts/", "PATCH")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`window.__dropped === 1`)
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`!!document.querySelector('[data-network-review-heading]') && document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('Review network access')`)
				art, err := r.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
				require.NoError(t, err)
				require.NotContains(t, art.NetworkAllowlist, "https://new.example.com", "the new site was not silently allowed")
			},
		},
		{
			name: "saved data lost then second edit",
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int) {
				id := createArtifact(t, r, map[string]any{"title": "Lost data", "body": "<html><body>hi</body></html>"})
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"v1"`}, true))
				openEdit(t, page.page, appURL, id, "#state-panel", width)
				page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
				page.eval(`(() => { const i = document.querySelector('.state-row input'); i.value = 'v2'; i.dispatchEvent(new Event('input', { bubbles: true })); })()`)
				installDropAfterCommit(page, "/state", "PUT")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`window.__dropped === 1`)
				state, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id)
				require.NoError(t, err)
				require.Equal(t, `"v2"`, state["note"], "the lost write landed")
				page.eval(`(() => { const i = document.querySelector('.state-row input'); i.value = 'v3'; i.dispatchEvent(new Event('input', { bubbles: true })); })()`)
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				state, err = r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id)
				require.NoError(t, err)
				require.Equal(t, `"v3"`, state["note"], "the second edit saved against the settled base, no false conflict")
			},
		},
		{
			name: "saved data put back after lost put",
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int) {
				id := createArtifact(t, r, map[string]any{"title": "Lost data back", "body": "<html><body>hi</body></html>"})
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"v1"`}, true))
				openEdit(t, page.page, appURL, id, "#state-panel", width)
				page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
				page.eval(`(() => { const i = document.querySelector('.state-row input'); i.value = 'v2'; i.dispatchEvent(new Event('input', { bubbles: true })); })()`)
				installDropAfterCommit(page, "/state", "PUT")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`window.__dropped === 1`)
				// Put the old text back: still unsaved while the server may hold v2.
				page.eval(`(() => { const i = document.querySelector('.state-row input'); i.value = 'v1'; i.dispatchEvent(new Event('input', { bubbles: true })); })()`)
				page.wait(`!document.querySelector('#state-save').hidden && document.querySelector('[data-unsaved-changes-target="status"]').textContent !== 'Saved'`)
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				state, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id)
				require.NoError(t, err)
				require.Equal(t, `"v1"`, state["note"])
			},
		},
		{
			name: "home widget lost landed",
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int) {
				id := createArtifact(t, r, map[string]any{"title": "Lost home", "body": "<html><body>hi</body></html>"})
				putHomeWidget(t, r, id)
				openEdit(t, page.page, appURL, id, "#home-screen", width)
				page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
				editDefinition(page, "Open items", "Lost items")
				page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
				installDropAfterCommit(page, "/home-widget", "PUT")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`window.__dropped === 1`)
				require.Contains(t, serverHomeBody(t, r, id), "Lost items")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				require.True(t, page.evalBool(`document.querySelector('[data-home-editor-target="conflict"]').hidden`), "own landed text is never shown as a newer version")
				require.Contains(t, serverHomeBody(t, r, id), "Lost items")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, width := range []int{320, 1280} {
				t.Run(fmt.Sprint(width), func(t *testing.T) {
					r, _ := newScopedTestRouter(t)
					tab, appURL := round4Tab(t, r)
					page := round4Page{t, tab}
					tc.run(t, r, page, appURL, width)
				})
			}
		})
	}
}

// The read-back after a source save must not rebase a draft over
// another writer's widget: comparison is offered, and the other
// writer's widget stays on the server until Keep + Save.
func TestReadbackComparesOtherWritersWidgetBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Concurrent home", "body": "<html><body>water</body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	// Load the home editor first (its base), then save only the source
	// with the read-back held.
	openEdit(t, tab, appURL, id, "#home-screen", 320)
	page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
	page.eval(`document.querySelector('[data-settings-row="source-panel"]').click()`)
	page.wait(`!!document.getElementById('body')`)
	page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><body>water v2</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	installHoldAll(page, "/home-widget", "GET")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`window.__gated === true`)
	// While the read-back is held: type the Juice draft, then another
	// writer saves Coffee for real.
	page.eval(`document.querySelector('[data-settings-row="home-screen"]').click()`)
	page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
	editDefinition(page, "Open items", "Juice items")
	doc := doJSON(t, r, "GET", "/api/artifacts/"+id+"/home-widget", nil)
	require.Equal(t, 200, doc.Code)
	var rev struct {
		HomeRevision   string `json:"home_widget_revision"`
		SourceRevision string `json:"source_revision"`
	}
	require.NoError(t, json.Unmarshal(doc.Body.Bytes(), &rev))
	coffee := strings.Replace(serverHomeBody(t, r, id), "Open items", "Coffee items", 1)
	put := doJSON(t, r, "PUT", "/api/artifacts/"+id+"/home-widget", map[string]any{
		"body": coffee, "expected_home_widget_revision": rev.HomeRevision, "expected_source_revision": rev.SourceRevision,
	})
	require.Equal(t, 200, put.Code, put.Body.String())
	page.eval(`window.__releaseAll()`)
	page.wait(`!document.querySelector('[data-home-editor-target="conflict"]').hidden`)
	juice, _ := chromedp.Run(tab, chromedp.Evaluate[string](`document.getElementById('home-definition')?.value || ''`))
	require.Contains(t, juice, "Juice items", "the draft survives word for word")
	require.Contains(t, serverHomeBody(t, r, id), "Coffee items", "the other writer's widget is still on the server")
	// Pressing Save must not silently overwrite it either.
	page.eval(`document.querySelector('[data-home-editor-target="save"]').click()`)
	require.NoError(t, chromedp.Do(tab, chromedp.Sleep(600*time.Millisecond)))
	require.Contains(t, serverHomeBody(t, r, id), "Coffee items")
}

// A held Home read-back belongs to the artifact save: the header stays
// Saving and Save and leave waits for it, then still leaves.
func TestHeldReadbackBlocksSavedAndLeaveBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Held readback", "body": "<html><body>s1</body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	openEdit(t, tab, appURL, id, "#source-panel", 320)
	page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><body>s2</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	installHoldAll(page, "/home-widget", "GET")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`window.__gated === true`)
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saving…'`)
	page.eval(`document.querySelector('.app-header-actions a')?.click()`)
	page.wait(`!!document.querySelector('dialog[open] [data-action="unsaved-changes#saveAndLeave"]')`)
	page.eval(`document.querySelector('[data-action="unsaved-changes#saveAndLeave"]').click()`)
	require.NoError(t, chromedp.Do(tab, chromedp.Sleep(1200*time.Millisecond)))
	require.True(t, page.evalBool(`location.pathname.includes('/edit')`), "Save and leave waits for the read-back")
	page.eval(`window.__releaseAll()`)
	require.Eventually(t, func() bool {
		path, err := chromedp.Run(tab, chromedp.Evaluate[string](`location.pathname`))
		return err == nil && !strings.Contains(path, "/edit")
	}, 12*time.Second, 200*time.Millisecond, "Save and leave departed after the read-back")
}

// A delayed policy refresh must land before the protection report,
// and discarding the protected draft withdraws the notice everywhere.
func TestDelayedPolicyRefreshThenDiscardBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"CONFIRMED"`}, true))
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	openEdit(t, tab, appURL, id, "#state-panel", 320)
	page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
	page.eval(`(() => { const i = document.querySelector('.state-row input'); i.value = 'LOCAL CHANGE'; i.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	approveTracker(t, r, id)
	page.eval(`(() => { const t = document.getElementById('title'); t.value = 'After approval'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	installHoldAll(page, "edit-actions", "GET")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`window.__gated === true`)
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saving…'`)
	page.eval(`window.__releaseAll()`)
	const want = "Saved data is now protected. Copy your edits, then discard them."
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent === ` + jsQuote(want))
	require.Equal(t, want, page.text("#state-status"))
	page.eval(`document.querySelector('#state-cancel').click()`)
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved' && document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent === ''`)
	state, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	require.Equal(t, `"CONFIRMED"`, state["note"])
}

// A failed restore reports beside its own row, in view with the button.
func TestRestoreFailureBesideRowAt320Browser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Many versions", "body": "<html><body>v1</body></html>"})
	for i := 2; i <= 11; i++ {
		res := doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"body": fmt.Sprintf("<html><body>v%d</body></html>", i)})
		require.Equal(t, 200, res.Code, res.Body.String())
	}
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	openEdit(t, tab, appURL, id, "#versions-panel", 320)
	page.wait(`document.querySelectorAll('[data-action="restore"]').length >= 10`)
	page.eval(`window.confirm = () => true`)
	installGate(page, "/restore", "POST", "nowAbort")
	page.eval(`document.querySelector('[data-action="restore"]').click()`)
	page.wait(`!!document.querySelector('.versions-restore-failure')`)
	rects, err := chromedp.Run(tab, chromedp.Evaluate[string](`(() => {
		const note = document.querySelector('.versions-restore-failure').getBoundingClientRect();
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

// A failed Agents-privacy save is named Permissions, not the source.
func TestPrivateFailureNamedPermissionsBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Private fail", "body": "<html><body>hi</body></html>"})
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	openEdit(t, tab, appURL, id, "#security-panel", 320)
	page.eval(`(() => { const s = document.getElementById('agent-state-select'); s.value = 'true'; s.dispatchEvent(new Event('change', { bubbles: true })); })()`)
	page.wait(`!document.querySelector('#save-button').disabled`)
	installGate(page, "/api/artifacts/", "PATCH", "now503")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't save Permissions")`)
}

// A policy refresh held past the 10s timeout is aborted for real and
// offers Retry; the late answer lands nothing and repeats nothing.
func TestPolicyRefreshTimeoutAbortsBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	openEdit(t, tab, appURL, id, "#actions-panel", 320)
	page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
	page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
	installHoldAll(page, "edit-actions", "GET")
	page.eval(`document.querySelector('[data-action="action-settings#save"]').click()`)
	page.wait(`window.__gated === true`)
	require.Eventually(t, func() bool {
		return strings.Contains(page.text(`[data-action-settings-target="status"]`), "Select Retry")
	}, 20*time.Second, 250*time.Millisecond, "the 10s timeout offers Retry")
	before, _ := chromedp.Run(tab, chromedp.Evaluate[string](`document.querySelector('[data-action-settings-target="status"]').textContent + '|' + !document.querySelector('[data-action-settings-target="retry"]').hidden + '|' + document.querySelector('main').inert`))
	page.eval(`window.__releaseAll()`)
	require.NoError(t, chromedp.Do(tab, chromedp.Sleep(1500*time.Millisecond)))
	after, _ := chromedp.Run(tab, chromedp.Evaluate[string](`document.querySelector('[data-action-settings-target="status"]').textContent + '|' + !document.querySelector('[data-action-settings-target="retry"]').hidden + '|' + document.querySelector('main').inert`))
	require.Equal(t, before, after, "the aborted late answer neither lands nor repeats the failure")
	require.Contains(t, after, "false", "the freeze was released")
}

// A running theme job outranks "Not supported" in the index row from
// the moment it starts.
func TestRunningThemeJobInIndexRowBrowser(t *testing.T) {
	h := newPiHarness(t)
	app := httptest.NewServer(h.router)
	t.Cleanup(app.Close)
	id := createArtifact(t, h.router, map[string]any{"title": "Reading list", "body": "<html><body><h1>Reading list</h1></body></html>"})
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "/edit#presentation-panel"))
	b.wait(`!document.querySelector('#presentation-panel').hidden`)
	b.check(`document.querySelector('#presentation-summary-text').textContent.includes('Not supported')`)
	b.run(chromedp.Click(chromedp.CSS("[data-theme-update-target=button]")))
	b.wait(`document.querySelector('[data-theme-update-target=button]:disabled') && document.querySelector('#presentation-summary-text').textContent.includes('Adding theme support')`)
}
