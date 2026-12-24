package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/agentscope"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// S1: text typed in the glance while Restore default is in flight stays
// as a dirty draft; the server still ends with the default glance.
func TestWidgetRestoreKeepsInFlightTypingBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{
		"title": "Glance", "body": "<html><body>hi</body></html>",
	})
	require.Equal(t, 200, putWidgetReq(t, r, id, "<html><body><b>custom</b></body></html>").Code)

	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#widget-panel")))
	page.wait(`document.getElementById('widget-src').value.includes('custom')`)
	page.eval(`
		window.confirm = () => true;
		window.__release = null;
		window.__gate = new Promise(resolve => { window.__release = resolve; });
		const original = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			if (String(url).includes('/widget') && (opts.method || '').toUpperCase() === 'DELETE') {
				window.__deleteSeen = true;
				return window.__gate.then(() => original(url, opts));
			}
			return original(url, opts);
		};
		document.getElementById('widget-remove').click();
	`)
	page.wait(`window.__deleteSeen === true`)
	page.eval(`(() => {
		const t = document.getElementById('widget-src');
		t.value = '<html><body>typed during restore</body></html>';
		t.dispatchEvent(new Event('input', { bubbles: true }));
		window.__release();
	})()`)
	page.wait(`document.getElementById('widget-status').textContent.includes('Removed')`)
	value, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.getElementById('widget-src').value`))
	require.NoError(t, err)
	require.Contains(t, value, "typed during restore", "newer text survived the in-flight restore")
	require.Equal(t, "Unsaved", page.text(`[data-unsaved-changes-target="status"]`))

	got := doJSON(t, r, "GET", "/api/artifacts/"+id+"/widget", nil)
	require.Equal(t, 404, got.Code, got.Body.String()) // no custom glance remains
	var widget struct {
		Body string `json:"body"`
	}
	require.NoError(t, json.Unmarshal(got.Body.Bytes(), &widget))
	require.Equal(t, "", strings.TrimSpace(widget.Body), "the server ended with the default glance")
}

// S2: a Home Screen save whose only edit is the compatibility tick
// finishes clean on the server and on the page.
func TestHomeConfirmOnlySaveFinishesBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{
		"title": "Home", "body": "<html><body>v1</body></html>",
	})
	definition := `{"schema":1,"title":"Open items","empty":"No saved report",
		"bindings":{"count":{"key":"report.v1","type":"integer","path":["open"]}},
		"actions":{},"components":{"count":{"kind":"metric","value":"count","unit":"items"}},
		"layouts":{"small":["count"],"medium":["count"],"large":["count"],"extraLarge":["count"]}}`
	doc := doJSON(t, r, "GET", "/api/artifacts/"+id+"/home-widget", nil)
	require.Equal(t, 200, doc.Code, doc.Body.String())
	var revisions struct {
		HomeRevision   string `json:"home_widget_revision"`
		SourceRevision string `json:"source_revision"`
	}
	require.NoError(t, json.Unmarshal(doc.Body.Bytes(), &revisions))
	put := doJSON(t, r, "PUT", "/api/artifacts/"+id+"/home-widget", map[string]any{
		"body":                          definition,
		"expected_home_widget_revision": revisions.HomeRevision,
		"expected_source_revision":      revisions.SourceRevision,
	})
	require.Equal(t, 200, put.Code, put.Body.String())
	// A source change makes the saved widget incompatible until confirmed.
	patch := doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{
		"body": "<html><body>v2</body></html>",
	})
	require.Equal(t, 200, patch.Code, patch.Body.String())

	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#home-screen")))
	page.wait(`!document.querySelector('[data-home-editor-target="compatibility"]').hidden &&
		document.querySelector('[data-home-editor-target="confirm"]').checked === false`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-home-editor-target="confirm"]`))))
	page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-home-editor-target="save"]`))))

	require.Eventually(t, func() bool {
		got := doJSON(t, r, "GET", "/api/artifacts/"+id+"/home-widget", nil)
		var after struct {
			Compatible bool `json:"compatible"`
		}
		if json.Unmarshal(got.Body.Bytes(), &after) != nil {
			return false
		}
		return after.Compatible
	}, 12*time.Second, 200*time.Millisecond, "the confirm-only PUT lands compatible on the server")
	page.wait(`document.querySelector('[data-home-editor-target="confirm"]').checked === false`)
	page.wait(`document.querySelector('[data-home-editor-target="save"]').disabled`)
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
}

// A3: first layout + a real 409 (the source changed elsewhere) +
// Keep editing my draft stays in the editor with Definition open and
// the tick visible; a confirm-only draft lands focus on the tick.
func TestKeepEditingDraftAfterReal409Browser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}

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
	page.eval(`document.body.dispatchEvent(new CustomEvent('jigsmith:editor-exit'))`)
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
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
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

// B1: newer typing during a Home save is not a failure.
func TestNewerTypingDuringHomeSaveIsNotFailureBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Newer typing", "body": "<html><body>hi</body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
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
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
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
	page.wait(`document.querySelector('[data-home-editor-target="saveStatus"]').textContent.includes('Fix the error in Edit JSON, then save.')`)
	require.True(t, page.evalBool(`document.querySelector('[data-home-editor-target="checkIssue"]').hidden`), "the stale check error is gone")
	require.Contains(t, page.text(`[data-home-editor-target="saveStatus"]`), "Fix the error in Edit JSON, then save.")
	count, err := chromedp.Run(tab, chromedp.Evaluate[int](`[...document.querySelectorAll('#home-screen [role="alert"]')].filter(el => !el.hidden && el.textContent.trim()).length`))
	require.NoError(t, err)
	require.LessOrEqual(t, count, 2, "definition detail plus the one save error, not a pile of stale errors")
}

// B7+B9: Stop works before the generate POST returns, and a failed
// Home generate POST says Couldn't reach Jigsmith, not Failed to fetch.
func TestHomeStopBeforePostReturnsAndFetchFailureWordingBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	mgr, err := agent.New(agent.Config{WorkRoot: t.TempDir(), Credentials: agentscope.NewRegistry()}, r.cfg.Store)
	require.NoError(t, err)
	r.cfg.Agent = mgr
	require.NoError(t, r.cfg.Store.SetAgentKey(t.Context(), &store.AgentKey{
		OwnerID: defaultOwnerID, Provider: "anthropic", KeyCiphertext: "sealed"}))
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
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
	page.wait(`document.querySelector('[data-home-editor-target="generationStatus"]').textContent.includes("Couldn't reach Jigsmith. Try again.")`)
	require.NotContains(t, page.text(`[data-home-editor-target="generationStatus"]`), "Failed to fetch")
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
		tab, appURL := settingsTab(t, r)
		page := settingsPage{t, tab}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(320, 640), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit")))
		page.wait(`document.querySelector('[data-home-summary]').textContent === 'Needs review'`)
		require.True(t, page.evalBool(`document.querySelector('[data-settings-row="home-screen"]').classList.contains('is-attention')`))
	})
}

func TestHomeSourceOnlySaveReadbackBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Source only", "body": "<html><body>s1</body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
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

func TestHomeReadbackFailureBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Readback fail", "body": "<html><body>f1</body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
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
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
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

// The read-back after a source save must not rebase a draft over
// another writer's widget: comparison is offered, and the other
// writer's widget stays on the server until Keep + Save.
func TestReadbackComparesOtherWritersWidgetBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Concurrent home", "body": "<html><body>water</body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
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

// Keeping a draft after a real 409 against a genuine third widget
// value resolves the conflict: the next Save PUTs the draft against
// the compared definition's revisions and the server ends with it.
func TestKeepEditingThirdWidgetValueSavesBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}

	id := createArtifact(t, r, map[string]any{"title": "Third value", "body": "<html><body><p>v1</p></body></html>"})
	putHomeWidget(t, r, id)
	openEdit(t, tab, appURL, id, "#home-screen", 390)
	page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
	editDefinition(page, "Open items", "Mine items")
	page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
	// Another writer saves a third value of the widget.
	doc := doJSON(t, r, "GET", "/api/artifacts/"+id+"/home-widget", nil)
	var revs struct {
		HomeRevision   string `json:"home_widget_revision"`
		SourceRevision string `json:"source_revision"`
	}
	require.NoError(t, json.Unmarshal(doc.Body.Bytes(), &revs))
	put := doJSON(t, r, "PUT", "/api/artifacts/"+id+"/home-widget", map[string]any{
		"body":                          strings.Replace(round5Definition, "Open items", "Theirs items", 1),
		"expected_home_widget_revision": revs.HomeRevision, "expected_source_revision": revs.SourceRevision,
	})
	require.Equal(t, 200, put.Code, put.Body.String())
	pressSave(t, page)
	page.wait(`!document.querySelector('[data-home-editor-target="conflict"]').hidden`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="home-editor#keep"]`))))
	page.wait(`document.querySelector('[data-home-editor-target="conflict"]').hidden && !document.querySelector('[data-home-editor-target="save"]').disabled`)
	pressSave(t, page)
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
	require.Contains(t, serverHomeBody(t, r, id), "Mine items", "the kept draft, not the third value, is what the server holds")
	require.NotContains(t, serverHomeBody(t, r, id), "Theirs items")
}

// The restored Home Screen copy fits a 320px phone: the intro, the
// generation note, the layout instruction and the definition note
// all read whole, with no sideways overflow, and the layout flow
// leads to the Edit JSON disclosure that carries the last of them.
func TestHomeCopyAt320Browser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	r.cfg.Agent = &agent.Manager{} // presence only: the allowance note renders
	enablePlatformMode(r)
	id := createArtifact(t, r, map[string]any{"title": "Copy at 320", "body": "<html><body><p>x</p></body></html>"})
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	openEdit(t, tab, appURL, id, "#home-screen", 320)
	page.wait(`!!document.querySelector('[data-home-editor-target="choices"]') && !document.querySelector('[data-home-editor-target="choices"]').hidden`)
	require.Contains(t, page.text(`[data-home-editor-target="choices"]`), "Show saved data on your iPhone or iPad Home Screen. Your gallery glance stays separate.")
	require.Contains(t, page.text(`[data-home-editor-target="generation"]`), "Creates the saved widget and may use your agent allowance.")
	page.eval(`document.querySelector('[data-action="home-editor#chooseLayout"]').click()`)
	page.wait(`!document.querySelector('[data-home-editor-target="starterRow"]').hidden`)
	require.Contains(t, page.text(`[data-home-editor-target="starterRow"]`), "Choose a layout, then select Edit JSON to match your data keys.")
	page.eval(`document.querySelector('[data-action="home-editor#insert"]').click()`)
	page.wait(`!document.querySelector('[data-home-editor-target="definitionDetails"]').hidden && !document.querySelector('[data-home-editor-target="definitionDetails"]').open`)
	require.Contains(t, page.text(`[data-home-editor-target="definitionDetails"]`), "Edit JSON")
	page.eval(`document.querySelector('[data-home-editor-target="definitionDetails"]').open = true`)
	require.Contains(t, page.text(`#home-help`), "Use schema 1 with small, medium, large and extraLarge layouts. Location, AI and external writes require the full artifact.")
	require.LessOrEqual(t, page.evalString(`String(document.documentElement.scrollWidth)`), "320", "no horizontal overflow at 320")
}

// A failed local Home save (503, then a held 503) returns focus to
// its Save button with the message fully on screen at 320px, and
// never steals focus from typing in the definition meanwhile.
func TestLocalHomeSaveFailureFocusBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Local fail focus", "body": "<html><body>water</body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	openEdit(t, tab, appURL, id, "#home-screen", 320)
	page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
	editDefinition(page, "Open items", "Mine items")
	page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
	installFailOnce(page, "/home-widget", "PUT", 503, `{"error":"down"}`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-home-editor-target="save"]`))))
	page.wait(`document.querySelector('[data-home-editor-target="saveStatus"]').textContent.includes("Couldn't reach") &&
		document.activeElement?.dataset?.homeEditorTarget === 'save'`)
	require.True(t, page.evalBool(`(() => { const s = document.querySelector('[data-home-editor-target="saveStatus"]').getBoundingClientRect();
		const b = document.querySelector('[data-home-editor-target="save"]').getBoundingClientRect();
		return s.top >= 0 && s.bottom <= window.innerHeight && b.top >= 0 && b.bottom <= window.innerHeight; })()`),
		"Save and its failure message are fully on screen")
	// Typing elsewhere during the next failed save keeps focus.
	editDefinition(page, "Mine items", "Yours items")
	page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
	installHoldProps(page, "/home-widget", "PUT", true)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-home-editor-target="save"]`))))
	page.wait(`window.__held?.length === 1`)
	page.eval(`(() => { document.querySelector('[data-home-editor-target="definitionDetails"]').open = true; const t = document.getElementById('home-definition'); t.focus(); t.value += ' '; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	page.eval(`window.__releaseHeld()`)
	page.wait(`document.querySelector('[data-home-editor-target="saveStatus"]').textContent.includes("Couldn't save the Home Screen widget")`)
	require.Equal(t, "home-definition", page.evalString(`document.activeElement?.id || ''`), "focus stays with the typist")
}
