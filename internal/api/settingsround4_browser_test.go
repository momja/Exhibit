package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

	"github.com/momja/Exhibit/internal/chromium"
	"github.com/momja/Exhibit/internal/chromium/chromiumtest"
	"github.com/momja/Exhibit/internal/store"
)

// Round-4 blockers, each against a real server: what the server ended up
// with is the assertion, not just what the page said.

func round4Tab(t *testing.T, r *Router) (context.Context, string) {
	t.Helper()
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	app := serveInferenceBrowser(t, r, 0)
	return browserTab(t, browser), app.URL
}

type round4Page struct {
	t    *testing.T
	page context.Context
}

func (p round4Page) eval(js string) {
	p.t.Helper()
	require.NoError(p.t, chromedp.Do(p.page, chromedp.Evaluate[chromedp.Void](js)))
}

func (p round4Page) wait(js string) {
	p.t.Helper()
	require.NoError(p.t, chromedp.Do(p.page, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(12*time.Second))), js)
}

func (p round4Page) text(selector string) string {
	p.t.Helper()
	text, err := chromedp.Run(p.page, chromedp.Evaluate[string](`document.querySelector(`+jsQuote(selector)+`)?.textContent ?? ''`))
	require.NoError(p.t, err)
	return text
}

func jsQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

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

	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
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

// S1: text typed in the glance while Restore default is in flight stays
// as a dirty draft; the server still ends with the default glance.
func TestWidgetRestoreKeepsInFlightTypingBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{
		"title": "Glance", "body": "<html><body>hi</body></html>",
	})
	require.Equal(t, 200, putWidgetReq(t, r, id, "<html><body><b>custom</b></body></html>").Code)

	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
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

	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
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

// S3: ticking an Actions grant, then saving source with no actions:
// the pending choice is dropped (said once) and the page goes clean.
func TestActionsPendingDroppedWhenManifestGoesBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)

	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit")))
	page.wait(`!!document.querySelector('[data-settings-row="actions-panel"]')`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-settings-row="actions-panel"]`))))
	page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#actions-panel input[name=modify]"))))
	page.wait(`document.querySelector('[data-settings-row="actions-panel"]')?.dataset.pending === '1'`)
	// Replace the source with one that declares no actions, then Save.
	page.eval(`document.querySelector('[data-settings-row="source-panel"]').click()`)
	page.wait(`!!document.getElementById('body')`)
	page.eval(`(() => {
		const t = document.getElementById('body');
		t.value = '<html><body>no actions here</body></html>';
		t.dispatchEvent(new Event('input', { bubbles: true }));
	})()`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))

	require.Eventually(t, func() bool {
		return strings.Contains(getArtifactBody(t, r, id), "no actions here")
	}, 12*time.Second, 200*time.Millisecond, "the source without actions saved")
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved' &&
		[...document.querySelectorAll('[data-settings-unsaved]')].every(m => m.hidden) &&
		document.querySelector('[data-settings-row="actions-panel"]').hidden`)
	// A5: the notice is in the page-level live message, actually
	// visible (not textContent of the hidden Actions section), the
	// fragment follows the user to the section they are in, and focus
	// lands on that section's heading.
	page.wait(`(() => { const m = document.querySelector('.editor-save-message');
		return m && !m.hidden && m.getClientRects().length > 0 &&
			m.textContent.includes('Your unapplied access choices were removed because the actions changed.'); })()`)
	page.wait(`location.hash === '' || location.hash === '#source-panel'`)
	page.wait(`document.activeElement?.id === 'source-panel-title' ||
		document.activeElement?.dataset?.settingsSection === 'source-panel'`)
	policy, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Equal(t, "", policy.Approval, "nothing was approved on the way through")
}
