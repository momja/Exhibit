package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/agentscope"
	"github.com/momja/Exhibit/internal/store"
)

// Round-6 behaviour fixes, each checked against the server's final
// state: a failed Actions refresh must never be read as policy (A1),
// a finishing operation must not steal focus from typing (A2), Keep
// editing my draft must leave a usable editor or the tick (A3), and a
// source save that makes the widget incompatible must say so (A4).

// installRefreshMode fails or delays only the Actions policy refresh
// (the htmx GET of the edit-actions partial); everything else passes
// through to the real server.
func installRefreshMode(page round4Page, mode string) {
	page.eval(`
		window.__refreshMode = ` + jsQuote(mode) + `;
		window.__refreshSeen = 0;
		const original = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			if (String(url).includes('/partials/edit-actions')) {
				window.__refreshSeen++;
				if (window.__refreshMode === 'abort') {
					return new Promise((_, reject) => setTimeout(() => reject(new TypeError('Failed to fetch')), 60));
				}
				if (window.__refreshMode === '503') {
					return Promise.resolve(new Response('<p>service unavailable</p>', { status: 503, headers: { 'Content-Type': 'text/html' } }));
				}
				if (window.__refreshMode === 'delayed') {
					return new Promise(resolve => setTimeout(() => resolve(original(url, opts)), 700));
				}
				if (window.__refreshMode === 'off') return original(url, opts);
			}
			return original(url, opts);
		};
	`)
}

// A1: for Approve, Pause and a title-only save with pending choices,
// an aborted or 503 Actions refresh keeps the last known controls and
// pending choices, releases the freeze, offers Retry (re-read only),
// and after a successful approval PUT the saved data is protected at
// once. A delayed success lands normally. The server is the proof.
func TestActionsRefreshFailureKeepsLastKnownPolicyBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	// One tab per sub-case: a tab's context is time-boxed, and nine
	// sub-cases on one tab would outlive it.
	setup := func(tab context.Context, page round4Page, appURL, mode string) string {
		id := hostedTracker(t, r)
		require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id,
			map[string]string{"demo": `"server value"`}, true))
		if mode == "pause" {
			approveTracker(t, r, id)
		}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
			chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#actions-panel")))
		page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
		return id
	}
	policyOf := func(id string) store.ActionPolicy {
		p, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
		require.NoError(t, err)
		return p
	}

	for _, mode := range []string{"approve", "pause", "title"} {
		for _, failure := range []string{"abort", "503", "delayed"} {
			t.Run(mode+"/"+failure, func(t *testing.T) {
				tab, appURL := round4Tab(t, r)
				page := round4Page{t, tab}
				id := setup(tab, page, appURL, mode)
				page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
				installRefreshMode(page, failure)
				switch mode {
				case "approve":
					require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
				case "pause":
					require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#pause"]`))))
				case "title":
					page.eval(`(() => { const ti = document.getElementById('title'); ti.focus(); ti.value = 'Retitled round6'; ti.dispatchEvent(new Event('input', { bubbles: true })); })()`)
					require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
				}
				page.wait(`window.__refreshSeen >= 1`)

				if failure == "delayed" && mode != "title" {
					// While the delayed refresh is in flight the freeze holds.
					page.wait(`document.querySelector('main').inert === true`)
				}
				if failure == "delayed" {
					if mode == "approve" {
						page.wait(`!!document.querySelector('#action-protected') && !document.querySelector('main').inert`)
						require.NotEmpty(t, policyOf(id).Approval)
						page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent.includes('Actions approved.')`)
					} else if mode == "pause" {
						page.wait(`!document.querySelector('main').inert`)
						page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent.includes('Actions paused.')`)
						require.NotEmpty(t, policyOf(id).Approval)
						require.Equal(t, "", policyOf(id).SourceRevision, "the pause landed on the server")
					} else {
						page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent === ''`)
						require.Equal(t, "Retitled round6", getArtifactTitle(t, r, id))
						require.Equal(t, "", policyOf(id).Approval, "a title save never approves")
					}
					return
				}
				// Abort / 503: the freeze is released, the last known
				// controls survive, and Retry is offered.
				want := map[string]string{
					"approve": "Actions approved. Select Retry to update this section.",
					"pause":   "Actions paused. Select Retry to update this section.",
					"title":   "Couldn't refresh Actions. Your choices are safe. Select Retry.",
				}[mode]
				// The refresh failure is reported once: beside Retry
				// under Actions' own button, in the header under the
				// shared Save (the title mode).
				page.wait(`window.__refreshSeen >= 1 && !document.querySelector('main').inert &&
					(document.querySelector('[data-action-settings-target="status"]')?.textContent.includes(` + jsQuote(want) + `) ||
					 document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes(` + jsQuote(want) + `))`)
				wantChecked := mode != "pause" // pause unticks Modify before submitting
				require.Equal(t, wantChecked, page.evalBool(`document.querySelector('#actions-panel input[name="modify"]').checked`), "the submitted choice is still here")
				require.True(t, page.evalBool(`!!document.querySelector('[data-action-settings-target="summary"]') && !document.querySelector('[data-settings-row="actions-panel"]').hidden`), "the Actions row did not disappear")
				switch mode {
				case "approve":
					require.NotEmpty(t, policyOf(id).Approval, "the approval PUT landed on the server")
					// Protected at once, before any refresh: the Saved
					// data section shows the server value read-only.
					page.eval(`document.querySelector('[data-settings-row="state-panel"]').click()`)
					page.wait(`document.querySelector('#state-panel').textContent.includes('Use the app to edit protected data.')`)
				case "pause":
					require.NotEmpty(t, policyOf(id).Approval)
					require.Equal(t, "", policyOf(id).SourceRevision, "the pause landed on the server")
				case "title":
					require.Equal(t, "Retitled round6", getArtifactTitle(t, r, id), "the title saved")
					require.Equal(t, "", policyOf(id).Approval)
					require.True(t, page.evalBool(`document.querySelector('[data-settings-row="actions-panel"]').dataset.pending === '1'`), "the pending choice is still pending")
				}
				// Retry re-reads only: no second approval PUT.
				page.eval(`window.__refreshMode = 'off'`)
				retry := `[data-action="action-settings#retryRefresh"]`
				page.wait(`!!document.querySelector(` + jsQuote(retry) + `) && !document.querySelector(` + jsQuote(retry) + `).hidden`)
				page.eval(`document.querySelector('[data-settings-row="actions-panel"]').click()`)
				page.wait(`document.body.dataset.currentSettingsSection === 'actions-panel'`)
				require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(retry))))
				page.wait(`window.__refreshSeen >= 2`)
				if mode == "approve" {
					page.wait(`!!document.querySelector('#action-protected')`)
					require.NotEmpty(t, policyOf(id).Approval)
				} else if mode == "title" {
					page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent === ''`)
					require.True(t, page.evalBool(`document.querySelector('#actions-panel input[name="modify"]').checked`), "the pending choice survives the retry too")
				}
			})
		}
	}
}

func (p round4Page) evalBool(js string) bool {
	p.t.Helper()
	v, err := chromedp.Run(p.page, chromedp.Evaluate[bool](js))
	require.NoError(p.t, err)
	return v
}

func getArtifactTitle(t *testing.T, r *Router, id string) string {
	t.Helper()
	a, err := r.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	return a.Title
}

func serverHomeCompatible(t *testing.T, r *Router, id string) bool {
	t.Helper()
	got := doJSON(t, r, "GET", "/api/artifacts/"+id+"/home-widget", nil)
	require.Equal(t, 200, got.Code, got.Body.String())
	var doc struct {
		Compatible bool `json:"compatible"`
	}
	require.NoError(t, json.Unmarshal(got.Body.Bytes(), &doc))
	return doc.Compatible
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
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}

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
	page.eval(`window.__fakeSources[0].onmessage({ data: JSON.stringify({ type: 'exhibit_widget_saved' }) })`)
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
	page.eval(`document.body.dispatchEvent(new CustomEvent('exhibit:editor-exit'))`)
	require.NoError(t, chromedp.Do(tab, chromedp.Navigate(appURL+"/artifacts/"+id2+"/edit#home-screen")))
	page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-home-editor-target="preview"]`))))
	page.wait(`document.querySelector('[data-home-editor-target="status"]').textContent === 'Preview ready.'`)
	focused2, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.activeElement?.dataset?.homeEditorTarget || ''`))
	require.NoError(t, err)
	require.Equal(t, "preview", focused2, "focus returns to Check when it was on Check")
}

// A3: first layout + a real 409 (the source changed elsewhere) +
// Keep editing my draft stays in the editor with Definition open and
// the tick visible; a confirm-only draft lands focus on the tick.
func TestKeepEditingDraftAfterReal409Browser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}

	// First layout.
	id := createArtifact(t, r, map[string]any{"title": "First 409", "body": "<html><body><p>v1</p></body></html>"})
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#home-screen")))
	page.wait(`!!document.querySelector('[data-action="home-editor#chooseLayout"]')`)
	page.eval(`document.querySelector('[data-action="home-editor#chooseLayout"]').click()`)
	page.wait(`!document.querySelector('[data-home-editor-target="starterRow"]').hidden`)
	page.eval(`document.querySelector('[data-action="home-editor#insert"]').click()`)
	page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
	draft, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.getElementById('home-definition').value`))
	require.NoError(t, err)
	require.NotEmpty(t, draft)
	// The source changes elsewhere: a real 409 on the Home PUT.
	patch := doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"body": "<html><body><p>elsewhere</p></body></html>"})
	require.Equal(t, 200, patch.Code, patch.Body.String())
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`!!document.querySelector('[data-action="home-editor#keep"]') && !document.querySelector('[data-home-editor-target="conflict"]').hidden`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="home-editor#keep"]`))))
	// The editor stays, Definition open, the compatibility tick visible —
	// not the three choices hiding both.
	page.wait(`!document.querySelector('[data-home-editor-target="editorBody"]').hidden &&
		document.querySelector('[data-home-editor-target="choices"]').hidden &&
		document.querySelector('[data-home-editor-target="definitionDetails"]').open &&
		!document.querySelector('[data-home-editor-target="compatibility"]').hidden`)
	kept, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.getElementById('home-definition').value`))
	require.NoError(t, err)
	require.Equal(t, draft, kept, "the draft text is still in the editor")
	focused, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.activeElement?.id || document.activeElement?.dataset?.homeEditorTarget || ''`))
	require.NoError(t, err)
	require.Contains(t, focused, "home-definition", "focus lands in the definition the owner keeps editing")
	// Tick and save: the server ends compatible with the draft saved.
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-home-editor-target="confirm"]`))))
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
	require.Equal(t, draft, serverHomeBody(t, r, id))
	require.True(t, serverHomeCompatible(t, r, id))

	// Confirm-only: existing widget, external source change, tick, then
	// a *second* source change, then Save — a real 409 — and Keep
	// editing lands focus on the checkbox.
	id2 := createArtifact(t, r, map[string]any{"title": "Confirm 409", "body": "<html><body><p>c1</p></body></html>"})
	putHomeWidget(t, r, id2)
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900)))
	page.eval(`document.body.dispatchEvent(new CustomEvent('exhibit:editor-exit'))`)
	require.NoError(t, chromedp.Do(tab, chromedp.Navigate(appURL+"/artifacts/"+id2+"/edit#home-screen")))
	page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
	patch2 := doJSON(t, r, "PATCH", "/api/artifacts/"+id2, map[string]any{"body": "<html><body><p>elsewhere2</p></body></html>"})
	require.Equal(t, 200, patch2.Code, patch2.Body.String())
	// A real reload (navigating to the same URL with a hash would not
	// reload): the section loads the widget against the new source, so
	// the compatibility tick is offered without editing the text.
	require.NoError(t, chromedp.Do(tab, chromedp.Reload()))
	page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
	page.wait(`!document.querySelector('[data-home-editor-target="compatibility"]').hidden`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-home-editor-target="confirm"]`))))
	// Only now does the source change again, so the save below is the
	// one that conflicts (409) against the revisions this page holds.
	patch3 := doJSON(t, r, "PATCH", "/api/artifacts/"+id2, map[string]any{"body": "<html><body><p>elsewhere3</p></body></html>"})
	require.Equal(t, 200, patch3.Code, patch3.Body.String())
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	// The real 409: the conflict panel appears and the header reports it.
	page.wait(`!document.querySelector('[data-home-editor-target="conflict"]').hidden`)
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('The saved widget changed. Compare it with your draft.')`)
	require.Contains(t, getArtifactBody(t, r, id2), "elsewhere3", "the 409 wrote nothing over the newer source")
	require.Equal(t, round5Definition, serverHomeBody(t, r, id2), "the widget text is untouched")
	// Keep editing: only the confirmation is missing, so the tick itself
	// takes focus, fully visible.
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="home-editor#keep"]`))))
	page.wait(`!document.querySelector('[data-home-editor-target="compatibility"]').hidden`)
	focused2, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.activeElement?.dataset?.homeEditorTarget || ''`))
	require.NoError(t, err)
	require.Equal(t, "confirm", focused2, "only the confirmation missing: focus and reveal the checkbox")
	require.True(t, page.evalBool(`document.querySelector('[data-home-editor-target="compatibility"]').checkVisibility()`), "the checkbox label is visible")
}

// A4: source and Home Screen saved together. The Home PUT lands first
// (against the old source revision), then the source save makes the
// widget incompatible on the server. The page must read that back,
// say so, and mark the row Needs review.
func TestSourceAndHomeSaveReportsIncompatibleBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Both saved", "body": "<html><body><p>both v1</p></body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#home-screen")))
	page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
	page.eval(`(() => {
		const t = document.getElementById('home-definition');
		t.value = t.value.replace('Open items', 'Both items');
		t.dispatchEvent(new Event('input', { bubbles: true }));
	})()`)
	page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
	page.eval(`document.querySelector('[data-settings-row="source-panel"]').click()`)
	page.eval(`(() => {
		const t = document.getElementById('body');
		t.value = '<html><body><p>both v2</p></body></html>';
		t.dispatchEvent(new Event('input', { bubbles: true }));
	})()`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	// Both writes land on the server, and the server then reports the
	// widget incompatible with the new source.
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
	require.Eventually(t, func() bool {
		return !serverHomeCompatible(t, r, id) && containsBoth(t, r, id)
	}, 12*time.Second, 200*time.Millisecond, "server: both saved, widget incompatible with the new source")
	// The page reads that back instead of stopping at Saved.
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('Source saved. Check that the Home Screen widget still works.')`)
	rowValue := page.text(`[data-settings-row="home-screen"] .settings-nav-value`)
	require.Equal(t, "Needs review", rowValue)
}

func containsBoth(t *testing.T, r *Router, id string) bool {
	t.Helper()
	return strings.Contains(getArtifactBody(t, r, id), "both v2") && strings.Contains(serverHomeBody(t, r, id), "Both items")
}

// B1: newer typing during a Home save is not a failure.
func TestNewerTypingDuringHomeSaveIsNotFailureBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Newer typing", "body": "<html><body>hi</body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#home-screen")))
	page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
	page.eval(`
		window.__releaseHome = null;
		window.__homePUT = false;
		const original = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			if (String(url).includes('/home-widget') && (opts.method || '').toUpperCase() === 'PUT') {
				window.__homePUT = true;
				return new Promise(resolve => { window.__releaseHome = () => resolve(original(url, opts)); });
			}
			return original(url, opts);
		};
	`)
	page.eval(`(() => {
		const t = document.getElementById('home-definition');
		t.value = t.value.replace('Open items', 'Saved items');
		t.dispatchEvent(new Event('input', { bubbles: true }));
	})()`)
	page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-home-editor-target="save"]`))))
	page.wait(`window.__homePUT === true`)
	// Type newer text while the PUT is in flight, then let it land.
	page.eval(`(() => {
		const t = document.getElementById('home-definition');
		t.value = t.value.replace('Saved items', 'Newer items');
		t.dispatchEvent(new Event('input', { bubbles: true }));
		window.__releaseHome();
	})()`)
	page.wait(`document.querySelector('[data-home-editor-target="saveStatus"]').textContent.includes('Widget saved. Your newer edits are still unsaved.')`)
	header := page.text(`[data-unsaved-changes-target="saveMessageText"]`)
	require.NotContains(t, header, "Couldn't save Home Screen")
	require.Contains(t, serverHomeBody(t, r, id), "Saved items", "the submitted text saved")
	require.NotContains(t, serverHomeBody(t, r, id), "Newer items")
	require.Equal(t, "Unsaved", page.text(`[data-unsaved-changes-target="status"]`))
}

// B2: editing the definition clears the saved result and old check
// errors at once; a Save after a failed Check shows one error.
func TestHomeEditClearsStaleResultsBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Stale results", "body": "<html><body>hi</body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#home-screen")))
	page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
	// Save something so "Home Screen widget saved." shows, then edit.
	page.eval(`(() => {
		const t = document.getElementById('home-definition');
		t.value = t.value.replace('Open items', 'Once items');
		t.dispatchEvent(new Event('input', { bubbles: true }));
	})()`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-home-editor-target="save"]`))))
	page.wait(`document.querySelector('[data-home-editor-target="saveStatus"]').textContent === 'Home Screen widget saved.'`)
	page.eval(`(() => {
		const t = document.getElementById('home-definition');
		t.value += ' ';
		t.dispatchEvent(new Event('input', { bubbles: true }));
	})()`)
	page.wait(`document.querySelector('[data-home-editor-target="saveStatus"]').hidden`)
	// Break the JSON, fail a Check, then Save without editing: one error.
	page.eval(`(() => {
		const t = document.getElementById('home-definition');
		t.value = '{broken json';
		t.dispatchEvent(new Event('input', { bubbles: true }));
	})()`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-home-editor-target="preview"]`))))
	page.wait(`!document.querySelector('[data-home-editor-target="checkIssue"]').hidden`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-home-editor-target="save"]`))))
	page.wait(`document.querySelector('[data-home-editor-target="saveStatus"]').textContent.includes('Fix the error in Definition JSON, then save.')`)
	require.True(t, page.evalBool(`document.querySelector('[data-home-editor-target="checkIssue"]').hidden`), "the stale check error is gone")
	require.Contains(t, page.text(`[data-home-editor-target="saveStatus"]`), "Fix the error in Definition JSON, then save.")
	count, err := chromedp.Run(tab, chromedp.Evaluate[int](`[...document.querySelectorAll('#home-screen [role="alert"]')].filter(el => !el.hidden && el.textContent.trim()).length`))
	require.NoError(t, err)
	require.LessOrEqual(t, count, 2, "definition detail plus the one save error, not a pile of stale errors")
}

// B7+B9: Stop works before the generate POST returns, and a failed
// Home generate POST says Couldn't reach Exhibit, not Failed to fetch.
func TestHomeStopBeforePostReturnsAndFetchFailureWordingBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	mgr, err := agent.New(agent.Config{WorkRoot: t.TempDir(), Credentials: agentscope.NewRegistry()}, r.cfg.Store)
	require.NoError(t, err)
	r.cfg.Agent = mgr
	require.NoError(t, r.cfg.Store.SetAgentKey(t.Context(), &store.AgentKey{
		OwnerID: defaultOwnerID, Provider: "anthropic", KeyCiphertext: "sealed"}))
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	id := createArtifact(t, r, map[string]any{"title": "Stop early", "body": "<html><body>hi</body></html>"})
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#home-screen")))
	page.wait(`!!document.querySelector('[data-home-editor-target="choices"] [data-home-editor-target="generate"]:not([disabled])')`)
	page.eval(`
		window.__genMode = 'gate';
		const original = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			if (String(url).includes('/home-widget/generate')) {
				if (window.__genMode === 'gate') {
					return new Promise((resolve, reject) => {
						const signal = opts.signal;
						if (signal) signal.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')), { once: true });
						setTimeout(() => resolve(original(url, opts)), 5000);
					});
				}
				return Promise.reject(new TypeError('Failed to fetch'));
			}
			return original(url, opts);
		};
		document.querySelector('[data-home-editor-target="choices"] [data-home-editor-target="generate"]').click();
	`)
	page.wait(`!document.querySelector('[data-home-editor-target="cancel"]').hidden`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-home-editor-target="cancel"]`))))
	page.wait(`document.querySelector('[data-home-editor-target="generationStatus"]').textContent.includes('Stopped. Reopen Home Screen to see if anything was saved.')`)
	// Now fail the POST outright: the shared unreachable sentence.
	page.eval(`window.__genMode = 'fail'`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-home-editor-target="choices"] [data-home-editor-target="generate"]`))))
	page.wait(`document.querySelector('[data-home-editor-target="generationStatus"]').textContent.includes("Couldn't reach Exhibit. Try again.")`)
	require.NotContains(t, page.text(`[data-home-editor-target="generationStatus"]`), "Failed to fetch")
}

// B9+B10: a malformed export says it could not be read and returns
// focus to Export; a failed Export returns focus to its button.
func TestStateExportMalformedAndFocusBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Export read", "body": "<html><body>hi</body></html>"})
	require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id,
		map[string]string{"demo": `"v1"`}, true))
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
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
	page.wait(`document.getElementById('state-export-status').textContent === "Couldn't reach Exhibit to export saved data. Try again."`)
	focused2, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.activeElement?.id || ''`))
	require.NoError(t, err)
	require.Equal(t, "state-export", focused2)
}

// B4+B8: a single vanished grant is noticed beside the Actions
// heading, and the notice clears on the next navigation.
func TestVanishedGrantNoticeBesideHeadingBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	r.cfg.MCPURL = "https://agents.example.test/mcp"
	gone := issueAgentGrant(t, r, "Vanishing agent")
	_ = issueAgentGrant(t, r, "Staying agent")
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#actions-panel")))
	page.wait(`!!document.querySelector('#actions-panel input[name="grant"][value="` + gone.Grant.ID + `"]')`)
	page.eval(`document.querySelector('#actions-panel input[name="grant"][value="` + gone.Grant.ID + `"]').click()`)
	page.wait(`document.querySelector('[data-settings-row="actions-panel"]').dataset.pending === '1'`)
	require.NoError(t, r.cfg.Store.DeleteAgentGrant(t.Context(), defaultOwnerID, gone.Grant.ID))
	page.eval(`document.body.dispatchEvent(new CustomEvent('exhibit:action-policy-changed'))`)
	page.wait(`(() => { const d = document.querySelector('[data-action-settings-target="dropped"]');
		return d && !d.hidden && d.textContent.includes('An agent is no longer available. Its access choice was removed.'); })()`)
	// Beside the heading, not at the foot of the panel.
	near, err := chromedp.Run(tab, chromedp.Evaluate[bool](`(() => {
		const d = document.querySelector('[data-action-settings-target="dropped"]');
		const h = document.getElementById('actions-panel-title');
		return Math.abs(d.getBoundingClientRect().top - h.getBoundingClientRect().bottom) < 300;
	})()`))
	require.NoError(t, err)
	require.True(t, near)
	require.Equal(t, "", page.text(`[data-action-settings-target="status"]`), "not repeated at the panel foot")
	// The next navigation withdraws it.
	page.eval(`document.querySelector('[data-settings-row="source-panel"]').click()`)
	page.wait(`document.querySelector('[data-action-settings-target="dropped"]').hidden === true &&
		document.querySelector('[data-action-settings-target="dropped"]').textContent === ''`)
}

// B6: a failed restore while the owner is on the index is reported in
// the header; the leave dialog names the frozen change, not a generation.
func TestFailedRestoreOnIndexAndLeaveFrozenTextBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Restore index", "body": "<html><body><p>r1</p></body></html>"})
	require.Equal(t, 200, doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"body": "<html><body><p>r2</p></body></html>"}).Code)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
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

// B9: a failed block reset stands alone in the header.
func TestFailedBlockResetStandsAloneBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Block reset", "body": "<html><body>hi</body></html>"})
	require.NoError(t, r.cfg.Store.SetOriginDecision(t.Context(), defaultOwnerID, id,
		"https://blocked.example.com", store.DecisionBlock, "runtime"))
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#security-panel")))
	page.wait(`!!document.querySelector('[data-action="forget"]')`)
	page.eval(`
		const original = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			if (String(url).includes('/origins') && (opts.method || '').toUpperCase() === 'DELETE') {
				return Promise.resolve(new Response(JSON.stringify({ error: 'down' }), { status: 503, headers: { 'Content-Type': 'application/json' } }));
			}
			return original(url, opts);
		};
		document.querySelector('[data-action="forget"]').click();
	`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent === "Couldn't reset the block on https://blocked.example.com. Try again."`)
}

// B10: a failed state import returns focus to the Import button.
func TestFailedImportReturnsFocusBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Import focus", "body": "<html><body>hi</body></html>"})
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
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
	page.wait(`document.getElementById('state-import-status').textContent === "Couldn't reach Exhibit to import saved data. Try again."`)
	focused, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.activeElement?.id || ''`))
	require.NoError(t, err)
	require.Equal(t, "state-import", focused, "the failed import returns focus to its button")
}
