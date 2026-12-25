package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/connectors"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPIConnectorApprovalBrowser(t *testing.T) {
	h := newPiHarness(t)
	app := httptest.NewServer(h.router)
	h.router.cfg.AppOrigin = app.URL
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	ctx, timeout := context.WithTimeout(ctx, 120*time.Second)
	defer func() { timeout(); closeTab(); app.CloseClientConnections(); app.Close() }()
	run := func(actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, actions...))
	}
	check := func(js string) {
		t.Helper()
		ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool](js))
		require.NoError(t, err)
		require.True(t, ok, js)
	}
	for _, width := range []int64{1280, 390, 320} {
		theme := "light"
		if width == 390 {
			theme = "dark"
		}
		_, err = chromedp.Call(ctx, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: theme}}})
		require.NoError(t, err)
		session, artifact, _, _, unsubscribe := askMockAPIConnector(t, h)
		run(chromedp.EmulateViewport(width, 1000), chromedp.Navigate(app.URL+"/artifacts/"+artifact+"?modify=1&live="+session), chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-controller="agent-api-connector"]')`))
		check(`document.querySelector('.connector-trust input').checked === false`)
		check(`document.querySelector('.connector-key input').type === 'password' && document.querySelector('.connector-key input').value === ''`)
		run(chromedp.Click(chromedp.CSS(`[data-controller="agent-api-connector"] [type="submit"]`)))
		check(`document.querySelector('[data-interaction-id]').dataset.pending === 'true'`)
		run(chromedp.SendKeys(chromedp.CSS(`.connector-key input`), "browser-private-key"), chromedp.Click(chromedp.CSS(`[data-controller="agent-api-connector"] [type="submit"]`)))
		check(`document.querySelector('[data-interaction-id]').dataset.pending === 'true'`)
		check(`document.documentElement.scrollWidth <= innerWidth`)
		if dir := os.Getenv("JIGSMITH_REVIEW_DIR"); dir != "" {
			require.NoError(t, os.MkdirAll(dir, 0755))
			run(chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-interaction-id]').scrollIntoView({block:'start'})`))
			shot, err := chromedp.Run(ctx, chromedp.CaptureScreenshot())
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("connector-%d.png", width)), shot, 0644))
		}
		if width == 1280 {
			run(chromedp.Evaluate[chromedp.Void](`document.querySelector('.connector-key input').value = 'sk-proj-fake-wrong-domain'`),
				chromedp.Click(chromedp.CSS(`.connector-trust input`)),
				chromedp.Click(chromedp.CSS(`[data-controller="agent-api-connector"] [type="submit"]`)),
				chromedp.Poll[chromedp.Void](`document.querySelector('.interaction-status')?.textContent.includes('normally goes to') && document.querySelector('.connector-key input')?.value === '' && !document.querySelector('.connector-trust input')?.checked`))
			check(`document.querySelector('[data-interaction-id]').dataset.pending === 'true' && !document.querySelector('.connector-trust input').checked`)
			run(chromedp.SendKeys(chromedp.CSS(`.connector-key input`), "browser-private-key"))
			run(chromedp.Evaluate[chromedp.Void](`window.beforeLink = true`),
				chromedp.Click(chromedp.CSS(`.connector-trust input`)), chromedp.Click(chromedp.CSS(`[data-controller="agent-api-connector"] [type="submit"]`)),
				chromedp.Poll[chromedp.Void](`!document.querySelector('.connector-key') && document.querySelector('[data-connected]')?.textContent.includes('can use this connection')`),
				// Linking offers a reload and leaves the page alone until then.
				chromedp.Poll[chromedp.Void](`!document.querySelector('#site-reload-banner').hidden && window.beforeLink === true`),
				chromedp.Click(chromedp.CSS(`#site-reload`)))
			// An evaluation in flight during the reload fails, so keep asking.
			require.EventuallyWithT(t, func(c *assert.CollectT) {
				ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool](`!window.beforeLink && !!document.querySelector('[data-connected]')`))
				assert.NoError(c, err)
				assert.True(c, ok)
			}, 30*time.Second, 100*time.Millisecond)
		} else {
			run(chromedp.Click(chromedp.CSS(`[data-action="agent-api-connector#deny"]`)), chromedp.Poll[chromedp.Void](`!document.querySelector('.connector-key') && document.querySelector('.interaction-status')?.textContent.includes('Connection declined')`))
		}
		check(`!document.querySelector('input[type="password"]') || document.querySelector('input[type="password"]').value === ''`)

		connections, err := h.router.cfg.Connections.List(context.Background(), defaultOwnerID)
		require.NoError(t, err)
		for _, c := range connections {
			require.NoError(t, h.router.cfg.Connections.Revoke(context.Background(), defaultOwnerID, c.ID))
		}
		unsubscribe()
	}
}

// Cancel delivery after the durable decision commits, before any pipe write.
// Continue must use the current revision and send the saved outcome without
// another credential field, approval or decline.
func TestAPIConnectorDeliveryPendingContinueBrowser(t *testing.T) {
	h := newPiHarness(t)
	session, artifact, requestID, _, unsubscribe := askMockAPIConnector(t, h)
	defer unsubscribe()
	s := h.router.cfg.Agent.Get(defaultOwnerID, session)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := s.ResolveInteraction(ctx, requestID, 1, agent.InteractionAPIConnector,
		func(ctx context.Context, current agent.Interaction) (agent.InteractionCompletion, error) {
			_, err := h.router.cfg.Connections.ResolveAPIProposal(ctx, defaultOwnerID, artifact, current.ProposalID, false, "", "", "", connectors.UnlimitedLimits())
			if err != nil {
				return agent.InteractionCompletion{}, err
			}
			cancel()
			return agent.APIConnectorCompletion("denied")
		})
	require.ErrorIs(t, err, agent.ErrInteractionDeliveryPending)
	w := doJSON(t, h.router, http.MethodPost, "/api/agent/sessions/"+session+"/prompt", map[string]string{"message": "continue"})
	require.Equal(t, http.StatusConflict, w.Code)
	require.Contains(t, w.Body.String(), "Review the connection request in the conversation. Never send a key in chat.")
	app := httptest.NewServer(h.router)
	h.router.cfg.AppOrigin = app.URL
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	browserCtx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	browserCtx, timeout := context.WithTimeout(browserCtx, 60*time.Second)
	defer func() { timeout(); closeTab(); app.CloseClientConnections(); app.Close() }()
	require.NoError(t, chromedp.Do(browserCtx,
		chromedp.EmulateViewport(1280, 1000),
		chromedp.Navigate(app.URL+"/artifacts/"+artifact+"?modify=1&live="+session),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-action="submit->agent-api-connector#resume"]') && !document.querySelector('.connector-key')`)))
	if dir := os.Getenv("JIGSMITH_REVIEW_DIR"); dir != "" {
		require.NoError(t, os.MkdirAll(dir, 0755))
		shot, err := chromedp.Run(browserCtx, chromedp.CaptureScreenshot())
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "connector-continue.png"), shot, 0644))
	}
	require.NoError(t, chromedp.Do(browserCtx,
		chromedp.Click(chromedp.CSS(`[data-action="submit->agent-api-connector#resume"] button`)),
		chromedp.Poll[chromedp.Void](`document.querySelector('[data-interaction-id]')?.dataset.pending === 'false' && !document.querySelector('[data-action="submit->agent-api-connector#resume"]') && document.querySelector('.interaction-status')?.textContent.includes('Connection declined')`)))
	connections, err := h.router.cfg.Connections.List(context.Background(), defaultOwnerID)
	require.NoError(t, err)
	require.Empty(t, connections)
}
