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
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

func TestAgentThemeChoiceBrowser(t *testing.T) {
	h := newPiHarness(t)
	app := httptest.NewServer(h.router)
	renderMux := http.NewServeMux()
	render := httptest.NewServer(renderMux)
	h.router.cfg.AppOrigin = app.URL
	h.router.cfg.RenderOrigin = render.URL
	renderMux.Handle("/", h.router.RenderHandler(testRenderStore(h.router)))
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	ctx, timeout := context.WithTimeout(ctx, 120*time.Second)
	defer func() { timeout(); closeTab(); render.Close(); app.CloseClientConnections(); app.Close() }()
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
	lookOf := func() string {
		t.Helper()
		look, err := h.router.cfg.Store.GetLibraryLook(context.Background(), store.OwnerID(defaultOwnerID))
		require.NoError(t, err)
		return look
	}
	for _, width := range []int64{1280, 390, 320} {
		theme := "light"
		if width == 390 {
			theme = "dark"
		}
		_, err = chromedp.Call(ctx, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: theme}}})
		require.NoError(t, err)
		require.NoError(t, h.router.cfg.Store.SetLibraryLook(context.Background(), store.OwnerID(defaultOwnerID), store.LookGrove))
		body := counterBody
		if width == 390 {
			// A portable artifact with its own override keeps that theme when
			// the library preference changes.
			body = `<html class="jigsmith-ui-v1"><body><main>Theme demo</main></body></html>`
		}
		session, artifact, _, events, unsubscribe := askMockThemeWithBody(t, h, body)
		if width == 390 {
			require.NoError(t, h.router.cfg.Store.UpdateArtifact(context.Background(), int64(store.OwnerID(defaultOwnerID)), artifact, map[string]any{"look": store.LookIris}))
		}
		run(chromedp.EmulateViewport(width, 900), chromedp.Navigate(app.URL+"/artifacts/"+artifact+"?modify=1&live="+session),
			chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-controller="agent-theme"]')`))
		check(fmt.Sprintf(`document.querySelectorAll('[data-controller="agent-theme"] input[name="theme"]').length === %d`, len(themeChoices(messages.EnglishUS))))
		check(`document.querySelector('[data-controller="agent-theme"] input[value="grove"]').checked`)
		check(`document.querySelectorAll('[data-controller="agent-theme"] .theme-preview[data-gallery-theme]').length === document.querySelectorAll('[data-controller="agent-theme"] input[name="theme"]').length`)
		check(`document.documentElement.scrollWidth <= innerWidth`)
		if width == 390 {
			check(`document.documentElement.dataset.galleryTheme === 'iris'`)
		}
		if dir := os.Getenv("JIGSMITH_REVIEW_DIR"); dir != "" {
			require.NoError(t, os.MkdirAll(dir, 0755))
			run(chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-interaction-id]').scrollIntoView({block:'start'})`))
			shot, err := chromedp.Run(ctx, chromedp.CaptureScreenshot())
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("theme-card-%d.png", width)), shot, 0644))
		}
		switch width {
		case 1280:
			run(chromedp.Evaluate[chromedp.Void](`window.__frameBefore = document.querySelector('#live-artifact-frame').contentWindow`))
			run(chromedp.Poll[chromedp.Void](`document.activeElement?.id.startsWith('agent-interaction-')`))
			run(chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-controller="agent-theme"] input[value="grove"]').focus()`))
			check(`document.activeElement.matches('[data-controller="agent-theme"] input[value="grove"]')`)
			run(chromedp.KeyEvent(kb.ArrowRight))
			check(`document.querySelector('[data-controller="agent-theme"] input[value="tide"]').checked`)
			run(chromedp.Evaluate[chromedp.Void](`window.__tide = {...document.querySelector('[data-controller="agent-theme"] input[value="tide"]').dataset}`))
			run(chromedp.KeyEvent(kb.Tab))
			check(`document.activeElement.matches('[data-controller="agent-theme"] button[type="submit"]')`)
			run(chromedp.KeyEvent(kb.Enter))
			run(chromedp.Poll[chromedp.Void](`document.querySelector('[data-interaction-id]')?.dataset.pending === 'false' && document.querySelector('.question-completed')?.textContent.includes('Theme set to Tide.')`))
			run(chromedp.Poll[chromedp.Void](`document.documentElement.dataset.galleryTheme === 'tide'`))
			check(`document.querySelector('#live-artifact-frame').contentWindow !== window.__frameBefore`)
			check(`document.querySelector('meta[name="theme-color"][media*="light"]').content === window.__tide.chromeLight && document.querySelector('meta[name="theme-color"][media*="dark"]').content === window.__tide.chromeDark`)
			check(`document.activeElement && document.activeElement.id.startsWith('agent-interaction-')`)
			require.Equal(t, store.LookTide, lookOf())
			settles(t, events, 1)

			// Remount after the card is replaced: a second prompt opens a new
			// controller instance, and the persisted choice is selected.
			prompt := doJSON(t, h.router, http.MethodPost, "/api/agent/sessions/"+session+"/prompt", map[string]string{"message": "mock-choose-theme"})
			require.Equal(t, http.StatusAccepted, prompt.Code, prompt.Body.String())
			seen := awaitEvent(t, events, func(line string) bool {
				return strings.Contains(line, `"jigsmith_interaction"`) && strings.Contains(line, `"pending":true`)
			}, "the second theme card")
			var request struct {
				RequestID string `json:"requestId"`
			}
			require.NoError(t, json.Unmarshal([]byte(seen[len(seen)-1]), &request))
			run(chromedp.Poll[chromedp.Void](fmt.Sprintf(`(document.getElementById(%q)?.querySelector('input[value="tide"]')?.checked) === true`, "agent-interaction-"+request.RequestID)))
			run(chromedp.Click(chromedp.CSS(`[data-action="agent-theme#cancel"]`)),
				chromedp.Poll[chromedp.Void](`document.querySelector('[data-interaction-id]')?.dataset.pending === 'false' && document.querySelector('.question-skipped')?.textContent.includes('Theme not changed.')`))
			require.Equal(t, store.LookTide, lookOf())
			settles(t, events, 1)
		case 390:
			run(chromedp.Evaluate[chromedp.Void](`window.__frameBefore = document.querySelector('#live-artifact-frame').contentWindow; window.__themeAnswers = []; document.addEventListener('jigsmith:modify-preview-request', event => { if (event.detail?.kind === 'theme' && event.detail.response) event.detail.response.then(answer => window.__themeAnswers.push(answer)); });`))
			run(chromedp.Click(chromedp.CSS(`[data-controller="agent-theme"] input[value="studio"]`)),
				chromedp.Click(chromedp.CSS(`[data-controller="agent-theme"] [type="submit"]`)),
				chromedp.Poll[chromedp.Void](`document.querySelector('[data-interaction-id]')?.dataset.pending === 'false' && document.querySelector('.question-completed')?.textContent.includes('Theme set to Studio.') && document.documentElement.dataset.galleryTheme === 'iris'`),
				chromedp.Poll[chromedp.Void](`window.__themeAnswers.includes('unchanged')`))
			check(`document.querySelector('#live-artifact-frame').contentWindow === window.__frameBefore`)
			require.Equal(t, store.LookStudio, lookOf())
			settles(t, events, 1)
		default:
			run(chromedp.Click(chromedp.CSS(`[data-action="agent-theme#cancel"]`)),
				chromedp.Poll[chromedp.Void](`document.querySelector('[data-interaction-id]')?.dataset.pending === 'false' && document.querySelector('.question-skipped')?.textContent.includes('Theme not changed.') && document.documentElement.dataset.galleryTheme === 'grove'`))
			require.Equal(t, store.LookGrove, lookOf())
			settles(t, events, 1)
		}
		check(`document.documentElement.scrollWidth <= innerWidth`)
		check(`!document.querySelector('[data-controller="agent-theme"] input[name="theme"]')`)
		unsubscribe()
	}
}
