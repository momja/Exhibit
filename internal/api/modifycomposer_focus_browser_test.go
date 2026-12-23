package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/require"
)

// The composer is one rounded surface. Focusing it must draw that surface's
// ring, not a square outline around the bare textarea inside it (AUD-A22): the
// generic `:is(button, a, textarea, [tabindex]):focus-visible` rule used to
// reach the textarea and cut a hard rectangle across the 24px-radius field.
func TestModifyComposerFocusRingBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	const page = `<!doctype html><html lang="en"><head><meta charset="utf-8">
<link rel="stylesheet" href="/assets/gallery/tokens.css">
<link rel="stylesheet" href="/assets/gallery/components.css">
<link rel="stylesheet" href="/assets/gallery/modify-shell.css">
<link rel="stylesheet" href="/assets/gallery/modify-composer.css">
</head><body>
<div id="modify-mode" data-intent="modify" data-surface="artifact">
  <div id="modify-pill" class="modify-pill">
    <form id="modify-compose" class="modify-field">
      <div class="modify-field-row">
        <textarea id="modify-request" class="modify-request" rows="1" aria-label="Describe the change"></textarea>
        <div class="modify-field-actions">
          <button type="button" class="modify-field-btn" id="modify-send" aria-label="Send"><i class="ph ph-paper-plane-right"></i></button>
        </div>
      </div>
    </form>
  </div>
</div></body></html>`

	mux := http.NewServeMux()
	mux.Handle("/assets/", assetsHandler())
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, page) })
	server := httptest.NewServer(mux)
	defer server.Close()

	type ring struct {
		Outline string `json:"outline"`
		Shadow  string `json:"shadow"`
		Radius  string `json:"radius"`
		Focused bool   `json:"focused"`
	}

	_, err = chromedp.Run(ctx, chromedp.EmulateViewport(900, 700))
	require.NoError(t, err)
	_, err = chromedp.Run(ctx, chromedp.Navigate(server.URL))
	require.NoError(t, err)
	_, err = chromedp.Run(ctx, chromedp.Poll[chromedp.Void](`(() => {
		const field = document.getElementById('modify-request');
		field.focus();
		// The ring is a transitioned box-shadow; wait for it to settle rather
		// than reading a frame mid-animation.
		const shadow = getComputedStyle(document.getElementById('modify-compose')).boxShadow;
		return document.activeElement === field && shadow.includes('0px 0px 0px 2px');
	})()`, chromedp.WithPollingInterval(50*time.Millisecond)))
	require.NoError(t, err)

	got, err := chromedp.Run(ctx, chromedp.Evaluate[ring](`(() => {
		const field = document.getElementById('modify-request');
		const compose = document.getElementById('modify-compose');
		const f = getComputedStyle(field);
		const c = getComputedStyle(compose);
		return {
			outline: f.outlineStyle,
			shadow: c.boxShadow,
			radius: c.borderRadius,
			focused: document.activeElement === field
		};
	})()`))
	require.NoError(t, err)
	require.True(t, got.Focused, "the field is focused")
	require.Equal(t, "none", got.Outline, "the textarea must not draw its own outline")
	require.Contains(t, got.Shadow, "0px 0px 0px 2px", "the rounded surface draws the focus ring")
	require.Equal(t, "24px", got.Radius, "the ring follows the composer's radius")
}
