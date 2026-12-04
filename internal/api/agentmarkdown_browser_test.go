package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/chromium"
	"github.com/momja/Exhibit/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/require"
)

const markdownBrowserOverview = "## Your reading list is ready\n\nUse **tags** to organize it, *search* to find a title, and `localStorage` to keep changes. ~~No setup needed.~~\n\n### What is included\n\n- [x] Save titles and links\n- [ ] Add your first book\n- Organize the collection\n  - Filter by tag\n  - Sort by title\n\n> Your list stays with this artifact.\n\n1. Open the preview.\n2. Add a book and try [search](https://example.com/search).\n\n```js\nconst title = \"The Left Hand of Darkness\";\nlocalStorage.setItem(\"book\", title);\n```"
const markdownBrowserFence = "### Streaming an HTML example\n\nAn unfinished code fence still displays as code:\n\n```html\n<div class=\"reading-list\" data-description=\"a deliberately long line that should scroll inside this code block on a narrow phone\">\n  <script>window.pwned = true</script>"
const markdownBrowserEdges = markdownBrowserFence + "\n</div>\n```\n\n| Feature | Desktop | Small phone | Status |\n| --- | --- | --- | --- |\n| Wide content | Scrolls within the message | Keeps the composer visible | Ready |\n\nA long link: https://example.com/reading/averylongunbrokentitlethatmustwrapwithoutwideningthechatpaneorhidingthecopybutton\n\n**HTML stays disabled.** Raw tags are omitted; fenced examples above remain readable.\n\n<script>window.pwned = true</script>\n\n<style>body{display:none}</style>\n\n<img src=x onerror=\"window.pwned=true\">\n\n<div hx-get=\"/should-not-run\" hx-trigger=\"load\">raw HTML</div>\n\n![Book cover](https://example.com/cover.png?conversation=private)\n\n[Unsafe link](javascript&colon;alert%281%29) · [Safe link](https://example.com)"

// Use the actual page, assets, history routes and htmx. Only the Pi subprocess
// boundary is replaced by a controllable stream of its delta-only wire events.
func markdownBrowserFixture(t *testing.T) (http.Handler, string, chan []byte) {
	t.Helper()
	router := newTestRouter(t)
	enablePlatformMode(router)
	router.cfg.Agent = &agent.Manager{}
	id := createArtifact(t, router, map[string]any{"title": "Reading list", "body": "<html><body>Reading list</body></html>"})
	var transcript strings.Builder
	transcript.WriteString("{\"type\":\"session\",\"version\":3,\"id\":\"markdown\",\"cwd\":\"/\"}\n")
	for i, message := range []map[string]any{
		{"role": "user", "content": "Show **Markdown** and <b>HTML</b> examples."},
		{"role": "assistant", "content": []map[string]string{{"type": "text", "text": markdownBrowserOverview}}},
		{"role": "assistant", "content": []map[string]string{{"type": "text", "text": markdownBrowserEdges}}},
	} {
		line, err := json.Marshal(map[string]any{"type": "message", "id": fmt.Sprint(i), "message": message})
		require.NoError(t, err)
		transcript.Write(line)
		transcript.WriteByte('\n')
	}
	keepConversation(t, router, id, "markdown", "Markdown examples", transcript.String())
	handler, events := agentBrowserStream(router, "markdown")
	return handler, id, events
}

func agentBrowserStream(router *Router, session string) (http.Handler, chan []byte) {
	events := make(chan []byte, 32)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/agent/sessions", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusCreated, map[string]string{"id": session, "sse_ticket": "fixture"})
	})
	mux.HandleFunc("POST /api/agent/sessions/"+session+"/prompt", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("DELETE /api/agent/sessions/"+session, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /api/agent/sessions/"+session+"/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		var markdown agentMarkdownStream
		ticker := time.NewTicker(agentMarkdownInterval)
		defer ticker.Stop()
		for {
			select {
			case line := <-events:
				fmt.Fprintf(w, "data: %s\n\n", markdown.renderEvent(line))
				w.(http.Flusher).Flush()
			case <-ticker.C:
				if line := markdown.flush(); line != nil {
					fmt.Fprintf(w, "data: %s\n\n", line)
					w.(http.Flusher).Flush()
				}
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.Handle("/", router)
	return mux, events
}

// The live half of the Markdown work, on the surface that streams it now
// (Exh-xj41): Modify's conversation on the artifact page. A streamed reply
// renders as Markdown while it arrives, executable-looking HTML stays inert, a
// remote image never fires a request, a long fence and a wide table scroll inside
// themselves, and the person's own words are never treated as markup. The saved
// half is TestTranscriptBrowserInModify below.
func TestModifyMarkdownBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, cancel, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var imageRequests atomic.Int64
	imageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		imageRequests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer imageServer.Close()
	liveEdges := markdownBrowserEdges + "\n\n![Network probe](" + imageServer.URL + "/cover.png?conversation=private)"
	handler, id, events := markdownBrowserFixture(t)
	srv := httptest.NewServer(handler)
	defer func() {
		cancel()
		srv.CloseClientConnections()
		srv.Close()
	}()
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
	const messages = `#modify-conversation #messages`
	run(chromedp.EmulateViewport(1366, 900), chromedp.Navigate(srv.URL+"/artifacts/"+id+"?modify=1"),
		chromedp.Poll[chromedp.Void](`document.querySelector('#modify-mode')?.dataset.intent === 'modify'`),
		chromedp.Evaluate[chromedp.Void](`Object.defineProperty(navigator, 'clipboard', {configurable: true, value: {writeText: async text => {window.copied = text}}})`),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const field = document.querySelector('#modify-request');
			field.value = 'Show **Markdown** and <b>HTML</b> examples.';
			field.dispatchEvent(new Event('input', {bubbles: true}));
			document.querySelector('#modify-send').click();
		})()`),
		chromedp.Poll[chromedp.Void](`document.querySelector('#modify-mode').dataset.run === 'working'`),
		chromedp.Click(chromedp.CSS(`#modify-conversation-open`)),
		chromedp.Poll[chromedp.Void](`document.querySelector('#modify-mode').dataset.surface === 'conversation'`))
	// Modify draws the person's words from the server's echo of the prompt, never
	// optimistically, so the stream starts with that echo.
	events <- []byte(`{"type":"message_end","message":{"role":"user","content":[{"type":"text","text":"Show **Markdown** and <b>HTML</b> examples."}],"timestamp":1}}`)
	events <- []byte(`{"type":"agent_start"}`)
	events <- markdownWireEvent("text_delta", "## Your reading list is ready\n\nUse **ta", 0)
	run(chromedp.Poll[chromedp.Void](`document.querySelector('` + messages + ` h2')?.textContent === 'Your reading list is ready'`))
	events <- markdownWireEvent("text_delta", "gs**", 0)
	run(chromedp.Poll[chromedp.Void](`document.querySelector('` + messages + ` strong')?.textContent === 'tags'`))
	events <- markdownWireEvent("text_end", markdownBrowserOverview, 0)
	run(chromedp.Poll[chromedp.Void](`document.querySelector('` + messages + ` pre code')?.textContent.includes('localStorage')`))
	check(`document.querySelectorAll('` + messages + ` input[type=checkbox]').length === 2 && document.querySelector('` + messages + ` input[type=checkbox]').disabled`)
	// Copy on a live message takes its Markdown source, not the rendered text.
	run(chromedp.Click(chromedp.CSS(messages+` [data-message-action=copy]`)), chromedp.Poll[chromedp.Void](`window.copied != null`))
	check(fmt.Sprintf(`window.copied === %q`, markdownBrowserOverview))
	check(`Array.from(document.querySelectorAll('` + messages + ` .modify-message-user')).some(m => m.textContent === 'Show **Markdown** and <b>HTML</b> examples.') && !document.querySelector('` + messages + ` .modify-message-user b')`)
	run(chromedp.EmulateViewport(390, 844))
	check(`document.documentElement.scrollWidth <= innerWidth`)
	// An open fence holding executable-looking HTML stays inert, and its long
	// line scrolls inside the block instead of widening the panel.
	events <- markdownWireEvent("text_delta", markdownBrowserFence, 1)
	run(chromedp.Poll[chromedp.Void](`document.querySelectorAll('` + messages + ` pre').length === 2`))
	check(`!window.pwned && document.querySelectorAll('` + messages + ` script, ` + messages + ` iframe, ` + messages + ` style').length === 0`)
	check(`Array.from(document.querySelectorAll('` + messages + ` pre')).at(-1).scrollWidth > Array.from(document.querySelectorAll('` + messages + ` pre')).at(-1).clientWidth`)
	events <- markdownWireEvent("text_end", liveEdges, 1)
	events <- []byte(`{"type":"agent_settled"}`)
	run(chromedp.Poll[chromedp.Void](`document.querySelector('` + messages + ` table') != null`))
	check(`!window.pwned && document.querySelectorAll('` + messages + ` script, ` + messages + ` iframe, ` + messages + ` style, ` + messages + ` [hx-get], ` + messages + ` img').length === 0`)
	check(`document.querySelector('` + messages + `').textContent.includes('Book cover') && document.querySelector('` + messages + `').textContent.includes('Network probe')`)
	check(`!Array.from(document.querySelectorAll('` + messages + ` a')).some(a => a.textContent === 'Unsafe link')`)
	run(chromedp.Evaluate[chromedp.Void](`window.pageMarker = 'still here'; Array.from(document.querySelectorAll('` + messages + ` p')).find(p => p.textContent.includes('Unsafe link')).click()`))
	check(`window.pageMarker === 'still here'`)
	check(`document.documentElement.scrollWidth <= innerWidth`)
	check(`document.querySelector('` + messages + ` table').scrollWidth > document.querySelector('` + messages + ` table').clientWidth`)
	run(chromedp.EmulateViewport(320, 740))
	check(`document.documentElement.scrollWidth <= innerWidth`)
	require.Zero(t, imageRequests.Load(), "Markdown images must never trigger automatic requests")
}

// The saved-conversation half of the Markdown work, on the page that owns it now
// (Exh-xj41): the artifact detail page in Modify, whose History panel reads the
// same fragment. What this pins is everything a browser can see and a template
// test cannot — that the saved Markdown is inert inside the panel, that it stays
// inside a 320px phone, that Copy is actually offered on a saved message, that
// looking at an earlier version runs in the page's own modal with the sandbox it
// always had, and that none of it touches the live frame the person is working
// in.
func TestTranscriptBrowserInModify(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, cancel, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	router := newTestRouter(t)
	enablePlatformMode(router)
	router.cfg.Agent = &agent.Manager{}
	id := createArtifact(t, router, map[string]any{"title": "Reading list", "body": "<html><body>Reading list</body></html>"})
	var transcript strings.Builder
	transcript.WriteString("{\"type\":\"session\",\"version\":3,\"id\":\"markdown\",\"cwd\":\"/\"}\n")
	for i, message := range []map[string]any{
		{"role": "user", "content": "Show **Markdown** and <b>HTML</b> examples."},
		{"role": "assistant", "content": []map[string]string{{"type": "text", "text": markdownBrowserEdges}}},
	} {
		line, err := json.Marshal(map[string]any{"type": "message", "id": fmt.Sprint(i), "message": message})
		require.NoError(t, err)
		transcript.Write(line)
		transcript.WriteByte('\n')
	}
	keepConversation(t, router, id, "markdown", "Markdown examples", transcript.String())
	// The conversation was kept against v1; the artifact has moved on, so the
	// card offers both the version preview and the two ways to continue.
	patchArtifact(t, router, id, map[string]any{"body": "<html><body>Reading list, second draft</body></html>"})
	handler, _ := agentBrowserStream(router, "markdown")
	srv := httptest.NewServer(handler)
	renderMux := http.NewServeMux()
	render := httptest.NewServer(renderMux)
	router.cfg.AppOrigin, router.cfg.RenderOrigin = srv.URL, render.URL
	renderMux.Handle("/", router.RenderHandler(testRenderStore(router)))
	defer render.Close()
	defer func() {
		cancel()
		srv.CloseClientConnections()
		srv.Close()
	}()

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
	capture := func(name string) {
		if dir := os.Getenv("AGENT_MARKDOWN_SCREENSHOT_DIR"); dir != "" {
			require.NoError(t, os.MkdirAll(dir, 0755))
			shot, err := chromedp.Run(ctx, chromedp.Screenshot(chromedp.CSS(`body`)))
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), shot, 0644))
		}
	}

	// The detail page in Modify, with the conversation open and History reading
	// the saved one.
	run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(srv.URL+"/artifacts/"+id),
		chromedp.Poll[chromedp.Void](`typeof window.showPane !== 'function' && document.getElementById('modify-mode') != null`),
		chromedp.Evaluate[chromedp.Void](`window.liveFrame = document.querySelector('#modify-stage > iframe'); document.getElementById('modify-enter').click();`),
		chromedp.Poll[chromedp.Void](`document.getElementById('modify-mode').dataset.intent === 'modify'`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('modify-conversation-open').click()`),
		chromedp.Poll[chromedp.Void](`document.getElementById('modify-mode').dataset.surface === 'conversation'`))
	// History is offered on a phone, in the conversation's header.
	check(`document.getElementById('modify-history-open').getClientRects().length === 1`)
	run(chromedp.Evaluate[chromedp.Void](`document.getElementById('modify-history-open').click()`),
		chromedp.WaitVisible(chromedp.CSS(`[data-history-transcript="markdown"]`)),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-history-transcript="markdown"]').click()`),
		chromedp.WaitVisible(chromedp.CSS(`#history-messages table`)))
	// ...and the way back to the live conversation takes its place, at a size a
	// thumb can hit.
	check(`document.getElementById('modify-history-close').getClientRects().length === 1 && document.getElementById('modify-history-close').getBoundingClientRect().height >= 44`)

	// The saved conversation is on screen; the live one is out of the way but
	// still there, and the frame in it is the same node it was before.
	check(`getComputedStyle(document.getElementById('history')).display !== 'none' && getComputedStyle(document.getElementById('modify-current-conversation')).display === 'none'`)
	check(`window.liveFrame === document.querySelector('#modify-stage > iframe') && document.getElementById('messages') != null`)
	// Same inert Markdown the live transcript renders: no script, no image, no
	// htmx attribute that could fetch anything.
	check(`document.querySelectorAll('#history-messages table').length === 1 && document.querySelectorAll('#history-messages script, #history-messages img, #history-messages iframe, #history-messages [hx-get]').length === 0`)
	// Copy is offered on a saved message — the panel's own action, styled where
	// the live transcript deliberately hides it.
	check(`document.querySelectorAll('#history-messages [data-message-action="copy"]').length === 1 && getComputedStyle(document.querySelector('#history-messages .message-actions')).display !== 'none'`)
	// The card that continues it says which head it was drawn against, and offers
	// the version preview beside the decision.
	check(`document.getElementById('resume-card').dataset.headSeq === '2' && document.querySelector('[data-history-preview]').dataset.historyPreview === '1'`)
	// Nothing widened the page: the saved conversation's own Markdown scrolls
	// inside it, never beside it.
	check(`document.documentElement.scrollWidth <= innerWidth && document.getElementById('history-messages').scrollWidth <= document.getElementById('history-messages').clientWidth`)
	capture("07-phone-saved-conversation.png")

	run(chromedp.EmulateViewport(320, 740))
	check(`document.documentElement.scrollWidth <= innerWidth && document.getElementById('history-messages').scrollWidth <= document.getElementById('history-messages').clientWidth`)
	check(`document.getElementById('modify-history-close').getClientRects().length === 1`)
	// A line too long for the phone scrolls inside its code block, and a table
	// wider than the phone scrolls inside its own message, rather than widening
	// the panel or splitting its headings.
	check(`document.querySelector('#history-messages pre').scrollWidth > document.querySelector('#history-messages pre').clientWidth`)
	check(`document.querySelector('#history-messages table').scrollWidth > document.querySelector('#history-messages table').clientWidth`)
	capture("08-narrow-saved-conversation.png")

	// Put the empty dialog ahead of the stage to exercise the bridge with the
	// historical frame first in document order, without moving the live frame.
	run(chromedp.EmulateViewport(390, 844),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('modify-stage').before(document.getElementById('modify-version-dialog'))`),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-history-preview="1"]').click()`),
		chromedp.WaitVisible(chromedp.CSS(`#modify-version-viewer-slot .version-viewer-frame`)))
	check(`document.getElementById('modify-version-dialog').open && document.querySelector('#modify-version-viewer-slot .version-viewer-frame').getAttribute('sandbox') === 'allow-scripts allow-forms'`)
	check(`document.querySelector('iframe').matches('.version-viewer-frame') && window.liveFrame === document.getElementById('live-artifact-frame')`)
	check(`document.getElementById('modify-version-dialog').getBoundingClientRect().width <= innerWidth`)
	check(`document.querySelector('#modify-version-viewer-slot').textContent.includes('nothing you do here is saved')`)
	capture("09-phone-version-preview.png")

	checkVersionPreviewStateIsolation(t, ctx, router, id)

	// The dialog closes through the shared modal controller, and the artifact the
	// person was working in is still the same document behind it.
	run(chromedp.Evaluate[chromedp.Void](`document.querySelector('#modify-version-dialog .modal-header [data-modal-dismiss]').click()`))
	check(`!document.getElementById('modify-version-dialog').open && window.liveFrame === document.querySelector('#modify-stage > iframe')`)
}

func checkVersionPreviewStateIsolation(t *testing.T, ctx context.Context, router *Router, artifactID string) {
	t.Helper()
	require.NoError(t, chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const historical = document.querySelector('.version-viewer-frame').contentWindow;
		const live = document.getElementById('live-artifact-frame').contentWindow;
		window.stateMessages = [];
		window.stateWriteKeys = [];
		const write = window.ExhibitState.write;
		window.ExhibitState.write = function (api, path, options, version) {
			stateWriteKeys.push(JSON.parse(options.body).key);
			return write(api, path, options, version).then(response => {
				window.stateWriteStatus = response.status;
				return response;
			});
		};
		addEventListener('message', event => {
			if (event.data?.__avState !== true) return;
			const frame = event.source === historical ? 'historical' : event.source === live ? 'live' : 'unknown';
			stateMessages.push([frame, event.data.key]);
		});
	})()`)))

	// Both documents send a valid write for the current version. Verify that
	// the app receives each real MessageEvent before checking what it forwards.
	send := func(selector, readyText, key string) {
		t.Helper()
		frames, err := chromedp.Run(ctx, chromedp.Nodes(chromedp.CSS(selector), chromedp.AtLeast(1)))
		require.NoError(t, err)
		require.Len(t, frames, 1)
		require.NoError(t, chromedp.Do(ctx, chromedp.Poll[chromedp.Void](fmt.Sprintf(`(() => {
			if (document.body?.textContent.trim() !== %q) return false;
			parent.postMessage({__avState: true, artifactId: %q, version: 2, op: 'set', key: %q, value: 'saved'}, '*');
			return true;
		})()`, readyText, artifactID, key), chromedp.WithPollingInFrame(frames[0]))))
	}
	send(".version-viewer-frame", "Reading list", "historical-write")
	send("#live-artifact-frame", "Reading list, second draft", "live-write")
	require.NoError(t, chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`stateMessages.length === 2`)))
	messages, err := chromedp.Run(ctx, chromedp.Evaluate[[][]string](`stateMessages`))
	require.NoError(t, err)
	require.ElementsMatch(t, [][]string{{"historical", "historical-write"}, {"live", "live-write"}}, messages)
	writes, err := chromedp.Run(ctx, chromedp.Evaluate[[]string](`stateWriteKeys`))
	require.NoError(t, err)
	require.Equal(t, []string{"live-write"}, writes)
	require.NoError(t, chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`window.stateWriteStatus === 204`)))
	require.Equal(t, map[string]string{"live-write": "saved"}, getState(t, router, artifactID))
}
