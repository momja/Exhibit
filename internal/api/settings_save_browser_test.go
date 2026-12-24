package api

import (
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// R1: a source conflict stops the shared Save. The staged saved-data
// deletion behind it must never reach the server, the header carries the
// one report, and focus lands in the failing section.
func TestHeaderSaveStopsAtFirstFailureBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{
		"title": "Round trip", "body": "<html><body><p>one</p></body></html>",
	})
	require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id,
		map[string]string{"doomed": `"keep me"`, "other": `"v1"`}, true))

	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#state-panel")))
	page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
	// Stage a deletion, then edit the source source-side of a conflict.
	page.eval(`document.querySelector('[data-key="doomed"] button[aria-label^="Delete key"]').click()`)
	page.eval(`document.querySelector('[data-settings-row="source-panel"]').click()`)
	page.wait(`!!document.getElementById('body')`)
	page.eval(`(() => { const t = document.getElementById('body'); t.value = t.value.replace('one', 'local edit'); t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	bumped := doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{
		"body": "<html><body><p>bumped elsewhere</p></body></html>",
	})
	require.Equal(t, 200, bumped.Code, bumped.Body.String())

	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("changed elsewhere")`)
	report := page.text(`[data-unsaved-changes-target="saveMessageText"]`)
	require.Equal(t, "The source changed elsewhere. Copy your edits, then reload.", report,
		"a conflict stands alone without the \"Couldn't save <section>:\" wrapper")
	// The one report: no footer copy remains in the document at all.
	_, err := chromedp.Run(tab, chromedp.Evaluate[bool](`!document.getElementById('status')`))
	require.NoError(t, err)
	// Focus and the open section are the failing source section's.
	focused, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.activeElement?.id || ''`))
	require.NoError(t, err)
	require.Equal(t, "source-panel-title", focused)
	current, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.body.dataset.currentSettingsSection || ''`))
	require.NoError(t, err)
	require.Equal(t, "source-panel", current)

	// The server kept both the staged key and its own source revision:
	// nothing was written after the failure.
	state, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	require.Contains(t, state, "doomed", "the staged deletion behind the failed source write was never sent")
	require.Equal(t, `"v1"`, state["other"])
	require.Contains(t, getArtifactBody(t, r, id), "bumped elsewhere")
	require.NotContains(t, getArtifactBody(t, r, id), "local edit")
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

	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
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
				return Promise.resolve(new Response(JSON.stringify({ error: 'downstream refused' }), { status: 503, headers: { 'Content-Type': 'application/json', 'X-Jigsmith-Error': 'true' } }));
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
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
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
	page.eval(`document.body.dispatchEvent(new CustomEvent('jigsmith:editor-exit'))`)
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

// B9: a failed block reset stands alone in the header.
func TestFailedBlockResetStandsAloneBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Block reset", "body": "<html><body>hi</body></html>"})
	require.NoError(t, r.cfg.Store.SetOriginDecision(t.Context(), defaultOwnerID, id,
		"https://blocked.example.com", store.DecisionBlock, "runtime"))
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#security-panel")))
	page.wait(`!!document.querySelector('[data-action="forget"]')`)
	page.eval(`
		const original = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			if (String(url).includes('/origins') && (opts.method || '').toUpperCase() === 'DELETE') {
				return Promise.resolve(new Response(JSON.stringify({ error: 'down' }), { status: 503, headers: { 'Content-Type': 'application/json', 'X-Jigsmith-Error': 'true' } }));
			}
			return original(url, opts);
		};
		document.querySelector('[data-action="forget"]').click();
	`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent === "Couldn't reset the block on https://blocked.example.com. Try again."`)
}

func TestHomeCombinedSaveLeaveAndConfirmBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Combined leave", "body": "<html><body>c1</body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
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

// Rule 4: a failed restore outranks an older save issue in the header.
func TestRestoreFailureOutranksOlderSaveIssueBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Masked restore", "body": "<html><body>m1</body></html>"})
	require.Equal(t, 200, doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"body": "<html><body>m2</body></html>"}).Code)
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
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
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't reach Jigsmith to restore this version. Try again.")`)
	require.Contains(t, page.text("#versions-status"), "Couldn't reach Jigsmith to restore this version. Try again.", "Versions keeps its own status too")
}

// Rule 4: protection arriving over a failed saved-data write
// replaces the conflict as the one report (in the header under a
// shared Save, not repeated beside the rows).
func TestProtectionArrivalReplacesSaveFailureBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"CONFIRMED"`}, true))
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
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
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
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

// A title-only save carries no body, so the server answers with no
// warnings and no footprint change. A site review still waiting
// from an earlier source save (warnings with an unchanged
// footprint) must survive it: only a save that concerned the
// source may replace the pending warnings.
func TestTitleSaveKeepsPendingSourceReviewBrowser(t *testing.T) {
	for _, width := range []int{320, 1280} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			r, _ := newScopedTestRouter(t)
			tab, appURL := settingsTab(t, r)
			page := settingsPage{t, tab}
			body := `<html><body><script>fetch("https://corsproxy.io/?u=https://example.com")</script><p>v1</p></body></html>`
			id := createArtifact(t, r, map[string]any{"title": "warn", "body": body})
			openEdit(t, tab, appURL, id, "#source-panel", width)
			setBody(page, strings.Replace(body, "v1", "v2", 1))
			pressSave(t, page)
			page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('Review network access') && document.querySelector('#scan-result').style.display === 'block'`)
			page.eval(`(() => { const t = document.getElementById('title'); t.value = 'Retitled'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
			pressSave(t, page)
			page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('Review network access') && document.querySelector('#scan-result').style.display === 'block'`)
			require.Contains(t, getArtifactBody(t, r, id), "<p>v2</p>", "the source save landed")
			require.Equal(t, "Retitled", getArtifactTitle(t, r, id), "the title-only save landed too")
		})
	}
}

// A held Home read-back belongs to the artifact save: the header stays
// Saving and Save and leave waits for it, then still leaves.
func TestHeldReadbackBlocksSavedAndLeaveBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Held readback", "body": "<html><body>s1</body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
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
	// The mock agent session is still running in the background and
	// writes under the harness TempDirs: stop it with the agent
	// tests' closeAndWait helper, then wait for its scratch
	// directory to go too (the registry clears before removal
	// finishes) before the test ends and TempDir cleanup runs.
	if s := h.router.cfg.Agent.RunningThemeUpdate(defaultOwnerID, id); s != nil {
		closeAndWait(t, h.router, s.ID)
	}
	require.Eventually(t, func() bool {
		entries, err := os.ReadDir(h.workRoot)
		if err != nil {
			return false
		}
		for _, e := range entries {
			if e.IsDir() && e.Name() != "prompts" {
				return false
			}
		}
		return true
	}, 30*time.Second, 100*time.Millisecond, "the agent session scratch directory is removed before TempDir cleanup")
}

// A permission-only save is fenced by the reviewed source revision:
// the source moved elsewhere after Any site was confirmed, so the
// save writes nothing, the draft stays, and the server keeps the
// new source without the grant.
func TestPermissionSaveFencedByReviewedSourceBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Fenced", "body": "<html><body><p>reviewed</p></body></html>"})
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	openEdit(t, tab, appURL, id, "#security-panel", 390)
	page.eval(`(() => { const s = document.getElementById('net-mode-select'); s.value = 'true'; s.dispatchEvent(new Event('change', { bubbles: true })); })()`)
	page.wait(`document.getElementById('network-unrestricted-modal').open`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#network-unrestricted-confirm"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Unsaved'`)
	// Another writer replaces the source that was reviewed.
	bumped := doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"body": "<html><body><p>elsewhere</p></body></html>"})
	require.Equal(t, 200, bumped.Code, bumped.Body.String())
	pressSave(t, page)
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('The code changed since you opened this page. Reload, then set permissions again.') &&
		document.body.dataset.currentSettingsSection === 'security-panel'`)
	art, err := r.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.False(t, art.NetworkUnrestricted, "the grant was not applied to the unreviewed source")
	require.Contains(t, getArtifactBody(t, r, id), "elsewhere")
	require.Equal(t, "true", page.evalString(`document.getElementById('net-mode-select').value`), "the draft grant stays on screen")
}

// Approving a new source site must not discard Permissions edits
// made before the approval: the server ends with the confirmed
// list, and the page stays unsaved with the removal and addition.
func TestApproveOriginsKeepsPendingPermissionsEditsBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Approve keeps", "body": "<html><body><p>plain</p></body></html>"})
	granted := doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"network_allowlist": []string{"https://a.example.com"}})
	require.Equal(t, 200, granted.Code, granted.Body.String())
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	openEdit(t, tab, appURL, id, "#source-panel", 390)
	setBody(page, "<html><head><script src=\"https://b.example.com/x.js\"></script></head><body><p>plain</p></body></html>")
	pressSave(t, page)
	page.wait(`!!document.querySelector('[data-network-review-heading]')`)
	page.eval(`document.querySelector('[data-settings-row="security-panel"]').click()`)
	page.wait(`!!document.querySelector('#allowlist-rows [data-origin="https://a.example.com"]')`)
	page.eval(`document.querySelector('#allowlist-rows [data-origin="https://a.example.com"] [data-action="remove"]').click()`)
	page.eval(`document.getElementById('al-add-input').value = 'https://c.example.com'; document.getElementById('al-add-btn').click()`)
	page.wait(`!!document.querySelector('#allowlist-rows [data-origin="https://c.example.com"]')`)
	page.eval(`document.querySelector('[data-settings-row="source-panel"]').click()`)
	page.wait(`!!document.querySelector('#scan-result .al-origin[value="https://b.example.com"]')`)
	page.eval(`document.querySelector('#scan-result .al-origin[value="https://b.example.com"]').checked = true;
		document.querySelector('#scan-result button[onclick*="approveOrigins"]').click()`)
	page.wait(`document.getElementById('scan-result').style.display === 'none' &&
		!!document.querySelector('#allowlist-rows [data-origin="https://c.example.com"]')`)
	art, err := r.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Contains(t, art.NetworkAllowlist, "https://a.example.com", "the confirmed list keeps the site whose removal is still pending")
	require.Contains(t, art.NetworkAllowlist, "https://b.example.com")
	require.NotContains(t, art.NetworkAllowlist, "https://c.example.com", "the pending addition was not silently saved")
	page.wait(`!!document.querySelector('#allowlist-rows [data-origin="https://b.example.com"]') &&
		!!document.querySelector('#allowlist-rows [data-origin="https://c.example.com"]') &&
		!document.querySelector('#allowlist-rows [data-origin="https://a.example.com"]')`)
	require.Equal(t, "Unsaved", headerStatus(page), "the pending edits remain unsaved")
}

// An approval the server commits but whose answer is dropped must
// not read as Saved after Continue: the next Save reads first and
// sends the draft, removing the landed site from the server list.
func TestLandedLostApprovalContinueThenSaveBrowser(t *testing.T) {
	for _, width := range []int{320, 1280} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			r, _ := newScopedTestRouter(t)
			id := createArtifact(t, r, map[string]any{"title": "Lost approval", "body": "<html><body><p>plain</p></body></html>"})
			granted := doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"network_allowlist": []string{"https://a.example.com"}})
			require.Equal(t, 200, granted.Code, granted.Body.String())
			tab, appURL := settingsTab(t, r)
			page := settingsPage{t, tab}
			openEdit(t, tab, appURL, id, "#source-panel", width)
			setBody(page, "<html><head><script src=\"https://b.example.com/x.js\"></script></head><body><p>plain</p></body></html>")
			pressSave(t, page)
			page.wait(`!!document.querySelector('#scan-result .al-origin[value="https://b.example.com"]')`)
			installDropAfterCommit(page, "/api/artifacts/"+id, "PATCH")
			page.eval(`document.querySelector('#scan-result .al-origin[value="https://b.example.com"]').checked = true;
				document.querySelector('#scan-result button[onclick*="approveOrigins"]').click()`)
			page.wait(`window.__dropped === 1 && document.getElementById('network-approval-status').textContent.includes("Couldn't confirm which sites were allowed")`)
			art, err := r.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
			require.NoError(t, err)
			require.Contains(t, art.NetworkAllowlist, "https://b.example.com", "the dropped approval landed on the server")
			page.eval(`document.querySelector('#scan-result button[onclick*="finishEdit"]').click()`)
			page.wait(`document.getElementById('scan-result').style.display === 'none'`)
			require.Equal(t, "Unsaved", headerStatus(page), "Continue does not call an unconfirmed approval Saved")
			pressSave(t, page)
			page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
			art, err = r.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
			require.NoError(t, err)
			require.Equal(t, []string{"https://a.example.com"}, art.NetworkAllowlist,
				"the saving press read first and removed the landed site again")
		})
	}
}
