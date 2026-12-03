package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Exhibit/internal/chromium"
	"github.com/momja/Exhibit/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentConversationReloadBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t, "--disable-back-forward-cache"))
	require.NoError(t, err)
	h := newPiHarness(t)
	// Hold the provider's answer after create_artifact, so reload happens
	// after the artifact href changes and before any transcript is stored.
	var providerCalls atomic.Int32
	held, release := make(chan struct{}), make(chan struct{})
	releaseAnswer := sync.OnceFunc(func() { close(release) })
	defer releaseAnswer()
	mock := h.llm.inner
	h.llm.inner = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if providerCalls.Add(1) == 2 {
			close(held)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		mock.ServeHTTP(w, r)
	})

	app := httptest.NewServer(h.router)
	defer app.Close()
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	run := func(actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, actions...))
	}
	wait := func(expression string) {
		t.Helper()
		run(chromedp.Poll[chromedp.Void](expression))
	}
	reload := func() {
		t.Helper()
		_, err := chromedp.RunResponse(ctx, chromedp.Reload())
		require.NoError(t, err)
	}
	capture := func(name string) {
		t.Helper()
		if dir := os.Getenv("AGENT_RELOAD_SCREENSHOT_DIR"); dir != "" {
			require.NoError(t, os.MkdirAll(dir, 0755))
			shot, err := chromedp.Run(ctx, chromedp.Screenshot(chromedp.CSS("body")))
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), shot, 0644))
		}
	}
	query := func(key string) string {
		t.Helper()
		value, err := chromedp.Run(ctx, chromedp.Evaluate[string](fmt.Sprintf("new URLSearchParams(location.search).get(%q)", key)))
		require.NoError(t, err)
		require.NotEmpty(t, value)
		return value
	}
	send := func(message string) {
		t.Helper()
		run(chromedp.SendKeys(chromedp.CSS("#input"), message), chromedp.Click(chromedp.CSS("#send-btn")))
	}
	rowCount := func(pane, class, text string, count int) string {
		return fmt.Sprintf("Array.from(document.querySelectorAll(%q)).filter(row => row.textContent.includes(%q)).length === %d", pane+" ."+class, text, count)
	}
	const firstPrompt = "Build a reloadable click counter"
	const secondPrompt = "Help me plan meals for my family."
	const firstAnswer = "The preview on the right is live"
	const running = "document.getElementById('stop-btn').style.display === ''"
	const settled = "document.getElementById('stop-btn').style.display === 'none'"

	run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/agent"))
	wait("typeof window.send === 'function'")
	send(firstPrompt)
	wait("new URLSearchParams(location.search).has('artifact') && " + running)
	sessionID, artifactID := query("saved_session"), query("artifact")
	ro := h.router
	session := ro.cfg.Agent.Get(defaultOwnerID, sessionID)
	require.NotNil(t, session)
	defer ro.cfg.Agent.Close(defaultOwnerID, sessionID)
	select {
	case <-held:
	case <-ctx.Done():
		t.Fatal("the provider did not request a follow-up after creation")
	}
	stored, err := ro.cfg.Store.GetTranscript(ctx, defaultOwnerID, artifactID, sessionID)
	require.NoError(t, err)
	require.Nil(t, stored)
	// A session that has just become bound may still have an artifact-free
	// URL. Only its owner can resolve the artifact and live chat from that URL.
	pendingURL := "/agent?saved_session=" + sessionID
	ownerPage := getPage(t, ro, pendingURL)
	assert.Contains(t, ownerPage, `data-agent-live-session="`+sessionID+`"`)
	assert.Contains(t, ownerPage, `id="pv-frame"`)
	foreignRequest := httptest.NewRequest(http.MethodGet, pendingURL, nil)
	foreignRequest = foreignRequest.WithContext(withPrincipal(foreignRequest.Context(), Principal{OwnerID: otherOwner}))
	foreignResponse := httptest.NewRecorder()
	ro.agentPage(foreignResponse, foreignRequest)
	assert.Contains(t, foreignResponse.Body.String(), "This conversation is no longer available.")
	assert.NotContains(t, foreignResponse.Body.String(), sessionID)
	assert.NotContains(t, foreignResponse.Body.String(), artifactID)

	reload()
	wait(running + " && " + rowCount("#messages", "user", firstPrompt, 1))
	require.Same(t, session, ro.cfg.Agent.Get(defaultOwnerID, sessionID))
	capture("01-reloaded-running.png")
	releaseAnswer()
	wait(settled + " && " + rowCount("#messages", "assistant", firstAnswer, 1))
	keptConversation(t, ro, artifactID, sessionID, 1)

	// Reload a settled process, then keep using the same live conversation.
	reload()
	wait(settled + " && " + rowCount("#messages", "user", firstPrompt, 1) + " && " + rowCount("#messages", "assistant", firstAnswer, 1))
	send(secondPrompt)
	wait("!!document.querySelector('[data-question-form]')")
	// The first turn is already stored, and the second is blocked on the
	// question. Reattaching must retain both without replaying a row twice.
	reload()
	wait("!!document.querySelector('[data-question-form]') && " +
		rowCount("#messages", "user", firstPrompt, 1) + " && " +
		rowCount("#messages", "user", secondPrompt, 1) + " && " +
		rowCount("#messages", "assistant", firstAnswer, 1))
	run(chromedp.Click(chromedp.CSS("[data-question-choice]")),
		chromedp.Click(chromedp.CSS(".question-submit")))
	wait(settled)
	keptConversation(t, ro, artifactID, sessionID, 2)

	closeAndWait(t, ro, sessionID)
	reload()
	wait(rowCount("#history-messages", "user", firstPrompt, 1) + " && " +
		rowCount("#history-messages", "user", secondPrompt, 1) + " && " +
		rowCount("#history-messages", "assistant", firstAnswer, 1) +
		" && document.getElementById('messages').children.length === 0")
	capture("02-reloaded-stored.png")
	run(chromedp.Click(chromedp.CSS("[data-resume]")))
	wait("!document.getElementById('pane-chat').classList.contains('history-open') && " +
		rowCount("#messages", "user", firstPrompt, 1) + " && " +
		rowCount("#messages", "user", secondPrompt, 1))
	require.Equal(t, sessionID, query("saved_session"))
	require.NotNil(t, ro.cfg.Agent.Get(defaultOwnerID, sessionID))
}
