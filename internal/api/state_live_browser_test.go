package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
)

// Exh-1axc, end to end in a real browser with the real run tracker sample:
// a change made somewhere else — here the API write Pi's set_state makes, then
// a run logged in a second tab — appears in an open tracker without a reload,
// and a half-typed note survives it. Then the exported file is opened with no
// Jigsmith at all and keeps working, which is the portability half of the
// promise.

const trackerKey = "jigsmith.run-tracker.v1"

func runTrackerSource(t *testing.T) string {
	t.Helper()
	source, err := os.ReadFile("../../dev/samples/run-tracker/artifact.html")
	require.NoError(t, err)
	return string(source)
}

// trackerFrame finds the live artifact frame in a tab and waits for the
// tracker inside it to have drawn.
func trackerFrame(t *testing.T, ctx context.Context) *chromedp.Node {
	t.Helper()
	nodes, err := chromedp.Run(ctx, chromedp.Nodes(chromedp.CSS("#live-artifact-frame"), chromedp.AtLeast(1)))
	require.NoError(t, err)
	require.NoError(t, chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`!!document.getElementById('runForm')`,
		chromedp.WithPollingInFrame(nodes[0]), chromedp.WithPollingTimeout(15*time.Second))))
	return nodes[0]
}

// waitRuns waits for the tracker to list n runs. frame is nil for a
// top-level document (the exported file).
func waitRuns(t *testing.T, ctx context.Context, frame *chromedp.Node, n int, why string) {
	t.Helper()
	opts := []chromedp.PollOption{chromedp.WithPollingTimeout(5 * time.Second)}
	if frame != nil {
		opts = append(opts, chromedp.WithPollingInFrame(frame))
	}
	require.NoError(t, chromedp.Do(ctx, chromedp.Poll[chromedp.Void](
		`document.querySelectorAll('#runList li').length === `+strconv.Itoa(n), opts...)), why)
}

func browserTab(t *testing.T, browser *chromium.Browser) context.Context {
	t.Helper()
	ctx, cancel, err := browser.Tab(t.Context())
	require.NoError(t, err)
	t.Cleanup(cancel)
	ctx, timeout := context.WithTimeout(ctx, 90*time.Second)
	t.Cleanup(timeout)
	return ctx
}

func TestStateChangesReachAnOpenArtifactBrowser(t *testing.T) {
	if testing.Short() {
		t.Skip("Chromium integration disabled in short test runs")
	}
	ro := newTestRouter(t)
	id := createArtifact(t, ro, map[string]any{"title": "Run log", "body": runTrackerSource(t)})
	app := serveInferenceBrowser(t, ro, 0)

	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	tabA, tabB := browserTab(t, browser), browserTab(t, browser)

	require.NoError(t, chromedp.Do(tabA, chromedp.Navigate(app.URL+"/artifacts/"+id)))
	frameA := trackerFrame(t, tabA)
	require.NoError(t, chromedp.Do(tabB, chromedp.Navigate(app.URL+"/artifacts/"+id)))
	frameB := trackerFrame(t, tabB)
	// Both pages must have subscribed before anything is written, or the test
	// would pass on the `ready` catch-up alone.
	require.Eventually(t, func() bool { return ro.stateFeed.Subscribers(id) == 2 }, 10*time.Second, 50*time.Millisecond)

	// Somebody is halfway through typing in tab A when the change lands.
	require.NoError(t, chromedp.Do(tabA,
		chromedp.Focus(chromedp.CSS("#note"), chromedp.FromNode(frameA)),
		chromedp.SendKeys(chromedp.CSS("#note"), "easy along the ri", chromedp.FromNode(frameA)),
	))

	// The write Pi's set_state makes: an authenticated PUT, from no tab at all.
	putState(t, ro, id, trackerKey, `{"runs":[{"id":"agent-1","date":"2026-12-09","km":8.05,"note":"from the agent"}]}`)
	waitRuns(t, tabA, frameA, 1, "an agent's write appears in the open tracker without a reload")
	waitRuns(t, tabB, frameB, 1, "and in every other open view of the same rows")

	note, err := chromedp.Run(tabA, chromedp.Value(chromedp.CSS("#note"), chromedp.FromNode(frameA)))
	require.NoError(t, err)
	assert.Equal(t, "easy along the ri", note, "a redraw must not eat what somebody was typing")
	focused, err := chromedp.Run(tabA, chromedp.Poll[bool](`document.activeElement && document.activeElement.id === 'note'`,
		chromedp.WithPollingInFrame(frameA), chromedp.WithPollingTimeout(time.Second)))
	require.NoError(t, err)
	assert.True(t, focused, "or take the cursor out of the field")
	bannerHidden, err := chromedp.Run(tabA, chromedp.Evaluate[bool](`document.getElementById('state-changed-banner').hidden`))
	require.NoError(t, err)
	assert.True(t, bannerHidden, "an artifact that redraws itself is not offered a reload")

	// Tab B logs a run through the form: frame → host → PUT → push → tab A.
	require.NoError(t, chromedp.Do(tabB,
		chromedp.SetValue(chromedp.CSS("#km"), "5", chromedp.FromNode(frameB)),
		chromedp.Click(chromedp.CSS(`#runForm button[type=submit]`), chromedp.FromNode(frameB)),
	))
	waitRuns(t, tabB, frameB, 2, "the run logged in tab B")
	waitRuns(t, tabA, frameA, 2, "reaches tab A, alongside the agent's run rather than over it")

	// The exported file needs none of it. Serve it from a plain static server
	// with no Jigsmith to talk to, and open it twice side by side. (Each test
	// tab is its own browser context, so two same-origin frames on one page
	// stand in for two tabs: they share localStorage and its storage events
	// exactly as two tabs of one browser do.)
	export := doJSON(t, ro, http.MethodGet, "/api/artifacts/"+id+"/export", nil)
	require.Equal(t, http.StatusOK, export.Code)
	body, err := io.ReadAll(export.Body)
	require.NoError(t, err)
	static := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/side-by-side.html" {
			_, _ = io.WriteString(w, `<!doctype html><iframe id="one" src="/run-log.html"></iframe><iframe id="two" src="/run-log.html"></iframe>`)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(static.Close)

	require.NoError(t, chromedp.Do(tabA, chromedp.Navigate(static.URL+"/side-by-side.html")))
	one, err := chromedp.Run(tabA, chromedp.Nodes(chromedp.CSS("#one"), chromedp.AtLeast(1)))
	require.NoError(t, err)
	two, err := chromedp.Run(tabA, chromedp.Nodes(chromedp.CSS("#two"), chromedp.AtLeast(1)))
	require.NoError(t, err)
	for _, frame := range []*chromedp.Node{one[0], two[0]} {
		require.NoError(t, chromedp.Do(tabA, chromedp.Poll[chromedp.Void](`!!document.getElementById('runForm')`,
			chromedp.WithPollingInFrame(frame), chromedp.WithPollingTimeout(15*time.Second))))
	}
	waitRuns(t, tabA, one[0], 0, "the export starts from the browser's own empty storage")
	require.NoError(t, chromedp.Do(tabA,
		chromedp.SetValue(chromedp.CSS("#km"), "3", chromedp.FromNode(two[0])),
		chromedp.Click(chromedp.CSS(`#runForm button[type=submit]`), chromedp.FromNode(two[0])),
	))
	waitRuns(t, tabA, one[0], 1, "the exported file updates its other copy with plain localStorage and no Jigsmith")

	require.NoError(t, chromedp.Do(tabB, chromedp.Navigate(static.URL+"/run-log.html"),
		chromedp.WaitVisible(chromedp.CSS("#runForm"))))
	require.NoError(t, chromedp.Do(tabB,
		chromedp.SetValue(chromedp.CSS("#km"), "4"),
		chromedp.Click(chromedp.CSS(`#runForm button[type=submit]`)),
		chromedp.Reload(), chromedp.WaitVisible(chromedp.CSS("#runForm"))))
	waitRuns(t, tabB, nil, 1, "and opened on its own, a logged run survives a reload")
}

// An artifact that never listens cannot be redrawn by anybody but itself. It
// still learns of the change right away: the reload offer appears without a
// poll, which an own-data artifact never had before.
func TestAnArtifactThatDoesNotListenIsOfferedAReloadAtOnceBrowser(t *testing.T) {
	if testing.Short() {
		t.Skip("Chromium integration disabled in short test runs")
	}
	ro := newTestRouter(t)
	id := createArtifact(t, ro, map[string]any{"title": "Counter", "body": `<!doctype html><html><body>
<p id="n"></p><script>document.getElementById('n').textContent = localStorage.getItem('n') || '0';</script>
</body></html>`})
	app := serveInferenceBrowser(t, ro, 0)

	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx := browserTab(t, browser)
	require.NoError(t, chromedp.Do(ctx, chromedp.Navigate(app.URL+"/artifacts/"+id)))
	nodes, err := chromedp.Run(ctx, chromedp.Nodes(chromedp.CSS("#live-artifact-frame"), chromedp.AtLeast(1)))
	require.NoError(t, err)
	require.NoError(t, chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`document.getElementById('n').textContent === '0'`,
		chromedp.WithPollingInFrame(nodes[0]), chromedp.WithPollingTimeout(15*time.Second))))
	require.Eventually(t, func() bool { return ro.stateFeed.Subscribers(id) == 1 }, 10*time.Second, 50*time.Millisecond)

	putState(t, ro, id, "n", "7")
	require.NoError(t, chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`!document.getElementById('state-changed-banner').hidden`,
		chromedp.WithPollingTimeout(3*time.Second))), "the visitor is told at once, in Jigsmith's own chrome")

	// A code change may also have landed by the time the visitor decides.
	// Without a current host policy the new ordinary frame cannot save state.
	patchArtifact(t, ro, id, map[string]any{"body": `<!doctype html><script>
		localStorage.setItem('loaded', localStorage.getItem('n'));
	</script>`})
	require.NoError(t, chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.originalHost = document`),
		chromedp.Click(chromedp.CSS("#state-changed-reload")),
		chromedp.Poll[chromedp.Void](`window.originalHost === document && document.getElementById('state-changed-banner').hidden`,
			chromedp.WithPollingTimeout(5*time.Second))))
	require.Eventually(t, func() bool {
		state, err := ro.cfg.Store.GetStateAsViewer(ctx, 1, id)
		return err == nil && state["loaded"] == "7"
	}, 3*time.Second, 20*time.Millisecond)
}
