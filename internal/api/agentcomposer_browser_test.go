package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/chromium"
	"github.com/momja/Exhibit/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/require"
)

func TestAgentComposerEnterBrowser(t *testing.T) {
	router := newTestRouter(t)
	enablePlatformMode(router)
	router.cfg.Agent = &agent.Manager{}
	handler, _ := agentBrowserStream(router, "composer")
	prompts := make(chan string, 4)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/agent/sessions/composer/prompt" {
			var body struct{ Message string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			prompts <- body.Message
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		app.CloseClientConnections()
		app.Close()
	})

	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, timeout := context.WithTimeout(ctx, 15*time.Second)
	defer timeout()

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

	input := chromedp.CSS("#input")
	run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/agent"),
		chromedp.Poll[chromedp.Void](`typeof window.send === 'function'`),
		chromedp.SendKeys(input, "Please update the timer"))

	for _, composition := range []string{"isComposing: true", "keyCode: 229"} {
		// A synthetic keydown does not insert text. Its return value reports
		// whether the page canceled the keyboard's default action.
		check(`document.querySelector('#input').dispatchEvent(new KeyboardEvent('keydown', {
			key: 'Enter', bubbles: true, cancelable: true, ` + composition + `
		}))`)
		check(`document.querySelector('#input').value === 'Please update the timer' &&
			document.querySelector('.msg.user') === null`)
	}

	run(chromedp.KeyEvent(kb.Enter, chromedp.KeyModifiers(chromedp.ModifierShift)),
		chromedp.KeyEvent("Add a reset button"))
	check(`document.querySelector('#input').value === 'Please update the timer\nAdd a reset button' &&
		document.querySelector('.msg.user') === null`)
	run(chromedp.KeyEvent(kb.Enter))
	select {
	case message := <-prompts:
		require.Equal(t, "Please update the timer\nAdd a reset button", message)
	case <-ctx.Done():
		t.Fatal("normal Enter did not submit a prompt")
	}
	check(`document.querySelector('#input').value === '' &&
		document.querySelectorAll('.msg.user').length === 1 &&
		document.querySelector('.msg.user').textContent === 'Please update the timer\nAdd a reset button'`)
}

func TestAgentComposerReadinessBrowser(t *testing.T) {
	for _, mode := range []string{"byok-configured", "byok-pending-brief", "platform"} {
		t.Run(mode, func(t *testing.T) {
			ro := newTestRouter(t)
			ro.cfg.Agent = &agent.Manager{}
			if mode == "platform" {
				enablePlatformMode(ro)
			}
			if mode == "byok-configured" {
				require.Equal(t, http.StatusOK, doJSON(t, ro, "PUT", "/api/agent/key", map[string]string{
					"provider": "anthropic", "api_key": "fixture-key",
				}).Code)
			}
			handler, _ := agentBrowserStream(ro, "readiness")
			keyReady := make(chan struct{})
			var keyReads, starts, prompts atomic.Int64
			promptText := make(chan string, 1)
			app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/agent/key":
					keyReads.Add(1)
					select {
					case <-keyReady:
					case <-r.Context().Done():
						return
					}
				case "POST /api/agent/sessions":
					starts.Add(1)
				case "POST /api/agent/sessions/readiness/prompt":
					if prompts.Add(1) == 1 {
						var request struct{ Message string }
						_ = json.NewDecoder(r.Body).Decode(&request)
						promptText <- request.Message
					}
				}
				handler.ServeHTTP(w, r)
			}))
			defer func() {
				app.CloseClientConnections()
				app.Close()
			}()
			width := int64(390)
			if mode == "platform" {
				width = 1280
			}
			b := newModalBrowser(t, width)
			if mode == "byok-pending-brief" {
				b.run(chromedp.Navigate(app.URL + "/new"))
				b.eval(`sessionStorage.setItem('exhibit:agent-brief', JSON.stringify({title: 'Reading list'}))`)
			}
			b.run(chromedp.Navigate(app.URL + "/agent"))
			b.wait(`typeof window.send === 'function'`)
			draft := "Build a reading list"
			if mode != "platform" {
				b.run(chromedp.Click(chromedp.CSS("#input")), chromedp.KeyEvent(draft),
					chromedp.KeyEvent(kb.Enter), chromedp.Click(chromedp.CSS("#send-btn")))
				b.check(`!document.getElementById('key-modal').open`)
				b.check(`document.getElementById('input').disabled && document.getElementById('send-btn').disabled`)
				require.Zero(t, starts.Load())
				require.Zero(t, prompts.Load())
				if mode == "byok-configured" {
					b.capture("Exh-e2ze/waiting-for-key-status", width)
				}
			}
			close(keyReady)
			b.wait(`!document.getElementById('input').disabled`)
			if mode == "byok-pending-brief" {
				b.wait(`document.getElementById('key-modal').open`)
				draft = "Build a self-contained tool.\n\nTitle: Reading list"
				b.check(fmt.Sprintf(`document.getElementById('input').value === %q`, draft))
				require.Zero(t, prompts.Load())
				b.run(chromedp.Click(chromedp.CSS("#key-cancel")))
				b.wait(`!document.getElementById('key-modal').open`)
				b.check(fmt.Sprintf(`document.getElementById('input').value === %q`, draft))
				require.Zero(t, prompts.Load())
				b.run(chromedp.Click(chromedp.CSS("#key-btn")), chromedp.SendKeys(chromedp.CSS("#key-secret"), "fixture-key"),
					chromedp.Click(chromedp.CSS("#key-save")))
			} else {
				b.run(chromedp.SendKeys(chromedp.CSS("#input"), draft))
				b.check(`!document.getElementById('send-btn').disabled && !document.getElementById('key-modal')?.open`)
				// Click and Enter in the same turn, while session startup is pending.
				b.eval(`document.getElementById('send-btn').click()
					document.getElementById('input').dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter'}))`)
			}
			select {
			case message := <-promptText:
				require.Equal(t, draft, message)
			case <-time.After(5 * time.Second):
				t.Fatal("the composer did not POST its prompt")
			}
			b.check(`document.querySelectorAll('#messages .msg.user').length === 1 &&
				document.getElementById('input').value === '' && !document.getElementById('key-modal')?.open`)
			require.EqualValues(t, 1, starts.Load())
			require.EqualValues(t, 1, prompts.Load())
			if mode == "platform" {
				require.Zero(t, keyReads.Load())
			}
			b.capture("Exh-e2ze/"+mode+"-sent", width)
		})
	}
}

// Exercise the actual composer while a controllable session stream displays
// Stop. Its empty placeholder must fit one line without changing how messages
// wrap or how Shift+Enter inserts a new line.
func TestAgentComposerBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, cancel, err := browser.Tab(context.Background())
	require.NoError(t, err)
	ctx, timeout := context.WithTimeout(ctx, 60*time.Second)
	defer timeout()
	handler, id, events := markdownBrowserFixture(t)
	app := httptest.NewServer(handler)
	defer func() {
		cancel()
		app.CloseClientConnections()
		app.Close()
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

	for _, mode := range []string{"build", "modify"} {
		path := "/agent"
		if mode == "modify" {
			path += "?artifact=" + id
		}
		run(chromedp.EmulateViewport(1280, 900), chromedp.Navigate(app.URL+path),
			chromedp.Poll[chromedp.Void](`typeof window.send === 'function'`),
			chromedp.SendKeys(chromedp.CSS(`#input`), "Start a sample task"),
			chromedp.Click(chromedp.CSS(`#send-btn`)))
		events <- []byte(`{"type":"agent_start"}`)
		run(chromedp.Poll[chromedp.Void](`getComputedStyle(document.querySelector('#stop-btn')).display !== 'none' && document.querySelector('#input').value === ''`))
		for _, scenario := range []struct {
			name  string
			width int64
		}{
			{"phone-320", 320},
			{"phone-390", 390},
			{"desktop-narrow", 1280},
		} {
			for _, fontSize := range []int{16, 24, 32} {
				t.Run(fmt.Sprintf("%s/%s/font-%d", mode, scenario.name, fontSize), func(t *testing.T) {
					// The pane layout follows a matchMedia change event, which
					// lands after the resize; wait for it before using the panes.
					run(chromedp.EmulateViewport(scenario.width, 900),
						chromedp.Poll[chromedp.Void](`document.body.classList.contains('mobile-panes') === matchMedia('(max-width:640px)').matches`))
					if scenario.width > 640 {
						run(chromedp.Focus(chromedp.CSS(`#agent-pane-resizer`)), chromedp.KeyEvent(kb.Home),
							chromedp.Poll[chromedp.Void](`document.querySelector('#pane-chat').getBoundingClientRect().width === 280`))
					}
					run(chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`document.querySelector('#input').style.fontSize = '%dpx'`, fontSize)))
					metrics, err := chromedp.Run(ctx, chromedp.Evaluate[struct {
						ScrollHeight float64 `json:"scrollHeight"`
						ClientHeight float64 `json:"clientHeight"`
						SingleLine   float64 `json:"singleLine"`
						Fits         bool    `json:"fits"`
						Placeholder  string  `json:"placeholder"`
					}](`(() => {
						const input = document.querySelector('#input');
						const style = getComputedStyle(input);
						const row = document.querySelector('.compose-row').getBoundingClientRect();
						return {
							scrollHeight: input.scrollHeight,
							clientHeight: input.clientHeight,
							singleLine: parseFloat(style.lineHeight) + parseFloat(style.paddingTop) + parseFloat(style.paddingBottom),
							placeholder: input.placeholder,
							fits: [...document.querySelector('.compose-row').children].every(control => {
								const bounds = control.getBoundingClientRect();
								return bounds.left >= row.left && bounds.right <= row.right + 1;
							}) && document.documentElement.scrollWidth <= innerWidth
						};
					})()`))
					require.NoError(t, err)
					require.LessOrEqual(t, metrics.ScrollHeight, metrics.SingleLine+1, "empty placeholder must occupy at most one line: %+v", metrics)
					require.LessOrEqual(t, metrics.ScrollHeight, metrics.ClientHeight+1, "empty placeholder must not overflow vertically: %+v", metrics)
					require.True(t, metrics.Fits, "composer controls must fit the pane")
					require.Equal(t, "Describe what you want to build or change…", metrics.Placeholder)
					if fontSize == 32 {
						if root := os.Getenv("AGENT_COMPOSER_SCREENSHOT_DIR"); root != "" {
							require.NoError(t, os.MkdirAll(root, 0755))
							shot, err := chromedp.Run(ctx, chromedp.Screenshot(chromedp.CSS(`#pane-chat`)))
							require.NoError(t, err)
							require.NoError(t, os.WriteFile(filepath.Join(root, mode+"-"+scenario.name+".png"), shot, 0644))
						}
					}
				})
			}
		}
		// The same narrow field must still grow for wrapped and explicit lines.
		run(chromedp.Evaluate[chromedp.Void](`window.emptyComposerHeight=document.querySelector('#input').getBoundingClientRect().height`),
			chromedp.SendKeys(chromedp.CSS(`#input`), "A message long enough to wrap over several lines inside the narrow chat pane"))
		check(`document.querySelector('#input').getBoundingClientRect().height > window.emptyComposerHeight`)
		check(`document.querySelector('#input').scrollWidth <= document.querySelector('#input').clientWidth + 1`)
		run(chromedp.KeyEvent(kb.End), chromedp.KeyEvent(kb.Enter, chromedp.KeyModifiers(chromedp.ModifierShift)))
		check(`document.querySelector('#input').value.endsWith('\n')`)
		run(chromedp.Evaluate[chromedp.Void](`document.querySelector('#input').value=''; document.querySelector('#input').dispatchEvent(new Event('input',{bubbles:true}))`))
		events <- []byte(`{"type":"exhibit_interaction","requestId":"composer-question","kind":"questions","revision":1,"pending":true}`)
		run(chromedp.Poll[chromedp.Void](`document.querySelector('#hint').hidden`))
		check(`document.querySelector('#input').placeholder === 'Describe what you want to build or change…'`)
		events <- []byte(`{"type":"agent_settled"}`)
		run(chromedp.Poll[chromedp.Void](`getComputedStyle(document.querySelector('#stop-btn')).display === 'none'`))
		check(`document.querySelector('#input').placeholder === 'Describe what you want to build or change…'`)
	}
}
