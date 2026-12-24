package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/momja/Jigsmith/internal/messages"
)

func TestModifyHistoryLatestIntentBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	render := func(name string, data any) string {
		html, err := renderPage(messages.EnglishUS, name, data)
		require.NoError(t, err)
		return html
	}
	const artifact = "history-artifact"
	conversations := []conversationView{
		{ArtifactID: artifact, SessionID: "first", Title: "First", VersionSeq: 1, Resumable: true},
		{ArtifactID: artifact, SessionID: "slow", Title: "Slow", VersionSeq: 2, Resumable: true},
		{ArtifactID: artifact, SessionID: "latest", Title: "Latest", VersionSeq: 3, Resumable: true},
	}
	fragments := make(map[string]string)
	for _, conversation := range conversations {
		fragments[conversation.SessionID] = render("agentTranscript", agentTranscriptData{
			conversationView: conversation, HeadSeq: 4, AgentEnabled: true,
		})
	}
	list := render("agentHistory", agentHistoryData{ArtifactID: artifact, Items: conversations})
	panel := render("modifyConversation", detailPageData{ID: artifact})
	dialog := render("modifyVersionDialog", nil)
	mux := http.NewServeMux()
	mux.Handle("/assets/", assetsHandler())
	mux.HandleFunc("GET /partials/agent-history", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, list)
	})
	mux.HandleFunc("GET /partials/agent-transcript", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, fragments[r.URL.Query().Get("session")])
	})
	mux.HandleFunc("GET /partials/version-viewer", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<p id="version-preview">Earlier artifact version</p>`)
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<!doctype html><html lang="en"><meta charset="utf-8">
<script src="/assets/htmx/htmx.min.js"></script><body><div id="modify-mode">`,
			panel, dialog, `</div><script type="module">
import { connectModifyHistory } from '/assets/gallery/modify-history.js';
window.resumeCalls = [];
window.panel = connectModifyHistory({
  root: document.getElementById('modify-mode'),
  artifactId: 'history-artifact',
  session: { resume(request) { resumeCalls.push(request); } },
});
window.releases = {};
window.finished = {};
window.signals = {};
window.slowSwaps = 0;
function heldKey(path) {
  const url = new URL(path, location.href);
  if (url.pathname === '/partials/version-viewer') return 'preview';
  if (url.searchParams.get('session') === 'slow') return 'slow';
}
const nativeFetch = window.fetch.bind(window);
window.fetch = (path, options) => {
  const key = heldKey(path);
  if (!key) return nativeFetch(path, options);
  signals[key] = options.signal;
  // Deliver obsolete responses even after abort, to exercise the swap guard.
  const response = nativeFetch(path, { ...options, signal: undefined });
  return new Promise((resolve, reject) => {
    releases[key] = () => response.then(resolve, reject);
  });
};
document.addEventListener('htmx:finally:request', ({ detail: { ctx } }) => {
  const key = heldKey(ctx.request.action);
  if (key) finished[key] = (finished[key] || 0) + 1;
});
document.addEventListener('htmx:after:swap', ({ detail: { ctx } }) => {
  if (heldKey(ctx.request.action) === 'slow') slowSwaps++;
});
</script></body></html>`)
	})
	app := httptest.NewServer(mux)
	defer app.Close()

	eval := func(script string) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](script)))
	}
	wait := func(expression string) {
		t.Helper()
		if err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](expression, chromedp.WithPollingTimeout(5*time.Second))); err != nil {
			state, _ := chromedp.Run(ctx, chromedp.Evaluate[string](`JSON.stringify({
				finished, inert: document.getElementById('history').inert,
				view: document.getElementById('history-view')?.dataset,
				feedback: document.getElementById('modify-history-message').textContent
			})`))
			t.Fatalf("waiting for %s: %v\n%s", expression, err, state)
		}
	}
	check := func(expression string) {
		t.Helper()
		ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool](expression))
		require.NoError(t, err)
		require.True(t, ok, expression)
	}
	const latest = `document.querySelector('#history-view')?.dataset.historySession === 'latest'`
	const usable = `!document.getElementById('history').inert`
	require.NoError(t, chromedp.Do(ctx, chromedp.Navigate(app.URL)))
	wait(`Boolean(window.panel)`)
	eval(`document.getElementById('modify-history-open').click()`)
	wait(`document.querySelector('#history-view')?.dataset.historyView === 'list' && ` + usable)
	eval(`document.querySelector('[data-history-transcript=first]').click()`)
	wait(`document.querySelector('[data-resume=first]') !== null && ` + usable)

	eval(`void panel.showTranscript('slow')`)
	wait(`Boolean(releases.slow)`)
	check(`document.getElementById('history').inert`)
	eval(`document.querySelector('[data-resume=first]').focus();
	document.querySelector('[data-resume=first]').click()`)
	check(`resumeCalls.length === 0 && document.activeElement?.dataset.resume !== 'first'`)
	eval(`void panel.showTranscript('latest')`)
	wait(latest + ` && ` + usable)
	check(`signals.slow.aborted`)
	eval(`releases.slow()`)
	wait(`finished.slow === 1`)
	check(latest + ` && document.querySelector('[data-resume=slow]') === null`)

	eval(`void panel.showTranscript('slow')`)
	check(`!signals.slow.aborted`)
	eval(`document.getElementById('modify-history-close').click(); releases.slow()`)
	wait(`finished.slow === 2`)
	check(`signals.slow.aborted && document.getElementById('modify-mode').dataset.modifyHistoryView === 'current' && ` + latest)

	// Supersede a response after htmx has read its body, just before insertion.
	eval(`document.addEventListener('htmx:before:swap', function supersede({ detail: { ctx } }) {
		if (new URL(ctx.request.action, location.href).searchParams.get('session') !== 'slow') return;
		document.removeEventListener('htmx:before:swap', supersede, true);
		void panel.showTranscript('latest');
	}, true);
	void panel.showTranscript('slow');
	releases.slow()`)
	wait(`finished.slow === 3`)
	wait(latest + ` && ` + usable)
	check(`slowSwaps === 0`)

	// Start a version preview with the declarative hx-get.
	eval(`document.querySelector('[data-history-preview]').click()`)
	wait(`Boolean(releases.preview) && document.getElementById('modify-version-dialog').open`)
	eval(`document.querySelector('#modify-version-dialog [data-modal-dismiss]').click(); releases.preview()`)
	wait(`finished.preview === 1`)
	check(`signals.preview.aborted && !document.getElementById('modify-version-dialog').open &&
		document.getElementById('modify-version-viewer-slot').childElementCount === 0`)
}
