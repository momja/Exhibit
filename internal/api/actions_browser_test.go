package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

	"github.com/momja/Exhibit/internal/actionworker"
	"github.com/momja/Exhibit/internal/chromium"
	"github.com/momja/Exhibit/internal/chromium/chromiumtest"
	"github.com/momja/Exhibit/internal/store"
)

func TestHostedActionsBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	r, reg := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	r.cfg.MCPURL = "https://agents.example.test/mcp"
	issued := issueAgentGrant(t, r, "Trail assistant")
	pi, err := reg.Issue(defaultOwnerID, id, "")
	require.NoError(t, err)
	worker := r.cfg.Actions
	var conflict atomic.Bool
	r.cfg.Actions = actionFunc(func(ctx context.Context, in actionworker.Invocation) (json.RawMessage, error) {
		if conflict.Swap(false) {
			state, err := r.stateStore.GetStateAsViewer(ctx, store.ViewerID(defaultOwnerID), id)
			if err != nil {
				return nil, err
			}
			state["other"] = "owner edit"
			if err := r.cfg.Store.ImportState(ctx, defaultOwnerID, id, state, true); err != nil {
				return nil, err
			}
		}
		return worker.Run(ctx, in)
	})
	app := serveInferenceBrowser(t, r, 0)
	page := app.URL + "/artifacts/" + id
	editor := browserTab(t, browser)
	require.NoError(t, chromedp.Do(editor, chromedp.Navigate(page+"/edit"),
		chromedp.Click(chromedp.CSS("#actions-panel summary")),
		chromedp.Click(chromedp.CSS("#actions-panel input[name=modify]")),
		chromedp.Click(chromedp.CSS("#actions-panel input[name=grant]"))))
	for _, width := range []int64{390, 1180} {
		require.NoError(t, chromedp.Do(editor, chromedp.EmulateViewport(width, 980),
			chromedp.Evaluate[chromedp.Void](`document.querySelector('#actions-panel').scrollIntoView({block:'start'})`)))
		ok, err := chromedp.Run(editor, chromedp.Evaluate[bool](`document.documentElement.scrollWidth <= innerWidth`))
		require.NoError(t, err)
		require.True(t, ok)
		if dir := os.Getenv("EXHIBIT_REVIEW_DIR"); dir != "" {
			require.NoError(t, os.MkdirAll(dir, 0755))
			shot, err := chromedp.Run(editor, chromedp.CaptureScreenshot())
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("actions-%d.png", width)), shot, 0644))
		}
	}
	require.NoError(t, chromedp.Do(editor, chromedp.Click(chromedp.CSS("#actions-panel button")),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('#action-protected')`, chromedp.WithPollingTimeout(5*time.Second))))
	p, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, p.Modify)
	require.Equal(t, []string{issued.Grant.ID}, p.Grants)

	tab := browserTab(t, browser)
	require.NoError(t, chromedp.Do(tab, chromedp.Navigate(page)))
	frame := trackerFrame(t, tab)
	inFrame := chromedp.FromNode(frame)
	poll := func(js string) {
		t.Helper()
		require.NoError(t, chromedp.Do(tab, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingInFrame(frame), chromedp.WithPollingTimeout(12*time.Second))))
	}
	poll(`!!window.exhibit?.actions?.call`)
	require.NoError(t, chromedp.Do(tab, chromedp.SendKeys(chromedp.CSS("#note"), "my draft", inFrame)))
	path := "/api/artifacts/" + id + "/actions"
	args := logRunRequest(t, doWithToken(t, r, "GET", path, pi.Token(), nil).Body.String())
	saved := doWithToken(t, r, "POST", path, pi.Token(), args)
	require.Equal(t, 200, saved.Code, saved.Body.String())
	waitRuns(t, tab, frame, 1, "a Modify action reaches the open tracker")
	poll(`document.querySelector('#note').value==='my draft'`)

	submit := chromedp.CSS("#runForm button[type=submit]")
	conflict.Store(true)
	require.NoError(t, chromedp.Do(tab, chromedp.SetValue(chromedp.CSS("#km"), "3", inFrame), chromedp.Click(submit, inFrame)))
	poll(`document.querySelector('#formErr').textContent.includes('data changed')`)
	poll(`document.querySelector('#note').value==='my draft' && document.querySelector('#km').value==='3'`)
	waitRuns(t, tab, frame, 1, "conflict did not save or automatically retry")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(submit, inFrame)))
	waitRuns(t, tab, frame, 2, "the form also runs the hosted handler")
	poll(`document.querySelector('#note').value===''`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(".r-del"), inFrame)))
	waitRuns(t, tab, frame, 1, "the app-only removal works from the form")
	require.NoError(t, chromedp.Do(editor, chromedp.Click(chromedp.CSS("#actions-panel summary")),
		chromedp.Click(chromedp.CSS("#actions-panel .btn-sec")),
		chromedp.Poll[chromedp.Void](`document.querySelector('#actions-panel summary').textContent.includes('Paused')`, chromedp.WithPollingTimeout(5*time.Second))))
	require.Contains(t, doWithToken(t, r, "GET", path, pi.Token(), nil).Body.String(), "approval_required")
}
