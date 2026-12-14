package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Exhibit/internal/chromium"
	"github.com/momja/Exhibit/internal/chromium/chromiumtest"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/require"
)

// Script only the model. Pi calls the real extension, which queues a request
// through its scoped credential. The browser must learn about it over SSE.
func TestAgentConnectionSuggestionBrowser(t *testing.T) {
	h := newPiHarness(t)
	ro := h.router
	enableCalendarConnections(ro)
	id := createArtifact(t, ro, map[string]any{"title": "Planner", "body": "<h1>My week</h1>"})
	h.llm.inner = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(delta map[string]any, finish any) {
			chunk, _ := json.Marshal(map[string]any{
				"id": "calendar", "object": "chat.completion.chunk", "created": 0, "model": "exhibit-mock-1",
				"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}},
			})
			fmt.Fprintf(w, "data: %s\n\n", chunk)
		}
		calls := h.llm.toolCallNames()
		if !slices.Contains(calls, "request_connection") {
			name, args := "list_connections", "{}"
			if slices.Contains(calls, "list_connections") {
				name, args = "request_connection", `{"provider":"team-calendar","reason":"Show your upcoming meetings alongside your tasks."}`
			}
			send(map[string]any{"role": "assistant", "tool_calls": []map[string]any{{
				"index": 0, "id": "call_" + name, "type": "function",
				"function": map[string]any{"name": name, "arguments": args},
			}}}, nil)
			send(map[string]any{}, "tool_calls")
		} else {
			send(map[string]any{"role": "assistant", "content": "You can review calendar access below."}, "stop")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	})

	app := httptest.NewServer(ro)
	ro.cfg.AppOrigin = app.URL
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer func() { cancel(); closeTab(); app.CloseClientConnections(); app.Close() }()
	run := func(actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, actions...))
	}
	wait := func(expression string) {
		t.Helper()
		if err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](expression)); err != nil {
			state, _ := chromedp.Run(ctx, chromedp.Evaluate[string](`document.body.innerText`))
			t.Fatalf("waiting for %s: %v; tools %v, state %s", expression, err, h.llm.toolCallNames(), state)
		}
	}
	run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"))
	wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify'`)
	run(chromedp.Evaluate[chromedp.Void](`(() => {
		window.suggestions = 0;
		document.body.addEventListener('exhibit:connection-requested', () => window.suggestions++);
		const field = document.querySelector('#modify-request');
		field.value = "Add meetings to my weekly planner";
		field.dispatchEvent(new Event('input', {bubbles:true}));
		document.querySelector('#modify-send').click();
	})()`))
	wait(`window.suggestions === 1 && document.querySelector('.connection-suggestion')?.innerText.includes('Show your upcoming meetings')`)
	wait(`document.querySelector('#modify-mode').dataset.run === 'idle'`)
	session, err := chromedp.Run(ctx, chromedp.Evaluate[string](`new URLSearchParams(location.search).get('saved_session')`))
	require.NoError(t, err)
	defer ro.cfg.Agent.Close(defaultOwnerID, session)
	require.Equal(t, []string{"list_connections", "request_connection"}, slices.DeleteFunc(h.llm.toolCallNames(), func(name string) bool { return name == "get_artifact" }))
	modelTurns := len(h.llm.declaredToolSets())
	wait(`document.querySelector('#modify-mode').dataset.surface === 'conversation'`)
	wait(`document.querySelector('.connection-suggestion strong').innerText === 'Connect Google Calendar?' && document.querySelector('.connection-suggestion img')?.naturalWidth > 0`)
	wait(`document.querySelector('.connection-suggestion a').getAttribute('href') === '/connections?artifact=` + id + `&provider=vendor%3Ateam-calendar#connection-setup'`)
	for _, width := range []int64{390, 1280, 320} {
		run(chromedp.EmulateViewport(width, 844))
		wait(`[...document.querySelectorAll('.connection-suggestion a, [data-dismiss-connection]')].every(el => {
			const box = el.getBoundingClientRect();
			return box.height >= 44 && box.left >= 0 && box.right <= innerWidth && box.bottom <= innerHeight &&
				el.contains(document.elementFromPoint(box.x + box.width/2, box.y + box.height/2));
		})`)
		if dir := os.Getenv("EXHIBIT_REVIEW_DIR"); dir != "" {
			require.NoError(t, os.MkdirAll(dir, 0755))
			shot, err := chromedp.Run(ctx, chromedp.CaptureScreenshot())
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("suggestion-%d.png", width)), shot, 0644))
		}
	}

	// Reload gets the durable suggestion without another prompt. Dismiss with
	// the keyboard after the swap and preserve a reply the person has started.
	run(chromedp.Reload())
	wait(`document.querySelector('#modify-mode')?.dataset.surface === 'conversation' && !!document.querySelector('[data-dismiss-connection]')`)
	saveCalendarAccount(t, ro, "account-personal", "Personal")
	saveCalendarAccount(t, ro, "account-work", "Work")
	run(chromedp.Evaluate[chromedp.Void](`document.body.dispatchEvent(new CustomEvent('exhibit:connections-changed'))`))
	wait(`document.querySelectorAll('.connection-choice').length === 2 &&
		document.querySelector('[aria-label="Review Personal"]').href.endsWith('connection=account-personal#connection-access') &&
		document.querySelector('[aria-label="Review Work"]').href.endsWith('connection=account-work#connection-access')`)
	run(chromedp.Evaluate[chromedp.Void](`(() => {
			const reply = document.querySelector('#modify-reply-text');
			reply.value = 'Keep my draft';
			reply.dispatchEvent(new Event('input', { bubbles: true }));
		})()`),
		chromedp.SendKeys(chromedp.CSS("[data-dismiss-connection]"), "\r"))
	wait(`!document.querySelector('.connection-suggestion') && document.querySelector('#modify-reply-text').value === 'Keep my draft'`)
	s := ro.cfg.Store.(*store.SQLiteStore)
	pending, err := s.ListArtifactConnectionRequests(ctx, 1, id)
	require.NoError(t, err)
	require.Empty(t, pending)
	grants, err := s.ListConnectionGrants(ctx, 1, id)
	require.NoError(t, err)
	require.Empty(t, grants)
	require.Equal(t, modelTurns, len(h.llm.declaredToolSets()), "dismissing must not prompt the agent")

	// A separate request takes the user through review and back to the same
	// conversation. The agent receives no new message merely for linking.
	_, err = s.RequestArtifactConnection(ctx, 1, id, "team-calendar", "Show my work meetings")
	require.NoError(t, err)
	run(chromedp.Evaluate[chromedp.Void](`document.body.dispatchEvent(new CustomEvent('exhibit:connections-changed'))`))
	wait(`!!document.querySelector('[aria-label="Review Work"]')`)
	for _, selector := range []string{`[aria-label="Review Work"]`, ".grant-form button", `[data-connections-target="chat"][href*="saved_session"]`} {
		if selector == ".grant-form button" {
			wait(`document.querySelector('[data-connections-target="cancel"][href*="saved_session"]')?.innerText === 'Back to chat'`)
		}
		wait(`document.getAnimations().length === 0 && !!document.querySelector('` + selector + `')`)
		clickCtx, cancelClick := context.WithTimeout(ctx, 8*time.Second)
		_, err = chromedp.RunResponse(clickCtx, chromedp.Click(chromedp.CSS(selector)))
		cancelClick()
		if err != nil {
			state, _ := chromedp.Run(ctx, chromedp.Evaluate[string](`document.body.innerText`))
			t.Fatalf("clicking %s: %v, state %s", selector, err, state)
		}
	}
	wait(`document.querySelector('#modify-mode')?.dataset.surface === 'conversation' && document.querySelector('#messages').innerText.includes('Add meetings to my weekly planner')`)
	wait(`document.querySelector('#modify-reply-text').value === 'Keep my draft' && !sessionStorage.getItem('exhibit:connection-return')`)
	wait(`!document.querySelector('.connection-suggestion') && new URLSearchParams(location.search).get('saved_session') === '` + session + `'`)
	grants, err = s.ListConnectionGrants(ctx, 1, id)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.Equal(t, "account-work", grants[0].ConnectionID)
	require.Equal(t, modelTurns, len(h.llm.declaredToolSets()))
}
