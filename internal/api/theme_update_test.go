package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"
)

func TestThemeUpdateRequiresAnUnmarkedArtifact(t *testing.T) {
	ro := newTestRouter(t)
	for _, tc := range []struct {
		body       string
		compatible bool
		status     int
	}{
		{`<h1>Weather</h1><style>.exhibit-ui-v1{}</style>`, false, http.StatusServiceUnavailable},
		{`<main class="custom exhibit-ui-v1">Weather</main>`, true, http.StatusConflict},
	} {
		id := createArtifact(t, ro, map[string]any{"title": "Weather", "body": tc.body})
		page := getPage(t, ro, "/artifacts/"+id+"/edit")
		if tc.compatible {
			require.Contains(t, page, `id="artifact-themes"`)
			require.NotContains(t, page, "> Update Artifact</button>")
		} else {
			require.NotContains(t, page, `name="artifact-look"`)
			require.NotContains(t, page, `id="artifact-themes"`)
			require.Contains(t, page, "> Update Artifact</button>")
			require.Contains(t, page, `id="theme-agent-hint" data-theme-update-target="hint" role="status">The agent is unavailable.`)
		}
		require.Equal(t, tc.status, doJSON(t, ro, "POST", "/api/artifacts/"+id+"/themes/update", nil).Code)
		require.Equal(t, tc.body, artifactBody(t, ro, id))
	}
	require.Equal(t, http.StatusNotFound, doJSON(t, ro, "POST", "/api/artifacts/missing/themes/update", nil).Code)
}

func TestThemeUpdateBrowser(t *testing.T) {
	h := newPiHarness(t)
	app := httptest.NewServer(h.router)
	t.Cleanup(app.Close)
	id := createArtifact(t, h.router, map[string]any{"title": "Reading list", "body": "<html><body><h1>Reading list</h1></body></html>"})
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "/edit#presentation-panel"))
	b.wait(`document.querySelector('#presentation-panel').open`)
	b.check(`!document.getElementById('artifact-themes') && !document.querySelector('#presentation-summary-text').textContent`)
	b.check(`document.querySelector('#presentation-summary').getBoundingClientRect().top >= document.querySelector('.app-header').getBoundingClientRect().bottom`)
	b.eval(`document.querySelector('#title').value='My draft'; document.querySelector('[data-action="theme-update#start"]').click()`)
	b.wait(`document.querySelector('[data-theme-update-target=status]').textContent.includes('Save or discard')`)
	b.eval(`document.querySelector('#title').value='Reading list'; document.querySelector('#title').dispatchEvent(new Event('input', {bubbles:true}))`)
	b.wait(`!document.querySelector('[data-theme-update-target=status]').textContent`)
	b.run(chromedp.Click(chromedp.CSS("[data-theme-update-target=button]")))
	b.wait(`document.querySelector('[data-theme-update-target=button]:disabled[aria-busy=true]') && document.querySelector('#theme-agent-hint').textContent.includes('Agent running')`)
	require.Eventually(t, func() bool {
		ok, err := chromedp.Run(b.ctx, chromedp.Evaluate[bool](`document.querySelector('#presentation-panel')?.open && document.querySelector('#body').value.includes('class="exhibit-ui-v1"') && document.querySelector('#artifact-themes .library-choice input:checked') && !document.querySelector('[data-theme-update-target=button]')`))
		return err == nil && ok
	}, 35*time.Second, 100*time.Millisecond)
	require.Equal(t, `<html><body class="exhibit-ui-v1"><h1>Reading list</h1></body></html>`, artifactBody(t, h.router, id))
}

// Even a successful agent turn can end without a usable theme marker.
func TestThemeUpdateWithoutSaveBrowser(t *testing.T) {
	h := newPiHarness(t)
	app := httptest.NewServer(h.router)
	t.Cleanup(app.Close)
	id := createArtifact(t, h.router, map[string]any{"title": "Notes", "body": "<main>Notes</main>"})
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "/edit#presentation-panel"))
	b.run(chromedp.Click(chromedp.CSS("[data-theme-update-target=button]")))
	b.run(chromedp.Poll[chromedp.Void](`document.querySelector('[data-theme-update-target=status]').textContent.includes('without adding theme support')`, chromedp.WithPollingTimeout(35*time.Second)))
	b.check(`!document.querySelector('[data-theme-update-target=button]').disabled && !document.getElementById('artifact-themes')`)
	require.Equal(t, "<main>Notes</main>", artifactBody(t, h.router, id))
}
