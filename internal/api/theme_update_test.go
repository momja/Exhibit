package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/agentscope"
	"github.com/stretchr/testify/require"
)

func TestThemeUpdateRequiresAnUnmarkedArtifact(t *testing.T) {
	ro := newTestRouter(t)
	for _, tc := range []struct {
		body       string
		compatible bool
		status     int
	}{
		{`<h1>Weather</h1><style>.jigsmith-ui-v1{}</style>`, false, http.StatusServiceUnavailable},
		{`<main class="custom jigsmith-ui-v1">Weather</main>`, true, http.StatusConflict},
	} {
		id := createArtifact(t, ro, map[string]any{"title": "Weather", "body": tc.body})
		page := getPage(t, ro, "/artifacts/"+id+"/edit")
		if tc.compatible {
			require.Contains(t, page, `id="artifact-themes"`)
			require.NotContains(t, page, "> Add theme support</button>")
		} else {
			require.NotContains(t, page, `name="artifact-look"`)
			require.NotContains(t, page, `id="artifact-themes"`)
			require.Contains(t, page, "> Add theme support</button>")
			require.Contains(t, page, `data-theme-update-target="hint">The agent is unavailable.`)
		}
		require.Equal(t, tc.status, doJSON(t, ro, "POST", "/api/artifacts/"+id+"/themes/update", nil).Code)
		require.Equal(t, tc.body, artifactBody(t, ro, id))
	}
	require.Equal(t, http.StatusNotFound, doJSON(t, ro, "POST", "/api/artifacts/missing/themes/update", nil).Code)
}

func TestThemeUpdateGrantOnlyEditsBoundSource(t *testing.T) {
	ro, registry := newScopedTestRouter(t)
	id := createArtifact(t, ro, map[string]any{"title": "Tool", "body": "<main>Tool</main>"})
	other := createArtifact(t, ro, map[string]any{"title": "Other", "body": "<main>Other</main>"})
	grant, err := registry.IssueDocument(defaultOwnerID, id, "theme", agentscope.ThemeSource)
	require.NoError(t, err)
	path := "/api/artifacts/" + id
	for _, bad := range [][2]string{
		{"GET", "/api/artifacts/" + other}, {"PATCH", "/api/artifacts/" + other},
		{"POST", "/api/artifacts"}, {"DELETE", path}, {"GET", path + "/state"}, {"PUT", path + "/state"},
		{"PUT", path + "/widget"}, {"PUT", path + "/home-widget"}, {"POST", path + "/themes/update"},
		{"POST", path + "/assets"}, {"GET", path + "/agent-connections"}, {"PUT", "/api/library/look"},
	} {
		res := doWithToken(t, ro, bad[0], bad[1], grant.Token(), nil)
		require.Contains(t, []int{401, 403}, res.Code, "%s %s", bad[0], bad[1])
	}
	for _, url := range []string{path + "?body=true", path + "/assets"} {
		require.Equal(t, http.StatusOK, doWithToken(t, ro, "GET", url, grant.Token(), nil).Code)
	}
	credential := doWithToken(t, ro, "GET", "/api/agent/credential", grant.Token(), nil)
	require.JSONEq(t, `{"scope":"artifact","artifact_id":"`+id+`","theme_update_only":true}`, credential.Body.String())
	revision := contentRevisionForTest(t, ro, id)
	edits := []map[string]string{{"oldText": "<main>", "newText": `<main class="jigsmith-ui-v1">`}}
	for _, payload := range []map[string]any{
		{"body": "<main>Replaced</main>", "expected_source_revision": revision},
		{"edits": edits, "expected_source_revision": revision, "title": "Renamed"},
		{"edits": edits, "expected_source_revision": revision, "look": "iris"},
		{"edits": edits},
	} {
		require.Equal(t, http.StatusForbidden, doWithToken(t, ro, "PATCH", path, grant.Token(), payload).Code)
	}
	patch := map[string]any{"edits": edits, "expected_source_revision": revision}
	saved := doWithToken(t, ro, "PATCH", path, grant.Token(), patch)
	require.Equal(t, http.StatusOK, saved.Code, saved.Body.String())
	require.Equal(t, `<main class="jigsmith-ui-v1">Tool</main>`, artifactBody(t, ro, id))
	require.Equal(t, http.StatusConflict, doWithToken(t, ro, "PATCH", path, grant.Token(), patch).Code)
}

func TestThemeUpdateBrowser(t *testing.T) {
	h := newPiHarness(t)
	app := httptest.NewServer(h.router)
	t.Cleanup(app.Close)
	id := createArtifact(t, h.router, map[string]any{"title": "Reading list", "body": "<html><body><h1>Reading list</h1></body></html>"})
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "/edit#presentation-panel"))
	b.wait(`!document.querySelector('#presentation-panel').hidden`)
	b.check(`!document.getElementById('artifact-themes') && document.querySelector('#presentation-summary-text').textContent.includes('Not supported')`)
	b.check(`document.querySelector('#presentation-panel-title').getBoundingClientRect().top >= document.querySelector('.app-header').getBoundingClientRect().bottom`)
	b.eval(`document.querySelector('#title').value='My draft'; document.querySelector('[data-action="theme-update#start"]').click()`)
	b.wait(`document.querySelector('[data-theme-update-target=status]').textContent.includes('Save or discard')`)
	b.eval(`document.querySelector('#title').value='Reading list'; document.querySelector('#title').dispatchEvent(new Event('input', {bubbles:true}))`)
	b.wait(`!document.querySelector('[data-theme-update-target=status]').textContent`)
	b.run(chromedp.Click(chromedp.CSS("[data-theme-update-target=button]")))
	b.wait(`document.querySelector('[data-theme-update-target=button]:disabled') && document.querySelector('#theme-agent-hint').innerText.includes('Adding theme support')`)
	require.Eventually(t, func() bool {
		ok, err := chromedp.Run(b.ctx, chromedp.Evaluate[bool](`!document.querySelector('#presentation-panel')?.hidden && document.querySelector('#body').value.includes('class="jigsmith-ui-v1"') && document.querySelector('#artifact-themes .library-choice input:checked') && !document.querySelector('[data-theme-update-target=button]')`))
		return err == nil && ok
	}, 35*time.Second, 100*time.Millisecond)
	require.Equal(t, `<html><body class="jigsmith-ui-v1"><h1>Reading list</h1></body></html>`, artifactBody(t, h.router, id))
}

// Even a successful agent turn can end without a usable theme marker.
func TestThemeUpdateWithoutSaveBrowser(t *testing.T) {
	h := newPiHarness(t)
	app := httptest.NewServer(h.router)
	t.Cleanup(app.Close)
	id := createArtifact(t, h.router, map[string]any{"title": "Notes", "body": "<main>Notes</main>"})
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "/edit#presentation-panel"))
	// Resuming a conversation reuses its session ID. Pin both the event
	// subscription and cleanup to the original process returned by the POST.
	b.eval(`(() => {
		const request = window.apiFetch, subscribe = window.apiEventSource;
		window.apiFetch = async (path, options) => {
			if (options?.method === 'DELETE') window.cleanupPath = path;
			const response = await request(path, options);
			if (path.endsWith('/themes/update')) window.startedJob = await response.clone().json();
			return response;
		};
		window.apiEventSource = (path, ticket) => {
			window.subscriptionPath = path;
			return subscribe(path, ticket);
		};
	})()`)
	b.run(chromedp.Click(chromedp.CSS("[data-theme-update-target=button]")))
	b.run(chromedp.Poll[chromedp.Void](`document.querySelector('[data-theme-update-target=status]').textContent.includes('did not add theme support')`, chromedp.WithPollingTimeout(35*time.Second)))
	b.check(`!document.querySelector('[data-theme-update-target=button]').disabled && !document.getElementById('artifact-themes')`)
	b.check(`(() => {
		const job = window.startedJob;
		const base = '/api/agent/sessions/' + encodeURIComponent(job.session_id);
		const query = '?stream_id=' + encodeURIComponent(job.stream_id);
		return !!job.stream_id && window.subscriptionPath === base + '/events' + query &&
			window.cleanupPath === base + query;
	})()`)
	require.Equal(t, "<main>Notes</main>", artifactBody(t, h.router, id))
}

// The job outlives the page: another tab, or the same person coming back,
// follows it to its result instead of starting a second one.
func TestThemeUpdateSurvivesLeavingBrowser(t *testing.T) {
	h := newPiHarness(t)
	step, finish := holdModel(t, h)
	app := httptest.NewServer(h.router)
	t.Cleanup(app.Close)
	id := createArtifact(t, h.router, map[string]any{"title": "Reading list", "body": "<html><body><h1>Reading list</h1></body></html>"})
	settings := app.URL + "/artifacts/" + id + "/edit"
	update := "/api/artifacts/" + id + "/themes/update"
	running := func(status string) string {
		return `(() => {
			const button = document.querySelector('[data-theme-update-target=button]');
			const status = document.querySelector('#theme-agent-hint');
			return button?.disabled && status.checkVisibility() && status.innerText.includes('` + status + `') &&
				status.innerText.includes('You can leave this page') && !status.innerText.includes('Runs the agent') &&
				status.querySelector('.boil-strip').getAnimations()[0]?.playState === 'running' &&
				!document.querySelector('[data-theme-update-target=status]').textContent;
		})()`
	}

	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(settings))
	b.wait(`document.querySelector('[data-theme-update-target=button]')?.disabled === false`)
	b.check(`document.querySelector('#presentation-panel').hidden`)
	b.eval(`location.hash = 'presentation-panel'`)
	b.wait(`!document.querySelector('#presentation-panel').hidden`)
	require.Equal(t, http.StatusAccepted, doJSON(t, h.router, "POST", update, nil).Code)
	require.Equal(t, http.StatusConflict, doJSON(t, h.router, "POST", update, nil).Code)

	// This tab was drawn before the job began, so its button is still live.
	// Its first refresh and first stream fail, so it must ask the server again.
	b.eval(`{
		const request = window.fetch;
		let dropped = false;
		window.fetch = (...call) => {
			if (dropped || !String(call[0]?.url ?? call[0]).includes('/edit')) return request(...call);
			dropped = true;
			return Promise.reject(new TypeError('offline'));
		};
		const connect = window.apiEventSource;
		window.streams = 0;
		window.apiEventSource = (path, ticket) =>
			connect(window.streams++ ? path : path.replace(/sessions\/[^/]+/, 'sessions/gone'), ticket);
	}`)
	b.run(chromedp.Click(chromedp.CSS("[data-theme-update-target=button]")))
	b.wait(`window.streams === 2 && ` + running("Adding theme support"))

	b.run(chromedp.Navigate(app.URL + "/activity"))
	b.run(chromedp.Navigate(settings))
	b.wait(running("Adding theme support"))
	b.capture("Exh-vpq8", 390)

	// The agent has saved but is still working, four minutes in.
	step()
	waitForBody(t, h.router, id, func(body string) bool { return strings.Contains(body, "jigsmith-ui-v1") }, "the agent to save")
	h.router.cfg.Agent.RunningThemeUpdate(defaultOwnerID, id).StartedAt = time.Now().Add(-4 * time.Minute)
	b.run(chromedp.Navigate(app.URL + "/activity"))
	b.run(chromedp.Navigate(settings))
	b.wait(running("Still adding theme support"))
	// Saving elsewhere redraws the controls without opening a second stream.
	b.eval(`{
		const connect = window.apiEventSource;
		window.streams = 0;
		window.apiEventSource = (...stream) => { window.streams++; return connect(...stream); };
		window.drawn = document.querySelector('[data-theme-update-target=action]');
		document.body.dispatchEvent(new CustomEvent('jigsmith:source-changed'));
	}`)
	b.wait(`!drawn.isConnected && ` + running("Still adding theme support"))
	b.check(`streams === 0`)
	b.check(`!document.querySelector('#presentation-panel').innerText.includes('support themes yet')`)

	finish()
	require.Eventually(t, func() bool {
		ok, err := chromedp.Run(b.ctx, chromedp.Evaluate[bool](`!!document.querySelector('#artifact-themes') && document.querySelector('#body').value.includes('class="jigsmith-ui-v1"')`))
		return err == nil && ok
	}, 35*time.Second, 100*time.Millisecond)
	require.Equal(t, `<html><body class="jigsmith-ui-v1"><h1>Reading list</h1></body></html>`, artifactBody(t, h.router, id))
}

// A controller taken out of the page loses its stream. Put back, it asks the
// server rather than claiming the agent is still at work.
func TestThemeUpdateReconnectBrowser(t *testing.T) {
	h := newPiHarness(t)
	_, finish := holdModel(t, h)
	app := httptest.NewServer(h.router)
	t.Cleanup(app.Close)
	id := createArtifact(t, h.router, map[string]any{"title": "Notes", "body": "<main>Notes</main>"})
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "/edit#presentation-panel"))
	b.run(chromedp.Click(chromedp.CSS("[data-theme-update-target=button]")))
	b.wait(`document.querySelector('#theme-agent-hint').innerText.includes('You can leave')`)
	b.eval(`window.root = document.querySelector('[data-controller=theme-update]'); window.home = root.parentNode; root.remove()`)
	finish()
	require.Eventually(t, func() bool { return h.router.cfg.Agent.RunningThemeUpdate(defaultOwnerID, id) == nil }, 30*time.Second, 50*time.Millisecond)
	b.eval(`home.append(root)`)
	b.wait(`!document.querySelector('#theme-agent-hint').innerText.includes('Adding') && !document.querySelector('[data-theme-update-target=button]').disabled`)
}

// The server can accept a job whose answer never arrives. The page follows it
// instead of offering Update again.
func TestThemeUpdateLostAnswerBrowser(t *testing.T) {
	h := newPiHarness(t)
	_, finish := holdModel(t, h)
	app := httptest.NewServer(h.router)
	t.Cleanup(app.Close)
	id := createArtifact(t, h.router, map[string]any{"title": "Notes", "body": "<main>Notes</main>"})
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "/edit#presentation-panel"))
	// A start that fails outright says so, and can be tried again.
	b.eval(`window.request = window.fetch;
		window.fetch = (...call) => String(call[0]?.url ?? call[0]).endsWith('/themes/update') ?
			Promise.resolve(new Response('bad gateway', { status: 502 })) : request(...call)`)
	b.run(chromedp.Click(chromedp.CSS("[data-theme-update-target=button]")))
	b.wait(`document.querySelector('[data-theme-update-target=status]').textContent.includes('could not start') &&
		!document.querySelector('[data-theme-update-target=button]').disabled`)

	b.eval(`{
		window.fetch = async (...call) => {
			const response = await request(...call);
			if (!String(call[0]?.url ?? call[0]).endsWith('/themes/update')) return response;
			window.accepted = response.status === 202;
			throw new TypeError('offline');
		};
	}`)
	b.run(chromedp.Click(chromedp.CSS("[data-theme-update-target=button]")))
	b.wait(`window.accepted && document.querySelector('[data-theme-update-target=button]').disabled &&
		document.querySelector('#theme-agent-hint').innerText.includes('You can leave')`)
	// Without a key there is nothing to try again with once the run ends.
	require.Less(t, doJSON(t, h.router, "DELETE", "/api/agent/key", nil).Code, 300)
	finish()
	b.wait(`document.querySelector('[data-theme-update-target=status]').textContent.includes('did not add theme support')`)
	b.check(`document.querySelector('[data-theme-update-target=button]').disabled`)
}

// A connection that keeps dropping, or a server that cannot be reached, must
// neither retry forever nor offer Update while the job may still be running.
func TestThemeUpdateLostContactBrowser(t *testing.T) {
	h := newPiHarness(t)
	_, finish := holdModel(t, h)
	app := httptest.NewServer(h.router)
	t.Cleanup(app.Close)
	id := createArtifact(t, h.router, map[string]any{"title": "Notes", "body": "<main>Notes</main>"})
	require.Equal(t, http.StatusAccepted, doJSON(t, h.router, "POST", "/api/artifacts/"+id+"/themes/update", nil).Code)
	settings := app.URL + "/artifacts/" + id + "/edit#presentation-panel"
	stopped := `document.querySelector('[data-theme-update-target=status]')?.textContent.includes('Lost contact') &&
		document.querySelector('[data-theme-update-target=button]').disabled &&
		document.querySelector('[data-theme-update-target=progress]').hidden`
	b := newModalBrowser(t, 390)
	following := `document.querySelector('#theme-agent-hint')?.innerText.includes('You can leave')`

	b.run(chromedp.Navigate(settings))
	b.wait(following)
	// Each stream delivers an event and then drops.
	b.eval(`{
		window.streams = 0;
		window.apiEventSource = () => {
			window.streams++;
			const stream = { close() { clearTimeout(this.drop); } };
			stream.drop = setTimeout(() => { stream.onmessage({ data: '{"type":"notice"}' }); stream.onerror(); }, 10);
			return stream;
		};
		const root = document.querySelector('[data-controller=theme-update]');
		const home = root.parentNode;
		root.remove();
		setTimeout(() => home.append(root), 50);
	}`)
	b.wait(stopped)
	b.check(`streams === 4`)

	b.run(chromedp.Navigate(app.URL + "/activity"))
	b.run(chromedp.Navigate(settings))
	b.wait(following)
	// The stream drops while the settings page cannot be fetched either.
	b.eval(`{
		const root = document.querySelector('[data-controller=theme-update]');
		const home = root.parentNode;
		const request = window.fetch;
		window.fetch = (...call) => String(call[0]?.url ?? call[0]).includes('/edit') ? Promise.reject(new TypeError('offline')) : request(...call);
		root.remove();
		setTimeout(() => home.append(root), 50);
	}`)
	b.wait(stopped)
	finish()
}

// Other pages see the job as soon as its process starts, so the page that
// asked for it can leave before the agent has accepted the prompt.
func TestThemeUpdateSurvivesACancelledStart(t *testing.T) {
	h := newPiHarness(t)
	id := createArtifact(t, h.router, map[string]any{"title": "Notes", "body": "<html><body>Notes</body></html>"})
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	request := httptest.NewRequest("POST", "/api/artifacts/"+id+"/themes/update", nil).WithContext(ctx)
	request.Header.Set("Authorization", "Bearer "+h.router.cfg.AuthToken)
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		h.router.ServeHTTP(httptest.NewRecorder(), request)
	}()
	require.Eventually(t, func() bool { return h.router.cfg.Agent.RunningThemeUpdate(defaultOwnerID, id) != nil }, 20*time.Second, time.Millisecond)
	leave()
	<-answered
	waitForBody(t, h.router, id, func(body string) bool { return strings.Contains(body, "jigsmith-ui-v1") }, "the update to finish without its page")
}

// holdModel stops every model request until step lets one through or finish
// releases them all.
func holdModel(t *testing.T, h *piHarness) (step, finish func()) {
	t.Helper()
	steps := make(chan struct{})
	finish = sync.OnceFunc(func() { close(steps) })
	t.Cleanup(finish)
	model := h.llm.inner
	h.llm.inner = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-steps:
			model.ServeHTTP(w, r)
		case <-r.Context().Done():
		}
	})
	return func() {
		t.Helper()
		select {
		case steps <- struct{}{}:
		case <-time.After(20 * time.Second):
			t.Fatal("the agent never asked the model")
		}
	}, finish
}
