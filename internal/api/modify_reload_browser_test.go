package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A reload in the middle of a Modify turn reattaches to the same process
// instead of closing it (Exh-f6ok, carried from the agent page into Modify).
// The page's address names the conversation it is sending into; the reloaded
// page watches the turn it left, takes the conversation back once it settles,
// and shows every row once whatever the replay cursor covers (Exh-j8wc).
func TestModifyConversationReloadBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t, "--disable-back-forward-cache"))
	require.NoError(t, err)
	h := newPiHarness(t)
	// Hold the provider's answer after the write, so the reload lands while
	// the turn is running and before any transcript is stored.
	var heldOnce atomic.Bool
	held, release := make(chan struct{}), make(chan struct{})
	releaseAnswer := sync.OnceFunc(func() { close(release) })
	defer releaseAnswer()
	mock := h.llm.inner
	h.llm.inner = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := readBodyKeep(r)
		if strings.Contains(body, "Updated artifact ") && heldOnce.CompareAndSwap(false, true) {
			close(held)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		mock.ServeHTTP(w, r)
	})
	ro := h.router
	artifactID := createArtifact(t, ro, map[string]any{"title": "Counter", "body": counterBody})

	app := httptest.NewServer(ro)
	defer app.Close()
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	run := func(actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, actions...))
	}
	wait := func(expression string) {
		t.Helper()
		if err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](expression)); err != nil {
			state, _ := chromedp.Run(context.WithoutCancel(ctx), chromedp.Evaluate[string](`JSON.stringify({url: location.href,
				mode: {...document.querySelector('#modify-mode')?.dataset}, stop: document.getElementById('modify-stop')?.hidden, status: document.getElementById('modify-reply-status')?.textContent, request: document.getElementById('modify-request')?.value, reply: document.getElementById('modify-reply-text')?.value, composerStatus: document.querySelector('.modify-composer-status, #modify-composer-status')?.textContent,
				messages: Array.from(document.querySelectorAll('#messages > *')).map(n => n.className + ': ' + n.textContent.slice(0, 80))})`))
			t.Fatalf("waiting for %s: %v\nstate: %s", expression, err, state)
		}
	}
	reload := func() {
		t.Helper()
		_, err := chromedp.RunResponse(ctx, chromedp.Reload())
		require.NoError(t, err)
	}
	query := func(key string) string {
		t.Helper()
		value, err := chromedp.Run(ctx, chromedp.Evaluate[string](fmt.Sprintf("new URLSearchParams(location.search).get(%q) || ''", key)))
		require.NoError(t, err)
		return value
	}
	// The conversation's reply box sends once it is open; before that the
	// pill's field does.
	send := func(message string) {
		t.Helper()
		run(chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`(() => {
			const open = document.querySelector('#modify-mode').dataset.surface === 'conversation';
			const field = document.querySelector(open ? '#modify-reply-text' : '#modify-request');
			field.value = %q;
			field.dispatchEvent(new Event('input', {bubbles: true}));
			if (open) document.querySelector('#modify-reply').requestSubmit();
			else document.querySelector('#modify-send').click();
		})()`, message)))
	}
	rows := func(kind, text string, count int) string {
		// Rows are #messages' children: one the stream drew, or one the server
		// rendered for the attachment (agentTranscriptRows).
		return fmt.Sprintf(`Array.from(document.querySelectorAll('#messages > *')).filter(row => (row.matches('.modify-message-%s, .msg.%s') || (%q === 'assistant' && row.matches('.agent-message'))) && row.textContent.includes(%q)).length === %d`, kind, kind, kind, text, count)
	}
	const firstPrompt = "Make the button purple"
	const secondPrompt = "Help me plan meals for my family."
	const firstAnswer = "The preview on the right is live"
	const running = `!document.getElementById('modify-stop').hidden || document.querySelector('#modify-mode').dataset.run === 'working'`
	const idle = `document.querySelector('#modify-mode').dataset.run === 'idle'`
	const conversationOpen = `document.querySelector('#modify-mode').dataset.surface === 'conversation'`

	run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/artifacts/"+artifactID+"?modify=1"))
	wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify'`)
	send(firstPrompt)
	wait(`new URLSearchParams(location.search).has('saved_session')`)
	sessionID := query("saved_session")
	require.NotEmpty(t, sessionID)
	session := ro.cfg.Agent.Get(defaultOwnerID, sessionID)
	require.NotNil(t, session)
	defer ro.cfg.Agent.Close(defaultOwnerID, sessionID)
	select {
	case <-held:
	case <-ctx.Done():
		t.Fatal("the provider did not answer after the write")
	}
	stored, err := ro.cfg.Store.GetTranscript(ctx, defaultOwnerID, artifactID, sessionID)
	require.NoError(t, err)
	require.Nil(t, stored)
	// The attachment says the turn is running, so a page reattaching before
	// the replay arrives never takes the conversation back mid-turn.
	ticket := doJSON(t, ro, http.MethodPost, "/api/agent/sessions/"+sessionID+"/ticket", nil)
	require.Equal(t, http.StatusCreated, ticket.Code, ticket.Body.String())
	assert.Contains(t, ticket.Body.String(), `"running":true`)

	// Only the owner's page confirms the address; anybody else's reads nothing.
	ownerPage := getPage(t, ro, "/artifacts/"+artifactID+"?saved_session="+sessionID)
	assert.Contains(t, ownerPage, `data-modify-live-session="`+sessionID+`"`)
	assert.Contains(t, ownerPage, `data-modify-reload-session="true"`)

	reload()
	wait(conversationOpen + " && (" + running + ") && " + rows("user", firstPrompt, 1))
	require.Same(t, session, ro.cfg.Agent.Get(defaultOwnerID, sessionID), "the reload kept the running process")
	releaseAnswer()
	wait(idle + " && " + rows("assistant", firstAnswer, 1))
	keptConversation(t, ro, artifactID, sessionID, 1)

	// Reload a settled process, then keep using the same conversation.
	reload()
	wait(conversationOpen + " && " + rows("user", firstPrompt, 1) + " && " + rows("assistant", firstAnswer, 1))
	send(secondPrompt)
	wait(`!!document.querySelector('[data-question-form]')`)
	require.Equal(t, sessionID, query("saved_session"))
	// The first turn is stored and the second is waiting on a question.
	// Reattaching keeps both without drawing a row twice.
	reload()
	wait(`!!document.querySelector('[data-question-form]') && ` +
		rows("user", firstPrompt, 1) + " && " + rows("user", secondPrompt, 1) + " && " + rows("assistant", firstAnswer, 1))
	run(chromedp.Click(chromedp.CSS("[data-question-choice]")), chromedp.Click(chromedp.CSS(".question-submit")))
	wait(idle + ` && !document.querySelector('[data-question-form]')`)
	keptConversation(t, ro, artifactID, sessionID, 2)

	// Once the process is gone the address reads what was kept of it.
	closeAndWait(t, ro, sessionID)
	reload()
	wait(`new URLSearchParams(location.search).get('conversation') === ` + fmt.Sprintf("%q", sessionID) +
		` && !!document.querySelector('#history-messages')`)
}

// readBodyKeep reads a request body and puts it back for the next handler.
func readBodyKeep(r *http.Request) string {
	if r.Body == nil {
		return ""
	}
	raw, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return string(raw)
}
