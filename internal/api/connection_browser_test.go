package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"
)

type connectionBrowser struct {
	t   *testing.T
	ctx context.Context
}

func (b connectionBrowser) run(actions ...chromedp.Action[chromedp.Void]) {
	b.t.Helper()
	require.NoError(b.t, chromedp.Do(b.ctx, actions...))
}

func (b connectionBrowser) wait(js string) {
	b.t.Helper()
	require.NoError(b.t, chromedp.Do(b.ctx, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(8*time.Second))), js)
}

func (b connectionBrowser) viewport(width int64) {
	b.t.Helper()
	scheme := "light"
	if width == 390 {
		scheme = "dark"
	}
	_, err := chromedp.Call(b.ctx, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: scheme}}})
	require.NoError(b.t, err)
	b.run(chromedp.EmulateViewport(width, 900))
}

func (b connectionBrowser) capture(step string, width int64) {
	b.t.Helper()
	dir := os.Getenv("JIGSMITH_REVIEW_DIR")
	if dir == "" {
		return
	}
	require.NoError(b.t, os.MkdirAll(dir, 0755))
	b.run(chromedp.Evaluate[chromedp.Void](`document.fonts.ready`, chromedp.EvalAwaitPromise))
	shot, err := chromedp.Run(b.ctx, chromedp.CaptureScreenshot())
	require.NoError(b.t, err)
	require.NoError(b.t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%d.png", step, width)), shot, 0644))
}
