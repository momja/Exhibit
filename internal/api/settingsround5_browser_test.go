package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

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
	// First attempt fails: the reason shows and the page unlocks.
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="restore"]`))))
	page.wait(`document.getElementById('versions-status').textContent.includes('restore refused by server')`)
	page.wait(`!document.getElementById('title').disabled`)
	require.Contains(t, getArtifactBody(t, r, id), "restore v2", "the failed restore changed nothing")

	// Second attempt is gated in flight: the page locks while it runs.
	page.eval(`window.__restoreMode = 'gate'`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="restore"]`))))
	page.wait(`document.getElementById('versions-status').textContent.includes('Restoring version')`)
	page.wait(`document.getElementById('title').disabled === true && document.getElementById('save-button').disabled === true`)
	// A real typing attempt (focus + insertText), not a programmatic
	// value set: a disabled field takes neither.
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
	page.wait(`document.getElementById('title').disabled === true && document.getElementById('save-button').disabled === true`)
	page.eval(`window.__releaseApproval()`)
	page.wait(`!!document.querySelector('#action-protected') && !document.getElementById('title').disabled`)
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
	page.wait(`document.querySelector('#state-panel').textContent.includes('server value') &&
		!document.querySelector('#state-panel').textContent.includes('DRAFT VALUE')`)
	// Discard stays available, with a clear message, and the server
	// value was never replaced by the draft.
	page.wait(`(() => { const c = document.getElementById('state-cancel'); return c && !c.hidden && c.getClientRects().length > 0; })()`)
	require.Contains(t, page.text("#state-status"), "protected")
	state, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id2)
	require.NoError(t, err)
	require.Equal(t, `"server value"`, state["demo"])
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#state-cancel"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
	require.True(t, strings.Contains(page.text("#state-panel"), "server value"))
}
