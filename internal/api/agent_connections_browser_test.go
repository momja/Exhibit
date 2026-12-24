package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// Script only the model. Pi calls the real extension, which queues a request
// through its scoped credential. For background turns, wait for the browser
// to leave before saving the source or asking for a connection.
func scriptCalendarSuggestion(h *piHarness, departed <-chan struct{}) {
	h.llm.inner = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(delta map[string]any, finish any) {
			chunk, _ := json.Marshal(map[string]any{
				"id": "calendar", "object": "chat.completion.chunk", "created": 0, "model": "jigsmith-mock-1",
				"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}},
			})
			fmt.Fprintf(w, "data: %s\n\n", chunk)
		}
		calls := h.llm.toolCallNames()
		if !slices.Contains(calls, "request_connection") {
			name, args := "list_connections", "{}"
			if departed != nil && !slices.Contains(calls, "write_artifact") {
				select {
				case <-departed:
				case <-r.Context().Done():
					return
				}
				name = "get_artifact"
				if slices.Contains(calls, name) {
					name, args = "write_artifact", `{"body":"<!doctype html><title>Planner</title><h1>Upcoming meetings</h1>"}`
				}
			} else if slices.Contains(calls, "list_connections") {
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
}

func TestAgentConnectionSuggestionBrowser(t *testing.T) {
	h := newPiHarness(t)
	ro := h.router
	enableCalendarConnections(ro)
	id := createArtifact(t, ro, map[string]any{"title": "Planner", "body": "<h1>My week</h1>"})
	scriptCalendarSuggestion(h, nil)

	app := httptest.NewServer(ro)
	ro.cfg.AppOrigin = app.URL
	browser, err := chromium.New(chromiumtest.Start(t, "--disable-back-forward-cache"))
	require.NoError(t, err)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer func() { cancel(); closeTab(); app.CloseClientConnections(); app.Close() }()
	journey := connectionBrowser{t, ctx}
	run := journey.run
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
		document.body.addEventListener('jigsmith:connection-requested', () => window.suggestions++);
		const field = document.querySelector('#modify-request');
		field.value = "Add meetings to my weekly planner";
		field.dispatchEvent(new Event('input', {bubbles:true}));
		document.querySelector('#modify-send').click();
	})()`))
	wait(`window.suggestions === 1 && document.querySelector('[data-connection-request]')?.innerText.includes('Show your upcoming meetings')`)
	wait(`document.querySelector('#modify-mode').dataset.run === 'idle'`)
	session, err := chromedp.Run(ctx, chromedp.Evaluate[string](`new URLSearchParams(location.search).get('saved_session')`))
	require.NoError(t, err)
	defer ro.cfg.Agent.Close(defaultOwnerID, session)
	require.Equal(t, []string{"list_connections", "request_connection"}, slices.DeleteFunc(h.llm.toolCallNames(), func(name string) bool { return name == "get_artifact" }))
	modelTurns := len(h.llm.declaredToolSets())
	wait(`document.querySelector('#modify-mode').dataset.surface === 'conversation'`)
	wait(`document.querySelector('[data-connection-request] h3').innerText === 'Google Calendar' && document.querySelector('[data-connection-request] img')?.naturalWidth > 0`)
	wait(`(() => {
		const row = document.querySelector('[data-connection-request]');
		const href = new URL(row.querySelector('a').href);
		return href.pathname === '/connections' && href.searchParams.get('artifact') === '` + id + `' &&
			href.searchParams.get('request') === row.dataset.connectionRequest &&
			href.searchParams.get('provider') === 'vendor:team-calendar' && href.hash === '#connection-setup';
	})()`)
	for _, width := range []int64{390, 1280, 320} {
		run(chromedp.EmulateViewport(width, 844))
		wait(`[...document.querySelectorAll('[data-connection-request] a, [data-dismiss-connection]')].every(el => {
			const box = el.getBoundingClientRect();
			return box.height >= 44 && box.left >= 0 && box.right <= innerWidth && box.bottom <= innerHeight &&
				el.contains(document.elementFromPoint(box.x + box.width/2, box.y + box.height/2));
		})`)
		wait(`!document.activeViewTransition && !document.getAnimations().some(a => a.effect?.getTiming().iterations !== Infinity && a.playState === 'running')`)
		journey.capture("suggestion", width)
	}

	// Reload gets the durable suggestion without another prompt. Dismiss with
	// the keyboard after the swap and preserve a reply the person has started.
	wait(`!document.querySelector('[data-unseen-request]') && !document.querySelector('#review-access-open').hidden`)
	run(chromedp.Reload())
	wait(`document.querySelector('#modify-mode')?.dataset.surface === 'conversation' && !!document.querySelector('[data-dismiss-connection]')`)
	wait(`!document.querySelector('#access-review[open], #live-artifact-frame[data-review-src]')`)
	saveCalendarAccount(t, ro, "account-personal", "Personal")
	saveCalendarAccount(t, ro, "account-work", "Work")
	run(chromedp.Evaluate[chromedp.Void](`document.body.dispatchEvent(new CustomEvent('jigsmith:connections-changed'))`))
	wait(`document.querySelectorAll('.connection-choice').length === 2 &&
		document.querySelector('[data-connection-request] .request-actions a')?.textContent === 'Add another account' &&
		document.querySelector('[aria-label="Review Personal"]').href.endsWith('connection=account-personal#connection-access') &&
		document.querySelector('[aria-label="Review Work"]').href.endsWith('connection=account-work#connection-access')`)
	run(chromedp.Evaluate[chromedp.Void](`(() => {
			const reply = document.querySelector('#modify-reply-text');
			// The delete alone must remove the row, even without an htmx refresh.
			document.body.addEventListener('jigsmith:connections-changed', e => e.stopImmediatePropagation(), { capture: true, once: true });
			reply.value = 'Keep my draft';
			reply.dispatchEvent(new Event('input', { bubbles: true }));
		})()`),
		chromedp.SendKeys(chromedp.CSS("[data-dismiss-connection]"), "\r"))
	wait(`!document.querySelector('[data-connection-request]') && document.querySelector('#modify-reply-text').value === 'Keep my draft'`)
	wait(`document.querySelector('.modify-notices [role=status]').textContent === 'Request dismissed.'`)
	wait(`document.querySelector('.modify-notices [role=status]').textContent === ''`)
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
	_, err = ro.cfg.Connections.Requests().RequestArtifactConnection(ctx, 1, id, "team-calendar", "Show my work meetings")
	require.NoError(t, err)
	run(chromedp.Evaluate[chromedp.Void](`document.body.dispatchEvent(new CustomEvent('jigsmith:connections-changed'))`))
	wait(`!!document.querySelector('[aria-label="Review Work"]')`)
	// A browser may evict the original document while the user is reviewing
	// access. Back must recover the reply even without a cached page.
	run(chromedp.Evaluate[chromedp.Void](`window.reviewOrigin = true`))
	followConnectionStep(t, ctx, `[aria-label="Review Work"]`)
	run(chromedp.WaitVisible(chromedp.CSS(`[data-connections-target="cancel"][href*="saved_session"]`)))
	wait(`document.querySelector('#connection-access .request-reason')?.innerText.includes('Show my work meetings')`)
	_, err = chromedp.RunResponse(ctx, chromedp.Evaluate[chromedp.Void](`history.back()`))
	require.NoError(t, err)
	run(chromedp.WaitVisible(chromedp.CSS("#modify-reply-text")))
	wait(`!window.reviewOrigin && document.querySelector('#modify-reply-text')?.value === 'Keep my draft' &&
		!sessionStorage.getItem('exhibit:connection-return') && !history.state?.connectionReview`)
	wait(`!!document.querySelector('[aria-label="Review Work"]')`)
	for _, selector := range []string{`[aria-label="Review Work"]`, ".grant-form button", `[data-connections-target="chat"][href*="saved_session"]`} {
		if selector == ".grant-form button" {
			run(chromedp.WaitVisible(chromedp.CSS(`[data-connections-target="cancel"][href*="saved_session"]`)))
			wait(`document.querySelector('[data-connections-target="cancel"][href*="saved_session"]')?.innerText === 'Back to chat'`)
		}
		followConnectionStep(t, ctx, selector)
	}
	wait(`document.querySelector('#modify-mode')?.dataset.surface === 'conversation' && document.querySelector('#messages').innerText.includes('Add meetings to my weekly planner')`)
	wait(`document.querySelector('#modify-reply-text').value === 'Keep my draft' && !sessionStorage.getItem('exhibit:connection-return') && !new URLSearchParams(location.search).has('handoff')`)
	wait(`!document.querySelector('[data-connection-request]') && new URLSearchParams(location.search).get('saved_session') === '` + session + `'`)
	grants, err = s.ListConnectionGrants(ctx, 1, id)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.Equal(t, "account-work", grants[0].ConnectionID)
	require.Equal(t, modelTurns, len(h.llm.declaredToolSets()))

	// Building from the linked row starts a normal draft. Losing access
	// between writing and sending must keep both the words and the pill.
	run(chromedp.Navigate(app.URL + "/connections?artifact=" + id))
	followConnectionStep(t, ctx, `[aria-label="Build with Work"]`)
	wait(`document.querySelector('#modify-compose #modify-connection')?.getAttribute('aria-label') === 'Remove Google Calendar · Work from this message' && !document.querySelector('#modify-request').value`)
	for _, width := range []int64{320, 1280, 390} {
		run(chromedp.EmulateViewport(width, 844))
		wait(`(() => {
			const account = document.querySelector('.modify-connection-account');
			return account?.textContent.trim() === '· Work' && account.offsetWidth >= account.scrollWidth &&
				document.getAnimations().length === 0 && document.documentElement.scrollWidth <= innerWidth;
		})()`)
		journey.capture("account", width)
	}
	run(chromedp.SendKeys(chromedp.CSS("#modify-request"), "Show my next three meetings"))
	require.NoError(t, s.DeleteConnectionGrant(ctx, 1, id, "account-work"))
	run(chromedp.Click(chromedp.CSS("#modify-send")))
	wait(`document.querySelector('#modify-draft-status').innerText.includes('no longer available') && document.querySelector('#modify-request').value === 'Show my next three meetings' && !document.querySelector('#modify-connection').hidden`)
	require.Equal(t, modelTurns, len(h.llm.declaredToolSets()))

	// Only the selected app reaches the model. The account label, internal
	// identifiers and attachment notice stay out of the visible conversation.
	_, err = ro.cfg.Connections.Grant(ctx, 1, id, connectors.GrantRequest{ConnectionID: "account-work"})
	require.NoError(t, err)
	run(chromedp.Click(chromedp.CSS("#modify-send")))
	wait(`document.querySelector('#modify-connection').hidden && document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#messages').textContent.includes('Show my next three meetings')`)
	buildSession, err := chromedp.Run(ctx, chromedp.Evaluate[string](`new URLSearchParams(location.search).get('saved_session')`))
	require.NoError(t, err)
	defer ro.cfg.Agent.Close(defaultOwnerID, buildSession)
	run(chromedp.Click(chromedp.CSS("#modify-grabber")))
	wait(`document.querySelector('#modify-mode').dataset.surface === 'conversation' && !document.querySelector('#messages').innerText.includes('linked service')`)
	run(chromedp.SendKeys(chromedp.CSS("#modify-reply-text"), "Rename the heading"),
		chromedp.Click(chromedp.CSS(`#modify-reply button[type="submit"]`)))
	wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#messages').innerText.includes('Rename the heading')`)
	require.Equal(t, []string{agent.WithConnectionNotice("Show my next three meetings", "Google Calendar"), "Rename the heading"},
		messagesWithRole(lastTurn(t, h.llm), "user"))
}
