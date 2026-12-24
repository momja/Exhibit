package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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

// Two independent origins, ordinary local sign-in, two accounts and a mock
// credential broker. Only the relay can send the selected test credential.
type briefingFixture struct {
	ro       *Router
	grant    issuedAgentGrant
	ai       *fakeInferenceRuntime
	origin   string
	meetings atomic.Int32
	broker   atomic.Int32
}

func newBriefingFixture(t *testing.T) *briefingFixture {
	t.Helper()
	f := &briefingFixture{}
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/connections/private-work":
			f.broker.Add(1)
			fmt.Fprint(w, `{"connection_id":"private-work","provider_config_key":"calendar","tags":{"jigsmith_owner":"briefing:exhibit:1"},"end_user":{"id":"briefing:exhibit:1"},"credentials":{"type":"OAUTH2","access_token":"fixture-work-key"}}`)
		case "/events":
			if r.Header.Get("Authorization") != "Bearer fixture-work-key" {
				t.Error("calendar request without selected account")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			f.meetings.Add(1)
			fmt.Fprint(w, `{"title":"Design review","time":"10:30"}`)
		default:
			t.Errorf("unexpected provider path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(provider.Close)
	f.origin = provider.URL
	app, render := httptest.NewUnstartedServer(nil), httptest.NewUnstartedServer(nil)
	ro, db := newLoginTestRouter(t, nil, newTestCredential(t, testUsername, testPassword), func(c *Config) {
		c.MCPURL = "https://agents.example.test/mcp"
		c.AppOrigin = "http://" + app.Listener.Addr().String()
		c.RenderOrigin = "http://" + render.Listener.Addr().String()
		c.Relay = RelayConfig{Enabled: true, GateFactory: egress.NewForTests}
		c.Connections = connectors.New(connectors.Config{
			Store: c.Store.(*store.SQLiteStore), Box: c.Secrets, VendorEnabled: true,
			GateFactory: func(sites []string) (*egress.Gate, error) { return egress.NewForTests(sites, egress.Limits{}) },
			Vendor: connectors.VendorConfig{
				SecretKey: "fixture-operator-key", UserNamespace: "briefing", BaseURL: provider.URL,
				Providers: map[string]connectors.VendorProvider{
					"calendar": {Name: "Team Calendar", Toolkit: "googlecalendar", Origins: []string{provider.URL}},
					"tasks":    {Name: "Tasks", Toolkit: "todoist", Origins: []string{"https://tasks.example.test"}},
				},
			},
		})
	})
	f.ro = ro
	f.ai = withPlatformInference(t, ro)
	cookie := runLocalLogin(t, ro)
	session, err := db.GetSession(t.Context(), cookie.Value)
	require.NoError(t, err)
	require.Equal(t, int64(1), session.UserID)
	f.grant = decodeIssuedAgentGrant(t, doWithCookie(t, ro, http.MethodPost, "/api/agent-grants", cookie, map[string]string{"label": "Calendar assistant"}))
	for _, account := range []string{"Personal", "Work"} {
		id := strings.ToLower(account)
		seedSavedConnection(t, ro, store.ConnectionRecord{
			ID: id, OwnerID: 1, Name: account, Kind: "vendor", Provider: "calendar", Engine: "nango", ExternalRef: "private-" + id,
			RecipeJSON: fmt.Sprintf(`{"origins":[%[1]q],"header":"Authorization","scheme":"Bearer ","vendor_provider":"calendar","vendor_spec":{"engine":"nango","toolkit":"googlecalendar","origins":[%[1]q]}}`, provider.URL),
		}, `{"vendor_connection_id":"private-`+id+`"}`)
	}
	app.Config.Handler = ro
	render.Config.Handler = ro.RenderHandler(testRenderStore(ro))
	app.Start()
	render.Start()
	t.Cleanup(func() { app.CloseClientConnections(); app.Close(); render.Close() })
	return f
}

func (f *briefingFixture) manifest(tasks bool) map[string]any {
	services := []map[string]string{{"provider": "calendar", "reason": "Show upcoming meetings from your calendar."}}
	if tasks {
		services = append(services, map[string]string{"provider": "tasks", "reason": "Show tasks due today."})
	}
	return map[string]any{"connections": services, "ai": map[string]any{"reason": "Summarize the meeting you choose.", "optional": true}}
}

func (f *briefingFixture) body() string {
	return strings.ReplaceAll(`<!doctype html><html class="jigsmith-ui-v1"><head><meta name="viewport" content="width=device-width,initial-scale=1">
<style>body{background:var(--ex-surface);color:var(--ex-ink);font-family:var(--ex-font-body);margin:0}
main{max-width:36rem;margin:10vh auto;padding:1.5rem}h1{font-size:2rem}article{border-block:1px solid currentColor;padding:1.25rem 0;margin:1.5rem 0}
button{background:var(--ex-accent);color:var(--ex-on-accent);font:600 0.9rem var(--ex-font-body);padding:0 1.25rem;min-height:44px;border-radius:0.5rem;border:0;cursor:pointer}
button:disabled{opacity:.6}time{display:block;color:var(--ex-accent);font-weight:bold}input{display:block;width:100%;margin:0.5rem 0 1rem;box-sizing:border-box}</style></head>
<body><main><h1>Morning briefing</h1><article><time></time><h2 id="events">Connect your calendar</h2><button id="sync">Refresh</button></article>
<label>Meeting notes<input id="notes"></label><button id="summary" disabled>Summarize meeting</button><p id="answer"></p></main>
<script>
async function refresh() {
 const links=await window.jigsmith.connections.list();
 if(!links.some(c=>c.provider==='calendar' && c.status==='active' && c.origins.includes('CALENDAR_SITE'))) return;
 const response=await fetch('CALENDAR_SITE/events');
 if(!response.ok) return;
 const meeting=await response.json();
 document.querySelector('time').textContent=meeting.time;
 document.querySelector('#events').textContent=meeting.title;
}
document.querySelector('#sync').onclick=refresh;
refresh().catch(()=>{});
window.jigsmith.ai.available().then(a=>{document.querySelector('#summary').disabled=!a.complete;document.body.dataset.checked='yes'});
document.querySelector('#summary').onclick=async()=>{
 try{const result=await window.jigsmith.ai.complete({prompt:document.querySelector('#events').textContent}); document.querySelector('#answer').textContent=JSON.stringify(result)}
 catch{document.querySelector('#answer').textContent='Unavailable'}
};
</script></body></html>`, "CALENDAR_SITE", f.origin)
}

func TestMCPBriefingJourneyBrowser(t *testing.T) {
	f := newBriefingFixture(t)
	h := streamArtifactClient(t, f.ro, f.grant.Token, "complete")
	call := func(tool string, args map[string]any) string {
		t.Helper()
		out, failed := h.call(t, tool, args)
		require.False(t, failed, out)
		for _, private := range []string{"fixture-work-key", "private-work", "fixture-operator-key", f.grant.Token, "Personal"} {
			require.NotContains(t, out, private)
		}
		return out
	}
	require.Contains(t, call("list_connections", nil), `"saved":true`)
	body := f.body()
	raw := call("create_artifact", map[string]any{"title": "Morning briefing", "body": body, "setup": f.manifest(false)})
	var result struct {
		ID  string
		URL string `json:"artifact_url"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &result))
	require.Equal(t, f.ro.cfg.AppOrigin+"/artifacts/"+result.ID, result.URL)
	require.Contains(t, raw, "[Open in Jigsmith]("+result.URL+")")
	require.NoError(t, h.session.Close())

	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	tab, closeTab, err := browser.Tab(t.Context())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(tab, 120*time.Second)
	defer cancel()
	b := connectionBrowser{t, ctx}
	wait := func(js string) {
		t.Helper()
		if err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(10*time.Second))); err != nil {
			page, _ := chromedp.Run(ctx, chromedp.Evaluate[string](`location.pathname+" "+document.body?.innerText`))
			t.Fatalf("waiting for %s: %v; page %s", js, err, page)
		}
	}
	follow := func(selector string) { t.Helper(); followConnectionStep(t, ctx, selector) }
	allow := func(kind string) {
		t.Helper()
		wait(`document.readyState === 'complete' && !document.activeViewTransition && !!document.querySelector('#access-review [data-decision=allow]:enabled')`)
		b.run(chromedp.Evaluate[chromedp.Void](`document.fonts.ready`, chromedp.EvalAwaitPromise),
			chromedp.Click(chromedp.CSS(`#access-review [data-kind="`+kind+`"] [data-decision="allow"]`)))
		wait(`!!document.querySelector('#access-review [data-kind="` + kind + `"][data-status=approved]') && !document.querySelector('#access-review button:disabled')`)
	}
	b.viewport(1280)
	b.run(chromedp.Navigate(result.URL))
	wait(`location.pathname==='/auth/login' && !!document.getElementById('username')`)
	b.run(chromedp.SetValue(chromedp.CSS("#username"), testUsername), chromedp.SetValue(chromedp.CSS("#password"), testPassword))
	follow("form .login-submit")
	const opened = `document.getElementById('access-review')?.open === true`
	waitForLogo := func(file string) {
		t.Helper()
		wait(`document.querySelector('#access-review [data-kind=connection]:not([hidden]) .connection-icon img[src$="/` + file + `"]')?.naturalWidth > 0`)
	}
	wait(opened + ` && !document.querySelector('#access-review [data-new]')`)
	waitForLogo("google-calendar-2020.svg")
	wait(`!document.getElementById('live-artifact-frame').hasAttribute('src') && document.activeElement.id==='access-title'`)
	for _, width := range []int64{1280, 390, 320} {
		b.viewport(width)
		wait(`document.querySelector('#access-review .modal-body').scrollWidth<=document.querySelector('#access-review .modal-body').clientWidth && document.documentElement.scrollWidth<=innerWidth`)
		b.capture("briefing-review", width)
	}
	require.Zero(t, f.ai.calls())
	require.Zero(t, f.broker.Load())
	require.Zero(t, f.meetings.Load())
	b.viewport(1280)
	// The owner can choose an account in the request itself. Selecting one
	// goes straight to confirmation and cannot grant anything on its own.
	wait(`document.querySelectorAll('#access-review .connection-choice a').length === 2 &&
		!!document.querySelector('#access-review [aria-label="Review Personal"]') &&
		!document.querySelector('#access-review [data-kind="connection"] [data-decision="allow"]')`)
	follow(`#access-review [aria-label="Review Work"]`)
	// The review updates its own history entry before leaving. Wait for
	// the next document before evaluating anything in its JS context.
	b.run(chromedp.WaitVisible(chromedp.CSS(".grant-form")))
	wait(`document.querySelector('.grant-form input[name=connection]')?.value === 'work' &&
		!document.querySelector('.grant-form [name=approve_origins]')`)
	grants, err := f.ro.cfg.Connections.Grants(ctx, defaultOwnerID, result.ID)
	require.NoError(t, err)
	require.Empty(t, grants, "choosing an account should only open the confirmation form")
	require.Zero(t, f.meetings.Load())
	follow(".grant-form button")
	wait(opened + ` && !!document.querySelector('[data-kind=connection][data-status=approved]')`)
	waitForLogo("google-calendar-2020.svg")
	require.Zero(t, f.meetings.Load())
	allow("site")
	require.Zero(t, f.meetings.Load())
	allow("relay")
	require.Zero(t, f.meetings.Load())
	b.run(chromedp.Click(chromedp.CSS(`[data-access-review-target="done"]`)), chromedp.WaitVisible(chromedp.CSS("#live-artifact-frame[src]")))
	wait(`!document.querySelector('#access-review').open && !!document.querySelector('#live-artifact-frame').getAttribute('src')`)
	waitMeeting := func() {
		t.Helper()
		waitInArtifactFrame(t, ctx, `document.querySelector('#events')?.textContent==='Design review' && document.body.dataset.checked==='yes'`)
	}
	waitMeeting()
	require.Positive(t, f.meetings.Load())
	require.Zero(t, f.ai.calls())
	// Verify computed styles on actual elements. A marker with fixed colors
	// must not be counted as a successful theme switch.
	palette := func() []string {
		t.Helper()
		paint, err := chromedp.Run(ctx, chromedp.Poll[[]string](`(() => {
			const button = document.querySelector('#sync');
			if(!button) return false;
			const body = getComputedStyle(document.body);
			return [body.backgroundColor, body.color, getComputedStyle(button).backgroundColor];
		})()`, chromedp.WithPollingInFrame(liveArtifactFrame(t, ctx))))
		require.NoError(t, err)
		require.Len(t, paint, 3)
		return paint
	}
	pick := func(theme string) {
		t.Helper()
		b.run(chromedp.Navigate(result.URL+"/edit"), chromedp.Click(chromedp.CSS(`[data-settings-row="presentation-panel"]`)))
		wait(`!!document.querySelector('#artifact-themes input[value=` + theme + `]')`)
		b.run(chromedp.Evaluate[chromedp.Void](`document.querySelector('#artifact-themes input[value=` + theme + `]').click()`))
		wait(`!document.querySelector('[data-save-editor]').disabled`)
		b.run(chromedp.Click(chromedp.CSS("[data-save-editor]")))
		wait(`document.documentElement.dataset.galleryTheme==='` + theme + `' && document.querySelector('[data-save-editor]').disabled && document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
		b.run(chromedp.Navigate(result.URL))
		waitMeeting()
		wait(`document.documentElement.dataset.galleryTheme==='` + theme + `' && !document.querySelector('dialog[open]')`)
	}
	themes := func(step string) {
		t.Helper()
		b.viewport(1280)
		light := palette()
		b.capture("briefing-"+step+"-folio", 1280)
		b.viewport(390)
		dark := palette()
		pick("grove")
		green := palette()
		b.capture("briefing-"+step+"-grove", 390)
		b.viewport(1280)
		day := palette()
		for i := range light {
			require.NotEqual(t, light[i], dark[i])
			require.NotEqual(t, light[i], day[i])
			require.NotEqual(t, dark[i], green[i])
		}
		pick("folio")
		require.Equal(t, light, palette())
	}
	themes("create")
	b.run(chromedp.Navigate(result.URL))
	waitMeeting()
	wait(`!document.querySelector('dialog[open]')`)
	b.run(chromedp.Click(chromedp.CSS("#pip-more")), chromedp.Click(chromedp.CSS("#review-access-open")))
	wait(opened + ` && !!document.querySelector('[data-kind=ai][data-status=deferred]')`)
	allow("ai")
	b.run(chromedp.Click(chromedp.CSS("[data-access-review-target=done]")))
	wait(`!document.getElementById('access-review').open && !document.querySelector('[data-access-review-target=notice]').hidden`)
	b.run(chromedp.Navigate(result.URL))
	waitMeeting()
	frame := liveArtifactFrame(t, ctx)
	b.run(chromedp.Poll[chromedp.Void](`(document.querySelector('#summary').click(), true)`, chromedp.WithPollingInFrame(frame)),
		chromedp.Poll[chromedp.Void](`document.querySelector('#answer').textContent.includes('a summary')`, chromedp.WithPollingInFrame(frame)))
	require.Equal(t, 1, f.ai.calls())

	// The next agent session reads before editing. The live tab must
	// retain its input, receive an update and keep its old source policy.
	b.run(chromedp.Poll[chromedp.Void](`(document.querySelector('#notes').value='Draft notes',true)`, chromedp.WithPollingInFrame(frame)))
	h = streamArtifactClient(t, f.ro, f.grant.Token, "complete")
	h.id = result.ID
	require.Contains(t, call("get_artifact", nil), result.URL)
	require.Contains(t, call("list_connections", map[string]any{"artifact_id": result.ID}), `"relay_allowed":true`)
	before, after := "</main>", `<aside>Connect Tasks to see deadlines.</aside></main>`
	edit := call("edit_artifact", map[string]any{"edits": []map[string]string{{"oldText": before, "newText": after}}, "setup": f.manifest(true)})
	require.Contains(t, edit, result.URL)
	require.Contains(t, edit, `"theme_marker":true`)
	wait(`!document.querySelector('[data-access-review-target=notice]').hidden`)
	b.run(chromedp.Poll[chromedp.Void](`document.querySelector('#notes').value==='Draft notes'`, chromedp.WithPollingInFrame(frame)),
		chromedp.Poll[chromedp.Void](`(document.querySelector('#summary').click(), true)`, chromedp.WithPollingInFrame(frame)),
		chromedp.Poll[chromedp.Void](`document.querySelector('#answer').textContent==='Unavailable'`, chromedp.WithPollingInFrame(frame)))
	require.Equal(t, 1, f.ai.calls(), "prior version may not spend a new approval")
	b.run(chromedp.Navigate(result.URL))
	wait(opened + ` && !document.querySelector('#access-review [data-new]') && !document.activeViewTransition && document.querySelectorAll('#access-review [data-kind]:not([hidden])').length===2 &&
	    document.querySelector('#access-review [data-kind=connection]:not([hidden])').textContent.includes('Tasks') &&
		document.querySelector('#access-review [data-kind=site]:not([hidden])').textContent.includes('tasks.example.test')`)
	waitForLogo("todoist.svg")
	b.capture("briefing-edit", 1280)
	b.run(chromedp.Click(chromedp.CSS("[data-access-review-target=later]")))
	wait(`!!document.querySelector('#live-artifact-frame[src]') && !document.querySelector('dialog[open]')`)
	waitMeeting()
	themes("edit")
	rewritten := strings.Replace(strings.Replace(body, before, after, 1), "Morning briefing", "Daily briefing", 1)
	rewrite := call("write_artifact", map[string]any{"body": rewritten, "setup": f.manifest(true)})
	require.Contains(t, rewrite, result.URL)
	require.Contains(t, rewrite, `"theme_marker":true`)
	require.Contains(t, rewrite, `"needs_review":false`)
	require.NoError(t, h.session.Close())
	b.run(chromedp.Navigate(result.URL))
	waitMeeting()
	wait(`!document.querySelector('dialog[open]')`)
	themes("rewrite")
	require.Equal(t, 1, f.ai.calls())

	// Reviewing Tasks must leave approved AI usable by the running briefing.
	b.run(chromedp.Click(chromedp.CSS("#pip-more")), chromedp.Click(chromedp.CSS("#review-access-open")))
	const taskSite = `#access-review [data-origin="https://tasks.example.test"]`
	wait(opened + ` && document.querySelector('` + taskSite + ` [data-decision=allow]:enabled')`)
	answer, err := chromedp.Run(ctx, chromedp.PollFunction[string](`async () => {
		const ai = window.jigsmith.ai;
		if (!(await ai.available()).complete) return 'unavailable';
		return ai.complete({prompt: 'Summarize the meeting'}).then(JSON.stringify, e => e.code);
	}`, chromedp.WithPollingInFrame(liveArtifactFrame(t, ctx))))
	require.NoError(t, err)
	require.Contains(t, answer, "a summary")
	require.Equal(t, 2, f.ai.calls())
	wait(opened + ` && !document.getElementById('ai-modal').open`)

	// A first request after manual approval still hits the running frame's
	// original CSP. Keep the refresh notice instead of asking a second time.
	b.run(chromedp.Click(chromedp.CSS(taskSite + " [data-decision=allow]")))
	wait(`document.querySelector('` + taskSite + `[data-status=approved]') && !document.querySelector('#access-review button:disabled')`)
	b.run(chromedp.Click(chromedp.CSS("[data-access-review-target=done]")))
	wait(`!document.querySelector('dialog[open]') && !document.querySelector('[data-access-review-target=notice]').hidden`)
	b.run(chromedp.Evaluate[chromedp.Void](`window.addEventListener('message', e => {
		if (e.data?.__avNetwork && e.data.origin === 'https://tasks.example.test') window.tasksBlocked = true;
	})`), chromedp.Poll[chromedp.Void](`((new Image()).src='https://tasks.example.test/icon', true)`,
		chromedp.WithPollingInFrame(liveArtifactFrame(t, ctx))))
	wait(`window.tasksBlocked && !document.querySelector('dialog[open]') && !document.querySelector('[data-access-review-target=refresh]').hidden`)

	// Revoking server requests elsewhere leaves an approved row on this
	// page. Only Review access can ask again for that declared permission.
	b.run(chromedp.Navigate(result.URL))
	waitMeeting()
	wait(`!!document.querySelector('#access-review [data-kind=relay][data-status=approved]') && !document.querySelector('dialog[open]')`)
	calls := f.meetings.Load()
	require.NoError(t, f.ro.cfg.Store.(store.RelayStore).SetRelayGrant(ctx, defaultOwnerID, result.ID, store.RelayGrant{}))
	b.run(chromedp.Poll[chromedp.Void](fmt.Sprintf(`(fetch(%q).catch(() => window.relayRefused = true), true)`, f.origin+"/events"),
		chromedp.WithPollingInFrame(liveArtifactFrame(t, ctx))))
	waitInArtifactFrame(t, ctx, `window.relayRefused`)
	wait(`!document.querySelector('dialog[open]')`)
	require.Equal(t, calls, f.meetings.Load())
}

func liveArtifactFrame(t *testing.T, ctx context.Context) *chromedp.Node {
	t.Helper()
	nodes, err := chromedp.Run(ctx, chromedp.Nodes(chromedp.CSS("#live-artifact-frame"), chromedp.AtLeast(1)))
	require.NoError(t, err)
	return nodes[0]
}

// The initial about:blank and a subsequent render can exchange execution
// contexts while the first poll is in flight. Reacquire the live frame.
func waitInArtifactFrame(t *testing.T, ctx context.Context, js string) {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	for {
		frame := liveArtifactFrame(t, ctx)
		err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingInFrame(frame), chromedp.WithPollingTimeout(time.Second)))
		if err == nil {
			return
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			t.Fatalf("waiting for %s in artifact: %v", js, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
