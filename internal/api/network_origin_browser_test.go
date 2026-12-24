package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An already-approved stylesheet must load alongside multiple connections in
// both host pages, without a prompt or any saved-data cleanup. A new origin
// still requires ordinary approval while those connections remain attached.
func TestNetworkOriginBrowserKeepsApprovedStylesheetAlongsideConnections(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, cancel, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer cancel()
	ctx, timeout := context.WithTimeout(ctx, 40*time.Second)
	defer timeout()

	var stylesheetCalls atomic.Int64
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stylesheetCalls.Add(1)
		w.Header().Set("Content-Type", "text/css")
		fmt.Fprint(w, "h1 { color: rgb(12, 34, 56); }")
	}))
	defer cdn.Close()
	ro := newTestRouter(t)
	ro.cfg.Relay.Enabled = true
	ro.cfg.Connections = connectors.New(connectors.Config{CustomEnabled: true, Store: ro.cfg.Store.(*store.SQLiteStore), Box: ro.cfg.Secrets})
	ro.cfg.ConnectionPolicy = ro.cfg.Connections
	apiOrigins := []string{"https://first.example.test", "https://second.example.test"}
	body := `<!doctype html><html><head><link rel="stylesheet" href="` + cdn.URL + `/theme.css"></head><body><h1>Connected app</h1></body></html>`
	id := createArtifact(t, ro, map[string]any{
		"title": "Connected app", "body": body,
		"network_allowlist": append([]string{cdn.URL}, apiOrigins...),
	})
	connections := []*connectors.Connection{}
	for _, apiOrigin := range apiOrigins {
		connection, err := ro.cfg.Connections.Create(t.Context(), 1, connectors.CreateRequest{
			Name: "Example API", Recipe: "bearer", Origin: apiOrigin, Secret: "fixture-only-credential",
		}, connectors.UnlimitedLimits())
		require.NoError(t, err)
		_, err = ro.cfg.Connections.Grant(t.Context(), 1, id, connectors.GrantRequest{ConnectionID: connection.ID})
		require.NoError(t, err)
		connections = append(connections, connection)
	}
	before, err := ro.cfg.Store.ListOriginDecisions(t.Context(), 1, id)
	require.NoError(t, err)

	appMux, renderMux := http.NewServeMux(), http.NewServeMux()
	app := httptest.NewServer(appMux)
	defer app.Close()
	frame := httptest.NewServer(renderMux)
	defer frame.Close()
	ro.cfg.AppOrigin, ro.cfg.RenderOrigin = app.URL, frame.URL
	renderMux.Handle("/", ro.RenderHandler(testRenderStore(ro)))
	appMux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", authHeader())
		ro.ServeHTTP(w, r)
	}))
	run := func(actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, actions...))
	}
	check := func(expression string) {
		t.Helper()
		ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool](expression))
		require.NoError(t, err)
		require.True(t, ok, expression)
	}
	callsBefore := stylesheetCalls.Load()
	run(chromedp.Navigate(app.URL + "/artifacts/" + id))
	require.Eventually(t, func() bool { return stylesheetCalls.Load() > callsBefore }, 5*time.Second, 10*time.Millisecond)
	check(`!document.getElementById('net-modal').open`)
	// The agent preview pane used to be the second surface here; it went with the
	// workspace page (Exh-xj41), leaving this one page and one policy.
	after, err := ro.cfg.Store.ListOriginDecisions(t.Context(), 1, id)
	require.NoError(t, err)
	assert.Equal(t, before, after, "the page uses the saved approval without rewriting it")

	// Attaching connections cannot veto an ordinary new-origin approval.
	ordinaryID := createArtifact(t, ro, map[string]any{
		"title": "Ordinary app", "body": body, "network_allowlist": []string{},
	})
	for _, connection := range connections {
		_, err = ro.cfg.Connections.Grant(t.Context(), 1, ordinaryID, connectors.GrantRequest{ConnectionID: connection.ID})
		require.NoError(t, err)
	}
	callsBefore = stylesheetCalls.Load()
	run(chromedp.Navigate(app.URL+"/artifacts/"+ordinaryID), chromedp.Poll[chromedp.Void](`
document.getElementById('net-modal')?.open`))
	check(`document.getElementById('net-title').innerText === 'Allow network access?'`)
	check(`getComputedStyle(document.getElementById('net-allow')).display !== 'none' && getComputedStyle(document.getElementById('net-never')).display !== 'none'`)
	check(`document.getElementById('net-once').innerText === 'Block once'`)
	assert.Equal(t, callsBefore, stylesheetCalls.Load(), "the unapproved request is blocked before approval")
	// Adding an origin to a protected artifact changes the exact path the
	// current CSP allows. Offer a clean visit without navigating this tab.
	run(chromedp.Evaluate[chromedp.Void](`window.beforeApproval = document`),
		chromedp.Click(chromedp.CSS("#net-allow")),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('#al-status a[target="_blank"]')`))
	check(`window.beforeApproval === document && !document.getElementById('net-modal').open`)
	next, err := chromedp.Run(ctx, chromedp.Evaluate[string](`document.querySelector('#al-status a').href`))
	require.NoError(t, err)
	require.Equal(t, app.URL+"/artifacts/"+ordinaryID, next)
	run(chromedp.Navigate(next))
	check(`!document.getElementById('net-modal').open`)
	require.Eventually(t, func() bool { return stylesheetCalls.Load() > callsBefore }, 5*time.Second, 10*time.Millisecond)
	allowed, err := ro.cfg.Store.AllowedOrigins(t.Context(), 1, ordinaryID)
	require.NoError(t, err)
	assert.Contains(t, allowed, cdn.URL)
}
