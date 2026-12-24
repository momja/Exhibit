package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/stretchr/testify/require"

	"github.com/momja/Jigsmith/internal/messages"
)

// Both halves of every thumbnail must be on show, one above the other.
const previewsShowBothModes = `(() => {
	const previews = [...document.querySelectorAll('.theme-preview[data-gallery-theme]')];
	return previews.length > 0 && previews.every(preview => {
		const tile = preview.getBoundingClientRect();
		const [light, dark] = ['light', 'dark'].map(mode => preview.querySelector('.theme-sample-' + mode).getBoundingClientRect());
		return [light, dark].every(half => half.width > 0 && half.height > 0
				&& half.top >= tile.top && half.bottom <= tile.bottom && half.left >= tile.left && half.right <= tile.right)
			&& light.bottom <= dark.top;
	});
})()`

func TestSharedAppearanceSettingsBrowser(t *testing.T) {
	ro := newTestRouter(t)
	// Hold each partial response so clicks can exercise the in-flight state.
	partialStatus := make(chan int, 1)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/partials/library-look" {
			select {
			case code := <-partialStatus:
				if code == http.StatusUnauthorized {
					w.Header().Set("HX-Refresh", "true")
				}
				if code >= 400 {
					http.Error(w, http.StatusText(code), code)
					return
				}
			case <-r.Context().Done():
				return
			}
		}
		ro.ServeHTTP(w, r)
	}))
	defer app.Close()
	defer close(partialStatus)
	ro.cfg.AppOrigin = app.URL
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/settings"))
	b.wait(`document.querySelector('#appearance input[value=studio]')`)
	// Each choice has one native radio, a matching thumbnail and its visible name.
	b.check(fmt.Sprintf(`document.querySelectorAll('#appearance input[type=radio]').length === %d`, len(themeChoices(messages.EnglishUS))))
	b.check(`(() => {
			const strip = document.querySelector('#appearance .appearance-strip');
			const cards = [...strip.querySelectorAll('label')];
			strip.scrollLeft = strip.scrollWidth;
			const last = cards.at(-1).getBoundingClientRect();
			const reachable = strip.scrollLeft > 0 && last.right <= strip.getBoundingClientRect().right;
			strip.scrollLeft = 0;
			return reachable && cards.every(card => card.getBoundingClientRect().top === last.top)
				&& document.documentElement.scrollWidth <= innerWidth;
		})()`)
	for _, choice := range themeChoices(messages.EnglishUS) {
		b.check(fmt.Sprintf(`(() => {
				const label = document.querySelector('#appearance input[value=%q]')?.closest('label');
				const name = label?.querySelector('.theme-preview[data-gallery-theme=%q][aria-hidden=true] strong');
				return name?.textContent === %q && name.scrollWidth <= name.clientWidth;
			})()`, choice.ID, choice.ID, choice.Name))
	}
	// The radios stay native, visible controls under full-card labels, and the
	// picker sheet ships on the page after the theme sheet it extends.
	b.check(`[...document.querySelectorAll('#appearance input')].every(el => el.offsetParent !== null)`)
	b.check(`!!document.querySelector('link[href*="theme-picker.css"]')`)
	b.eval(`window.originalLook = document.querySelector('#appearance input[value=studio]'); document.querySelector('#appearance input:checked').focus()`)
	b.run(chromedp.KeyEvent(kb.ArrowRight))
	b.wait(`document.getElementById("library-look-status").textContent.includes("saved")`)
	b.check(`originalLook.matches(':disabled')`)
	b.eval(`document.querySelector('#appearance input[value=folio]').click()`)
	b.check(`originalLook.checked && document.documentElement.dataset.galleryTheme === "studio"`)
	partialStatus <- http.StatusOK
	b.wait(`!originalLook.isConnected && document.activeElement.matches('#appearance input[value=studio]:enabled:checked')`)

	partialStatus <- http.StatusOK
	b.run(chromedp.KeyEvent(kb.ArrowRight))
	b.wait(`document.activeElement.matches('#appearance input[value=grove]:enabled:checked') && document.activeElement.defaultChecked`)

	// A failed refresh preserves the saved choice and releases the controls.
	for _, tc := range []struct {
		status int
		look   string
	}{
		{http.StatusServiceUnavailable, "folio"},
		{http.StatusForbidden, "studio"},
	} {
		partialStatus <- tc.status
		selector := fmt.Sprintf("#appearance input[value=%q]", tc.look)
		b.run(chromedp.Click(chromedp.CSS(selector)))
		b.wait(`document.getElementById('library-look-status').textContent.includes('Reload')`)
		b.check(fmt.Sprintf("document.querySelector(%q).matches(':enabled:checked')", selector))
	}

	// htmx must still honor a session-expiry refresh from the server.
	partialStatus <- http.StatusUnauthorized
	response, err := chromedp.RunResponse(b.ctx, chromedp.Click(chromedp.CSS("#appearance input[value=folio]")))
	require.NoError(t, err)
	require.Equal(t, app.URL+"/settings", response.URL)
	b.check(`document.querySelector('#appearance input[value=folio]').defaultChecked`)
	b.run(chromedp.Navigate(app.URL + "/search"))
	b.check(`document.documentElement.dataset.galleryTheme === "folio"`)
	b.run(chromedp.Navigate(app.URL + "/settings"))
	// Persistence: a fresh server render must still show the saved default.
	b.wait(`document.querySelector('#appearance input:checked') && document.querySelector('#appearance input:checked').value === "folio"`)
}

// The last theme can start offscreen on phones. The library and editor both
// reveal their saved choice, even when a closed panel was initially unmeasurable.
func TestArtifactThemePickerBrowser(t *testing.T) {
	ro := newTestRouter(t)
	id := postMarkedArtifact(t, ro)
	require.NoError(t, ro.cfg.Store.SetLibraryLook(t.Context(), 1, "nightshade"))
	require.NoError(t, ro.cfg.Store.UpdateArtifact(t.Context(), 1, id, map[string]any{"look": "iris"}))
	app := httptest.NewServer(ro)
	defer app.Close()
	ro.cfg.AppOrigin = app.URL
	b := newModalBrowser(t, 320)
	const visible = `(() => {
   const strip = document.querySelector('.appearance-strip');
   const selected = strip?.querySelector('input:checked');
   if (!selected || !strip.clientWidth) return false;
   const tile = selected.getBoundingClientRect(), frame = strip.getBoundingClientRect();
   return tile.left >= frame.left && tile.right <= frame.right && document.documentElement.scrollWidth <= innerWidth;
 })()`
	b.run(chromedp.Navigate(app.URL + "/settings"))
	b.wait(visible)
	b.check(`document.querySelector('#appearance input:checked').value === 'nightshade'`)
	b.check(previewsShowBothModes)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "/edit"))
	b.run(chromedp.Click(chromedp.CSS(`[data-settings-row="presentation-panel"]`)))
	b.wait(visible)
	b.check(`document.querySelector('#artifact-themes input:checked').value === 'iris'`)
	b.check(previewsShowBothModes)
	b.check(fmt.Sprintf(`document.querySelectorAll('#artifact-themes .theme-preview[data-gallery-theme]').length === %d`, len(themeChoices(messages.EnglishUS))))
	b.check(`document.querySelector('#library-theme-name').textContent === 'Nightshade'`)
	b.eval(`document.querySelector('#artifact-themes input:checked').focus()`)
	b.run(chromedp.KeyEvent(kb.ArrowRight))
	b.wait(`document.querySelector('#artifact-themes input[value=nightshade]').checked && !document.querySelector('[data-save-editor]').disabled`)
	b.wait(visible)
	b.run(chromedp.KeyEvent(kb.ArrowLeft))
	b.wait(`document.querySelector('[data-save-editor]').disabled`)
	// A second device changes the library theme while the editor stays open.
	require.NoError(t, ro.cfg.Store.SetLibraryLook(t.Context(), 1, "grove"))
	b.eval(`document.querySelector('.library-choice input').click()`)
	b.wait(visible)
	b.check(`(() => {
		const name = document.createRange();
		name.selectNodeContents(document.querySelector('#library-theme-name'));
		const check = document.querySelector('.library-choice > .ph-check');
		return name.getBoundingClientRect().right < check.getBoundingClientRect().left;
	})()`)
	b.run(chromedp.Click(chromedp.CSS("[data-save-editor]")))
	b.wait(`document.documentElement.dataset.galleryTheme === 'grove'`)
	b.check(`document.querySelector('#library-theme-name').textContent === 'Grove'`)
	b.check(`document.querySelector('#presentation-summary-text').textContent.includes('Grove')`)
	b.check(`['light','dark'].every(scheme => document.querySelector('meta[name="theme-color"][media*="'+scheme+'"]').content === document.querySelector('#artifact-themes input[value=grove]').getAttribute('data-chrome-'+scheme))`)
	b.check(`document.querySelector('.library-choice input').checked`)
	require.Equal(t, portableMarkedExportBody, artifactBody(t, ro, id))
	require.Contains(t, exportGet(t, ro, id).Body.String(), `data-look="grove"`)
}

// A manual source save can change compatibility without a page reload.
// The picker follows the saved document and must keep working after a swap.
func TestArtifactThemePickerFollowsSavedSourceBrowser(t *testing.T) {
	ro := newTestRouter(t)
	id := postMarkedArtifact(t, ro)
	require.NoError(t, ro.cfg.Store.SetLibraryLook(t.Context(), 1, "grove"))
	require.NoError(t, ro.cfg.Store.UpdateArtifact(t.Context(), 1, id, map[string]any{"look": "iris"}))
	app := httptest.NewServer(ro)
	defer app.Close()
	ro.cfg.AppOrigin = app.URL
	b := newModalBrowser(t, 375)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "/edit#presentation-panel"))
	b.wait(`document.querySelector('#artifact-themes input[value=iris]:checked')`)
	saveSource := func(source string) {
		t.Helper()
		b.eval(fmt.Sprintf(`document.getElementById('body').value = %q;
			document.getElementById('body').dispatchEvent(new Event('input', {bubbles:true}))`, source))
		b.wait(`!document.querySelector('[data-save-editor]').disabled`)
		b.run(chromedp.Click(chromedp.CSS("[data-save-editor]")))
	}
	saveSource(`<main>Reading timer</main>`)
	// The new controls can be visible before htmx:after:swap updates the summary and page theme.
	b.wait(`document.querySelector('[data-theme-update-target=button]') && !document.getElementById('artifact-themes') &&
		document.getElementById('presentation-summary-text').textContent.includes('Not supported') && document.documentElement.dataset.galleryTheme === 'grove'`)
	b.check(`document.querySelector('meta[name="theme-color"][media*="light"]').content === document.getElementById('artifact-theme-result').dataset.chromeLight`)
	saveSource(`<main class="jigsmith-ui-v1">Reading timer</main>`)
	b.wait(`document.querySelector('#artifact-themes input[value=iris]:checked') && document.documentElement.dataset.galleryTheme === 'iris'`)
	b.check(`!document.querySelector('[data-theme-update-target=button]')`)
	b.eval(`document.querySelector('#artifact-themes input[value=kiln]').click()`)
	b.wait(`!document.querySelector('[data-save-editor]').disabled`)
	b.run(chromedp.Click(chromedp.CSS("[data-save-editor]")))
	b.wait(`document.documentElement.dataset.galleryTheme === 'kiln'`)
	require.Contains(t, exportGet(t, ro, id).Body.String(), `data-look="kiln"`)
}

// A source save requests a new Appearance panel. Its old selection must not
// win over a theme saved while the response was in transit.
func TestDelayedAppearanceRefreshBrowser(t *testing.T) {
	ro := newTestRouter(t)
	id := postMarkedArtifact(t, ro)
	require.NoError(t, ro.cfg.Store.UpdateArtifact(t.Context(), 1, id, map[string]any{"look": "iris"}))
	app := httptest.NewServer(ro)
	defer app.Close()
	ro.cfg.AppOrigin = app.URL
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "/edit#presentation-panel"))
	b.wait(`document.querySelector('#artifact-themes input[value=iris]:checked')`)
	// Hold the response after the body has arrived, when aborting fetch alone
	// cannot prevent the old fragment from being applied.
	b.eval(`(() => {
		const panel = document.getElementById('theme-update-controls');
		panel.addEventListener('htmx:before:request', ({ detail: { ctx } }) => {
			const fetchPanel = ctx.fetch;
			ctx.fetch = async (...args) => {
				const response = await fetchPanel(...args);
				const html = await response.text();
				await new Promise(resolve => { window.releasePanel = resolve; });
				return new Response(html, { headers: response.headers });
			};
			panel.addEventListener('htmx:finally:request', event => {
				if (event.detail.ctx === ctx) window.oldPanelFinished = true;
			});
		}, { once:true });
		document.body.dispatchEvent(new CustomEvent('jigsmith:source-changed'));
	})()`)
	b.wait(`typeof window.releasePanel === 'function'`)
	b.eval(`document.querySelector('#artifact-themes input[value=nightshade]').click()`)
	b.wait(`!document.querySelector('[data-save-editor]').disabled`)
	b.run(chromedp.Click(chromedp.CSS("[data-save-editor]")))
	b.wait(`document.documentElement.dataset.galleryTheme === 'nightshade'`)
	b.eval(`window.releasePanel()`)
	b.wait(`window.oldPanelFinished && !document.querySelector('#theme-update-controls.htmx-request')`)
	b.check(`document.documentElement.dataset.galleryTheme === 'nightshade' &&
		document.querySelector('#artifact-themes input[value=nightshade]').checked &&
		document.querySelector('#presentation-summary-text').textContent.includes('Nightshade') &&
		document.querySelector('[data-save-editor]').disabled`)
	require.Contains(t, exportGet(t, ro, id).Body.String(), `data-look="nightshade"`)
}

// An appearance-only save must not change the source revision that hosted
// actions were approved against. Both panels must survive the editor refresh.
func TestArtifactThemePreservesHostedActionApprovalBrowser(t *testing.T) {
	ro := newTestRouter(t)
	ro.cfg.Actions = testActionRunner(t)
	source := strings.Replace(runTrackerSource(t), "<html ", `<html class="jigsmith-ui-v1" `, 1)
	id := createArtifact(t, ro, map[string]any{"title": "Run log", "body": source})
	approveTracker(t, ro, id)
	before, err := ro.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, before.Modify)

	app := httptest.NewServer(ro)
	defer app.Close()
	ro.cfg.AppOrigin = app.URL
	b := newModalBrowser(t, 375)
	editor := app.URL + "/artifacts/" + id + "/edit#presentation-panel"
	b.run(chromedp.Navigate(editor))
	b.wait(`document.querySelector('#actions-panel #action-protected')`)
	b.run(chromedp.Click(chromedp.CSS("#artifact-themes input[value=nightshade]")))
	b.wait(`!document.querySelector('[data-save-editor]').disabled`)
	b.run(chromedp.Click(chromedp.CSS("[data-save-editor]")))
	b.wait(`document.documentElement.dataset.galleryTheme === 'nightshade' && document.querySelector('[data-save-editor]').disabled && document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
	b.run(chromedp.Reload())
	b.wait(`document.querySelector('#actions-panel #action-protected') && document.querySelector('#artifact-themes input[value=nightshade]:checked')`)
	after, err := ro.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.Equal(t, source, artifactBody(t, ro, id))
}
