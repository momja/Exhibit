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
	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/chromium"
	"github.com/momja/Exhibit/internal/chromium/chromiumtest"
	"github.com/momja/Exhibit/internal/connectors"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/require"
)

func newConnectionDirectory(t *testing.T) (*Router, string) {
	t.Helper()
	ro := newTestRouter(t)
	ro.cfg.Relay.Enabled = true
	ro.cfg.Agent = &agent.Manager{} // the handoff must not start a session
	st := ro.cfg.Store.(*store.SQLiteStore)
	apps := map[string]connectors.VendorProvider{}
	for key, name := range map[string]string{
		"work": "Linear", "notion": "Notion", "slack": "Slack", "gmail": "Gmail",
		"googlecalendar": "Google Calendar", "googledrive": "Google Drive",
		"github": "GitHub", "figma": "Figma", "spotify": "Spotify",
	} {
		apps[key] = connectors.VendorProvider{Name: name, Engine: "composio", AuthConfigID: "ac_fixture", Origins: []string{"https://" + key + ".example.test"}}
	}
	apps["work"] = connectors.VendorProvider{Name: "Linear", Toolkit: "linear", Engine: "composio", AuthConfigID: "ac_fixture", Origins: []string{"https://api.linear.app"}}
	ro.cfg.Connections = connectors.New(connectors.Config{Store: st, Box: ro.cfg.Secrets, VendorEnabled: true,
		Vendor: connectors.VendorConfig{ComposioAPIKey: "fixture-only", UserNamespace: "fixture", Providers: apps}})
	ro.cfg.ConnectionPolicy = ro.cfg.Connections
	id := createArtifact(t, ro, map[string]any{"title": "Team planner", "body": "<h1>Team planner</h1>"})
	sealed, err := ro.cfg.Secrets.Encrypt(`{"vendor_connection_id":"ca_private_fixture"}`)
	require.NoError(t, err)
	require.NoError(t, st.CreateConnection(t.Context(), &store.ConnectionRecord{
		ID: "linear-team", OwnerID: 1, Name: "Linear", Provider: "work", Kind: "vendor", Engine: "composio", ExternalRef: "ca_private_fixture",
		RecipeJSON: `{"origins":["https://api.linear.app"],"vendor_provider":"work","vendor_spec":{"engine":"composio","delivery_mode":"forward","origins":["https://api.linear.app"]}}`, EncryptedSecret: sealed,
	}, -1))
	return ro, id
}

func TestConnectionChatChecksLinkAndSiteOnEntry(t *testing.T) {
	ro, id := newConnectionDirectory(t)
	ctx := t.Context()
	st := ro.cfg.Store.(*store.SQLiteStore)
	page := func(query string) string {
		w := doJSON(t, ro, http.MethodGet, "/artifacts/"+id+"?modify=1&"+query, nil)
		require.Equal(t, 200, w.Code)
		require.NotContains(t, w.Body.String(), "ca_private_fixture")
		return w.Body.String()
	}
	const q = "connection=linear-team"
	require.NotContains(t, page(q), "data-connection-draft")
	second := doJSON(t, ro, http.MethodGet, "/connections?provider=vendor%3Awork", nil)
	require.Contains(t, second.Body.String(), `name="name" value="Linear 2"`)
	_, err := ro.cfg.Connections.Grant(ctx, 1, id, connectors.GrantRequest{ConnectionID: "linear-team"})
	require.NoError(t, err)
	require.NotContains(t, page(q), "data-connection-draft")
	directory := doJSON(t, ro, http.MethodGet, "/connections?artifact="+id, nil)
	require.Contains(t, directory.Body.String(), "Needs permission")
	require.NotContains(t, directory.Body.String(), "?modify=1")
	require.NoError(t, st.SetOriginDecision(ctx, 1, id, "https://api.linear.app", store.DecisionAllow, "test"))
	require.Contains(t, page(q), `data-connection-draft="Use my Linear connection to "`)
	for _, query := range []string{"connection=evil", q + "&build=1", q + "&conversation=old"} {
		require.NotContains(t, page(query), "data-connection-draft")
	}
	require.NoError(t, st.MarkVendorConnectionReconnect(ctx, 1, "linear-team"))
	require.NotContains(t, page(q), "data-connection-draft")
	ro.cfg.Agent = nil
	require.NotContains(t, doJSON(t, ro, http.MethodGet, "/connections?artifact="+id, nil).Body.String(), "?modify=1")
}

func TestConnectionsToChatBrowser(t *testing.T) {
	ro, id := newConnectionDirectory(t)
	app := httptest.NewServer(ro)
	defer app.Close()
	ro.cfg.AppOrigin = app.URL
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	tab, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(tab, 80*time.Second)
	defer cancel()
	run := func(actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, actions...))
	}
	wait := func(js string) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(8*time.Second))), js)
	}
	click := func(selector string) {
		t.Helper()
		_, err := chromedp.RunResponse(ctx, chromedp.Click(chromedp.CSS(selector)))
		require.NoError(t, err)
	}
	for _, width := range []int64{1280, 390, 320} {
		scheme := "light"
		if width == 390 {
			scheme = "dark"
		}
		_, err = chromedp.Call(ctx, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: scheme}}})
		require.NoError(t, err)
		capture := func(step string) {
			t.Helper()
			wait(`document.documentElement.scrollWidth <= innerWidth && document.getAnimations().length === 0 && [...document.querySelectorAll('.connection-icon img')].every(i=>i.naturalWidth>0)`)
			if dir := os.Getenv("EXHIBIT_REVIEW_DIR"); dir != "" {
				require.NoError(t, os.MkdirAll(dir, 0755))
				run(chromedp.Evaluate[chromedp.Void](`document.fonts.ready`, chromedp.EvalAwaitPromise))
				shot, err := chromedp.Run(ctx, chromedp.CaptureScreenshot())
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%d.png", step, width)), shot, 0644))
			}
		}
		run(chromedp.EmulateViewport(width, 900), chromedp.Navigate(app.URL+"/connections"))
		wait(`document.querySelectorAll('.connect-row').length === 9 && document.querySelector('.connection-details img').src.includes('linear-icon.svg')`)
		capture("apps")
		run(chromedp.SendKeys(chromedp.CSS(`.connect-search input`), "slack"))
		wait(`document.querySelectorAll('.connect-row:not([hidden])').length === 1`)
		click(`a[aria-label="Connect Slack"]`)
		wait(`document.querySelector('#connection-name')?.value === "Slack"`)
		capture("signin")
		run(chromedp.Navigate(app.URL + "/connections?artifact=" + id))
		wait(`!!document.querySelector('[aria-label="Link Linear to Team planner"]')`)
		capture("artifact")
		click(`[aria-label="Link Linear to Team planner"]`)
		wait(`!!document.querySelector('.grant-form')`)
		capture("review")
		grants, err := ro.cfg.Connections.Grants(ctx, 1, id)
		require.NoError(t, err)
		require.Empty(t, grants)
		if width == 390 {
			run(chromedp.Click(chromedp.CSS(`[name="approve_origins"]`)))
		}
		click(".grant-form button")
		if width == 390 {
			// Linking without site permission must not offer a broken chat handoff.
			wait(`document.getAnimations().length === 0 && document.querySelector('.grant-form button')?.innerText === "Allow access" && !document.querySelector('a[href*="modify=1"]')`)
			capture("permission")
			click(".grant-form button")
		}
		wait(`!!document.querySelector('a[href*="modify=1"]')`)
		capture("linked")
		click(`a[href*="modify=1"]`)
		wait(`document.querySelector('#modify-mode')?.dataset.surface === 'conversation' && document.activeElement.id === 'modify-reply-text' && document.activeElement.value === 'Use my Linear connection to ' && !location.search`)
		wait(`document.querySelector('#messages').childElementCount === 0 && document.querySelector('.modify-connection-start').innerText.includes("Show my open tasks")`)
		capture("chat")
		run(chromedp.Navigate(app.URL + "/connections?artifact=" + id))
		wait(`!!document.querySelector('.connection-grant')`)
		capture("linked-list")
		if width == 320 {
			run(chromedp.Navigate(app.URL + "/connections?artifact=" + id + "&connection=linear-team"))
			wait(`document.getAnimations().length === 0 && !!document.querySelector('#connection-access [data-action="connections#ungrant"]')`)
			click(`[data-action="connections#ungrant"]`)
			wait(`!location.search.includes('connection=') && !!document.querySelector('a[href="/artifacts/` + id + `"]')`)
		} else {
			run(chromedp.Click(chromedp.CSS(".connection-grant summary")), chromedp.Click(chromedp.CSS(`[data-action="connections#ungrant"]`)))
		}
		wait(`!document.querySelector('.connection-grant') && !!document.querySelector('[aria-label="Link Linear to Team planner"]')`)
		require.NoError(t, ro.cfg.Store.DeleteOriginDecision(ctx, 1, id, "https://api.linear.app"))
	}
}
