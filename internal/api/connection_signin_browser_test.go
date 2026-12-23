package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/egress"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// Exercise the actual managed flow (including the browser binding and
// polling), replacing only the remote provider and its separate window.
func managedSignInFixture(t *testing.T) (*Router, *atomic.Int32) {
	t.Helper()
	var opened atomic.Int32
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3.1/connected_accounts/link":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"connected_account_id":"ca_demo%d","redirect_url":"https://connect.composio.dev/link/ln_demo","expires_at":%q}`,
				opened.Add(1), time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case "/api/v3.1/connected_accounts/ca_demo2/revoke":
			fmt.Fprintln(w, "{}")
		case "/api/v3.1/connected_accounts/ca_demo1", "/api/v3.1/connected_accounts/ca_demo2", "/api/v3.1/connected_accounts/ca_demo3":
			if r.Method == http.MethodDelete {
				fmt.Fprintln(w, "{}")
				return
			}
			status := "ACTIVE"
			if opened.Load() == 1 {
				status = "INITIATED"
			}
			fmt.Fprintf(w, `{"id":%q,"user_id":"fixture:exhibit:1","status":%q,"auth_config":{"id":"ac_demo"},"toolkit":{"slug":"slack"}}`, path.Base(r.URL.Path), status)
		default:
			t.Errorf("unexpected provider call to %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(provider.Close)
	ro := newTestRouter(t)
	ro.cfg.Relay.Enabled = true
	ro.cfg.Connections = connectors.New(connectors.Config{
		Store: ro.cfg.Store.(*store.SQLiteStore), Box: ro.cfg.Secrets, VendorEnabled: true,
		Vendor: connectors.VendorConfig{SecretKey: "demo-key", ComposioAPIKey: "test", ComposioBaseURL: provider.URL, UserNamespace: "fixture",
			Providers: map[string]connectors.VendorProvider{
				"team-calendar": {Name: "Google Calendar", Toolkit: "googlecalendar", Origins: []string{"https://calendar.example.test"}},
				"team":          {Name: "Slack", Engine: "composio", Toolkit: "slack", AuthConfigID: "ac_demo", Origins: []string{"https://slack.com"}},
			}},
		GateFactory: func(o []string) (*egress.Gate, error) { return egress.NewForTests(o, egress.Limits{}) },
	})
	return ro, &opened
}

func TestConnectionManagedSignInBrowser(t *testing.T) {
	ro, opened := managedSignInFixture(t)
	id := createArtifact(t, ro, map[string]any{"title": "Team planner", "body": "<h1>Team planner</h1>"})
	request, err := ro.cfg.Connections.Requests().RequestArtifactConnection(t.Context(), 1, id, "team", "Show team updates.")
	require.NoError(t, err)
	require.NotNil(t, request)
	app := httptest.NewServer(ro)
	defer app.Close()
	ro.cfg.AppOrigin = app.URL
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	tab, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(tab, 35*time.Second)
	defer cancel()
	run := func(actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, actions...))
	}
	wait := func(js string) {
		t.Helper()
		if err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(8*time.Second))); err != nil {
			state, _ := chromedp.Run(ctx, chromedp.Evaluate[string](`document.body.innerText`))
			t.Fatalf("waiting for %s: %v, state %s", js, err, state)
		}
	}
	// A stale setup tab cannot start sign-in, even when the provider ID
	// is still valid. Use the live suggestion for the full review flow.
	stale := doJSON(t, ro, http.MethodPost, "/api/connections/vendor/begin", map[string]any{
		"artifact_id": id, "provider": "team", "request_id": "expired",
	})
	require.Equal(t, http.StatusConflict, stale.Code)
	require.Zero(t, opened.Load())
	run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/connections?artifact="+id+"&request="+request.ID+"&provider=vendor%3Ateam"))
	wait(`document.querySelector('#connection-setup')?.innerText.includes('Show team updates.')`)
	wait(`document.getAnimations().length === 0 && document.querySelector('#connection-name')?.value === 'Slack'`)
	submit := chromedp.Click(chromedp.CSS(".connect-submit"))
	run(chromedp.Evaluate[chromedp.Void](`window.open = () => null`), submit)
	wait(`document.querySelector('[role="alert"]').innerText.includes('popups')`)
	require.Zero(t, opened.Load())

	// Closing the window before consent preserves the form, with no account.
	run(chromedp.Evaluate[chromedp.Void](`(() => {
		document.querySelector('#connection-name').value = 'Studio';
		window.open = () => window.popup = { closed: true, close() {}, location: {replace(url) {window.signIn = url}} };
	})()`), submit)
	wait(`window.signIn === 'https://connect.composio.dev/link/ln_demo' && window.popup.opener === null &&
		document.querySelector('[role="alert"]').innerText.includes('closed')`)
	accounts, err := ro.cfg.Connections.List(ctx, 1)
	require.NoError(t, err)
	require.Empty(t, accounts)

	// Retry succeeds, but the artifact cannot use anything until review.
	_, err = chromedp.RunResponse(ctx, chromedp.Evaluate[chromedp.Void](`window.open = () => ({closed: false, close() {}, location: {replace() {}}})`), submit)
	require.NoError(t, err)
	wait(`!!document.querySelector('.grant-form') && document.querySelector('#connection-access h2').innerText.includes("Link Studio to Team planner")`)
	wait(`document.querySelector('#connection-access').innerText.includes('Show team updates.') && new URL(location.href).searchParams.get('request') === '` + request.ID + `'`)
	require.Equal(t, int32(2), opened.Load())
	accounts, err = ro.cfg.Connections.List(ctx, 1)
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	require.Equal(t, "Studio", accounts[0].Name)
	grants, err := ro.cfg.Connections.Grants(ctx, 1, id)
	require.NoError(t, err)
	require.Empty(t, grants)
	a, err := ro.cfg.Store.GetArtifact(ctx, 1, id)
	require.NoError(t, err)
	require.Empty(t, a.NetworkAllowlist)
}
