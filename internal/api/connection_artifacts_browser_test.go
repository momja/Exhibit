package api

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/require"
)

func TestConnectionArtifactPickerBrowser(t *testing.T) {
	ro := newTestRouter(t)
	account := enablePickerAccount(t, ro)
	id := createArtifact(t, ro, map[string]any{"title": "Book club calendar", "body": "<h1>Books</h1>"})
	for _, title := range []string{"Project notes", "Team calendar", "Reading goals", "Trip planner", "Family recipes", "Weekend walks", "Reading queue", "Library loans", "Highlights", "Monthly budget"} {
		createArtifact(t, ro, map[string]any{"title": title, "body": "<h1>Notes</h1>"})
	}

	app := httptest.NewServer(ro)
	defer app.Close()
	ro.cfg.AppOrigin = app.URL
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, cancel, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	journey := connectionBrowser{t, ctx}
	run, wait := journey.run, journey.wait
	for _, width := range []int64{1280, 390, 320} {
		journey.viewport(width)
		run(chromedp.Navigate(app.URL + "/connections"))
		wait(`document.querySelector('[aria-label="Link to artifact using Reading list"]')?.innerText.trim() === 'Link to artifact'`)
		followConnectionStep(t, ctx, `[aria-label="Link to artifact using Reading list"]`)
		wait(`document.querySelectorAll('#connection-artifacts a').length === 10 && document.activeElement.type === 'search'`)
		wait(`document.documentElement.scrollWidth <= innerWidth && [...document.querySelectorAll('.connection-picker :is(a, button, input[type=search])')].every(e => e.offsetHeight >= 44)`)
		journey.capture("picker", width)
		run(chromedp.Focus(chromedp.CSS("#connection-artifacts button")), chromedp.KeyEvent(kb.Enter))
		wait(`document.querySelectorAll('#connection-artifacts a').length === 11 && document.activeElement === document.querySelector('#connection-artifacts li:last-child a')`)
		search := chromedp.CSS(".connection-picker input[type=search]")
		run(chromedp.SendKeys(search, "nonexistent"))
		wait(`document.querySelector('#connection-artifacts').textContent.includes('No matches')`)
		run(chromedp.KeyEvent(kb.Escape), chromedp.SendKeys(search, "club"))
		wait(`document.querySelectorAll('#connection-artifacts a').length === 1 && document.activeElement.type === 'search'`)
		run(chromedp.KeyEvent(kb.Tab))
		wait(`document.activeElement.textContent.trim() === 'Book club calendar'`)
		_, err = chromedp.RunResponse(ctx, chromedp.KeyEvent(kb.Enter))
		require.NoError(t, err)
		wait(fmt.Sprintf(`location.href === %q && !!document.getElementById('connection-access')`, app.URL+"/connections?artifact="+id+"&connection="+account.ID+"#connection-access"))
		grants, err := ro.cfg.Connections.Grants(ctx, defaultOwnerID, id)
		require.NoError(t, err)
		require.Empty(t, grants)
	}
}
