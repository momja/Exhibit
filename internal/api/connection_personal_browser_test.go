package api

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

func newPersonalConnectionsFixture(t *testing.T) (*Router, string, string) {
	t.Helper()
	ro := newTestRouter(t)
	ro.cfg.Relay.Enabled = true
	st := ro.cfg.Store.(*store.SQLiteStore)
	ro.cfg.Connections = connectors.New(connectors.Config{
		Store: st, Box: ro.cfg.Secrets, CustomEnabled: true, OAuthEnabled: true,
		GitHub: connectors.OAuthProvider{ClientID: "screenshot-fixture", ClientSecret: "fixture-only"},
	})
	ro.cfg.ConnectionPolicy = ro.cfg.Connections
	id := createArtifact(t, ro, map[string]any{
		"title": "My reading list", "body": "<!doctype html><title>My reading list</title><h1>My reading list</h1><p>Books and articles to read next.</p>",
	})
	ctx := t.Context()
	const origin = "https://reading.example.test"
	require.NoError(t, st.SetOriginDecision(ctx, 1, id, origin, store.DecisionAllow, "test"))
	account, err := ro.cfg.Connections.Create(ctx, 1, connectors.CreateRequest{Name: "My reading account", Recipe: "bearer", Origin: origin, Secret: "fixture-original"}, connectors.UnlimitedLimits())
	require.NoError(t, err)
	_, err = ro.cfg.Connections.Grant(ctx, 1, id, connectors.GrantRequest{ConnectionID: account.ID})
	require.NoError(t, err)
	_, err = ro.cfg.Connections.Requests().RequestArtifactConnection(ctx, 1, id, "github", "Bring your saved repositories into this reading list.")
	require.NoError(t, err)
	require.NoError(t, st.SetStateAsViewer(ctx, 1, id, "reading-list", `[{"title":"A guide to better notes","status":"To read"}]`))
	return ro, id, account.ID
}

// followConnectionStep drives a real pointer click followed by a navigation.
// During cross-document transitions Chromium can direct events to the old
// snapshot. Also wait for any scrolling caused by focusing an input to settle.
func followConnectionStep(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	step, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	button := chromedp.CSS(selector)
	require.NoError(t, chromedp.Do(step,
		chromedp.WaitVisible(button),
		chromedp.Evaluate[chromedp.Void](`document.fonts.ready`, chromedp.EvalAwaitPromise),
		chromedp.ScrollIntoView(button),
		chromedp.PollFunction[chromedp.Void](`async selector => {
			const button = document.querySelector(selector);
			const before = button.getBoundingClientRect();
			await new Promise(requestAnimationFrame);
			await new Promise(requestAnimationFrame);
			const after = button.getBoundingClientRect();
			const hit = document.elementFromPoint(after.x + after.width / 2, after.y + after.height / 2);
			return document.readyState === 'complete' && !document.activeViewTransition &&
				before.x === after.x && before.y === after.y &&
				before.width === after.width && before.height === after.height &&
				!button.disabled && button.contains(hit);
		}`, chromedp.WithPollingArgs(selector))), selector)
	if _, err := chromedp.RunResponse(step, chromedp.Click(button)); err != nil {
		state, _ := chromedp.Run(ctx, chromedp.Evaluate[string](`document.body.innerText`))
		t.Fatalf("clicking %s: %v, state %s", selector, err, state)
	}
}

// A saved account can use the same sign-in method as a completely different
// service. Check the path from that choice through new account setup and review.
func TestCustomConnectionSuggestionBrowser(t *testing.T) {
	ro, _, existing := newPersonalConnectionsFixture(t)
	id := createArtifact(t, ro, map[string]any{"title": "Events", "body": "<h1>Next up</h1>"})
	st := ro.cfg.Store.(*store.SQLiteStore)
	suggestion, err := ro.cfg.Connections.Requests().RequestArtifactConnection(t.Context(), 1, id, "bearer", "Show upcoming events.")
	require.NoError(t, err)
	app := httptest.NewServer(ro)
	defer app.Close()
	ro.cfg.AppOrigin = app.URL
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	tab, closeTab, err := browser.Tab(t.Context())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(tab, 40*time.Second)
	defer cancel()
	require.NoError(t, chromedp.Do(ctx, chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(app.URL+"/connections?artifact="+id),
		chromedp.Poll[chromedp.Void](`document.querySelector('[data-connection-request]')?.innerText.includes("reading.example.test")`)))
	followConnectionStep(t, ctx, `[data-connection-request] a[href*="advanced=1"]`)
	require.NoError(t, chromedp.Do(ctx,
		chromedp.Poll[chromedp.Void](`document.querySelector('#connection-kind')?.value === 'bearer' && document.querySelector('#connection-setup').innerText.includes('Show upcoming events.')`),
		chromedp.Poll[chromedp.Void](`[...document.querySelectorAll('[data-recipes]')].every(section =>
			section.dataset.recipes.split(' ').includes('bearer') ? section.offsetHeight > 0 : section.offsetHeight === 0)`),
		chromedp.SendKeys(chromedp.CSS("#connection-name"), "Event listings"),
		chromedp.SendKeys(chromedp.CSS("#connection-origin"), "https://events.example.test"),
		chromedp.SendKeys(chromedp.CSS("#connection-secret"), "fixture-only")))
	followConnectionStep(t, ctx, ".connect-submit")
	require.NoError(t, chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`document.querySelector('#connection-access')?.innerText.includes('Show upcoming events.') && document.querySelector('.grant-form').innerText.includes('events.example.test')`)))
	pending, err := st.ListArtifactConnectionRequests(ctx, 1, id)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, suggestion.ID, pending[0].ID)
	grants, err := ro.cfg.Connections.Grants(ctx, 1, id)
	require.NoError(t, err)
	require.Empty(t, grants)

	followConnectionStep(t, ctx, ".grant-form button")
	pending, err = st.ListArtifactConnectionRequests(ctx, 1, id)
	require.NoError(t, err)
	require.Empty(t, pending)
	grants, err = ro.cfg.Connections.Grants(ctx, 1, id)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.NotEqual(t, existing, grants[0].Connection.ID)
	require.Equal(t, []string{"https://events.example.test"}, grants[0].Connection.Origins)
}

func TestPersonalConnectionsBrowser(t *testing.T) {
	for _, width := range []int64{1280, 390} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			ro, id, connectionID := newPersonalConnectionsFixture(t)
			app := httptest.NewServer(ro)
			defer app.Close()
			ro.cfg.AppOrigin = app.URL
			browser, err := chromium.New(chromiumtest.Start(t))
			require.NoError(t, err)
			ctx, cancel, err := browser.Tab(context.Background())
			require.NoError(t, err)
			defer cancel()
			ctx, cancel = context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			_, err = chromedp.Call(ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: width, Height: 900, DeviceScaleFactor: 1, Mobile: width < 600})
			require.NoError(t, err)
			check := func(js, message string) {
				t.Helper()
				ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool](js))
				require.NoError(t, err)
				require.True(t, ok, message)
			}
			base := app.URL + "/connections?artifact=" + id
			require.NoError(t, chromedp.Do(ctx, chromedp.Navigate(base), chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-connection-request] a')`)))
			check(`!document.querySelector('#connection-origin, #connection-secret, #connection-header, [name="share_with_recipients"]') && !!document.querySelector('[aria-label="Review GitHub"]') && !document.querySelector('[aria-label="Connect GitHub"]')`, "the suggested app has one entry and ordinary setup has no custom credential or account-sharing inputs")
			check(`document.querySelector('.connection-grant').textContent.includes('Linked') && document.body.textContent.includes('Only you can use your accounts') && document.body.textContent.includes('Saved data') && document.documentElement.scrollWidth <= innerWidth`, "personal permission and saved results are distinct, with no horizontal overflow")
			check(fmt.Sprintf(`(() => { const link = document.querySelector('[data-connection-request] a'); const url = new URL(link.href); return link.textContent.trim() === 'Review' && link.getAttribute('aria-label') === 'Review GitHub' && url.searchParams.get('artifact') === %q && url.searchParams.get('provider') === 'github'; })()`, id), "agent request offers a concrete setup action tied to the tool")
			b := connectionBrowser{t, ctx}
			b.wait(`!document.activeViewTransition && document.getAnimations().length === 0 && document.querySelector('[data-connection-request] img')?.naturalWidth > 0`)
			b.capture("directory-suggestion", width)
			followConnectionStep(t, ctx, `[data-connection-request] a`)
			check(fmt.Sprintf(`new URLSearchParams(location.search).get('artifact') === %q && document.querySelector('#connection-setup .lede strong').textContent === 'My reading list' && document.querySelector('.connect-submit').textContent.includes('Continue to GitHub')`, id), "request navigation preserves the originating tool")

			require.NoError(t, chromedp.Do(ctx, chromedp.Navigate(base+"&advanced=1&provider=bearer"), chromedp.Poll[chromedp.Void](`document.querySelector('#connection-secret')?.disabled === false`)))
			check(`document.querySelector('.lede h2').textContent === 'Advanced connections' && !document.querySelector('#connection-origin').disabled && document.querySelector('#connection-secret').type === 'password' && document.documentElement.scrollWidth <= innerWidth`, "advanced custom setup explicitly exposes credential fields and fits mobile")

			before, err := ro.cfg.Store.(*store.SQLiteStore).GetConnection(ctx, 1, connectionID)
			require.NoError(t, err)
			require.NoError(t, chromedp.Do(ctx, chromedp.Navigate(base+"&reconnect="+connectionID), chromedp.WaitVisible(chromedp.CSS(`#connection-setup a.btn`))))
			check(`!document.querySelector('#repair-secret') && document.querySelector('#connection-setup a.btn').textContent === 'Go to Advanced to reconnect'`, "custom repair credentials are confined to advanced setup")
			followConnectionStep(t, ctx, `#connection-setup a.btn`)
			require.NoError(t, chromedp.Do(ctx,
				chromedp.WaitVisible(chromedp.CSS(`#repair-secret`)),
				chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`import(%q).then(({application}) => { window.connectionsApplication = application; })`, assetURL("gallery/controllers.js"))),
				chromedp.Poll[chromedp.Void](`window.connectionsApplication?.getControllerForElementAndIdentifier(document.querySelector('.connect-page'), 'connections')?.lifetime?.signal.aborted === false && document.getAnimations().length === 0`),
				chromedp.SendKeys(chromedp.CSS(`#repair-secret`), "fixture-replacement")))
			check(`!document.querySelector('[data-connections-target="createForm"]') && document.querySelector('#repair-secret').value === 'fixture-replacement' && document.documentElement.scrollWidth <= innerWidth`, "reconnect is a repair form and fits the viewport")
			followConnectionStep(t, ctx, `[data-action="submit->connections#repair"] button`)
			require.NoError(t, chromedp.Do(ctx, chromedp.WaitVisible(chromedp.CSS(`.connection-grant`))))
			check(fmt.Sprintf(`new URLSearchParams(location.search).get('artifact') === %q && new URLSearchParams(location.search).get('connection') === %q && document.querySelectorAll('.connection-grant').length === 1`, id, connectionID), "repair returns to this tool with its original account and grant")
			after, err := ro.cfg.Store.(*store.SQLiteStore).GetConnection(ctx, 1, connectionID)
			require.NoError(t, err)
			require.NotEqual(t, before.EncryptedSecret, after.EncryptedSecret)
			grants, err := ro.cfg.Connections.Grants(ctx, 1, id)
			require.NoError(t, err)
			require.Len(t, grants, 1)
			require.Equal(t, connectionID, grants[0].Connection.ID)

			b.run(chromedp.Navigate(base), chromedp.WaitVisible(chromedp.CSS("[data-dismiss-connection]")))
			b.wait(`!document.activeViewTransition && document.getAnimations().length === 0`)
			b.run(chromedp.SendKeys(chromedp.CSS("[data-dismiss-connection]"), "\r"))
			b.wait(`!document.querySelector('[data-connection-request]') && !!document.querySelector('.connection-grant') &&
				!!document.querySelector('[aria-label="Connect GitHub"]')`)
			pending, err := ro.cfg.Connections.Requests().ListArtifactConnectionRequests(ctx, 1, id)
			require.NoError(t, err)
			require.Empty(t, pending)
		})
	}
}
