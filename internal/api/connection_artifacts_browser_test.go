package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/momja/Exhibit/internal/chromium"
	"github.com/momja/Exhibit/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/require"
)

func TestConnectionArtifactPickerBrowser(t *testing.T) {
	ro := newTestRouter(t)
	account := enablePickerAccount(t, ro)
	id := createArtifact(t, ro, map[string]any{"title": "Book club calendar", "body": "<h1>Books</h1>"})
	for _, title := range []string{"Project notes", "Team calendar", "Reading goals", "Trip planner", "Family recipes", "Weekend walks", "Reading queue", "Library loans", "Highlights", "Monthly budget"} {
		createArtifact(t, ro, map[string]any{"title": title, "body": "<h1>Notes</h1>"})
	}

	// Mount the picker independently. Searches and review use the real router.
	picker, err := renderPage("connectionArtifactPicker", connectionPageView{Preview: &connectionGrantPreview{Connection: *account}})
	require.NoError(t, err)
	header, err := renderPage("appHeader", subpageHeader("Connections"))
	require.NoError(t, err)
	mux := http.NewServeMux()
	mux.Handle("/", ro)
	mux.HandleFunc("GET /picker", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<link rel="stylesheet" href="/assets/fonts/fonts.css">
<link rel="stylesheet" href="/assets/phosphor/regular.css">
<link rel="stylesheet" href="/assets/gallery/tokens.css">
<link rel="stylesheet" href="/assets/gallery/components.css">
<link rel="stylesheet" href="/assets/gallery/settings.css">
<link rel="stylesheet" href="/assets/gallery/connections-picker.css">
<script src="/assets/htmx/htmx.min.js"></script></head><body>`, header, "<main>", picker, "</main></body></html>")
	})
	app := httptest.NewServer(mux)
	defer app.Close()
	ro.cfg.AppOrigin = app.URL
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, cancel, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	run := func(actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, actions...))
	}
	wait := func(js string) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(5*time.Second))), js)
	}
	for _, width := range []int64{1280, 390, 320} {
		theme := "light"
		if width == 390 {
			theme = "dark"
		}
		_, err = chromedp.Call(ctx, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: theme}}})
		require.NoError(t, err)
		run(chromedp.EmulateViewport(width, 900), chromedp.Navigate(app.URL+"/picker"))
		wait(`document.querySelectorAll('#connection-artifacts a').length === 10 && document.activeElement.type === 'search'`)
		wait(`document.documentElement.scrollWidth <= innerWidth && [...document.querySelectorAll('.connection-picker :is(a, button, input[type=search])')].every(e => e.offsetHeight >= 44)`)
		if dir := os.Getenv("EXHIBIT_REVIEW_DIR"); dir != "" {
			require.NoError(t, os.MkdirAll(dir, 0755))
			run(chromedp.Evaluate[chromedp.Void](`document.fonts.ready`, chromedp.EvalAwaitPromise))
			shot, err := chromedp.Run(ctx, chromedp.CaptureScreenshot())
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("picker-%d.png", width)), shot, 0644))
		}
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
