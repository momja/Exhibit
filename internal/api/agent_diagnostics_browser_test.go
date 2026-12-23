package api

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/require"
)

// Drive the actual owner frame, Modify, Pi and its extension. Only the model
// is scripted. The exception message comes from saved data, never the source.
func TestModifyDiagnosticsBrowser(t *testing.T) {
	h := newPiHarness(t)
	ro := h.router
	const body = `<!doctype html><html><head><title>Weekly budget</title>
<style>body{background:#f4f7f1;color:#1f4834;font:18px system-ui;padding:8vw}
main{background:white;border:1px solid #d4dfd3;border-radius:18px;padding:2em;max-width:24em;margin:auto}
h1{font-size:1.5em;margin:0 0 1em}strong{font-size:2em}</style></head>
<body><main><h1>Weekly budget</h1>Remaining balance<p><strong>—</strong></p></main>
<script>
const saved = localStorage.getItem('secret');
addEventListener('message', event => {
  if (event.data === 'recalculate') {
    parent.postMessage('recalculated', '*');
    throw new URIError(saved);
  }
});
if (saved) {
  Promise.reject(new RangeError(saved));
  throw new TypeError(saved);
}
</script>
<link rel="icon"
      type="image/png"
      href="data:,">
</body></html>`
	id := createArtifact(t, ro, map[string]any{"title": "Weekly budget", "body": body})
	savePrivateSecret(t, ro, id)
	app := serveInferenceBrowser(t, ro, 0)
	b := newModalBrowser(t, 1200)
	review := connectionBrowser{t, b.ctx}
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "?modify=1"))
	b.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify'`)
	b.eval(`window.diagnosticPosts = [];
	const fetchOriginal = window.fetch;
	window.fetch = function(url, options) {
	  if (String(url).includes('/diagnostics?')) diagnosticPosts.push(options.body);
	  return fetchOriginal.apply(this, arguments);
	}`)
	ask := func() {
		t.Helper()
		b.eval(`{
			const input = document.querySelector('#modify-request');
			input.value = 'Check preview diagnostics';
			input.dispatchEvent(new Event('input', { bubbles: true }));
		}`)
		b.run(chromedp.Click(chromedp.CSS("#modify-send")))
		b.wait(`new URLSearchParams(location.search).has('saved_session')`)
		b.eval(`document.querySelector('#modify-conversation-open').click()`)
		b.wait(`document.querySelector('#modify-mode').dataset.surface === 'conversation'`)
	}
	answered := func(text string) {
		t.Helper()
		condition := `document.querySelector('#messages').textContent.includes('` + text + `') &&
			document.querySelector('#modify-mode').dataset.run === 'idle'`
		if err := chromedp.Do(b.ctx, chromedp.Poll[chromedp.Void](condition, chromedp.WithPollingTimeout(20*time.Second))); err != nil {
			visible, _ := chromedp.Run(b.ctx, chromedp.Evaluate[string](`document.querySelector('#messages').textContent`))
			t.Fatalf("waiting for %q: %v, saw %q", text, err, visible)
		}
	}
	toggle := func() {
		t.Helper()
		// The floating preview may be tucked away on a narrow screen.
		b.run(chromedp.Focus(chromedp.CSS("#modify-conversation-close")), chromedp.KeyEvent(kb.Escape))
		b.wait(`document.querySelector('#modify-mode').dataset.surface === 'artifact'`)
		b.run(chromedp.Click(chromedp.CSS("#modify-private-toggle")))
	}
	ask()
	session, err := chromedp.Run(b.ctx, chromedp.Evaluate[string](`new URLSearchParams(location.search).get('saved_session')`))
	require.NoError(t, err)
	defer closeAndWait(t, ro, session)
	// Removing the multiline icon link below the script must not move
	// the first failure in the model's source.
	prefix, _, _ := strings.Cut(body, "throw new TypeError")
	line := strconv.Itoa(1 + strings.Count(prefix, "\n"))
	answered("TypeError near line " + line)
	review.capture("diagnostics-allowed", 1200)
	b.check(`diagnosticPosts.length === 1 && !diagnosticPosts[0].includes('` + privateSecret + `')`)
	tools := h.llm.messagesInRole("tool")
	require.Contains(t, tools[len(tools)-1], `"detail":"RangeError"`)
	require.NotContains(t, strings.Join(tools, ""), privateSecret)

	toggle()
	b.wait(`document.querySelector('#modify-mode dialog:modal')?.textContent.includes('check preview errors')`)
	review.capture("diagnostics-explained", 1200)
	b.run(chromedp.Click(chromedp.CSS("#modify-mode dialog:modal [data-modal-dismiss]")))
	b.wait(`!!document.querySelector('#modify-private-toggle[aria-pressed="true"][aria-busy="false"]')`)
	b.eval(`window.recalculated = false;
		window.addEventListener('message', e => { if (e.data === 'recalculated') window.recalculated = true; });
		document.querySelector('#live-artifact-frame').contentWindow.postMessage('recalculate', '*')`)
	b.wait(`window.recalculated`)
	ask()
	answered("Private mode is on. I can still review the code.")
	b.check(`diagnosticPosts.length === 1`)
	b.check(`document.querySelector('#messages').textContent.includes('Private mode kept the agent from reading preview errors')`)
	review.capture("diagnostics-private", 1200)
	review.viewport(390)
	b.check(`document.documentElement.scrollWidth <= innerWidth`)
	review.capture("diagnostics-private", 390)

	// Returning to shared mode must not make errors from the private
	// interval available, even when the same frame is still running.
	toggle()
	b.wait(`!!document.querySelector('#modify-private-toggle[aria-pressed="false"][aria-busy="false"]')`)
	ask()
	answered("The preview reported no recent errors.")
	b.check(`diagnosticPosts.length === 2 && JSON.parse(diagnosticPosts[1]).preview.events.length === 0`)
	require.NotContains(t, strings.Join(h.llm.messagesInRole("tool"), ""), privateSecret)
}

// Use can outlive several changes to the default before there is a Pi
// session to hear about them. Keep the first tab and its original frame
// alive while a second tab changes the setting in both directions.
func TestDiagnosticsBeforeFirstModifyBrowser(t *testing.T) {
	h := newPiHarness(t)
	ro := h.router
	const body = `<!doctype html><html><title>Budget</title><script>
addEventListener('message', ({data}) => {
  if (data === 'calculate') {
    parent.postMessage('calculated', '*');
    throw new URIError('private error');
  }
});
</script></head><body>Budget</body></html>`
	id := createArtifact(t, ro, map[string]any{"title": "Budget", "body": body})
	app := serveInferenceBrowser(t, ro, 0)
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	settings := modalBrowser{t, browserTab(t, browser)}
	page := modalBrowser{t, browserTab(t, browser)}
	url := app.URL + "/artifacts/" + id
	settings.run(chromedp.Navigate(url + "/edit"))
	page.run(chromedp.Navigate(url))
	page.wait(`!!document.querySelector('#modify-mode[data-intent="use"][data-private="false"]')`)
	change := func(private bool) {
		t.Helper()
		status, err := chromedp.Run(settings.ctx, chromedp.Evaluate[int](`fetch('/api/artifacts/`+id+`', {
			method:'PATCH', headers:{'Content-Type':'application/json'},
			body: JSON.stringify({agent_state_private: `+strconv.FormatBool(private)+`})
		}).then(r => r.status)`, chromedp.EvalAwaitPromise))
		require.NoError(t, err)
		require.Equal(t, 200, status)
	}
	change(true)
	page.eval(`window.calculated = false;
		window.addEventListener('message', e => { if (e.data === 'calculated') window.calculated = true; });
		document.querySelector('#live-artifact-frame').contentWindow.postMessage('calculate', '*')`)
	page.wait(`window.calculated`)
	change(false)
	// On short screens the first pointer press only expands the toolbar.
	// Focusing its Modify control expands it before keyboard activation.
	page.run(chromedp.Focus(chromedp.CSS("#modify-enter")), chromedp.KeyEvent(kb.Enter))
	page.wait(`document.querySelector('#modify-mode').dataset.intent === 'modify'`)
	page.run(chromedp.SendKeys(chromedp.CSS("#modify-request"), "Check preview diagnostics"),
		chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`new URLSearchParams(location.search).has('saved_session')`)
	session, err := chromedp.Run(page.ctx, chromedp.Evaluate[string](`new URLSearchParams(location.search).get('saved_session')`))
	require.NoError(t, err)
	defer closeAndWait(t, ro, session)
	require.Eventually(t, func() bool {
		tools := h.llm.messagesInRole("tool")
		return len(tools) > 0 && strings.Contains(tools[len(tools)-1], `"events":[]`)
	}, 20*time.Second, 50*time.Millisecond, "the first read excludes failures from the earlier private interval")
	// The model sees the tool result before Pi finishes the turn. Let the
	// browser settle and verify the saved answer before closing the process.
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle'`)
	kept := keptConversation(t, ro, id, session, 1)
	require.Contains(t, kept.SessionFile, "The preview reported no recent errors.")
}
