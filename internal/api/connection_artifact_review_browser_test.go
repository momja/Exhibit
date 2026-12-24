package api

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/egress"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// The owner can finish setup after the MCP session has ended, without Pi.
// Exercise both the saved-account chooser and managed sign-in in one review.
func TestArtifactConnectionReviewBrowser(t *testing.T) {
	ro, opened := managedSignInFixture(t)
	require.Nil(t, ro.cfg.Agent)
	setup := artifactAccountSetup(t, ro, "team-calendar", "team")
	id := setup.ArtifactID
	st := ro.cfg.Store.(*store.SQLiteStore)
	app := httptest.NewServer(ro)
	ro.cfg.AppOrigin = app.URL
	defer func() { app.CloseClientConnections(); app.Close() }()
	browser, err := chromium.New(chromiumtest.Start(t, "--disable-back-forward-cache"))
	require.NoError(t, err)
	tab, closeTab, err := browser.Tab(t.Context())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(tab, 65*time.Second)
	defer cancel()
	b := connectionBrowser{t, ctx}
	wait, run := b.wait, b.run
	capture := func(step string, width int64) {
		t.Helper()
		wait(`!document.activeViewTransition && document.getAnimations().length === 0`)
		b.capture(step, width)
	}
	follow := func(selector string) { t.Helper(); followConnectionStep(t, ctx, selector) }
	review := func(provider string) {
		t.Helper()
		run(chromedp.Navigate(app.URL + setupConnectionURL(id, setup.ID, provider)))
	}
	back := fmt.Sprintf(`location.pathname === %q && !location.search.includes("session") && !location.search.includes("modify")`, "/artifacts/"+id)
	links := func(n int) []store.ConnectionGrantRecord {
		t.Helper()
		grants, err := st.ListConnectionGrants(ctx, 1, id)
		require.NoError(t, err)
		require.Len(t, grants, n)
		return grants
	}
	// A lone account opens directly for confirmation. A second matching
	// account requires the owner to select one before the form appears.
	b.viewport(1280)
	saveCalendarAccount(t, ro, "personal-account", "Personal")
	review("team-calendar")
	wait(`document.querySelector('.grant-form input[name=connection]')?.value === 'personal-account' && !document.querySelector('[name=approve_origins]')`)
	follow(".grant-form [data-connections-target=cancel]")
	wait(back)
	links(0)

	// Saving another account in Connections leaves the artifact's grants
	// unchanged. Reopening the review must still offer the new account.
	wait(`document.querySelector('#access-review[open] [aria-label="Review Personal"]') &&
		!document.querySelector('#access-review [data-new], #access-review button:disabled') && !document.activeViewTransition`)
	run(chromedp.Click(chromedp.CSS("[data-access-review-target=later]")))
	wait(`!document.querySelector('dialog[open]') && !!document.querySelector('#live-artifact-frame[src]')`)
	run(chromedp.Evaluate[chromedp.Void](`window.beforeReview = document.querySelector('#live-artifact-frame').contentWindow`))
	saveCalendarAccount(t, ro, "work-account", "Work")
	run(chromedp.Click(chromedp.CSS("#pip-more")), chromedp.Click(chromedp.CSS("#review-access-open")))
	wait(`document.querySelectorAll('#access-review[open] .connection-choice').length === 2 &&
		!!document.querySelector('#access-review [aria-label="Review Work"]') &&
		window.beforeReview === document.querySelector('#live-artifact-frame').contentWindow`)
	links(0)

	// Switching to another tab with the dialog still open follows the
	// same path, including when an unlinked account has been removed.
	run(chromedp.Evaluate[chromedp.Void](`Object.defineProperty(document, 'visibilityState', {configurable:true, value:'hidden'});
		document.dispatchEvent(new Event('visibilitychange'))`))
	wait(`document.querySelector('#access-review').inert`)
	require.NoError(t, st.DeleteConnection(ctx, defaultOwnerID, "personal-account"))
	run(chromedp.Evaluate[chromedp.Void](`delete document.visibilityState; document.dispatchEvent(new Event('visibilitychange'))`))
	wait(`!document.querySelector('#access-review').inert &&
		!document.querySelector('#access-review [aria-label="Review Personal"]') &&
		!!document.querySelector('#access-review[open] [aria-label="Review Work"]')`)
	links(0)
	run(chromedp.Click(chromedp.CSS("[data-access-review-target=done]")))
	wait(`!document.querySelector('dialog[open]')`)
	saveCalendarAccount(t, ro, "personal-account", "Personal")

	for _, width := range []int64{1280, 390, 320} {
		b.viewport(width)
		review("team-calendar")
		wait(`document.querySelectorAll('#connection-access .connect-form a').length === 2 &&
			!document.querySelector('.grant-form') && document.documentElement.scrollWidth <= innerWidth &&
			[...document.querySelectorAll('#connection-access a')].every(a=>a.getBoundingClientRect().height>=44)`)
		capture("mcp-account-chooser", width)
	}
	follow(`a[href*="connection=personal-account"]`)
	wait(`document.querySelector('#connection-access h2')?.textContent.includes('Personal')`)
	_, err = chromedp.RunResponse(ctx, chromedp.Evaluate[chromedp.Void](`history.back()`))
	require.NoError(t, err)
	wait(`document.querySelectorAll('#connection-access .connect-form a').length === 2`)
	links(0)
	// A stale form cannot link even when only an independent site changed.
	follow(`a[href*="connection=work-account"]`)
	require.NoError(t, st.SetOriginDecision(ctx, 1, id, "https://calendar.example.test", store.DecisionAllow, "user"))
	wait(`document.readyState === 'complete' && !document.activeViewTransition && document.querySelector('.grant-form input[name=connection]')?.value === 'work-account'`)
	run(chromedp.Evaluate[chromedp.Void](`document.querySelector('.grant-form button').click()`))
	wait(`document.querySelector('.connect-feedback')?.textContent.includes('review access again')`)
	links(0)
	run(chromedp.Reload())
	wait(`document.querySelector('#connection-access h2')?.textContent.includes('Work') &&
		document.querySelector('details[open]')?.textContent.includes('https://calendar.example.test')`)
	capture("mcp-account-review", 320)
	follow(".grant-form button")
	wait(back)
	require.Equal(t, "work-account", links(1)[0].ConnectionID)
	review("team-calendar")
	wait(`!document.querySelector('.grant-form') && document.querySelector('#connection-access h2')?.textContent.includes('Work')`)
	follow("#connection-access a.btn")
	wait(back)

	// Sign-in is a separate step. An interrupted pop-up can be retried.
	b.viewport(390)
	review("team")
	wait(`!document.activeViewTransition && document.querySelector('#connection-name')?.value === 'Slack'`)
	run(chromedp.Evaluate[chromedp.Void](`window.open = () => ({closed:true, close(){},location:{replace(){}}})`), chromedp.Click(chromedp.CSS(".connect-submit")))
	wait(`document.querySelector('[role=alert]')?.textContent.includes('closed')`)
	links(1)
	const popup = `window.open = () => ({closed:false, close(){},location:{replace(){}}})`
	run(chromedp.Evaluate[chromedp.Void](popup))
	follow(".connect-submit")
	wait(`!!document.querySelector('.grant-form') && document.querySelector('#connection-access h2')?.textContent.includes('Slack') &&
		!document.body.innerText.includes('ca_demo') && !location.href.includes('ca_demo')`)
	require.Equal(t, int32(2), opened.Load())
	links(1)
	capture("mcp-account-link", 390)
	follow(".grant-form button")
	wait(back)
	links(2)
	// Expiry retains the selected account and leaves site and server consent
	// untouched. The repaired grant should take effect without a duplicate.
	accounts, err := ro.cfg.Connections.List(ctx, 1)
	require.NoError(t, err)
	var linked string
	for _, c := range accounts {
		if c.Provider == "team" {
			linked = c.ID
		}
	}
	require.NotEmpty(t, linked)
	require.NoError(t, st.MarkVendorConnectionReconnect(ctx, 1, linked))
	review("team")
	wait(`!!document.querySelector('[data-action="connections#reconnect"]') && !document.querySelector('.grant-form')`)
	capture("mcp-account-reconnect", 390)
	run(chromedp.Evaluate[chromedp.Void](popup))
	follow(`[data-action="connections#reconnect"]`)
	wait(`document.querySelector('#connection-replacement h2')?.textContent.includes('Slack') &&
		document.body.innerText.includes('scheduled requests') && document.body.innerText.includes('My briefing') &&
		!document.body.innerText.includes('ca_demo') && !location.href.includes('ca_demo')`)
	existing, err := st.GetConnection(ctx, 1, linked)
	require.NoError(t, err)
	require.Equal(t, "reconnect", existing.Status)
	require.Equal(t, "ca_demo2", existing.ExternalRef)
	capture("mcp-account-replacement", 390)
	follow("#connection-replacement button")
	wait(`document.querySelector('#connection-access h2')?.textContent.includes('Slack') && !document.querySelector('.grant-form')`)
	follow("#connection-access a.btn")
	wait(back)
	require.Equal(t, int32(3), opened.Load())
	links(2)
	account, err := st.GetGrantedConnection(ctx, 1, id, linked)
	require.NoError(t, err)
	require.Equal(t, "active", account.Status)
	require.Equal(t, "ca_demo3", account.ExternalRef)
	artifact, err := st.GetArtifact(ctx, 1, id)
	require.NoError(t, err)
	require.Equal(t, []string{"https://calendar.example.test"}, artifact.NetworkAllowlist)
	relay, err := st.GetRelayGrant(ctx, 1, id)
	require.NoError(t, err)
	require.False(t, relay.Allowed)
}

// Direct OAuth temporarily leaves Jigsmith. The return must follow the
// verified flow even if the provider supplies forged navigation parameters.
func TestArtifactConnectionReviewOAuthBrowser(t *testing.T) {
	in := newTwoOwnerInstance(t)
	ro := in.ro
	st := ro.cfg.Store.(*store.SQLiteStore)
	owner := sessionCookieFor(t, st, in.ownerOne, "review-owner")
	app := httptest.NewServer(ro)
	defer func() { app.CloseClientConnections(); app.Close() }()
	ro.cfg.AppOrigin = app.URL
	const id = "oauth-briefing"
	var exchanges atomic.Int32
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/authorize" {
			http.NotFound(w, r)
			return
		}
		if strings.Contains(r.URL.String(), id) || strings.Contains(r.URL.String(), "client-secret") {
			t.Error("setup or secret leaked to authorization URL")
		}
		state := url.QueryEscape(r.URL.Query().Get("state"))
		base := html.EscapeString(app.URL + "/api/connections/oauth/github/callback?state=" + state + "&return_to=https://outside.example.test&artifact=switched")
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<a id="allow" href="%s&amp;code=fixture">Sign in</a><a id="cancel" href="%s&amp;error=access_denied">Cancel</a>`, base, base)
	}))
	defer auth.Close()
	token := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && r.URL.Path == "/revoke" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if exchanges.Add(1) == 1 {
			// Account permissions changed between validating the browser and
			// receiving the credential. The token must never be adopted.
			if err := st.SetOriginDecision(r.Context(), 1, id, "https://other.example.test", store.DecisionBlock, "user"); err != nil {
				t.Error(err)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"private-fixture","token_type":"bearer","expires_in":3600}`)
	}))
	defer token.Close()
	ro.cfg.Connections = connectors.New(connectors.Config{
		Store: st, Box: ro.cfg.Secrets, OAuthEnabled: true, GitHub: connectors.OAuthProvider{
			ClientID: "public-client", ClientSecret: "client-secret", AuthURL: auth.URL + "/authorize",
			TokenURL: token.URL + "/token", RevokeURL: token.URL + "/revoke", APIOrigin: token.URL,
		}, GateFactory: func(origins []string) (*egress.Gate, error) { return egress.NewForTests(origins, egress.Limits{}) },
	})
	ro.cfg.MCPURL = "https://agents.example.test/mcp"
	grant := decodeIssuedAgentGrant(t, doWithCookie(t, ro, http.MethodPost, "/api/agent-grants", owner, map[string]string{"label": "My agent"}))
	const body = `<h1>Changes</h1><img src="https://z.example.test/a"><img src="https://m.example.test/b"><img src="https://a.example.test/c">`
	require.NoError(t, ro.cfg.Blob.Put(t.Context(), "briefing-body", strings.NewReader(body)))
	require.NoError(t, st.PutArtifact(t.Context(), &store.Artifact{ID: id, OwnerID: in.ownerOne, Title: "Changes", Tier: store.Tier1, SourceBlobID: "briefing-body", InitialSetup: &store.ArtifactSetup{
		Sites: []string{"https://a.example.test", "https://m.example.test", "https://z.example.test"},
		Agent: "My agent", Connections: []store.SetupConnection{{Provider: "github", Reason: "Show new changes.", Fingerprint: ro.cfg.Connections.RequestFingerprint("github")}},
	}}))
	setup, err := st.GetArtifactSetup(t.Context(), 1, id)
	require.NoError(t, err)
	require.NotNil(t, setup)
	start := app.URL + setupConnectionURL(id, setup.ID, "github")
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	tab, closeTab, err := browser.Tab(t.Context())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(tab, 55*time.Second)
	defer cancel()
	b := connectionBrowser{t, ctx}
	signIn := func(cookie *http.Cookie) {
		t.Helper()
		_, err := chromedp.Call(ctx, network.SetCookie, network.SetCookieParams{Name: cookie.Name, Value: cookie.Value, URL: app.URL, Path: "/"})
		require.NoError(t, err)
	}
	begin := func() {
		t.Helper()
		b.run(chromedp.Navigate(start))
		followConnectionStep(t, ctx, ".connect-submit")
		b.wait(`location.pathname==='/authorize' && !!document.getElementById("allow")`)
	}
	b.viewport(390)
	signIn(owner)
	begin()
	followConnectionStep(t, ctx, "#cancel")
	b.wait(`location.search.includes('connection_error=cancelled') && !location.href.includes('outside') &&
		!!document.querySelector('.connect-submit') && document.querySelector('a[data-connections-target=cancel]')?.href.includes('/artifacts/oauth-briefing?review_access=')`)
	begin()
	signIn(in.cookieTwo)
	followConnectionStep(t, ctx, "#allow")
	b.wait(`location.pathname === '/connections' && location.search === '?connection_error=interrupted' && !document.body.innerText.includes("Show new changes.")`)
	require.Zero(t, exchanges.Load())
	signIn(owner)
	begin()
	followConnectionStep(t, ctx, "#allow")
	b.wait(`location.search.includes("connection_error=stale") && !document.querySelector(".grant-form") &&
		!!document.querySelector('#connection-workspace a[href*="review_access="]')`)
	accounts, err := ro.cfg.Connections.List(ctx, in.ownerOne)
	require.NoError(t, err)
	require.Empty(t, accounts)
	begin()
	// Repeating the save while the owner is at the provider must not
	// invalidate the return, even if the scan visits sites out of order.
	retry := readLibrarySave(t, doWithToken(t, ro, http.MethodPatch, "/api/artifacts/"+id, grant.Token, map[string]any{
		"body": body, "expected_source_revision": setup.SourceRevision, "expected_setup_revision": setup.DeclarationRevision(),
		"setup": map[string]any{"connections": []map[string]string{{"provider": "github", "reason": "Show new changes."}}},
	}), http.StatusOK)
	require.Equal(t, setup.DeclarationRevision(), retry.SetupRevision)
	require.Equal(t, setup.ID, readSavedSetup(t, ro, id).ID)
	followConnectionStep(t, ctx, "#allow")
	b.wait(`document.querySelector('.grant-form') && !location.href.includes("outside") && !location.href.includes("private-fixture") && !document.body.innerText.includes("private-fixture")`)
	require.Equal(t, int32(2), exchanges.Load())
	grants, err := st.ListConnectionGrants(ctx, in.ownerOne, id)
	require.NoError(t, err)
	require.Empty(t, grants)
	// Cancelling a second sign-in cannot substitute the first account.
	followConnectionStep(t, ctx, ".grant-form a[href*='add=1']")
	followConnectionStep(t, ctx, ".connect-submit")
	followConnectionStep(t, ctx, "#cancel")
	b.wait(`location.search.includes('connection_error=cancelled') && !!document.querySelector('.connect-submit') && !document.querySelector('.grant-form')`)
	b.run(chromedp.Navigate(start))
	followConnectionStep(t, ctx, ".grant-form button")
	b.wait(`location.pathname==='/artifacts/oauth-briefing' && !location.search.includes('session')`)
	grants, err = st.ListConnectionGrants(ctx, in.ownerOne, id)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	// A new provider authorization can identify a different GitHub user.
	// The saved account and all its access must wait for a Jigsmith decision.
	reconnect := func() {
		t.Helper()
		b.run(chromedp.Navigate(app.URL + "/connections?artifact=" + id + "&reconnect=" + grants[0].ConnectionID))
		followConnectionStep(t, ctx, `[data-action="connections#reconnect"]`)
		followConnectionStep(t, ctx, "#allow")
		b.wait(`document.querySelector('#connection-replacement')?.innerText.includes('scheduled requests') &&
			!location.href.includes("fixture") && !location.href.includes("code=") && !location.href.includes("state=")`)
	}
	reconnect()
	followConnectionStep(t, ctx, "#connection-replacement a[data-confirm=false]")
	b.wait(`location.pathname==='/connections' && !location.search.includes('replace=')`)
	require.Equal(t, int32(2), exchanges.Load())
	reconnect()
	require.Equal(t, int32(2), exchanges.Load())
	followConnectionStep(t, ctx, "#connection-replacement button")
	b.wait(`location.search.includes("connected=1") && !location.search.includes("replace=")`)
	require.Equal(t, int32(3), exchanges.Load())

	// This account is still unlinked on the owner's other artifact. A
	// suggestion must survive GitHub's redirects and a replacement decision
	// without granting access. A dismissed suggestion cannot start sign-in.
	requests := ro.cfg.Connections.Requests()
	openRepair := func() string {
		t.Helper()
		suggestion, err := requests.RequestArtifactConnection(ctx, in.ownerOne, in.artifactOne, "github", "Check new issues.")
		require.NoError(t, err)
		require.NotNil(t, suggestion)
		b.run(chromedp.Navigate(app.URL + "/connections?artifact=" + in.artifactOne + "&reconnect=" + grants[0].ConnectionID +
			"&handoff=review&request=" + suggestion.ID))
		b.wait(`document.querySelector('#connection-setup')?.innerText.includes('Check new issues.')`)
		return suggestion.ID
	}
	stale := openRepair()
	require.NoError(t, requests.DeleteArtifactConnectionRequest(ctx, in.ownerOne, in.artifactOne, stale))
	b.wait(`!document.activeViewTransition && !document.getAnimations().length`)
	b.run(chromedp.Click(chromedp.CSS(`[data-action="connections#reconnect"]`)))
	b.wait(`document.querySelector('.connect-feedback')?.innerText.includes('This suggestion has expired')`)
	live := openRepair()
	bound := fmt.Sprintf(`new URLSearchParams(location.search).get('request') === %q && location.search.includes('handoff=review')`, live)
	followConnectionStep(t, ctx, `[data-action="connections#reconnect"]`)
	followConnectionStep(t, ctx, "#cancel")
	b.wait(bound + ` && location.search.includes('connection_error=cancelled')`)
	followConnectionStep(t, ctx, `[data-action="connections#reconnect"]`)
	followConnectionStep(t, ctx, "#allow")
	b.wait(bound + ` && !!document.querySelector('#connection-replacement')`)
	followConnectionStep(t, ctx, "#connection-replacement button")
	b.wait(bound + ` && !!document.querySelector('.grant-form') && document.querySelector('#connection-access')?.innerText.includes('Check new issues.')`)
	unlinked, err := st.ListConnectionGrants(ctx, in.ownerOne, in.artifactOne)
	require.NoError(t, err)
	require.Empty(t, unlinked)
	require.NoError(t, ro.cfg.Connections.Revoke(ctx, in.ownerOne, grants[0].ConnectionID))
	current, err := st.GetArtifactSetup(ctx, in.ownerOne, id)
	require.NoError(t, err)
	require.NotNil(t, current)
	require.Equal(t, "denied", current.Decisions["connection:github:"+setup.Connections[0].Fingerprint])
}
