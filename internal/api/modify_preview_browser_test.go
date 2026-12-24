package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/portableui"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// Exercise both ways a settled edit reaches the live preview. The agent
// transport is scripted, but the two origins, grants, render and bridges are
// real. In particular, a new tab would issue another detail request even if
// the original page appeared unchanged.
func TestModifyPreviewRefreshBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	t.Run("desktop", func(t *testing.T) {
		checkModifyPreviewRefresh(t, browser, 1080, 760, "#modify-conversation-open")
	})
	t.Run("phone", func(t *testing.T) {
		checkModifyPreviewRefresh(t, browser, 390, 844, "#modify-grabber")
	})
}

func checkModifyPreviewRefresh(t *testing.T, browser *chromium.Browser, width, height int64, openConversation string) {
	ro := newTestRouter(t)
	enablePlatformMode(ro)
	ro.cfg.Agent = &agent.Manager{}
	ro.cfg.Relay.Enabled = true
	ro.cfg.Connections = connectors.New(connectors.Config{CustomEnabled: true, Store: ro.cfg.Store.(*store.SQLiteStore), Box: ro.cfg.Secrets})
	body := func(title, class string) string {
		return `<!doctype html><html><head><style>
			body { background:#eff7f2; color:#183d31; padding:7vw; font:22px system-ui; }
			h1 { font-size:7vw; margin:.3em 0 } strong { font-size:10vw }
			</style></head><body class="` + class + `">Activity<h1>` + title + `</h1><strong>42 km</strong><script>
			const prior = window.name;
			window.name = 'private';
			const title = document.querySelector('h1').textContent;
			localStorage.setItem('loaded', title);
			window.jigsmith.connections.list().then(accounts => {
				parent.postMessage({testTitle: title, prior, count: accounts.length}, '*');
			});
			</script></body></html>`
	}
	// Source edits can remove and restore theme support without a top-level
	// navigation. The saved override must only apply to compatible previews.
	require.NoError(t, ro.cfg.Store.SetLibraryLook(t.Context(), 1, store.LookGrove))
	id := createArtifact(t, ro, map[string]any{"title": "Activity", "body": body("Distance", "jigsmith-ui-v1")})
	patchArtifact(t, ro, id, map[string]any{"look": store.LookNightshade})
	account, err := ro.cfg.Connections.Create(t.Context(), 1, connectors.CreateRequest{
		Name: "Activity", Recipe: "bearer", Origin: "https://activity.example.test", Secret: "fixture",
	}, connectors.UnlimitedLimits())
	require.NoError(t, err)
	_, err = ro.cfg.Connections.Grant(t.Context(), 1, id, connectors.GrantRequest{ConnectionID: account.ID})
	require.NoError(t, err)

	handler, events := agentBrowserStream(ro, "preview-session")
	var pages, sessions, streams atomic.Int32
	prompts := make(chan string, 3)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/artifacts/" + id:
			pages.Add(1)
		case "/api/agent/sessions":
			if r.Method == http.MethodPost {
				sessions.Add(1)
			}
		case "/api/agent/sessions/preview-session/events":
			streams.Add(1)
		case "/api/agent/sessions/preview-session/prompt":
			prompts <- readBodyKeep(r)
		}
		r.Header.Set("Authorization", authHeader())
		handler.ServeHTTP(w, r)
	}))
	defer app.Close()
	defer app.CloseClientConnections()
	renderMux := http.NewServeMux()
	render := httptest.NewServer(renderMux)
	defer render.Close()
	ro.cfg.AppOrigin, ro.cfg.RenderOrigin = app.URL, render.URL
	var holdNext atomic.Bool
	release := make(chan struct{})
	renderer := ro.RenderHandler(testRenderStore(ro))
	renderMux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if holdNext.Swap(false) {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		renderer.ServeHTTP(w, r)
	})

	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	run := func(actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, actions...))
	}
	eval := func(js string) {
		t.Helper()
		run(chromedp.Evaluate[chromedp.Void](js))
	}
	wait := func(js string) {
		t.Helper()
		if err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(8*time.Second))); err != nil {
			detail, _ := chromedp.Run(ctx, chromedp.Evaluate[string](`JSON.stringify({
				mode: document.querySelector('#modify-mode').dataset,
				result: window.result, rendered: window.rendered,
				length: document.querySelector('#messages').textContent.length,
				focus: document.activeElement?.id, draft: document.querySelector('#modify-reply-text').value,
				scroll: ['.modify-transcript', '#messages'].map(selector => {
					const e = document.querySelector(selector);
					return [e.scrollTop, e.clientHeight, e.scrollHeight];
				})})`))
			t.Fatalf("waiting for %s: %v\n%s", js, err, detail)
		}
	}
	turn := func(text string) {
		t.Helper()
		select {
		case prompt := <-prompts:
			require.Contains(t, prompt, text)
		case <-time.After(5 * time.Second):
			t.Fatal("prompt did not reach the live session")
		}
		events <- []byte(fmt.Sprintf(`{"type":"message_end","message":{"role":"user","content":%q}}`, text))
		events <- []byte(`{"type":"agent_start"}`)
	}
	save := func(title, class string) {
		t.Helper()
		patchArtifact(t, ro, id, map[string]any{"body": body(title, class)})
		events <- []byte(fmt.Sprintf(`{"type":"jigsmith_artifact_saved","artifactId":%q,"action":"updated"}`, id))
		events <- []byte(`{"type":"agent_settled"}`)
	}
	checkTheme := func(look string) {
		t.Helper()
		chrome := portableui.Chrome(look)
		wait(fmt.Sprintf(`document.documentElement.dataset.galleryTheme === %q &&
			document.querySelector('meta[name="theme-color"][media*="light"]').content === %q &&
			document.querySelector('meta[name="theme-color"][media*="dark"]').content === %q`, look, chrome.Light, chrome.Dark))
	}
	checkPreview := func(title string) {
		t.Helper()
		wait(fmt.Sprintf(`window.result === 'requested' && window.rendered?.testTitle === %q`, title))
		wait(`window.rendered.count === 1 && window.rendered.prior === '' &&
			before.frame === document.querySelector('#live-artifact-frame') &&
			before.child !== before.frame.contentWindow && before.policy !== document.body.dataset.relayHostPolicyValue &&
			before.url === location.href && before.historyLength === history.length &&
			!document.querySelector('#modify-mode').dataset.modifyReloadSession`)
		require.Eventually(t, func() bool {
			state, err := ro.cfg.Store.GetStateAsViewer(ctx, 1, id)
			return err == nil && state["loaded"] == title
		}, 3*time.Second, 20*time.Millisecond)
		require.EqualValues(t, 1, pages.Load())
		require.EqualValues(t, 1, streams.Load())
		require.EqualValues(t, 1, sessions.Load())
	}

	run(chromedp.EmulateViewport(width, height), chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"))
	wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify'`)
	checkTheme(store.LookNightshade)
	require.Eventually(t, func() bool {
		state, err := ro.cfg.Store.GetStateAsViewer(ctx, 1, id)
		return err == nil && state["loaded"] == "Distance"
	}, 5*time.Second, 20*time.Millisecond)
	eval(`window.snapshot = () => {
		const frame = document.querySelector('#live-artifact-frame');
		window.before = {frame, child: frame.contentWindow, policy: document.body.dataset.relayHostPolicyValue,
			url: location.href, historyLength: history.length};
		window.result = null;
	};
	document.addEventListener('jigsmith:modify-preview-request', e => {
		if (e.detail.kind === 'source') e.detail.response.then(answer => window.result = answer);
	});
	window.addEventListener('message', e => {
		if (e.source === document.querySelector('#live-artifact-frame')?.contentWindow && e.data?.testTitle) window.rendered = e.data;
	});
	const field = document.querySelector('#modify-request');
	field.value = 'Show the weekly total';
	field.dispatchEvent(new Event('input', {bubbles: true}));
	document.querySelector('#modify-send').click();`)
	turn("Show the weekly total")
	wait(`new URLSearchParams(location.search).get('saved_session') === 'preview-session'`)
	run(chromedp.Click(chromedp.CSS(openConversation)))
	wait(`document.querySelector('#modify-mode').dataset.surface === 'conversation'`)
	events <- markdownWireEvent("text_end", "## Weekly activity\n\n"+strings.Repeat("Your walks and runs are included in the weekly distance.\n\n", 40), 0)
	wait(`document.querySelector('.modify-transcript').scrollHeight > 1000`)
	run(chromedp.SendKeys(chromedp.CSS("#modify-reply-text"), "Add a date"))
	eval(`snapshot();
		before.input = document.querySelector('#modify-reply-text');
		before.scroll = document.querySelector('.modify-transcript');
		before.scroll.scrollTop = 180;`)
	save("This week", "")
	checkPreview("This week")
	checkTheme(store.LookGrove)
	wait(`before.scroll.scrollTop === 180 && document.activeElement === before.input &&
		before.input.value === 'Add a date' && before.input.selectionStart === 10`)
	// A late message queued by the previous document must not spend the new
	// policy. Then send the draft through the same live session.
	eval(`window.dispatchEvent(new MessageEvent('message', {source: before.child,
		data: {__avState: true, artifactId: ID, document: 'previous', op: 'set', key: 'stale', value: 'replayed'}}));`)
	run(chromedp.KeyEvent(kb.Enter))
	turn("Add a date")
	run(chromedp.Click(chromedp.CSS("#modify-conversation-close")))
	wait(`document.querySelector('#modify-mode').dataset.intent === 'use'`)
	eval(`snapshot()`)
	save("Week of May 4", "jigsmith-ui-v1")
	wait(`!document.querySelector('#modify-load-update').hidden && document.querySelector('#modify-load-update').textContent === 'Load update' &&
		before.child === before.frame.contentWindow && window.result === null`)
	// Even a slow render must leave the conversation usable. Open it again
	// while the new document is still waiting for its first byte.
	holdNext.Store(true)
	run(chromedp.Click(chromedp.CSS("#modify-load-update")))
	wait(`before.child !== before.frame.contentWindow && window.result === null`)
	checkTheme(store.LookGrove) // The replacement has not confirmed its version yet.
	run(chromedp.Click(chromedp.CSS("#modify-view-changes")))
	wait(`document.querySelector('#modify-mode').dataset.surface === 'conversation'`)
	run(chromedp.SendKeys(chromedp.CSS("#modify-reply-text"), "Show the daily average"), chromedp.KeyEvent(kb.Enter))
	turn("Show the daily average")
	close(release)
	checkPreview("Week of May 4")
	checkTheme(store.LookNightshade)
	events <- []byte(`{"type":"agent_settled"}`)
	state, err := ro.cfg.Store.GetStateAsViewer(ctx, 1, id)
	require.NoError(t, err)
	require.NotContains(t, state, "stale")
}
