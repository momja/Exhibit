package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/momja/Exhibit/internal/chromium"
	"github.com/momja/Exhibit/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/require"
)

// A1/A2/A4: browser history on this page belongs to the settings
// navigation alone. After a save that needs a network review — and after a
// conflicting save — Back, Forward and the phone Settings control must
// never refetch the page (which threw away the editor buffer), must not
// push a duplicate entry for the section already showing, and must keep
// the source text, its revision and the dirty state exactly as typed.
func TestSettingsNavigationPreservesEditsAfterSaveAndConflictBrowser(t *testing.T) {
	ro := newTestRouter(t)
	id := createArtifact(t, ro, map[string]any{"title": "History tool", "body": "<h1>History</h1>"})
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
	check := func(js, message string) {
		t.Helper()
		ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool](js))
		require.NoError(t, err)
		require.True(t, ok, "%s: %s", message, js)
	}
	entries := func() int64 {
		t.Helper()
		history, err := chromedp.Run(ctx, chromedp.NavigationEntries())
		require.NoError(t, err)
		return int64(len(history.Entries))
	}
	step := func(delta int64) {
		t.Helper()
		history, err := chromedp.Run(ctx, chromedp.NavigationEntries())
		require.NoError(t, err)
		target := history.Entries[history.CurrentIndex+delta]
		_, err = chromedp.Call(ctx, page.NavigateToHistoryEntry, page.NavigateToHistoryEntryParams{EntryID: target.ID})
		require.NoError(t, err)
	}
	sourceHas := func(marker string) string {
		return `document.getElementById('body').value.includes('` + marker + `')`
	}
	indexShown := `!document.querySelector('.settings-index').hidden`

	require.NoError(t, chromedp.Do(ctx, chromedp.Navigate(app.URL+"/artifacts/"+id+"/edit")))
	wait(indexShown)
	eval(`document.querySelector('[data-settings-row="source-panel"]').click()`)
	wait(`document.querySelector('.cm-editor') && !document.getElementById('source-panel').hidden`)
	require.NoError(t, chromedp.Do(ctx, chromedp.SendKeys(chromedp.CSS(`#source-panel .cm-content`), `<script src="https://history.example.test/lib.js"></script><!-- alpha-marker -->`)))
	wait(sourceHas("alpha-marker"))
	beforeSave := entries()

	// Save, then complete the network review it asks for.
	eval(`document.getElementById('save-button').click()`)
	wait(`document.getElementById('scan-result').style.display === 'block' && document.querySelector('#scan-result .al-origin[value="https://history.example.test"]')`)
	// While the review is pending the page must not say both Saved and
	// Unsaved: the header carries the one Needs review state.
	check(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Needs review' && document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('Review network access')`,
		"a pending review reads as Needs review in the one header report")
	eval(`document.querySelector('#scan-result button[onclick="approveOrigins(event)"]').click()`)
	wait(`document.getElementById('scan-result').style.display === 'none' && document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
	require.Equal(t, beforeSave, entries(), "showing the section already showing pushes no duplicate entry")

	// Type again, then walk Back, Forward and Settings: the buffer, its
	// revision and the dirty state survive every step.
	require.NoError(t, chromedp.Do(ctx, chromedp.SendKeys(chromedp.CSS(`#source-panel .cm-content`), `<!-- bravo-marker -->`)))
	wait(sourceHas("bravo-marker") + ` && document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Unsaved'`)
	revision, err := chromedp.Run(ctx, chromedp.Evaluate[string](`document.getElementById('body').dataset.revision`))
	require.NoError(t, err)
	eval(`document.querySelector('.app-header-back').click()`)
	wait(indexShown)
	eval(`document.querySelector('[data-settings-row="source-panel"]').click()`)
	wait(`document.querySelector('.cm-editor') && ` + sourceHas("bravo-marker"))
	step(-1)
	wait(indexShown)
	step(1)
	wait(`document.querySelector('.cm-editor') && ` + sourceHas("bravo-marker"))
	revisionAfter, err := chromedp.Run(ctx, chromedp.Evaluate[string](`document.getElementById('body').dataset.revision`))
	require.NoError(t, err)
	require.Equal(t, revision, revisionAfter, "history travel must not refetch the source")
	check(`!document.querySelector('[data-settings-row="source-panel"] [data-settings-unsaved]').hidden`,
		"the source row still carries its Unsaved marker after Back and Forward")

	// A conflicting save (409) jumps to the source: same survival rules.
	require.Equal(t, http.StatusOK, doJSON(t, ro, "PATCH", "/api/artifacts/"+id, map[string]any{"body": "<h1>Changed elsewhere</h1>"}).Code)
	require.NoError(t, chromedp.Do(ctx, chromedp.SendKeys(chromedp.CSS(`#source-panel .cm-content`), `<!-- charlie-marker -->`)))
	wait(sourceHas("charlie-marker"))
	eval(`document.getElementById('save-button').click()`)
	wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('changed elsewhere') && !document.getElementById('source-panel').hidden`)
	step(-1)
	wait(indexShown)
	step(1)
	wait(`document.querySelector('.cm-editor') && ` + sourceHas("charlie-marker"))
	check(sourceHas("bravo-marker"), "edits from before the conflict also survive")
}

// A2: Settings on a phone always lands on the index, including when the
// viewport shrinks from desktop after chaining through two sections (the
// entry behind the current one is another section, not the index).
func TestSettingsBackAfterResizeLandsOnIndexBrowser(t *testing.T) {
	ro := newTestRouter(t)
	id := createArtifact(t, ro, map[string]any{"title": "Resize tool", "body": "<h1>Resize</h1>"})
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
	_, err = chromedp.Call(ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 1280, Height: 900, DeviceScaleFactor: 1})
	require.NoError(t, err)
	eval := func(js string) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](js)))
	}
	wait := func(js string) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(15*time.Second))), js)
	}

	require.NoError(t, chromedp.Do(ctx, chromedp.Navigate(app.URL+"/artifacts/"+id+"/edit")))
	wait(`!document.getElementById('source-panel').hidden`)
	eval(`document.querySelector('[data-settings-row="tags-panel"]').click()`)
	wait(`!document.getElementById('tags-panel').hidden`)
	eval(`document.querySelector('[data-settings-row="security-panel"]').click()`)
	wait(`!document.getElementById('security-panel').hidden`)
	// Shrink to a phone: the header control becomes Settings, and it must
	// land on the index even though Back here would show Tags.
	_, err = chromedp.Call(ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 390, Height: 900, DeviceScaleFactor: 1})
	require.NoError(t, err)
	wait(`document.querySelector('.app-header-back-label').textContent === 'Settings'`)
	eval(`document.querySelector('.app-header-back').click()`)
	wait(`!document.querySelector('.settings-index').hidden && location.pathname.endsWith('/edit') && document.body.dataset.currentSettingsSection === ''`)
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
