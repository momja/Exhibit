package api

import (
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

// Round-5 behaviour fixes, each checked against what the server ended
// up with: the shared Save order (A1), the page lock held by a version
// restore (A2) and by the first approval (A3), and the page-level
// dropped-choices notice lives in the round-4 S3 test (A5).

const round5Definition = `{"schema":1,"title":"Open items","empty":"No saved report",
	"bindings":{"count":{"key":"report.v1","type":"integer","path":["open"]}},
	"actions":{},"components":{"count":{"kind":"metric","value":"count","unit":"items"}},
	"layouts":{"small":["count"],"medium":["count"],"large":["count"],"extraLarge":["count"]}}`

func putHomeWidget(t *testing.T, r *Router, id string) {
	t.Helper()
	doc := doJSON(t, r, "GET", "/api/artifacts/"+id+"/home-widget", nil)
	require.Equal(t, 200, doc.Code, doc.Body.String())
	var revisions struct {
		HomeRevision   string `json:"home_widget_revision"`
		SourceRevision string `json:"source_revision"`
	}
	require.NoError(t, json.Unmarshal(doc.Body.Bytes(), &revisions))
	put := doJSON(t, r, "PUT", "/api/artifacts/"+id+"/home-widget", map[string]any{
		"body":                          round5Definition,
		"expected_home_widget_revision": revisions.HomeRevision,
		"expected_source_revision":      revisions.SourceRevision,
	})
	require.Equal(t, 200, put.Code, put.Body.String())
}

func serverHomeBody(t *testing.T, r *Router, id string) string {
	t.Helper()
	got := doJSON(t, r, "GET", "/api/artifacts/"+id+"/home-widget", nil)
	require.Equal(t, 200, got.Code, got.Body.String())
	var doc struct {
		Body string `json:"body"`
	}
	require.NoError(t, json.Unmarshal(got.Body.Bytes(), &doc))
	return doc.Body
}

// A1: the shared Save runs home-screen, artifact, state — the order the
// old page saved in. Editing the source and the Home Screen widget in
// one Save must land both on the server, never conflict with itself;
// a Home failure stops the run (nothing after it is written) and the
// retry then lands everything.
func TestSaveOrderHomeBeforeArtifactBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{
		"title": "Order", "body": "<html><body><p>source v1</p></body></html>",
	})
	putHomeWidget(t, r, id)

	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#home-screen")))
	page.wait(`document.querySelector('[data-home-editor-target="editorBody"]') && !document.querySelector('[data-home-editor-target="editorBody"]').hidden`)
	page.eval(`(() => {
		const t = document.getElementById('home-definition');
		t.value = t.value.replace('Open items', 'Changed items');
		t.dispatchEvent(new Event('input', { bubbles: true }));
	})()`)
	page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
	page.eval(`document.querySelector('[data-settings-row="source-panel"]').click()`)
	page.wait(`!!document.getElementById('body')`)
	page.eval(`(() => {
		const t = document.getElementById('body');
		t.value = '<html><body><p>source v2</p></body></html>';
		t.dispatchEvent(new Event('input', { bubbles: true }));
	})()`)
	// Fail the Home PUT once: the run must stop there, with the source
	// unwritten on the server and one honest header report.
	page.eval(`
		window.__failHome = true;
		const original = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			if (window.__failHome && String(url).includes('/home-widget') && (opts.method || 'GET').toUpperCase() === 'PUT') {
				window.__failHome = false;
				return Promise.resolve(new Response(JSON.stringify({ error: 'downstream refused' }), { status: 503, headers: { 'Content-Type': 'application/json' } }));
			}
			return original(url, opts);
		};
	`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('downstream refused')`)
	require.Contains(t, getArtifactBody(t, r, id), "source v1", "nothing is written after the Home failure")
	require.NotContains(t, serverHomeBody(t, r, id), "Changed items")
	require.Equal(t, "", page.text(`[data-home-editor-target="saveStatus"]`),
		"the header carries the one report; the Home local line stays empty")
	require.NotContains(t, page.text(`[data-home-editor-target="status"]`), "Preview ready")

	// Retry: both edits land, no self-conflict, page clean.
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
	require.Contains(t, getArtifactBody(t, r, id), "source v2")
	require.Contains(t, serverHomeBody(t, r, id), "Changed items")
	require.NotContains(t, page.text(`[data-unsaved-changes-target="saveMessageText"]`), "changed elsewhere")
}

// A1, continued: a first layout and a compatibility tick each save
// together with a source edit in the same header Save.
func TestSaveOrderFirstLayoutAndCompatTickBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)

	// First layout + source edit.
	id := createArtifact(t, r, map[string]any{
		"title": "First layout", "body": "<html><body><p>layout v1</p></body></html>",
	})
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#home-screen")))
	page.wait(`!!document.querySelector('[data-action="home-editor#chooseLayout"]')`)
	page.eval(`document.querySelector('[data-action="home-editor#chooseLayout"]').click()`)
	page.wait(`!document.querySelector('[data-home-editor-target="starterRow"]').hidden`)
	page.eval(`document.querySelector('[data-action="home-editor#insert"]').click()`)
	page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
	page.eval(`document.querySelector('[data-settings-row="source-panel"]').click()`)
	page.eval(`(() => {
		const t = document.getElementById('body');
		t.value = '<html><body><p>layout v2</p></body></html>';
		t.dispatchEvent(new Event('input', { bubbles: true }));
	})()`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
	require.Contains(t, getArtifactBody(t, r, id), "layout v2")
	require.NotEmpty(t, serverHomeBody(t, r, id), "the first layout saved in the same Save")

	// Compatibility tick + source edit.
	id2 := createArtifact(t, r, map[string]any{
		"title": "Tick", "body": "<html><body><p>tick v1</p></body></html>",
	})
	putHomeWidget(t, r, id2)
	patch := doJSON(t, r, "PATCH", "/api/artifacts/"+id2, map[string]any{
		"body": "<html><body><p>tick v2</p></body></html>",
	})
	require.Equal(t, 200, patch.Code, patch.Body.String())
	// The typed title is still unsaved: leave through the editor-exit
	// allowance instead of hanging on its beforeunload prompt.
	page.eval(`document.body.dispatchEvent(new CustomEvent('exhibit:editor-exit'))`)
	require.NoError(t, chromedp.Do(tab, chromedp.Navigate(appURL+"/artifacts/"+id2+"/edit#home-screen")))
	page.wait(`!document.querySelector('[data-home-editor-target="compatibility"]').hidden`)
	page.eval(`document.querySelector('[data-home-editor-target="confirm"]').click()`)
	page.eval(`document.querySelector('[data-settings-row="source-panel"]').click()`)
	page.eval(`(() => {
		const t = document.getElementById('body');
		t.value = '<html><body><p>tick v3</p></body></html>';
		t.dispatchEvent(new Event('input', { bubbles: true }));
	})()`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
	require.Contains(t, getArtifactBody(t, r, id2), "tick v3")
	require.Contains(t, serverHomeBody(t, r, id2), "Open items", "the confirmed widget saved in the same Save")
	require.NotContains(t, page.text(`[data-unsaved-changes-target="saveMessageText"]`), "changed elsewhere")
}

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

	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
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
	page.wait(`document.querySelector('.versions-restore-failure')?.textContent.includes('restore refused by server')`)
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

// A3: the first approval holds the same page lock until the policy
// refresh has landed, so saved data cannot be edited underneath it;
// protection arriving from elsewhere shows the server value, keeps
// Discard, and never presents a draft as saved.
func TestApprovalLocksPageAndProtectionArrivalBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id,
		map[string]string{"demo": `"server value"`}, true))

	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#actions-panel")))
	page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
	page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
	// Hold the approval PUT in flight, then try to edit underneath it.
	page.eval(`
		window.__releaseApproval = null;
		window.__approvalSeen = false;
		const original = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			if (String(url).includes('/actions/approval') && (opts.method || '').toUpperCase() === 'PUT') {
				window.__approvalSeen = true;
				return new Promise(resolve => { window.__releaseApproval = () => resolve(original(url, opts)); });
			}
			return original(url, opts);
		};
	`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
	page.wait(`window.__approvalSeen === true`)
	page.wait(`document.querySelector('main').inert === true && document.getElementById('save-button').disabled === true`)
	// A control swapped in during the freeze (as the policy refresh
	// partial will be) is frozen by the same inert ancestor, without
	// any per-control bookkeeping.
	page.eval(`(() => { const b = document.createElement('button'); b.id = 'swap-probe'; b.textContent = 'probe';
		document.getElementById('actions-panel-body').appendChild(b); b.focus(); })()`)
	probeFocus, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.activeElement?.id || ''`))
	require.NoError(t, err)
	require.NotEqual(t, "swap-probe", probeFocus, "a swapped-in control stays frozen under main.inert")
	page.eval(`window.__releaseApproval()`)
	page.wait(`!!document.querySelector('#action-protected') && !document.querySelector('main').inert &&
		!document.querySelector('[data-action="action-settings#save"]').disabled`)
	policy, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.NotEmpty(t, policy.Approval, "the approval landed on the server")

	// Elsewhere: a fresh artifact, a draft in Saved data, protection
	// arriving from another session.
	id2 := hostedTracker(t, r)
	require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id2,
		map[string]string{"demo": `"server value"`}, true))
	require.NoError(t, chromedp.Do(tab, chromedp.Navigate(appURL+"/artifacts/"+id2+"/edit#state-panel")))
	page.wait(`document.querySelector('#state-add-btn') && !document.querySelector('#state-add-btn').disabled`)
	page.eval(`(() => {
		const input = document.querySelector('.state-row[data-key="demo"] input');
		input.value = 'DRAFT VALUE';
		input.dispatchEvent(new Event('input', { bubbles: true }));
	})()`)
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Unsaved'`)
	dataset, err := chromedp.Run(tab, chromedp.Evaluate[string](`
		(() => { const d = document.querySelector('[data-action-settings-target="summary"]').dataset;
			return JSON.stringify({ source: d.source, approval: d.approval }); })()`))
	require.NoError(t, err)
	var grant struct{ Source, Approval string }
	require.NoError(t, json.Unmarshal([]byte(dataset), &grant))
	put := doJSON(t, r, "PUT", "/api/artifacts/"+id2+"/actions/approval", map[string]any{
		"source_revision": grant.Source, "approval": grant.Approval,
		"suspend": false, "modify": true, "grants": []string{},
	})
	require.Equal(t, 204, put.Code, put.Body.String())
	page.eval(`document.body.dispatchEvent(new CustomEvent('exhibit:action-policy-changed'))`)
	page.wait(`!!document.querySelector('#action-protected')`)
	// Round 6 (B3): the stranded draft stays visible as read-only text
	// labelled not saved, below the confirmed server value.
	page.wait(`document.querySelector('#state-panel').textContent.includes('server value') &&
		document.querySelector('#state-panel').textContent.includes('DRAFT VALUE') &&
		document.querySelector('#state-panel').textContent.includes('Not saved')`)
	// Discard stays available, with a clear message, and the server
	// value was never replaced by the draft.
	page.wait(`(() => { const c = document.getElementById('state-cancel'); return c && !c.hidden && c.getClientRects().length > 0; })()`)
	require.Contains(t, page.text("#state-status"), "Saved data is now protected. Copy your edits, then discard them.")
	require.NotContains(t, page.text("[data-unsaved-changes-target=\"saveMessageText\"]"), "Saved data is now protected. Copy your edits, then discard them.", "the protection message appears once: beside the rows while this section shows")
	state, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id2)
	require.NoError(t, err)
	require.Equal(t, `"server value"`, state["demo"])
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#state-cancel"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
	require.True(t, strings.Contains(page.text("#state-panel"), "server value"))
}

// 5B-4: a failed approval leaves every control in its correct state —
// unfrozen, the pending tick intact, Save available (the tick is still
// unsaved work), no stale running notice in the header. The refusal
// here is a definite 400: a 5xx is not a refusal (see the next test).
func TestFailedApprovalLeavesControlsCorrectBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#actions-panel")))
	page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
	page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
	page.eval(`
		const original = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			if (String(url).includes('/actions/approval') && (opts.method || '').toUpperCase() === 'PUT') {
				return Promise.resolve(new Response(JSON.stringify({ error: 'approval refused by server' }),
					{ status: 400, headers: { 'Content-Type': 'application/json' } }));
			}
			return original(url, opts);
		};
	`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
	page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent.includes('approval refused by server')`)
	page.wait(`!document.querySelector('main').inert && !document.getElementById('title').disabled &&
		!document.querySelector('[data-action="action-settings#save"]').disabled &&
		document.querySelector('#actions-panel input[name="modify"]').checked &&
		!document.getElementById('save-button').disabled &&
		!(document.querySelector('.editor-save-message')?.textContent || '').includes('Saving')`)
	policy, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Equal(t, "", policy.Approval, "nothing was approved on the way through")
}

// D1: an approval the server commits but answers 503 may have been
// applied, so the page must never look clean: the submitted controls
// stay unresolved, Apply is held, Retry offers a re-read, and unticking
// afterwards is still unsaved work against the landed state.
func TestApproval503AfterCommitKeepsAccessUnresolvedBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#actions-panel")))
	page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
	page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
	page.eval(`
		const original = window.fetch.bind(window);
		window.fetch = async (url, opts = {}) => {
			if (String(url).includes('/actions/approval') && (opts.method || '').toUpperCase() === 'PUT') {
				const committed = await original(url, opts);
				if (!committed.ok) return committed;
				return new Response(JSON.stringify({ error: 'Service Unavailable' }),
					{ status: 503, headers: { 'Content-Type': 'application/json' } });
			}
			return original(url, opts);
		};
	`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
	page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent.includes('confirm your access changes')`)
	policy, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, policy.Modify, "the approval really committed before the 503")
	require.NotEmpty(t, policy.Approval)
	page.wait(`!document.querySelector('main').inert &&
		document.querySelector('[data-action="action-settings#save"]').disabled &&
		!document.querySelector('[data-action-settings-target="retry"]').hidden &&
		document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Unsaved'`)
	// Unticking Modify now must stay unsaved work: the server holds it on.
	page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
	page.wait(`!document.querySelector('#actions-panel input[name="modify"]').checked &&
		document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Unsaved'`)
	// Retry re-reads: Modify comes back ticked from the server and the
	// untick is reapplied over it, still pending; the server is unchanged.
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action-settings-target="retry"]`))))
	page.wait(`document.querySelector('[data-action-settings-target="summary"]')?.dataset.approval &&
		!document.querySelector('[data-action-settings-target="pending"]').hidden &&
		!document.querySelector('#actions-panel input[name="modify"]').checked &&
		document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Unsaved'`)
	policy, err = r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, policy.Modify, "the re-read changed nothing on the server")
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
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}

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
	page.eval(`window.__fakeSources[0].onmessage({ data: JSON.stringify({ type: 'exhibit_widget_saved' }) })`)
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
	page.eval(`document.body.dispatchEvent(new CustomEvent('exhibit:editor-exit'))`)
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
	page.eval(`window.__fakeSources[0].onmessage({ data: JSON.stringify({ type: 'exhibit_home_widget_saved', artifactId: ` + jsQuote(id2) + ` }), lastEventId: '1' })`)
	page.wait(`document.querySelector('[data-home-editor-target="cancel"]').hidden && !document.querySelector('main').inert`)
	title, err = chromedp.Run(tab, chromedp.Evaluate[string](`document.getElementById('title').value`))
	require.NoError(t, err)
	require.Contains(t, title, "TYPED", "the title typed during Home generation is still here")
	require.Equal(t, "Unsaved", page.text(`[data-unsaved-changes-target="status"]`))
}
