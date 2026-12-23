package api

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/require"
)

// Phone galleries hide the header and space tabs while scrolling down and
// bring them back on the way up (Exh-se4n). The direction rules themselves are
// scroll-chrome.test.mjs; this covers what only a browser shows: where the bars
// end up, focus, a space switch replacing the tabs, and desktop ignoring it.
func TestGalleryPhoneChromeBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, cancel, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	in := newGrantedInstance(t)
	seedSharedGallery(t, in, 30)
	_, err = in.ro.cfg.Store.CreateGrant(ctx, in.ownerTwo, in.artifactTwo, in.ownerOne)
	require.NoError(t, err)
	app := httptest.NewServer(in.ro)
	defer app.Close()
	in.ro.cfg.AppOrigin = app.URL
	_, err = chromedp.Call(ctx, network.SetCookie, network.SetCookieParams{Name: in.cookieTwo.Name, Value: in.cookieTwo.Value, URL: app.URL, Path: "/"})
	require.NoError(t, err)

	_, err = chromedp.Call(ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 390, Height: 844, DeviceScaleFactor: 1, Mobile: true})
	require.NoError(t, err)
	const (
		shown = `(() => { const h = document.querySelector('[data-app-header]').getBoundingClientRect(), r = document.querySelector('.gallery-rail').getBoundingClientRect();
			return Math.abs(h.top) < 1 && Math.abs(r.bottom - innerHeight) < 1; })()`
		hidden = `(() => { const h = document.querySelector('[data-app-header]').getBoundingClientRect(), r = document.querySelector('.gallery-rail').getBoundingClientRect();
			return h.bottom <= 0 && r.top >= innerHeight; })()`
	)
	poll := func(script, message string) {
		t.Helper()
		pollCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		err := chromedp.Do(pollCtx, chromedp.Poll[chromedp.Void](script))
		if err != nil {
			state, _ := chromedp.Run(ctx, chromedp.Evaluate[string](`JSON.stringify({y:scrollY, first:window.firstY, top:document.querySelector('[data-app-header]').getBoundingClientRect().top, bottom:document.querySelector('.gallery-rail').getBoundingClientRect().bottom-innerHeight, url:location.pathname, finished:window.navigationFinished})`))
			t.Log(state)
		}
		require.NoError(t, err, message)
	}
	// GALLERY_CHROME_SCREENSHOT_DIR keeps the docs' screenshots current.
	capture := func(name string) {
		t.Helper()
		if dir := os.Getenv("GALLERY_CHROME_SCREENSHOT_DIR"); dir != "" {
			require.NoError(t, os.MkdirAll(dir, 0755))
			shot, err := chromedp.Call(ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, name+".png"), shot.Data, 0644))
		}
	}
	eval := func(script string) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](script)))
	}

	require.NoError(t, chromedp.Do(ctx, chromedp.Navigate(app.URL+"/shared"), chromedp.WaitVisible(chromedp.CSS(`.gallery-more button`))))
	poll(shown, "both bars start on screen")
	poll(`getComputedStyle(document.querySelector('[data-app-header]')).boxShadow !== 'none'`, "the header casts a shadow over the cards")

	// Keep a real touch down across several frames. A timed transition
	// would run ahead of the cards during the pause or lag on reversal.
	_, err = chromedp.Call(ctx, emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true, MaxTouchPoints: 1})
	require.NoError(t, err)
	touch := func(kind input.DispatchTouchEventType, y float64) {
		t.Helper()
		params := input.DispatchTouchEventParams{Type: kind}
		if kind != input.DispatchTouchEventTypeTouchEnd {
			params.TouchPoints = []*input.TouchPoint{{X: 180, Y: y}}
		}
		_, err := chromedp.Call(ctx, input.DispatchTouchEvent, params)
		require.NoError(t, err)
	}
	const tracking = `(() => {
		const h = document.querySelector('[data-app-header]').getBoundingClientRect();
		const r = document.querySelector('.gallery-rail').getBoundingClientRect();
		return Math.abs(h.top + scrollY) < 1 && Math.abs(r.bottom - innerHeight - scrollY) < 1;
	})()`
	capture("drag-start")
	touch(input.DispatchTouchEventTypeTouchStart, 500)
	touch(input.DispatchTouchEventTypeTouchMove, 464)
	poll(`scrollY > 0 && scrollY < 40 && `+tracking, "both bars follow the first drag")
	time.Sleep(100 * time.Millisecond)
	eval(`window.firstY = scrollY`)
	touch(input.DispatchTouchEventTypeTouchMove, 454)
	poll(`scrollY > window.firstY && `+tracking, "another ten pixels move both bars with the cards")
	time.Sleep(100 * time.Millisecond)
	capture("drag-down")
	touch(input.DispatchTouchEventTypeTouchMove, 469)
	poll(`scrollY > 0 && scrollY < window.firstY && `+tracking, "reversing the drag immediately reverses both bars")
	time.Sleep(250 * time.Millisecond)
	ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool](tracking))
	require.NoError(t, err)
	require.True(t, ok, "holding a finger still keeps the partial offsets")
	capture("drag-reversed")
	touch(input.DispatchTouchEventTypeTouchEnd, 0)
	poll(shown, "releasing a short drag restores the bars")
	eval(`window.scrollTo(0, 0)`)
	poll(`scrollY === 0 && `+shown, "back at the start")
	_, err = chromedp.Call(ctx, emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: false})
	require.NoError(t, err)

	// At the endpoints the header preserves the top inset, while the
	// bottom tabs move their full height including the home indicator.
	top, bottom := int64(24), int64(34)
	_, err = chromedp.Call(ctx, emulation.SetSafeAreaInsetsOverride, emulation.SetSafeAreaInsetsOverrideParams{Insets: &emulation.SafeAreaInsets{Top: &top, Bottom: &bottom}})
	require.NoError(t, err)
	eval(`window.scrollTo(0, 600)`)
	const insetHidden = `document.querySelector('[data-app-header]').getBoundingClientRect().bottom === 24 &&
		document.querySelector('.gallery-rail').getBoundingClientRect().top >= innerHeight`
	poll(insetHidden, "scrolling down keeps the status area covered and fully hides the taller tabs")
	eval(`window.scrollBy(0, -12)`)
	poll(`document.querySelector('[data-app-header]').getBoundingClientRect().bottom === 36 &&
		document.querySelector('.gallery-rail').getBoundingClientRect().top === innerHeight - 12`, "the first twelve pixels reveal twelve pixels of each bar")
	poll(insetHidden, "small reversals settle back out of view")
	eval(`window.scrollBy(0, -48)`)
	poll(shown, "longer reversals settle fully into view")
	top, bottom = 0, 0
	_, err = chromedp.Call(ctx, emulation.SetSafeAreaInsetsOverride, emulation.SetSafeAreaInsetsOverrideParams{Insets: &emulation.SafeAreaInsets{Top: &top, Bottom: &bottom}})
	require.NoError(t, err)
	eval(`window.scrollTo(0, 0)`)
	poll(`scrollY === 0 && `+shown, "back at the start without insets")

	// Reduced motion retains instant changes with a small direction tolerance.
	_, err = chromedp.Call(ctx, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}})
	require.NoError(t, err)

	// Let the media query change reset the controller before scrolling.
	require.NoError(t, chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done)))`, chromedp.EvalAwaitPromise)))
	eval(`window.scrollTo(0, 600)`)
	poll(hidden, "scrolling down moves the header above the viewport and the tabs below it")
	capture("01-scrolling-down-390")
	eval(`window.scrollBy(0, -40)`)
	poll(shown, "scrolling back up returns both bars to their places")
	capture("02-scrolling-up-390")

	eval(`window.scrollTo(0, 1200)`)
	poll(hidden, "a second scroll down hides them again")
	eval(`window.scrollTo(0, 0)`)
	poll(shown, "the top of the page always shows them")

	// Keyboard focus entering a hidden bar brings it back where the reader
	// is and pins it. The mobile search field lives on its own page, so use
	// the header's Add artifact link to exercise the shared bar behavior.
	eval(`window.scrollTo(0, 600)`)
	poll(hidden, "hidden before a header control takes focus")
	eval(`document.querySelector('[data-app-header] a[href="/new"]').focus()`)
	poll(shown, "focusing a header control reveals the bars")
	poll(`window.scrollY === 600`, "focusing a hidden field keeps the reader's place")
	eval(`window.scrollBy(0, 400)`)
	poll(`window.scrollY === 1000`, "the page scrolled further")
	require.NoError(t, chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done)))`, chromedp.EvalAwaitPromise)))
	poll(shown, "the bars stay while a header control has keyboard focus")
	eval(`document.activeElement.blur(); window.scrollBy(0, 100)`)
	poll(hidden, "once focus leaves, scrolling down hides them again")

	// A space switch swaps in new tabs, which must follow the same state.
	require.NoError(t, chromedp.Do(ctx, chromedp.Navigate(app.URL+"/"), chromedp.WaitVisible(chromedp.CSS(`.gallery-spaces`))))
	poll(shown, "a short gallery shows its bars")
	// Navigation resets scroll in its final request handler, after the swap.
	eval(`window.oldRail = document.querySelector('.gallery-rail');
		const link = document.querySelector('.gallery-spaces a[href="/shared"]');
		let navigation;
		document.addEventListener('htmx:before:request', event => {
			if (event.detail.ctx.sourceElement === link) navigation = event.detail.ctx;
		});
		document.addEventListener('htmx:finally:request', event => {
			if (event.detail.ctx === navigation) window.navigationFinished = true;
		});
		link.click()`)
	poll(`window.navigationFinished && document.querySelector('.gallery-rail') !== window.oldRail && document.querySelector('.gallery-more button') !== null`, "the switch finished replacing the tabs")
	eval(`window.scrollTo(0, 600)`)
	poll(hidden, "the swapped-in tabs hide with the header")

	// Desktop keeps its sticky header and rail whatever the attribute says.
	_, err = chromedp.Call(ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 1280, Height: 800, DeviceScaleFactor: 1})
	require.NoError(t, err)
	poll(`window.scrollY > 0 && Math.abs(document.querySelector('[data-app-header]').getBoundingClientRect().top) < 1 && getComputedStyle(document.querySelector('.gallery-rail')).transform === 'none'`, "desktop ignores the phone behaviour")
}
