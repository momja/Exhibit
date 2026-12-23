package api

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/momja/Exhibit/internal/chromium"
	"github.com/momja/Exhibit/internal/chromium/chromiumtest"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/store"
)

// The agent's working indicator is a brush that boils (Exh-s8yu). Its frames
// are baked by the icon build; web/icons/boil.test.mjs holds the bake to being
// deterministic and to the embedded bytes being a fresh bake.
func TestIconBakeSuite(t *testing.T) {
	runNodeTestSuites(t, "icons", "boil.test.mjs")
}

// Modify carries the whole indicator, frames included, in the two places a
// run's status shows: the conversation's header and the notice in Use. No
// script holds path data or builds the markup; CSS boils it from data-run.
func TestModifyCarriesTheBoilingIndicator(t *testing.T) {
	a := &store.Artifact{ID: "abc123", OwnerID: 1, Title: "Modify Tool", Tier: store.Tier1, CreatedAt: time.Now(), VersionSeq: 7}
	page, err := renderDetailPage(a, testRenderURLs("https://render.example.com"), testPageCreds, nil, detailNetworkPolicy{Modify: true})
	require.NoError(t, err)

	raw, err := fs.ReadFile(assetsFS(), "phosphor/paint-brush-household-boil.svg")
	require.NoError(t, err)
	svg := strings.TrimSpace(string(raw))
	assert.Equal(t, 3, strings.Count(svg, "<path "), "exactly three frames")
	for _, frame := range []string{`class="f f1"`, `class="f f2"`, `class="f f3"`} {
		assert.Equal(t, 1, strings.Count(svg, frame), frame)
	}
	assert.Contains(t, svg, `fill="currentColor"`, "the icon takes the text colour")

	assert.Equal(t, 2, strings.Count(page, svg), "the baked SVG, inlined verbatim, twice")
	rest := `<i class="ph ph-paint-brush-household boil-rest" aria-hidden="true"></i>`
	assert.Contains(t, page, `<p class="modify-conversation-sub">`+rest+svg+`<span id="modify-conversation-status"></span></p>`,
		"the glyph at rest, the boiling brush beside it for CSS to swap in")
	_, notice, ok := strings.Cut(page, `<div id="modify-notice"`)
	require.True(t, ok)
	notice, _, _ = strings.Cut(notice, `<div class="banner-body">`)
	assert.Contains(t, notice, rest+svg, "the notice carries both too")
	assert.NotContains(t, page, "modify-conversation-dot", "the brush replaced the pulsing dot")
}

// The edit page's Update artifact button swaps its sparkle for a boiling copy
// while busy, using the same shared filmstrip and keyframes as Modify's brush.
func TestThemeUpdateCarriesTheBoilingSparkle(t *testing.T) {
	ro := newTestRouter(t)
	id := createArtifact(t, ro, map[string]any{"title": "Weather", "body": "<h1>Weather</h1>"})
	page := getPage(t, ro, "/artifacts/"+id+"/edit")

	raw, err := fs.ReadFile(assetsFS(), "phosphor/sparkle-boil.svg")
	require.NoError(t, err)
	svg := strings.TrimSpace(string(raw))
	assert.Equal(t, 3, strings.Count(svg, "<path "), "exactly three frames")
	for _, frame := range []string{`class="f f1"`, `class="f f2"`, `class="f f3"`} {
		assert.Equal(t, 1, strings.Count(svg, frame), frame)
	}
	assert.Contains(t, svg, `fill="currentColor"`, "the icon takes the text colour")
	assert.Equal(t, 1, strings.Count(page, svg), "the baked SVG, inlined verbatim")

	rest := `<i class="ph ph-sparkle boil-rest" aria-hidden="true"></i>`
	assert.Contains(t, page, rest+svg+` Update artifact</button>`,
		"the glyph at rest, the boiling sparkle beside it for CSS to swap in")

	css, err := embeddedAssets.ReadFile("assets/gallery/edit.css")
	require.NoError(t, err)
	assert.Contains(t, string(css), `.theme-update-action [aria-busy=true] .boil{display:inline-block}`)
	assert.Contains(t, string(css), `.theme-update-action [aria-busy=true] .boil-strip{animation:boil 375ms steps(3,end) infinite}`)
	assert.NotContains(t, string(css), "theme-working", "the old rotating spinner is gone")
}

func TestInlineSVGRefusesWhatItCannotInline(t *testing.T) {
	_, err := inlineSVG("phosphor/regular.css")
	assert.ErrorContains(t, err, "not an SVG")
	_, err = inlineSVG("phosphor/no-such-icon.svg")
	assert.ErrorContains(t, err, "make assets")
}

// Exactly one frame is in view at any moment while a run works, in either
// colour scheme and with Reduce Motion on (av-90ej: the indicator keeps
// boiling); idle or waiting on an answer, the ordinary glyph shows. What
// counts is what is drawn: a frame is in view when its box overlaps the SVG's.
// The sweep pauses the strip and steps it through two whole cycles, with
// probes either side of every step; the live pass watches it run for real.
// Both places run on Modify's real templates and stylesheets.
func TestBoilingIndicatorBrowser(t *testing.T) {
	conversation, err := renderPage(messages.EnglishUS, "modifyConversation", detailPageData{ID: "boil-artifact"})
	require.NoError(t, err)
	notice, err := renderPage(messages.EnglishUS, "modifyNotice", nil)
	require.NoError(t, err)
	mux := http.NewServeMux()
	mux.Handle("/assets/", assetsHandler())
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<!doctype html><html lang="en"><meta charset="utf-8">`)
		for _, sheet := range []string{"phosphor/regular.css", "gallery/tokens.css", "gallery/components.css", "gallery/detail.css",
			"gallery/modify-shell.css", "gallery/modify-conversation.css", "gallery/modify-outcome.css"} {
			fmt.Fprintf(w, `<link rel="stylesheet" href="/assets/%s">`, sheet)
		}
		fmt.Fprint(w, `<body><div id="modify-mode" data-surface="conversation" data-run="idle">`, conversation, `</div><div class="pip-notices">`, notice, `</div></body></html>`)
	})
	app := httptest.NewServer(mux)
	defer app.Close()

	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, cancel, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	evaluate := func(expression string) string {
		t.Helper()
		out, err := chromedp.Run(ctx, chromedp.Evaluate[string](expression, chromedp.EvalAwaitPromise))
		require.NoError(t, err)
		return out
	}
	shots := os.Getenv("BOIL_SCREENSHOT_DIR")

	colours := map[string]string{}
	// Neither setting affects the other, so each value runs once.
	for _, setting := range []struct{ scheme, motion string }{{"light", "no-preference"}, {"dark", "reduce"}} {
		scheme, motion := setting.scheme, setting.motion
		_, err := chromedp.Call(ctx, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{
			{Name: "prefers-color-scheme", Value: scheme}, {Name: "prefers-reduced-motion", Value: motion}}})
		require.NoError(t, err)
		require.NoError(t, chromedp.Do(ctx, chromedp.EmulateViewport(390, 320), chromedp.Navigate(app.URL+"/")))
		require.NoError(t, chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`document.readyState === 'complete'`)))
		evaluate(`(() => {
				const root = document.getElementById('modify-mode');
				const notice = document.getElementById('modify-notice');
				notice.hidden = false;
				notice.dataset.tone = 'working';
				document.getElementById('modify-dismiss').hidden = true;
				document.getElementById('modify-status').textContent = 'Working…';
				document.getElementById('modify-conversation-status').textContent = 'Working';
				const inView = svg => {
					const box = svg.getBoundingClientRect();
					return [...svg.querySelectorAll('.f')].filter(f => {
						const r = f.getBoundingClientRect();
						return Math.min(r.right, box.right) - Math.max(r.left, box.left) > 0.01;
					}).map(f => f.classList[1]);
				};
				window.boil = { root, inView };
				return '';
			})()`)

		// The conversation covers the notice, so the notice is seen in Use.
		for _, place := range []struct{ name, surface, selector string }{
			{"conversation", "conversation", ".modify-conversation-sub svg.boil"},
			{"notice", "artifact", "#modify-notice svg.boil"},
		} {
			t.Logf("%s, reduced motion %s, %s", scheme, motion, place.name)
			evaluate(`window.boil.root.dataset.surface = '` + place.surface + `';
					window.boil.svg = document.querySelector('` + place.selector + `'); ''`)
			// Not working, the place shows the ordinary glyph and no drawing.
			// asking shows the conversation's status; idle shows the notice.
			assert.Equal(t, "ok", evaluate(`(() => {
					const { root, svg } = window.boil;
					const rest = svg.parentElement.querySelector('.boil-rest');
					if (!rest || !rest.classList.contains('ph-paint-brush-household')) return 'no resting glyph';
					const drawn = el => el.getClientRects().length > 0;
					const placeShown = svg.closest('.modify-conversation-sub, #modify-notice');
					for (const run of ['asking', 'idle']) {
						root.dataset.run = run;
						if (!drawn(placeShown)) continue;
						if (drawn(svg)) return run + ' draws the boiling brush';
						if (!drawn(rest)) return run + ' shows no glyph';
					}
					root.dataset.run = 'working';
					if (drawn(rest)) return 'working still shows the glyph';
					const box = svg.getBoundingClientRect();
					if (box.width < 13 || box.width > 17 || box.width !== box.height) return 'size ' + box.width + 'x' + box.height;
					return 'ok';
				})()`), "the glyph unless a run works, then the icon-sized boiling brush")

			if place.name == "notice" {
				assert.Equal(t, "centered", evaluate(`(() => {
						const { svg } = window.boil;
						const toast = svg.parentElement.getBoundingClientRect();
						const brush = svg.getBoundingClientRect();
						const text = document.createRange();
						text.selectNodeContents(document.getElementById('modify-status'));
						const label = text.getBoundingClientRect();
						const horizontal = (brush.left + label.right - toast.left - toast.right) / 2;
						const vertical = (label.top + label.bottom - toast.top - toast.bottom) / 2;
						return Math.abs(horizontal) < 1 && Math.abs(vertical) < 1
							? 'centered' : JSON.stringify({ horizontal, vertical });
					})()`), "the brush and working label are centered in the phone toast")
				assert.Equal(t, "visible below label", evaluate(`(() => {
						const button = document.getElementById('modify-load-update');
						button.hidden = false;
						const action = button.getBoundingClientRect();
						const label = document.getElementById('modify-status').getBoundingClientRect();
						button.hidden = true;
						return action.height > 0 && action.top >= label.bottom ? 'visible below label' : 'action missing or misplaced';
					})()`), "a working toast keeps the stale preview's Load update action")
			}

			assert.Equal(t, "[]", evaluate(`(() => {
					const { svg, inView } = window.boil;
					const all = svg.querySelector('.boil-strip').getAnimations();
					if (all.length !== 1 || all[0].playState !== 'running') return 'not boiling';
					const [boil] = all;
					boil.pause();
					const times = [];
					for (let t = 0; t <= 750; t += 0.5) times.push(t);
					for (let b = 125; b <= 750; b += 125) times.push(b - 1e-3, b - 1e-6, b + 1e-6, b + 1e-3);
					const wrong = [];
					for (const t of times) {
						boil.currentTime = t;
						const shown = inView(svg);
						if (shown.length !== 1) wrong.push(t + 'ms:' + (shown.join('+') || 'none'));
					}
					boil.currentTime = 0;
					boil.play();
					return JSON.stringify(wrong);
				})()`), "exactly one frame in view at every point of the cycle")

			live := evaluate(`new Promise(resolve => {
					const { svg, inView } = window.boil;
					const seen = new Set(), wrong = [];
					const end = performance.now() + 1500;
					(function sample() {
						const shown = inView(svg);
						if (shown.length !== 1) wrong.push(shown.join('+') || 'none');
						else seen.add(shown[0]);
						if (performance.now() < end) requestAnimationFrame(sample);
						else resolve(wrong.length ? 'wrong ' + wrong : [...seen].sort().join(','));
					})();
				})`)
			assert.Equal(t, "f1,f2,f3", live, "running for real, it shows one frame at a time and cycles all three")

			// fill="currentColor": the brush is drawn in its text's colour.
			colour := evaluate(`(() => {
					const { svg } = window.boil;
					const fill = getComputedStyle(svg.querySelector('.f')).fill, ink = getComputedStyle(svg).color;
					return fill === ink ? ink : 'fill ' + fill + ' is not ' + ink;
				})()`)
			assert.True(t, strings.HasPrefix(colour, "rgb"), colour)
			colours[scheme+" "+place.name] = colour
		}

		if shots != "" {
			captureBoilFrames(t, ctx, shots, scheme)
		}
	}
	assert.NotEqual(t, colours["light conversation"], colours["dark conversation"], "the colour follows the scheme")
	assert.NotEqual(t, colours["light notice"], colours["dark notice"], "the colour follows the scheme")
}

// captureBoilFrames saves the chat with each frame pinned, at 1x, 2x and 3x,
// for review (BOIL_SCREENSHOT_DIR).
func captureBoilFrames(t *testing.T, ctx context.Context, dir, scheme string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	for _, scale := range []float64{1, 2, 3} {
		_, err := chromedp.Call(ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 480, Height: 320, DeviceScaleFactor: scale})
		require.NoError(t, err)
		for frame := 0; frame < 3; frame++ {
			// The middle of each frame's third of the 375ms cycle.
			_, err := chromedp.Run(ctx, chromedp.Evaluate[bool](`(() => {
				for (const strip of document.querySelectorAll('.boil-strip')) {
					const [a] = strip.getAnimations();
					if (!a) continue;
					a.pause();
					a.currentTime = `+[]string{"62", "187", "312"}[frame]+`;
				}
				return true;
			})()`))
			require.NoError(t, err)
			shot, err := chromedp.Run(ctx, chromedp.Screenshot(chromedp.CSS(`body`)))
			require.NoError(t, err)
			name := scheme + "-" + []string{"1x", "2x", "3x"}[int(scale)-1] + "-f" + string(rune('1'+frame)) + ".png"
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), shot, 0o644))
		}
	}
	_, err := chromedp.Call(ctx, emulation.ClearDeviceMetricsOverride, cdp.Empty{})
	require.NoError(t, err)
}
