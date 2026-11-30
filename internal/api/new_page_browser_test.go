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

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/chromium"
	"github.com/momja/Exhibit/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/require"
)

func TestNewPageChooserBrowser(t *testing.T) {
	r := newTestRouter(t)
	// An agent-capable instance: these tests drive the brief, and Build is the
	// control a server without an agent deliberately turns off (Exh-xj41).
	r.cfg.Agent = &agent.Manager{}
	app := httptest.NewServer(r)
	defer app.Close()
	r.cfg.AppOrigin = app.URL
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, cancel, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer cancel()
	ctx, timeout := context.WithTimeout(ctx, 90*time.Second)
	defer timeout()

	for _, width := range []int64{320, 375, 390, 430, 1280} {
		for _, scheme := range []string{"light", "dark"} {
			t.Run(fmt.Sprintf("%d/%s", width, scheme), func(t *testing.T) {
				_, err := chromedp.Call(ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: width, Height: 844, DeviceScaleFactor: 1})
				require.NoError(t, err)
				_, err = chromedp.Call(ctx, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: scheme}}})
				require.NoError(t, err)
				require.NoError(t, chromedp.Do(ctx, chromedp.Navigate(app.URL+"/new")))
				for _, mode := range []string{"agent", "paste", "url"} {
					require.NoError(t, chromedp.Do(ctx, chromedp.Click(chromedp.CSS(`.route[data-mode="`+mode+`"]`))))
					fits, err := chromedp.Run(ctx, chromedp.Evaluate[bool](`(() => {
						const routes = [...document.querySelectorAll('.route')];
						const selected = document.querySelector('.route[aria-pressed="true"]');
						if (document.querySelectorAll('.route[aria-pressed="true"]').length !== 1) return false;
						if (document.documentElement.scrollWidth > innerWidth) return false;
						if (!routes.every(el => {const r = el.getBoundingClientRect(); return r.width >= 44 && r.height >= 44})) return false;
						const note = document.querySelector('#route-description');
						if (innerWidth > 640) return !note.getClientRects().length && routes.every(el => el.querySelector('.route-note').getClientRects().length);
						const panel = document.querySelector('.ingest-panel:not([hidden])');
						const action = panel.querySelector('.ingest-foot button').getBoundingClientRect();
						return routes.every(el => !el.querySelector('.route-note').getClientRects().length) &&
							note.textContent === selected.querySelector('.route-note').textContent &&
							note.getBoundingClientRect().top >= document.querySelector('.routes').getBoundingClientRect().bottom &&
							panel.getBoundingClientRect().top >= note.getBoundingClientRect().bottom &&
							panel.getBoundingClientRect().top - note.getBoundingClientRect().bottom <= 24 && action.bottom < innerHeight &&
							[...panel.querySelectorAll('.field,.btn,.snapshot-row')].filter(el => el.getClientRects().length).every(el => el.getBoundingClientRect().height >= 44);
					})()`))
					require.NoError(t, err)
					require.True(t, fits, "%s: compact choices, one explanation and reachable action", mode)
					if dir := os.Getenv("NEW_PAGE_SCREENSHOT_DIR"); dir != "" {
						require.NoError(t, os.MkdirAll(dir, 0755))
						shot, err := chromedp.Run(ctx, chromedp.Screenshot(chromedp.CSS(`body`)))
						require.NoError(t, err)
						require.NoError(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d-%s-%s.png", width, scheme, mode)), shot, 0644))
					}
				}
				if width > 640 {
					return
				}
				// Stress the actual page with long labels and twice its computed text
				// sizes, without shrinking touch targets or clipping the page to hide overflow.
				require.NoError(t, chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`
					document.querySelector('[data-mode="agent"] .route-label-compact').textContent = 'Build with an assistant';
					document.querySelector('[data-mode="paste"] .route-label-compact').textContent = 'Paste saved HTML source';
					document.querySelector('[data-mode="url"] .route-label-compact').textContent = 'Import from a website address';
					const sizes = [...document.querySelectorAll('main, main *')].map(el => [el, parseFloat(getComputedStyle(el).fontSize)]);
					for (const [el, size] of sizes) el.style.fontSize = size * 2 + 'px';
				`)))
				inset := int64(34)
				_, err = chromedp.Call(ctx, emulation.SetSafeAreaInsetsOverride, emulation.SetSafeAreaInsetsOverrideParams{Insets: &emulation.SafeAreaInsets{Bottom: &inset}})
				require.NoError(t, err)
				for _, mode := range []string{"agent", "paste", "url"} {
					require.NoError(t, chromedp.Do(ctx,
						chromedp.Click(chromedp.CSS(`.route[data-mode="`+mode+`"]`)),
						chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, document.documentElement.scrollHeight)`)))
					fits, err := chromedp.Run(ctx, chromedp.Evaluate[bool](`(() => {
						const action = document.querySelector('.ingest-panel:not([hidden]) .ingest-foot button').getBoundingClientRect();
						return document.documentElement.scrollWidth <= innerWidth && action.top >= 0 && action.bottom <= innerHeight - 34 &&
							[...document.querySelectorAll('.route')].every(el => el.scrollWidth <= el.clientWidth);
					})()`))
					require.NoError(t, err)
					require.True(t, fits, "%s: enlarged text wraps and the action scrolls above the safe area", mode)
				}
				zero := int64(0)
				_, err = chromedp.Call(ctx, emulation.SetSafeAreaInsetsOverride, emulation.SetSafeAreaInsetsOverrideParams{Insets: &emulation.SafeAreaInsets{Bottom: &zero}})
				require.NoError(t, err)
			})
		}
	}
}

func TestNewPageModeSwitchBrowser(t *testing.T) {
	for _, width := range []int64{390, 1280} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			r := newTestRouter(t)
			// Build has to be live for this test: it drives the brief's create and
			// hand-off, which a server with no agent turns off (Exh-xj41).
			r.cfg.Agent = &agent.Manager{}
			payloads := make(chan map[string]any, 4)
			var buildCreates int32
			app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodPost && req.URL.Path == "/api/artifacts" {
					var payload map[string]any
					if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
					payloads <- payload
					body, _ := payload["body"].(string)
					if strings.Contains(body, "Waiting for its first build") {
						// An agent build: refuse the first attempt, then create,
						// so the test can show a definite refusal spending
						// nothing and a second press creating exactly one item.
						if atomic.AddInt32(&buildCreates, 1) == 1 {
							http.Error(w, "Test build refusal", http.StatusBadRequest)
							return
						}
						w.Header().Set("Content-Type", "application/json")
						fmt.Fprint(w, `{"artifact":{"id":"new-build"}}`)
						return
					}
					// Keep the form mounted to verify values survive a server refusal.
					http.Error(w, "Test ingest refusal", http.StatusBadRequest)
					return
				}
				if strings.HasSuffix(req.URL.Path, "/gallery/modify-build.js") {
					// The asset registry is the lead's to wire at integration;
					// until it lists this module, serve the same source file the
					// next build copies, so the hand-off can be driven here. The
					// path is versioned (/assets/v/<hash>/…), hence the suffix.
					module, err := os.ReadFile(filepath.Join("..", "..", "web", "gallery", "modify-build.js"))
					if err != nil {
						http.NotFound(w, req)
						return
					}
					w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
					_, _ = w.Write(module)
					return
				}
				r.ServeHTTP(w, req)
			}))
			defer app.Close()
			r.cfg.AppOrigin = app.URL
			browser, err := chromium.New(chromiumtest.Start(t))
			require.NoError(t, err)
			ctx, cancel, err := browser.Tab(context.Background())
			require.NoError(t, err)
			defer cancel()
			ctx, timeout := context.WithTimeout(ctx, 30*time.Second)
			defer timeout()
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
			run(chromedp.EmulateViewport(width, 844), chromedp.Navigate(app.URL+"/new"))
			check(`!document.querySelector('#agent-panel').hidden && !document.querySelector('.cm-editor') && document.querySelector('[data-mode="agent"]').getAttribute('aria-pressed') === 'true'`)
			run(chromedp.Click(chromedp.CSS(`#agent-panel button[type="submit"]`)))
			check(`location.pathname === '/new' && document.activeElement.id === 'agent-description' && !sessionStorage.getItem('exhibit:modify-build-brief') && document.querySelector('#agent-description').value === ''`)
			run(chromedp.SendKeys(chromedp.CSS(`#agent-title`), "Session timer"), chromedp.SendKeys(chromedp.CSS(`#agent-description`), "Keep my session time"),
				chromedp.Focus(chromedp.CSS(`[data-mode="agent"]`)), chromedp.KeyEvent(kb.Tab))
			check(`document.activeElement.dataset.mode === 'paste' && document.activeElement.matches(':focus-visible') && getComputedStyle(document.activeElement).outlineStyle === 'solid'`)
			run(chromedp.KeyEvent(kb.Enter), chromedp.WaitVisible(chromedp.CSS(`.cm-editor`)))
			check(`document.activeElement.dataset.mode === 'paste' && document.querySelector('#snapshot-row').hidden && document.querySelector('#url-field').hidden`)
			run(chromedp.Click(chromedp.CSS(`#ingest-panel .ingest-foot button`)))
			check(`document.querySelector('#body-error').textContent === 'Paste HTML first.' && !document.querySelector('#body-error').hidden && document.activeElement.getAttribute('aria-label') === 'HTML source'`)
			run(chromedp.SendKeys(chromedp.CSS(`#title`), "Saved source"), chromedp.SendKeys(chromedp.CSS(`.cm-content`), "Preserved source"),
				chromedp.Evaluate[chromedp.Void](`window.originalEditor = document.querySelector('.cm-editor')`),
				chromedp.Focus(chromedp.CSS(`[data-mode="paste"]`)), chromedp.KeyEvent(kb.Tab), chromedp.KeyEvent(" "))
			check(`document.activeElement.dataset.mode === 'url' && !document.querySelector('#snapshot-row').hidden && document.querySelector('#source-field').hidden`)
			run(chromedp.Click(chromedp.CSS(`#ingest-panel .ingest-foot button`)))
			check(`document.querySelector('#url-input-error').textContent === 'Enter a URL first.' && !document.querySelector('#url-input-error').hidden && document.activeElement.id === 'url-input'`)
			run(chromedp.SendKeys(chromedp.CSS(`#url-input`), "https://example.test/tool.html"), chromedp.Click(chromedp.CSS(`#snapshot-toggle`)),
				chromedp.Click(chromedp.CSS(`[data-mode="agent"]`)))
			check(`document.querySelector('#agent-title').value === 'Session timer' && document.querySelector('#agent-description').value === 'Keep my session time'`)
			run(chromedp.Click(chromedp.CSS(`[data-mode="paste"]`)))
			check(`document.querySelector('.cm-editor') === originalEditor && document.querySelectorAll('.cm-editor').length === 1 && document.querySelector('#body').value === 'Preserved source' && document.querySelector('#title').value === 'Saved source'`)
			run(chromedp.Click(chromedp.CSS(`#ingest-panel .ingest-foot button`)), chromedp.Poll[chromedp.Void](`document.querySelector('#status').textContent === 'Couldn’t add the artifact: Test ingest refusal'`))
			select {
			case payload := <-payloads:
				require.Equal(t, "Preserved source", payload["body"])
				require.NotContains(t, payload, "snapshot")
				require.NotContains(t, payload, "url")
			case <-ctx.Done():
				t.Fatal("paste did not submit")
			}
			run(chromedp.Click(chromedp.CSS(`[data-mode="url"]`)))
			check(`document.querySelector('#url-input').value === 'https://example.test/tool.html' && !document.querySelector('#snapshot-toggle').checked`)
			run(chromedp.Click(chromedp.CSS(`#ingest-panel .ingest-foot button`)), chromedp.Poll[chromedp.Void](`document.querySelector('#status').textContent === 'Couldn’t add the artifact: Test ingest refusal'`))
			select {
			case payload := <-payloads:
				require.Equal(t, "https://example.test/tool.html", payload["url"])
				require.Equal(t, false, payload["snapshot"])
				require.NotContains(t, payload, "body")
			case <-ctx.Done():
				t.Fatal("URL did not submit")
			}
			run(chromedp.Click(chromedp.CSS(`[data-mode="agent"]`)))
			// Build with agent creates the artifact here and hands its brief to
			// the artifact page in Modify. A definite refusal spends nothing, so
			// the brief and the form stay exactly as they were.
			run(chromedp.Click(chromedp.CSS(`#agent-panel button[type="submit"]`)),
				chromedp.Poll[chromedp.Void](`document.querySelector('#agent-status').textContent === 'Couldn’t create the artifact: Test build refusal'`))
			check(`location.pathname === '/new' && !document.querySelector('#agent-panel button[type="submit"]').disabled && document.querySelector('#agent-description').value === 'Keep my session time' && !sessionStorage.getItem('exhibit:modify-build-brief')`)
			select {
			case payload := <-payloads:
				require.Equal(t, "Session timer", payload["title"])
				require.Contains(t, payload["body"], "Waiting for its first build.")
				require.NotContains(t, payload["body"], "Keep my session time", "the brief never enters the artifact")
			case <-ctx.Done():
				t.Fatal("the build did not create an artifact")
			}

			// Two presses while the first is in flight are one create, and the
			// brief travels in storage rather than in the URL.
			run(chromedp.Evaluate[chromedp.Void](`(() => {
				const build = document.querySelector('#agent-panel button[type="submit"]');
				build.click();
				build.click();
			})()`))
			// The create navigates; the poll starts a new evaluation on the page
			// that replaced this one.
			// The presses navigate; let that document replace this one before
			// reading where the build went.
			require.NoError(t, chromedp.Do(ctx, chromedp.Sleep(300*time.Millisecond)))
			run(chromedp.Poll[chromedp.Void](`location.pathname === '/artifacts/new-build'`))
			check(`location.search === '?modify=1&build=1' && !location.href.includes('Keep') && !location.href.includes('session')`)
			check(`JSON.parse(sessionStorage.getItem('exhibit:modify-build-brief')).artifactId === 'new-build' && JSON.parse(sessionStorage.getItem('exhibit:modify-build-brief')).title === 'Session timer' && JSON.parse(sessionStorage.getItem('exhibit:modify-build-brief')).description === 'Keep my session time'`)
			select {
			case payload := <-payloads:
				require.Equal(t, "Session timer", payload["title"])
			case <-ctx.Done():
				t.Fatal("the build did not create an artifact")
			}
			select {
			case extra := <-payloads:
				t.Fatalf("the build created a second artifact: %v", extra)
			case <-time.After(300 * time.Millisecond):
			}
		})
	}
}
