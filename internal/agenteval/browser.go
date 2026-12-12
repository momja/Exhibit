package agenteval

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

// BrowserPass is what rendering an artifact in headless Chromium found.
type BrowserPass struct {
	Shots []Shot `json:"shots"`
	// Errors are uncaught exceptions and console errors, across every shot.
	Errors []string `json:"errors,omitempty"`
	// PhoneOverflow is how many CSS pixels the page is wider than a phone
	// screen; anything over a couple means sideways scrolling.
	PhoneOverflow   int    `json:"phone_overflow_px"`
	LightBackground string `json:"light_background"`
	DarkBackground  string `json:"dark_background"`
	LightText       string `json:"light_text_color"`
	DarkText        string `json:"dark_text_color"`
	// Visible says whether the page drew anything: text, a canvas or an SVG.
	Visible bool `json:"visible"`
}

// Shot is one screenshot, relative to the results directory.
type Shot struct {
	Name   string `json:"name"`
	File   string `json:"file"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Dark   bool   `json:"dark"`
}

type viewport struct {
	name          string
	width, height int
	scale         float64
	mobile, dark  bool
	widget        bool
}

var viewports = []viewport{
	{name: "desktop-light", width: 1280, height: 800, scale: 1},
	{name: "desktop-dark", width: 1280, height: 800, scale: 1, dark: true},
	{name: "phone-light", width: 390, height: 844, scale: 2, mobile: true},
}

// The card tile's size (docs/widgets.md).
var widgetViewports = []viewport{
	{name: "widget-light", width: 264, height: 132, scale: 2, widget: true},
	{name: "widget-dark", width: 264, height: 132, scale: 2, widget: true, dark: true},
}

// browser renders artifacts from the results directory over loopback HTTP, so
// localStorage and module scripts behave as they do on a real origin.
type browser struct {
	allocCtx context.Context
	root     context.Context
	cancel   func()
	baseURL  string
	srv      *http.Server
	mu       sync.Mutex // one render at a time keeps memory bounded
}

// FindChromium returns a headless Chromium to drive: explicit, then
// CHROMIUM_BIN / CHROMIUM_TEST_BINARY, then a Playwright headless shell, then
// a chromium on PATH. Empty means none was found.
func FindChromium(explicit string) string {
	for _, c := range []string{explicit, os.Getenv("CHROMIUM_BIN"), os.Getenv("CHROMIUM_TEST_BINARY")} {
		if c != "" {
			return c
		}
	}
	home, _ := os.UserHomeDir()
	matches, _ := filepath.Glob(filepath.Join(home, ".cache/ms-playwright/chromium_headless_shell-*/*/chrome-headless-shell"))
	if len(matches) > 0 {
		return matches[len(matches)-1]
	}
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome", "chrome-headless-shell"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

func newBrowser(binary, resultsDir string) (*browser, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: http.FileServer(http.Dir(resultsDir)), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()

	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(binary),
		chromedp.Flag("disable-features", "LocalNetworkAccessChecks"),
		chromedp.NoSandbox,
		chromedp.Flag("hide-scrollbars", true),
	)
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	root, cancelRoot := chromedp.NewContext(allocCtx)
	if err := chromedp.Do(root); err != nil {
		cancelRoot()
		cancelAlloc()
		_ = srv.Close()
		return nil, fmt.Errorf("start chromium: %w", err)
	}
	return &browser{
		allocCtx: allocCtx, root: root, baseURL: "http://" + ln.Addr().String(), srv: srv,
		cancel: func() { cancelRoot(); cancelAlloc() },
	}, nil
}

func (b *browser) Close() {
	b.cancel()
	_ = b.srv.Close()
}

// render loads a run's exported artifact (and widget, when there is one) at
// each viewport, saving screenshots beside it.
func (b *browser) render(ctx context.Context, resultsDir, runDir string, hasWidget bool) *BrowserPass {
	b.mu.Lock()
	defer b.mu.Unlock()
	pass := &BrowserPass{}
	errs := set{}
	for _, vp := range viewports {
		m, err := b.shoot(ctx, resultsDir, runDir, "export.html", vp, errs)
		if err != nil {
			errs.add(vp.name + ": " + err.Error())
			continue
		}
		pass.Shots = append(pass.Shots, m.shot)
		switch vp.name {
		case "desktop-light":
			pass.LightBackground, pass.LightText, pass.Visible = m.background, m.text, m.visible
		case "desktop-dark":
			pass.DarkBackground, pass.DarkText = m.background, m.text
		case "phone-light":
			pass.PhoneOverflow = m.overflow
		}
	}
	if hasWidget {
		for _, vp := range widgetViewports {
			m, err := b.shoot(ctx, resultsDir, runDir, "widget.html", vp, set{})
			if err == nil {
				pass.Shots = append(pass.Shots, m.shot)
			}
		}
	}
	pass.Errors = errs.sorted(20)
	return pass
}

type measured struct {
	shot       Shot
	background string
	text       string
	overflow   int
	visible    bool
}

// pageMeasure is what pageProbe returns.
type pageMeasure struct {
	Background string `json:"background"`
	Text       string `json:"text"`
	Overflow   int    `json:"overflow"`
	Visible    bool   `json:"visible"`
}

const pageProbe = `(() => {
  const effective = (el) => {
    for (; el; el = el.parentElement) {
      const c = getComputedStyle(el).backgroundColor;
      if (c && c !== 'rgba(0, 0, 0, 0)' && c !== 'transparent') return c;
    }
    return 'rgba(0, 0, 0, 0)';
  };
  const body = document.body || document.documentElement;
  const main = document.elementFromPoint(innerWidth / 2, Math.min(innerHeight / 2, 200)) || body;
  return {
    background: effective(main),
    text: getComputedStyle(main).color,
    overflow: Math.max(0, document.documentElement.scrollWidth - innerWidth),
    visible: (body.innerText || '').trim().length > 0 || !!document.querySelector('canvas, svg, img, video'),
  };
})()`

func (b *browser) shoot(ctx context.Context, resultsDir, runDir, file string, vp viewport, errs set) (measured, error) {
	tab, cancel := chromedp.NewContext(b.root)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()

	// Subscribe before navigating so no message from startup is lost. The
	// subscription buffers; a goroutine drains it until the tab closes.
	messages := chromedp.Console(tab)
	var mu sync.Mutex
	var seen []string
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for m, err := range messages {
			if err != nil {
				return
			}
			if m.Type != chromedp.ConsoleError && m.Type != chromedp.ConsoleException {
				continue
			}
			text := firstLine(m.Text)
			if m.Source == "network" && m.URL != "" && !strings.Contains(text, m.URL) {
				text += " " + m.URL
			}
			mu.Lock()
			seen = append(seen, string(m.Type)+": "+text)
			mu.Unlock()
		}
	}()
	defer func() {
		cancel()
		<-drained
		mu.Lock()
		for _, m := range seen {
			errs.add(m)
		}
		mu.Unlock()
	}()

	scheme := "light"
	if vp.dark {
		scheme = "dark"
	}
	opts := []chromedp.EmulateViewportOption{chromedp.EmulateScale(vp.scale)}
	if vp.mobile {
		opts = append(opts, chromedp.EmulatePortrait, chromedp.EmulateMobile, chromedp.EmulateTouch)
	}
	url := b.baseURL + "/" + filepath.ToSlash(runDir) + "/" + file

	timed, cancelTimeout := context.WithTimeout(tab, 30*time.Second)
	defer cancelTimeout()
	var probe pageMeasure
	var png []byte
	err := chromedp.Do(timed,
		chromedp.EmulateViewport(int64(vp.width), int64(vp.height), opts...),
		chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			_, err := cdp.Call(ctx, t, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
				Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: scheme}},
			})
			return err
		}),
		chromedp.Navigate(url),
		chromedp.Sleep(1500*time.Millisecond), // let startup scripts and fonts settle
		chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			var err error
			if probe, err = chromedp.Evaluate[pageMeasure](pageProbe)(ctx, t); err != nil {
				return err
			}
			png, err = chromedp.CaptureScreenshot()(ctx, t)
			return err
		}),
	)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return measured{}, errors.New("the page did not finish loading in 30s")
		}
		return measured{}, err
	}
	rel := filepath.Join(runDir, vp.name+".png")
	if err := os.WriteFile(filepath.Join(resultsDir, rel), png, 0o644); err != nil {
		return measured{}, err
	}
	return measured{
		shot:       Shot{Name: vp.name, File: filepath.ToSlash(rel), Width: vp.width, Height: vp.height, Dark: vp.dark},
		background: probe.Background, text: probe.Text, overflow: probe.Overflow, visible: probe.Visible,
	}, nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// browserChecks turns a render into pass/fail checks.
func browserChecks(p *BrowserPass) []Check {
	var out []Check
	if len(p.Errors) > 0 {
		shown := p.Errors
		if len(shown) > 3 {
			shown = shown[:3]
		}
		out = append(out, fail("runtime_errors", fmt.Sprintf("%d error(s): %s", len(p.Errors), strings.Join(shown, " | "))))
	} else {
		out = append(out, pass("runtime_errors", "no exceptions or console errors"))
	}
	if !p.Visible {
		out = append(out, fail("renders_content", "the page drew no text, canvas, SVG or image"))
	} else {
		out = append(out, pass("renders_content", ""))
	}
	if p.PhoneOverflow > 2 {
		out = append(out, fail("phone_layout", fmt.Sprintf("%dpx wider than a 390px phone screen", p.PhoneOverflow)))
	} else {
		out = append(out, pass("phone_layout", "fits a 390px phone screen"))
	}
	switch {
	case p.LightBackground == "" || p.DarkBackground == "":
		out = append(out, skip("dark_mode_renders", "a screenshot failed"))
	case p.LightBackground == p.DarkBackground && p.LightText == p.DarkText:
		out = append(out, fail("dark_mode_renders", "looks the same in light and dark mode ("+p.LightBackground+")"))
	default:
		out = append(out, pass("dark_mode_renders", p.LightBackground+" → "+p.DarkBackground))
	}
	return out
}
