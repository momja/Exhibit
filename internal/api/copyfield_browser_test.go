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

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/stretchr/testify/require"

	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
)

func TestCopyFieldBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, cancel, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	ro := newTestRouter(t)
	ro.cfg.MCPURL = "https://jigsmith-mcp.fly.dev/mcp?literal='\"<&"
	mux := http.NewServeMux()
	mux.Handle("/assets/", assetsHandler())
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		view, err := ro.agentGrantsPanel(r)
		require.NoError(t, err)
		panel, err := renderPage(requestLocale(r), "agentGrantsPanel", view)
		require.NoError(t, err)
		fmt.Fprint(w, `<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"><link rel="stylesheet" href="/assets/gallery/tokens.css"><link rel="stylesheet" href="/assets/gallery/components.css"><link rel="stylesheet" href="/assets/gallery/settings.css"><link rel="stylesheet" href="/assets/phosphor/regular.css"></head><body><main style="max-width:760px;margin:24px auto;padding:16px">`, panel, `<p id="copy-field-probe">Content below the copy fields.</p></main><script type="module">import { application } from '/assets/gallery/controllers.js'; window.application=application;</script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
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
	resetScroll := func() {
		t.Helper()
		run(chromedp.Evaluate[chromedp.Void](`(() => { const field=document.getElementById('agent-mcp-url'); field.blur(); field.value=field.value; field.setSelectionRange(0,0); field.scrollLeft=0; })()`))
		run(chromedp.Poll[chromedp.Void](`document.getElementById('agent-mcp-url').scrollLeft === 0`, chromedp.WithPollingTimeout(3*time.Second)))
	}
	swipe := func() {
		t.Helper()
		rect, err := chromedp.Run(ctx, chromedp.Evaluate[struct{ Left, Right, Y float64 }](`(() => {
			const r=document.getElementById('agent-mcp-url').getBoundingClientRect();
			return {Left:r.left,Right:r.right,Y:r.top+r.height/2};
		})()`))
		require.NoError(t, err)
		_, err = chromedp.Call(ctx, emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true, MaxTouchPoints: 1})
		require.NoError(t, err)
		start, end := rect.Right-60, rect.Left+24
		for i := 0; i <= 10; i++ {
			kind := input.DispatchTouchEventTypeTouchMove
			if i == 0 {
				kind = input.DispatchTouchEventTypeTouchStart
			}
			x := start + (end-start)*float64(i)/10
			_, err = chromedp.Call(ctx, input.DispatchTouchEvent, input.DispatchTouchEventParams{
				Type: kind, TouchPoints: []*input.TouchPoint{{X: x, Y: rect.Y}},
			})
			require.NoError(t, err)
			time.Sleep(16 * time.Millisecond)
		}
		_, err = chromedp.Call(ctx, input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: input.DispatchTouchEventTypeTouchEnd})
		require.NoError(t, err)
		_, err = chromedp.Call(ctx, emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: false})
		require.NoError(t, err)
	}
	run(chromedp.Navigate(srv.URL), chromedp.Poll[chromedp.Void](`window.application?.controllers.length === 3`))
	run(chromedp.Evaluate[chromedp.Void](`window.copied=[];Object.defineProperty(navigator,'clipboard',{configurable:true,value:{writeText:async text=>copied.push(text)}})`))
	check(`document.querySelector('#agent-mcp-url').value === "https://jigsmith-mcp.fly.dev/mcp?literal='\"<&"`)
	// The feedback line is reserved, so a message must never move the content
	// below the field.
	run(chromedp.Evaluate[chromedp.Void](`window.feedback={field:document.querySelector('.copy-field').getBoundingClientRect().height,probe:document.getElementById('copy-field-probe').getBoundingClientRect().top}`))
	stillLaidOut := func() {
		t.Helper()
		check(`(() => {const field=document.querySelector('.copy-field').getBoundingClientRect(),probe=document.getElementById('copy-field-probe').getBoundingClientRect();return Math.abs(field.height-window.feedback.field)<0.5 && Math.abs(probe.top-window.feedback.probe)<0.5})()`)
	}
	// Native keyboard activation copies literal bytes from the focused instance.
	run(chromedp.Focus(chromedp.CSS(`[aria-label="Copy URL"]`)), chromedp.KeyEvent(kb.Enter), chromedp.Poll[chromedp.Void](`copied.length === 1`))
	check(`copied[0] === document.querySelector('#agent-mcp-url').value && document.querySelector('#agent-mcp-url-status').textContent === 'Copied.'`)
	// Success needs no visible text: the check icon says it, and the live region
	// keeps the announcement for screen readers.
	check(`document.querySelector('#agent-mcp-url-status').firstElementChild.classList.contains('sr-only')`)
	stillLaidOut()
	check(`document.querySelector('#agent-mcp-command-status').textContent === ''`)
	run(chromedp.Click(chromedp.CSS(`[aria-label="Copy command"]`)), chromedp.Poll[chromedp.Void](`copied.length === 2`))
	check(`copied[1] === document.querySelector('#agent-mcp-command').value`)
	stillLaidOut()
	// Rejection and missing API both keep a manual selection available.
	for _, clipboard := range []string{`{writeText:async()=>{throw Error('denied')}}`, `undefined`} {
		run(chromedp.Evaluate[chromedp.Void](`Object.defineProperty(navigator,'clipboard',{configurable:true,value:`+clipboard+`})`), chromedp.Click(chromedp.CSS(`[aria-label="Copy URL"]`)), chromedp.Poll[chromedp.Void](`document.querySelector('#agent-mcp-url-status').textContent === 'Could not copy. Select and copy.'`))
		check(`!document.querySelector('#agent-mcp-url-status').firstElementChild.classList.contains('sr-only')`)
		check(`document.activeElement.id === 'agent-mcp-url' && document.activeElement.selectionEnd === document.activeElement.value.length`)
		stillLaidOut()
	}
	// A replacement from server markup connects independently, with no page wiring.
	run(chromedp.Evaluate[chromedp.Void](`const field=document.querySelector('.copy-field');field.outerHTML=field.outerHTML;`), chromedp.Poll[chromedp.Void](`window.application.controllers.length === 3`))
	run(chromedp.Evaluate[chromedp.Void](`Object.defineProperty(navigator,'clipboard',{configurable:true,value:{writeText:async text=>copied.push(text)}})`), chromedp.Click(chromedp.CSS(`[aria-label="Copy URL"]`)), chromedp.Poll[chromedp.Void](`copied.length === 3`))
	run(chromedp.Poll[chromedp.Void](`document.querySelector('#agent-mcp-url-status').textContent === ''`))
	for _, width := range []int64{1280, 390, 320} {
		for _, scheme := range []string{"light", "dark"} {
			_, err = chromedp.Call(ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: width, Height: 1000, DeviceScaleFactor: 1})
			require.NoError(t, err)
			_, err = chromedp.Call(ctx, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: scheme}}})
			require.NoError(t, err)
			check(`document.documentElement.scrollWidth <= innerWidth`)
			check(`Array.from(document.querySelectorAll('.copy-field')).every(field=>{const box=field.querySelector('.copy-field-box').getBoundingClientRect(), input=field.querySelector('.copy-field-input').getBoundingClientRect(), button=field.querySelector('button').getBoundingClientRect();return input.right<=button.left+0.5 && button.left>=box.left && button.right<=box.right && button.top>=box.top && button.bottom<=box.bottom})`)
			// A message fills the reserved line without growing the field or
			// wrapping into a second line at any supported width.
			run(chromedp.Evaluate[chromedp.Void](`window.heights=Array.from(document.querySelectorAll('.copy-field')).map(field=>field.getBoundingClientRect().height);document.querySelectorAll('.copy-field-status').forEach(status=>{status.firstElementChild.textContent='Could not copy. Select and copy.';status.firstElementChild.classList.remove('sr-only')})`))
			check(`Array.from(document.querySelectorAll('.copy-field')).every((field,index)=>Math.abs(field.getBoundingClientRect().height-window.heights[index])<0.5)`)
			check(`Array.from(document.querySelectorAll('.copy-field-status')).filter(status=>status.getClientRects().length>0).every(status=>{const rect=status.getBoundingClientRect(),line=parseFloat(getComputedStyle(status).lineHeight);return Math.abs(rect.height-line)<0.5 && status.scrollWidth<=status.clientWidth+1})`)
			run(chromedp.Evaluate[chromedp.Void](`document.querySelectorAll('.copy-field-status').forEach(status=>{status.firstElementChild.textContent='';status.firstElementChild.classList.add('sr-only')})`))
			check(`document.getElementById('agent-mcp-url').tagName === 'TEXTAREA' && getComputedStyle(document.getElementById('agent-mcp-url')).overflowX === 'auto'`)
			if width == 390 && scheme == "light" {
				// Touch reveals the clipped value; copy still returns every byte.
				eval := func(expression string) { run(chromedp.Evaluate[chromedp.Void](expression)) }
				check(`document.getElementById('agent-mcp-url').scrollWidth > document.getElementById('agent-mcp-url').clientWidth`)
				eval(`scrollTo(0,0)`)
				resetScroll()
				swipe()
				run(chromedp.Poll[chromedp.Void](`document.getElementById('agent-mcp-url').scrollLeft > 0`, chromedp.WithPollingTimeout(3*time.Second)))
				check(`document.getElementById('agent-mcp-url').value === "https://jigsmith-mcp.fly.dev/mcp?literal='\"<&"`)
				run(chromedp.Click(chromedp.CSS(`#agent-mcp-url-copy i`)), chromedp.Poll[chromedp.Void](`copied.length === 4`))
				check(`copied[3] === document.getElementById('agent-mcp-url').value`)
				eval(`copied.length=3`)

				// Keyboard reaches both ends of the same native scrollport. Wait for
				// the swipe's momentum to stop so it cannot move the field later.
				time.Sleep(500 * time.Millisecond)
				resetScroll()
				run(chromedp.Focus(chromedp.CSS(`#agent-mcp-url`)), chromedp.KeyEvent(kb.End))
				run(chromedp.Poll[chromedp.Void](`(() => { const field=document.getElementById('agent-mcp-url'); return field.scrollLeft >= field.scrollWidth-field.clientWidth-1; })()`, chromedp.WithPollingTimeout(3*time.Second)))
				run(chromedp.KeyEvent(kb.Home))
				run(chromedp.Poll[chromedp.Void](`document.getElementById('agent-mcp-url').scrollLeft === 0`, chromedp.WithPollingTimeout(3*time.Second)))
				check(`document.activeElement.id === 'agent-mcp-url'`)

			}
			if dir := os.Getenv("COPY_FIELD_SCREENSHOT_DIR"); dir != "" {
				require.NoError(t, os.MkdirAll(dir, 0755))
				shot, err := chromedp.Run(ctx, chromedp.FullScreenshot(90))
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d-%s.png", width, scheme)), shot, 0644))
			}
		}
	}
}

// Exercise consumers in their actual pages: token values are browser-only,
// and sharing fields reconnect after the real htmx link replacement.
func TestCopyFieldTokenBrowser(t *testing.T) {
	ro := newTestRouter(t)
	ro.cfg.MCPURL = "https://agents.example.test/mcp"
	app := httptest.NewServer(ro)
	defer app.Close()
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/settings"))
	b.wait(`document.getElementById('agent-grant-form') && window.apiFetch`)
	b.eval(`window.copied=[];Object.defineProperty(navigator,'clipboard',{configurable:true,value:{writeText:async text=>copied.push(text)}});document.getElementById('agent-grant-label').value='Copy test';document.getElementById('agent-grant-form').requestSubmit()`)
	b.wait(`!document.getElementById('agent-grant-issued').hidden && !document.getElementById('agent-grant-issue').disabled`)
	b.run(chromedp.Click(chromedp.CSS(`#agent-grant-token-copy i`)))
	b.wait(`copied.length===1`)
	b.check(`copied[0] === document.getElementById('agent-grant-token').value && copied[0].length>0`)
	b.eval(`document.getElementById('agent-grant-dismiss').click()`)
	b.check(`document.getElementById('agent-grant-token').value==='' && document.getElementById('agent-grant-issued').hidden && document.getElementById('agent-grant-remote-command').textContent==='' && document.getElementById('agent-grant-remote-config').textContent===''`)
}

func TestShareCopyFieldsBrowser(t *testing.T) {
	for _, width := range []int64{1280, 320} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			ro := newTestRouter(t)
			id := createTestArtifact(t, ro, "Copy fields")
			app := httptest.NewServer(ro)
			defer app.Close()
			ro.cfg.AppOrigin = app.URL
			b := newModalBrowser(t, width)
			b.run(chromedp.Navigate(app.URL + "/artifacts/" + id))
			b.wait(`document.getElementById('share-open') && window.apiFetch`)
			b.eval(`window.copied=[];Object.defineProperty(navigator,'clipboard',{configurable:true,value:{writeText:async text=>copied.push(text)}});document.getElementById('share-open').click();document.getElementById('share-link-toggle').click()`)
			b.wait(`document.getElementById('share-widget-details') && !document.getElementById('share-close').disabled`)
			b.run(chromedp.Click(chromedp.CSS(`#share-artifact-url-copy i`)))
			b.wait(`copied.length===1`)
			b.check(`copied[0]===document.getElementById('share-artifact-url').value`)
			b.eval(`document.getElementById('share-widget-details').open=true`)
			b.run(chromedp.Click(chromedp.CSS(`#share-widget-embed-copy i`)))
			b.wait(`copied.length===2`)
			b.check(`copied[1]===document.getElementById('share-widget-embed').value && copied[1].startsWith('<iframe ')`)
			b.eval(`document.getElementById('share-link-replace').click()`)
			b.wait(`document.getElementById('share-widget-embed').value!==copied[1] && !document.getElementById('share-close').disabled`)
			b.run(chromedp.Click(chromedp.CSS(`#share-artifact-url-copy`)))
			b.wait(`copied.length===3`)
			// Replacing rotates the link itself (mct-r8if): the field now
			// carries the new URL, and the old one is no longer handed out.
			b.check(`copied[2]===document.getElementById('share-artifact-url').value && copied[2]!==copied[0] && document.getElementById('share-widget-details').open`)
			// Native fieldset locking continues to cover the generic controls.
			b.eval(`document.getElementById('share-body').disabled=true;document.getElementById('share-widget-embed-copy').click()`)
			b.check(`copied.length===3 && document.getElementById('share-widget-embed-copy').matches(':disabled')`)
			b.eval(`document.getElementById('share-body').disabled=false;Object.defineProperty(navigator,'clipboard',{configurable:true,value:undefined})`)
			b.run(chromedp.Click(chromedp.CSS(`#share-widget-embed-copy`)))
			b.wait(`document.getElementById('share-widget-embed-status').textContent==='Could not copy. Select and copy.'`)
			b.check(`document.activeElement.id==='share-widget-embed' && document.activeElement.selectionEnd===document.activeElement.value.length`)
			b.eval(`Object.defineProperty(navigator,'clipboard',{configurable:true,value:{writeText:async text=>copied.push(text)}});document.getElementById('share-widget-embed-copy').click()`)
			b.wait(`document.getElementById('share-widget-embed-status').textContent==='' && document.getElementById('share-artifact-url-status').textContent===''`)
			// The modal's generic paragraph rule sets a taller line, so only the
			// reserved line itself keeps the fields from growing here.
			b.eval(`window.heights=[...document.querySelectorAll('.copy-field')].map(field=>field.getBoundingClientRect().height)`)
			b.eval(`document.querySelectorAll('.copy-field-status').forEach(status=>{status.firstElementChild.textContent='Could not copy. Select and copy.';status.firstElementChild.classList.remove('sr-only')})`)
			b.check(`[...document.querySelectorAll('.copy-field')].every((field,index)=>Math.abs(field.getBoundingClientRect().height-window.heights[index])<0.5)`)
			b.check(`[...document.querySelectorAll('.copy-field-status')].filter(status=>status.getClientRects().length>0).every(status=>{const rect=status.getBoundingClientRect(),line=parseFloat(getComputedStyle(status).lineHeight);return Math.abs(rect.height-line)<0.5 && status.scrollWidth<=status.clientWidth+1})`)
			b.eval(`document.querySelectorAll('.copy-field-status').forEach(status=>{status.firstElementChild.textContent='';status.firstElementChild.classList.add('sr-only')})`)
			b.eval(`document.getElementById('share-close').focus();document.querySelectorAll('.copy-field-input').forEach(input=>{input.scrollLeft=0})`)

			for _, scheme := range []string{"light", "dark"} {
				_, err := chromedp.Call(b.ctx, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: scheme}}})
				require.NoError(t, err)
				b.eval(`document.querySelector('.modal-body').scrollTop=0`)
				b.check(`document.getElementById('share-panel').scrollWidth===document.getElementById('share-panel').clientWidth`)
				b.capture("Exh-qq4y/sharing-"+scheme, width)
			}
		})
	}
}
