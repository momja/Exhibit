package api

import (
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// Leave the app after sending the brief, before the model calls any tools.
// Exercise both entry points and wait for the real Pi turn to finish without
// an event stream or a browser to receive its suggestion.
func TestBackgroundAgentReviewBrowser(t *testing.T) {
	for _, mode := range []string{"build", "edit"} {
		t.Run(mode, func(t *testing.T) {
			h := newPiHarness(t)
			ro := h.router
			enableCalendarConnections(ro)
			departed := make(chan struct{})
			release := sync.OnceFunc(func() { close(departed) })
			defer release()
			scriptCalendarSuggestion(h, departed)
			app := serveInferenceBrowser(t, ro, 0)
			b := newModalBrowser(t, 1280)
			if mode == "build" {
				b.run(chromedp.Navigate(app.URL+"/new"),
					chromedp.SendKeys(chromedp.CSS("#agent-title"), "Planner"),
					chromedp.SendKeys(chromedp.CSS("#agent-description"), "Show my meetings"))
				followConnectionStep(t, b.ctx, "#agent-panel button[type=submit]")
			} else {
				id := createArtifact(t, ro, map[string]any{"title": "Planner", "body": "<h1>My week</h1>"})
				b.run(chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"),
					chromedp.SendKeys(chromedp.CSS("#modify-request"), "Add my meetings"),
					chromedp.Click(chromedp.CSS("#modify-send")))
			}
			b.wait(`new URLSearchParams(location.search).has('saved_session')`)
			id, err := chromedp.Run(b.ctx, chromedp.Evaluate[string](`document.querySelector('#modify-mode').dataset.artifactId`))
			require.NoError(t, err)
			session, err := chromedp.Run(b.ctx, chromedp.Evaluate[string](`new URLSearchParams(location.search).get('saved_session')`))
			require.NoError(t, err)
			defer ro.cfg.Agent.Close(defaultOwnerID, session)
			require.Eventually(t, func() bool { return len(h.llm.declaredToolSets()) > 0 }, 15*time.Second, 50*time.Millisecond)
			b.run(chromedp.Navigate("about:blank"))
			release()
			require.Eventually(t, func() bool {
				return slices.Contains(h.llm.toolCallNames(), "request_connection") && len(ro.cfg.Agent.RunningSessions(defaultOwnerID)) == 0
			}, 15*time.Second, 50*time.Millisecond)
			require.Contains(t, artifactBody(t, ro, id), "Upcoming meetings")
			b.run(chromedp.Navigate(app.URL + "/artifacts/" + id))
			b.wait(`document.querySelector('#access-review[open] [data-connection-request]')?.innerText.includes('Show your upcoming meetings')`)
			b.check(`document.querySelector('#live-artifact-frame[data-review-src]:not([src])') !== null`)
			b.wait(`!document.querySelector('#access-review [data-unseen-request]')`)
			b.run(chromedp.Click(chromedp.CSS("[data-access-review-target=later]")))
			waitInArtifactFrame(t, b.ctx, `document.body?.innerText.includes('Upcoming meetings')`)
			b.run(chromedp.Reload())
			b.wait(`!!document.querySelector('#live-artifact-frame[src]') && !document.querySelector('dialog[open]')`)
			b.run(chromedp.Click(chromedp.CSS("#pip-more")), chromedp.Click(chromedp.CSS("#review-access-open")))
			b.wait(`!!document.querySelector('#access-review[open] [data-connection-request]')`)
			b.run(chromedp.Click(chromedp.CSS("#access-review [data-dismiss-connection]")))
			b.wait(`!document.querySelector('dialog[open]') && document.querySelector('#review-access-open').hidden`)
			pending, err := ro.cfg.Connections.Requests().ListArtifactConnectionRequests(t.Context(), defaultOwnerID, id)
			require.NoError(t, err)
			require.Empty(t, pending)
		})
	}
}

// Wait for the hidden request to finish, even though its HTML must never
// be inserted. The foreground visit will request a fresh copy.
const observeHiddenSuggestions = `document.addEventListener('htmx:finally:request', event => {
    const {sourceElement, response} = event.detail.ctx;
    if (sourceElement?.id === 'agent-connection-requests' && response?.raw.ok) window.hiddenLoadFinished = true;
}, true);`

// Exercise a browser coming back to an already running artifact and one
// reopening it from scratch. Neither the delivery record nor reviewing a
// saved account confers access.
func TestAgentReviewOnReturnBrowser(t *testing.T) {
	ro := newResumeRefusalRouter(t)
	enableCalendarConnections(ro)
	id := createArtifact(t, ro, map[string]any{"title": "Weekly planner", "body": "<input placeholder=Notes>"})
	saveCalendarAccount(t, ro, "calendar-personal", "Personal")
	saveCalendarAccount(t, ro, "calendar-work", "Work")
	grant, err := ro.cfg.AgentCredentials.Issue(defaultOwnerID, id, "")
	require.NoError(t, err)
	suggest := func() {
		t.Helper()
		w := doWithToken(t, ro, http.MethodPost, "/api/artifacts/"+id+"/agent-connections", grant.Token(), map[string]string{
			"provider": "team-calendar", "reason": "Show your upcoming meetings alongside your tasks.",
		})
		require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	}
	app := serveInferenceBrowser(t, ro, 0)
	url := app.URL + "/artifacts/" + id
	b := newModalBrowser(t, 1280)
	journey := connectionBrowser{t, b.ctx}
	b.run(chromedp.Navigate(url))
	waitInArtifactFrame(t, b.ctx, `!!document.querySelector('input') && !!(document.querySelector('input').value = 'Keep my draft')`)
	b.eval(`window.beforeReview = document.querySelector('#live-artifact-frame').contentWindow;
		document.querySelector('#clip-modal').showModal();
		Object.defineProperty(document, 'visibilityState', {configurable:true, value:'hidden'});
		document.dispatchEvent(new Event('visibilitychange'));`)
	suggest()
	b.eval(observeHiddenSuggestions + `document.body.dispatchEvent(new CustomEvent('jigsmith:connection-requested'))`)
	b.wait(`window.hiddenLoadFinished`)
	b.check(`document.querySelector('#agent-connection-requests').hidden &&
		!document.querySelector('#agent-connection-requests [data-connection-request], #access-review[open]')`)
	pending, err := ro.cfg.Connections.Requests().ListArtifactConnectionRequests(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.False(t, pending[0].Seen)
	b.eval(`delete document.visibilityState; document.dispatchEvent(new Event('visibilitychange'));`)
	b.wait(`!document.querySelector('#review-access-open').hidden`)
	b.check(`document.querySelector('#clip-modal').open && !document.querySelector('#access-review').open`)
	b.eval(`document.querySelector('#clip-modal').close()`)
	b.wait(`document.querySelectorAll('#access-review[open] .connection-choice').length === 2 &&
		!document.querySelector('#access-review [data-unseen-request]')`)
	b.run(chromedp.Click(chromedp.CSS("#access-review [data-dismiss-connection]")))
	b.wait(`!document.querySelector('dialog[open]') && document.querySelector('#review-access-open').hidden`)
	b.wait(`!document.querySelector('#agent-connection-requests [data-connection-request]')`)
	b.check(`window.beforeReview === document.querySelector('#live-artifact-frame').contentWindow`)
	waitInArtifactFrame(t, b.ctx, `document.querySelector('input')?.value === 'Keep my draft'`)

	b.run(chromedp.Navigate("about:blank"))
	suggest()
	b.run(chromedp.Navigate(url))
	b.wait(`document.querySelector('#access-review[open] [aria-label="Review Work"]') &&
		document.querySelector('#access-review img')?.naturalWidth > 0 && !document.querySelector('#access-review [data-unseen-request]')`)
	b.check(`document.querySelectorAll('#access-review [data-connection-request] a[href*="handoff=review"]').length === 3`)
	for _, width := range []int64{320, 390, 1280} {
		journey.viewport(width)
		b.wait(`!document.activeViewTransition && !document.getAnimations().some(a => a.playState === 'running' && a.effect?.getTiming().iterations !== Infinity)`)
		b.check(`[...document.querySelectorAll('#access-review[open] .access-request :is(a,button)')].every(el => {
			const box = el.getBoundingClientRect();
			return box.left >= 0 && box.right <= innerWidth && box.height >= 44;
		})`)
		journey.capture("background-review", width)
	}
	follow := func(selector string) { t.Helper(); followConnectionStep(t, b.ctx, selector) }
	reviewWork := `#access-review [aria-label="Review Work"]`
	follow(reviewWork)
	b.run(chromedp.WaitVisible(chromedp.CSS(`.grant-form [data-connections-target=cancel]`)))
	b.check(`document.querySelector('.grant-form input[name=connection]')?.value === 'calendar-work'`)
	follow(".grant-form [data-connections-target=cancel]")
	b.wait(`document.querySelectorAll('#access-review[open] .connection-choice').length === 2`)
	grants, err := ro.cfg.Connections.Grants(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Empty(t, grants)
	follow(reviewWork)
	follow(".grant-form button")
	b.run(chromedp.WaitVisible(chromedp.CSS("#live-artifact-frame")))
	b.wait(`!!document.querySelector('#live-artifact-frame[src]') && !document.querySelector('dialog[open]') && document.querySelector('#review-access-open').hidden`)
	b.wait(`!new URL(location.href).searchParams.has('review_access')`)
	grants, err = ro.cfg.Connections.Grants(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.Equal(t, "calendar-work", grants[0].Connection.ID)
}

// A refusal while recording or dismissing a row retires private UI
// without restarting the running document. Ignore an older visit's refusal.
func TestAgentReviewRefusalBrowser(t *testing.T) {
	for _, method := range []string{"PUT", "DELETE"} {
		t.Run(method, func(t *testing.T) { testAgentReviewRefusal(t, method) })
	}
}

func testAgentReviewRefusal(t *testing.T, method string) {
	ro := newResumeRefusalRouter(t)
	enableCalendarConnections(ro)
	id := createOwnArtifact(t, ro)
	saveCalendarAccount(t, ro, "private-account", "Private planner")
	app := serveInferenceBrowser(t, ro, 0)
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id))
	b.wait(`!!document.querySelector('#live-artifact-frame[src]')`)
	_, err := ro.cfg.Connections.Requests().RequestArtifactConnection(t.Context(), defaultOwnerID, id, "team-calendar", "Private meetings.")
	require.NoError(t, err)
	b.eval(`{
		window.beforeReview = document.querySelector('#live-artifact-frame').contentWindow;
		const realFetch = window.fetch;
		window.refusals = [];
		window.fetch = (url, opts) => opts?.method === '` + method + `' && String(url).includes('/connection-requests/')
			? new Promise(resolve => window.refusals.push(() => resolve(new Response('', {status:403}))))
			: realFetch(url, opts);
		document.body.dispatchEvent(new CustomEvent('jigsmith:connection-requested'));
	}`)
	b.wait(`!document.querySelector('#review-access-open').hidden && !!document.querySelector('#agent-connection-requests [data-connection-request]')`)
	b.run(chromedp.Click(chromedp.CSS("#pip-more")), chromedp.Click(chromedp.CSS("#review-access-open")))
	attempt := func() {
		t.Helper()
		b.wait(`document.querySelector('#access-review[open]:not([inert])')?.innerText.includes('Private planner')`)
		if method == "DELETE" {
			b.wait(`!document.querySelector('#access-review [data-unseen-request]')`)
			b.run(chromedp.Click(chromedp.CSS("#access-review [data-dismiss-connection]")))
		}
	}
	attempt()
	b.wait(`window.refusals.length === 1`)
	b.eval(`Object.defineProperty(document, 'visibilityState', {configurable:true, value:'hidden'});
		document.dispatchEvent(new Event('visibilitychange'));
		delete document.visibilityState; document.dispatchEvent(new Event('visibilitychange'));`)
	attempt()
	b.wait(`window.refusals.length >= 2`)
	b.eval(`window.refusals[0]()`)
	b.check(`!!document.querySelector('#access-review[open]')`)
	b.eval(`window.refusals.at(-1)()`)
	b.wait(`!document.querySelector('#access-review, #review-access-open, [data-connection-request]')`)
	b.check(`!document.body.textContent.includes('Private planner') && !document.body.textContent.includes('Private meetings.') &&
		window.beforeReview === document.querySelector('#live-artifact-frame').contentWindow`)
}

// Keep the real DELETE pending until the test calls window.complete().
func pauseDismissal(b modalBrowser, container string) {
	b.t.Helper()
	b.eval(`{
		const send = window.originalFetch ??= window.fetch;
		delete window.complete;
		window.fetch = (url, opts) => {
			if (opts?.method === 'DELETE') return new Promise(resolve => {
				window.complete = () => resolve(window.expired ? new Response('', {status:403}) : send(url, opts));
			});
			if (window.expired) {
				window.rechecked = true;
				return Promise.resolve(new Response('', {status:window.expired}));
			}
			return send(url, opts);
		};
		window.originalRow = document.querySelector('` + container + ` [data-connection-request]');
		window.originalRow.querySelector('[data-dismiss-connection]').click();
	}`)
	b.wait(`!!window.complete`)
}

func dismissWhileAway(b modalBrowser, container string) {
	b.t.Helper()
	pauseDismissal(b, container)
	b.eval(`Object.defineProperty(document, 'visibilityState', {configurable:true, value:'hidden'});
		document.dispatchEvent(new Event('visibilitychange'));`)
}

const returnToSuggestions = `delete document.visibilityState; document.dispatchEvent(new Event('visibilitychange'));`

// Reopen while a delete is pending. Release the HTML the server rendered
// before the delete only after its subsequent status check has finished.
func TestReopenedReviewDismissalBrowser(t *testing.T) {
	ro, _ := managedSignInFixture(t)
	requests := ro.cfg.Connections.Requests()
	app := serveInferenceBrowser(t, ro, 0)
	for _, more := range []bool{false, true} {
		id := createOwnArtifact(t, ro)
		first, err := requests.RequestArtifactConnection(t.Context(), defaultOwnerID, id, "team-calendar", "Show meetings.")
		require.NoError(t, err)
		ids := []string{first.ID}
		if more {
			second, err := requests.RequestArtifactConnection(t.Context(), defaultOwnerID, id, "team", "Show messages.")
			require.NoError(t, err)
			ids = append(ids, second.ID)
		}
		require.NoError(t, requests.MarkConnectionRequestsSeen(t.Context(), defaultOwnerID, id, ids))
		b := newModalBrowser(t, 390)
		b.run(chromedp.Navigate(app.URL + "/artifacts/" + id))
		open := func() {
			t.Helper()
			b.run(chromedp.Click(chromedp.CSS("#pip-more")), chromedp.Click(chromedp.CSS("#review-access-open")))
		}
		open()
		b.wait(`!!document.querySelector('#access-review[open] [data-dismiss-connection]')`)
		pauseDismissal(b, "#access-review")
		b.run(chromedp.Click(chromedp.CSS("[data-access-review-target=done]")))
		b.wait(`!document.querySelector('#access-review[open]')`)
		b.eval(`{
			const send = window.fetch;
			window.fetch = async (url, opts) => {
				const response = await send(url, opts);
				if (String(url).endsWith('/setup') && !window.release) {
					return new Promise(resolve => { window.release = () => resolve(response); });
				}
				if (window.deleted && String(url).endsWith('/setup?check=1')) window.checked = true;
				return response;
			};
			document.body.addEventListener('jigsmith:connections-changed', () => { window.deleted = true; }, {capture:true});
		}`)
		open()
		b.wait(`!!window.release`)
		b.eval(`window.complete()`)
		b.wait(`window.checked`)
		b.eval(`window.release()`)
		b.wait(`!document.querySelector('#access-review[data-opening]')`)
		b.check(`![...document.querySelectorAll('#access-review [data-connection-request]')].some(row =>
			row.dataset.connectionRequest === window.originalRow.dataset.connectionRequest)`)
		if more {
			b.check(`document.querySelectorAll('#access-review[open] [data-connection-request]').length === 1`)
		} else {
			b.check(`!document.querySelector('#access-review[open]') && document.querySelector('#review-access-open').hidden`)
		}
	}
}

func TestRefreshedReviewDismissalBrowser(t *testing.T) {
	ro, _ := managedSignInFixture(t)
	id := createOwnArtifact(t, ro)
	requests := ro.cfg.Connections.Requests()
	for _, service := range []string{"team-calendar", "team"} {
		_, err := requests.RequestArtifactConnection(t.Context(), defaultOwnerID, id, service, "Show today's updates.")
		require.NoError(t, err)
	}
	app := serveInferenceBrowser(t, ro, 0)
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id))
	b.wait(`document.querySelectorAll('#access-review[open] [data-connection-request]').length === 2`)
	for _, remaining := range []int{1, 0} {
		dismissWhileAway(b, "#access-review")
		b.eval(returnToSuggestions)
		b.wait(`!window.originalRow.isConnected && document.querySelector('#access-review[open]:not([inert]) [data-connection-request]')?.dataset.connectionRequest === window.originalRow.dataset.connectionRequest`)
		b.eval(`window.complete()`)
		if remaining > 0 {
			b.wait(`document.querySelectorAll('#access-review[open] [data-connection-request]').length === 1 &&
				document.querySelector('#access-review [data-connection-request]').dataset.connectionRequest !== window.originalRow.dataset.connectionRequest`)
		} else {
			b.wait(`!document.querySelector('#access-review[open]') && !!document.querySelector('#live-artifact-frame[src]')`)
		}
		pending, err := requests.ListArtifactConnectionRequests(t.Context(), defaultOwnerID, id)
		require.NoError(t, err)
		require.Len(t, pending, remaining)
	}
}

// Delay a real dismissal past a tab switch. A successful delete is final
// even when the foreground check finished first. A refused directory
// refresh must not redisplay the previous owner's account labels.
func TestAgentDismissalOnReturnBrowser(t *testing.T) {
	ro := newResumeRefusalRouter(t)
	enableCalendarConnections(ro)
	saveCalendarAccount(t, ro, "private-account", "Private planner")
	requests := ro.cfg.Connections.Requests()
	app := serveInferenceBrowser(t, ro, 0)
	for _, surface := range []string{"Modify", "Connections", "Replacement", "Expired", "OfflineModify"} {
		t.Run(surface, func(t *testing.T) {
			id := createOwnArtifact(t, ro)
			request, err := requests.RequestArtifactConnection(t.Context(), defaultOwnerID, id, "team-calendar", "Private meetings.")
			require.NoError(t, err)
			require.NoError(t, requests.MarkConnectionRequestsSeen(t.Context(), defaultOwnerID, id, []string{request.ID}))
			path := "/connections?artifact=" + id
			if surface == "Modify" || surface == "OfflineModify" {
				path = "/artifacts/" + id + "?modify=1"
			}
			b := newModalBrowser(t, 390)
			b.run(chromedp.Navigate(app.URL + path))
			b.wait(`!!document.querySelector('[data-dismiss-connection]')`)
			dismissWhileAway(b, "")
			if surface == "Expired" {
				b.eval(`window.expired = 403; window.complete()`)
			} else if surface == "OfflineModify" {
				b.eval(`window.expired = 503; window.complete()`)
			}
			if surface == "Replacement" {
				require.NoError(t, requests.DeleteArtifactConnectionRequest(t.Context(), defaultOwnerID, id, request.ID))
				next, err := requests.RequestArtifactConnection(t.Context(), defaultOwnerID, id, "team-calendar", "Show the new schedule.")
				require.NoError(t, err)
				require.NotEqual(t, request.ID, next.ID)
			}
			b.eval(returnToSuggestions)
			if surface == "OfflineModify" {
				b.wait(`window.rechecked && !document.body.textContent.includes('Private planner') && !document.body.textContent.includes('Private meetings.')`)
				return
			}
			if surface == "Expired" {
				b.wait(`window.rechecked && !document.body.textContent.includes('Private planner') && !document.body.textContent.includes('Private meetings.') &&
					document.body.innerText.includes('Couldn’t verify your account.')`)
				return
			}
			b.wait(`!!document.querySelector('[data-connection-request]')`)
			b.eval(`window.complete()`)
			if surface == "Replacement" {
				b.wait(`document.querySelector('[data-connection-request]')?.innerText.includes('Show the new schedule.') &&
					document.querySelector('[data-connections-target=feedback]').innerText.length > 0`)
				return
			}
			b.wait(`!document.querySelector('[data-connection-request]')`)
			pending, err := requests.ListArtifactConnectionRequests(t.Context(), defaultOwnerID, id)
			require.NoError(t, err)
			require.Empty(t, pending)
		})
	}
}

// The initial Modify list can still be in flight before its first
// suggestion heading exists. Delay the rendered HTML across a tab change.
func TestInitialModifySuggestionBrowser(t *testing.T) {
	ro := newResumeRefusalRouter(t)
	enableCalendarConnections(ro)
	id := createOwnArtifact(t, ro)
	saveCalendarAccount(t, ro, "private-account", "Private planner")
	requests := ro.cfg.Connections.Requests()
	req, err := requests.RequestArtifactConnection(t.Context(), defaultOwnerID, id, "team-calendar", "Private meetings.")
	require.NoError(t, err)
	require.NoError(t, requests.MarkConnectionRequestsSeen(t.Context(), defaultOwnerID, id, []string{req.ID}))
	app := serveInferenceBrowser(t, ro, 0)
	b := newModalBrowser(t, 390)
	_, err = chromedp.Call(b.ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
		Source: `if (top === self) {
			const send = window.fetch;
			window.fetch = async (url, opts) => {
				const path = String(url.url || url);
				if (window.expired && path.includes('/setup')) {
					window.checked = true;
					return new Response('', {status:503});
				}
				if (!path.includes('/partials/agent-connection-requests')) return send(url, opts);
				if (window.expired) return new Response('', {status:503});
				const response = await send(url, opts);
				const html = await response.text();
				if (!html.includes('Private planner')) throw new Error('expected a saved account');
				// Once buffered, the HTML can arrive even after fetch is aborted.
				window.buffered = new Response(html, {headers:response.headers});
				return new Promise(resolve => { window.release = () => resolve(window.buffered); });
			};
			document.addEventListener('htmx:finally:request', event => {
				if (event.detail.ctx.response?.raw === window.buffered && window.buffered) window.settled = true;
			}, true);
		}`,
	})
	require.NoError(t, err)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "?modify=1"))
	b.wait(`!!window.release && document.querySelector('#modify-mode')?.dataset.intent === 'modify'`)
	b.eval(`Object.defineProperty(document, 'visibilityState', {configurable:true, value:'hidden'});
		document.dispatchEvent(new Event('visibilitychange')); window.expired = true;` + returnToSuggestions)
	b.wait(`window.checked`)
	b.eval(`window.release()`)
	b.wait(`window.settled`)
	b.check(`!document.body.textContent.includes('Private planner') && !document.body.textContent.includes('Private meetings.') &&
		!document.querySelector('[data-dismiss-connection]')`)
}

func TestModifyDismissalDuringReviewBrowser(t *testing.T) {
	ro, id := newConnectionDirectory(t)
	requests := ro.cfg.Connections.Requests()
	for _, service := range []string{"work", "slack"} {
		req, err := requests.RequestArtifactConnection(t.Context(), defaultOwnerID, id, service, "Show team updates.")
		require.NoError(t, err)
		require.NoError(t, requests.MarkConnectionRequestsSeen(t.Context(), defaultOwnerID, id, []string{req.ID}))
	}
	app := serveInferenceBrowser(t, ro, 0)
	b := newModalBrowser(t, 1280)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "?modify=1"))
	b.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify' &&
		document.querySelectorAll('#agent-connection-requests [data-connection-request]').length === 2`)
	b.run(chromedp.Click(chromedp.CSS("#modify-conversation-open")))
	b.wait(`document.querySelector('#modify-mode').dataset.surface === 'conversation'`)
	pauseDismissal(b, "#agent-connection-requests")
	b.run(chromedp.Click(chromedp.CSS("#modify-conversation-close")))
	b.wait(`document.querySelector('#modify-mode').dataset.intent === 'use'`)
	b.run(chromedp.Click(chromedp.CSS("#pip-more")), chromedp.Click(chromedp.CSS("#review-access-open")))
	b.wait(`document.querySelectorAll('#access-review[open] [data-connection-request]').length === 2`)
	b.eval(`window.complete()`)
	b.wait(`document.querySelectorAll('#agent-connection-requests [data-connection-request]').length === 1`)
	b.check(`document.querySelectorAll('#access-review[open] [data-connection-request]').length === 1 &&
		document.querySelector('#access-review [data-connection-request]').dataset.connectionRequest !== window.originalRow.dataset.connectionRequest`)
}

// The first dismissal refreshes the directory. Its response can already
// contain the second suggestion when a subsequent request loses access.
func TestConnectionDirectoryRefusalBrowser(t *testing.T) {
	ro, _ := managedSignInFixture(t)
	saveCalendarAccount(t, ro, "private-account", "Private planner")
	requests := ro.cfg.Connections.Requests()
	app := serveInferenceBrowser(t, ro, 0)
	for _, refused := range []string{"dismiss", "refresh", "account"} {
		t.Run(refused, func(t *testing.T) {
			id := createOwnArtifact(t, ro)
			for _, provider := range []string{"team", "team-calendar"} {
				req, err := requests.RequestArtifactConnection(t.Context(), defaultOwnerID, id, provider, "Private reason.")
				require.NoError(t, err)
				require.NoError(t, requests.MarkConnectionRequestsSeen(t.Context(), defaultOwnerID, id, []string{req.ID}))
			}
			b := newModalBrowser(t, 390)
			b.run(chromedp.Navigate(app.URL + "/connections?artifact=" + id))
			b.wait(`document.querySelectorAll('[data-dismiss-connection]').length === 2 && document.body.innerText.includes('Private planner')`)
			b.eval(`{
				const send = window.fetch;
				const panel = document.querySelector('#connection-workspace');
				// htmx sends completion to the document if the target was removed.
				document.addEventListener('htmx:finally:request', event => {
					if (event.detail.ctx.sourceElement === panel) window.settled = true;
				}, true);
				window.fetch = async (url, opts) => {
					if (window.expired) return new Response('', {status:403});
					const response = await send(url, opts);
					if (!String(url.url || url).includes('/partials/connections')) return response;
					window.snapshot = await response.clone().text();
					return new Promise(resolve => { window.release = refused => resolve(refused ? new Response('', {status:403}) : response); });
				};
				panel.querySelector('[data-provider="team"] [data-dismiss-connection]').click();
			}`)
			b.wait(`!!window.release && window.snapshot.includes('Private planner') && window.snapshot.includes('Private reason.')`)
			if refused == "refresh" {
				b.eval(`window.release(true)`)
			} else {
				b.eval(`window.expired = true; window.confirm = () => true;`)
				if refused == "dismiss" {
					b.eval(`document.querySelector('[data-dismiss-connection]').click()`)
				} else {
					b.eval(`document.querySelector('[data-action="connections#revoke"]').click()`)
				}
				b.wait(`document.body.innerText.includes('Couldn’t verify your account.')`)
				b.eval(`window.release(false)`)
			}
			b.wait(`window.settled`)
			b.check(`document.body.innerText.includes('Couldn’t verify your account.') &&
				!document.body.textContent.includes('Private planner') && !document.body.textContent.includes('Private reason.') &&
				!document.querySelector('[data-dismiss-connection]')`)
		})
	}
}

// The confirmation has no suggestion list. Returning to a signed-in
// page keeps the selected account and handoff. An expired session at
// either the foreground check or the grant must remove private details.
func TestAgentConfirmationViewerBrowser(t *testing.T) {
	ro := newResumeRefusalRouter(t)
	enableCalendarConnections(ro)
	id := createOwnArtifact(t, ro)
	saveCalendarAccount(t, ro, "calendar-work", "Private planner")
	_, err := ro.cfg.Connections.Requests().RequestArtifactConnection(t.Context(), defaultOwnerID, id, "team-calendar", "Private meetings.")
	require.NoError(t, err)
	app := serveInferenceBrowser(t, ro, 0)
	for _, expire := range []string{"return", "grant"} {
		t.Run(expire, func(t *testing.T) {
			b := newModalBrowser(t, 390)
			b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "?review_access=connections"))
			b.wait(`!!document.querySelector('#access-review[open] [data-connection-request] a')`)
			followConnectionStep(t, b.ctx, "#access-review [data-connection-request] a")
			b.run(chromedp.WaitVisible(chromedp.CSS(".grant-form")))
			b.check(`document.body.innerText.includes('Private planner') && document.body.innerText.includes('Private meetings.')`)
			b.eval(`{
				const send = window.fetch;
				window.fetch = (url, opts) => {
					if (opts?.method === 'POST') window.grantAttempted = true;
					if (String(url).endsWith('/agent-connections')) window.verified = true;
					return window.expired ? Promise.resolve(new Response('', {status:401})) : send(url, opts);
				};
				Object.defineProperty(document, 'visibilityState', {configurable:true, value:'hidden'});
				document.dispatchEvent(new Event('visibilitychange'));
			}`)
			b.check(`!document.querySelector('.grant-form').getClientRects().length`)
			if expire == "return" {
				b.eval(`window.expired = true`)
			}
			b.eval(returnToSuggestions)
			if expire == "grant" {
				b.wait(`window.verified && document.querySelector('.grant-form')?.getClientRects().length > 0`)
				b.check(`document.querySelector('.grant-form input[name=connection]').value === 'calendar-work' &&
					document.querySelector('.grant-form [data-connections-target=cancel]').href.includes('review_access=connections')`)
				b.eval(`window.expired = true; document.querySelector('.grant-form').requestSubmit()`)
				b.wait(`window.grantAttempted`)
			}
			b.wait(`!document.querySelector('.grant-form') && !document.body.textContent.includes('Private planner') &&
				!document.body.textContent.includes('Private meetings.') && document.body.innerText.includes('Couldn’t verify your account.')`)
			grants, err := ro.cfg.Connections.Grants(t.Context(), defaultOwnerID, id)
			require.NoError(t, err)
			require.Empty(t, grants)
		})
	}
}

// An account may stop working between choosing Review and opening its
// confirmation. The extra Reconnect link still belongs to this request.
func TestAgentReconnectFromReviewBrowser(t *testing.T) {
	ro := newResumeRefusalRouter(t)
	enableCalendarConnections(ro)
	id := createOwnArtifact(t, ro)
	account := saveCalendarAccount(t, ro, "calendar-work", "Private planner")
	req, err := ro.cfg.Connections.Requests().RequestArtifactConnection(t.Context(), defaultOwnerID, id, "team-calendar", "Private meetings.")
	require.NoError(t, err)
	app := serveInferenceBrowser(t, ro, 0)
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id))
	const review = `#access-review[open] [data-connection-request] a[href*="connection=calendar-work"]`
	b.run(chromedp.WaitVisible(chromedp.CSS(review)))
	require.NoError(t, ro.cfg.Store.(*store.SQLiteStore).MarkVendorConnectionReconnect(t.Context(), defaultOwnerID, account.ID))
	followConnectionStep(t, b.ctx, review)
	followConnectionStep(t, b.ctx, `#connection-workspace a[href*="reconnect=calendar-work"]`)
	b.run(chromedp.WaitVisible(chromedp.CSS(`[data-action="connections#reconnect"]`)))
	b.eval(`Object.defineProperty(document, 'visibilityState', {configurable:true, value:'hidden'});
		document.dispatchEvent(new Event('visibilitychange'));`)
	b.check(`!document.querySelector('#connection-setup').getClientRects().length`)
	b.eval(returnToSuggestions)
	b.wait(`document.querySelector('#connection-setup')?.getClientRects().length > 0`)
	b.check(`document.body.innerText.includes('Private planner') && document.body.innerText.includes('Private meetings.') &&
		document.querySelector('[data-connections-target=cancel]').href.includes('review_access=connections')`)
	b.eval(`window.open = () => ({closed:false, close() {}, location:{replace() {}}});
		window.fetch = async (url, opts) => {
			if (String(url).endsWith('/vendor/begin')) window.attempt = JSON.parse(opts.body);
			return new Response('', {status:401});
		};
		document.querySelector('[data-action="connections#reconnect"]').click();`)
	b.wait(`window.attempt && document.body.innerText.includes('Couldn’t verify your account.')`)
	b.check(`window.attempt.request_id === '` + req.ID + `' && window.attempt.handoff === 'review' &&
		!document.body.textContent.includes('Private planner') && !document.body.textContent.includes('Private meetings.')`)
}

func TestAgentReviewBackgroundTabBrowser(t *testing.T) {
	ro := newResumeRefusalRouter(t)
	enableCalendarConnections(ro)
	id := createOwnArtifact(t, ro)
	requests := ro.cfg.Connections.Requests()
	request, err := requests.RequestArtifactConnection(t.Context(), defaultOwnerID, id, "team-calendar", "Show upcoming meetings.")
	require.NoError(t, err)
	app := serveInferenceBrowser(t, ro, 0)
	b := newModalBrowser(t, 390)
	_, err = chromedp.Call(b.ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
		Source: `if (top === self) {
			Object.defineProperty(document, 'visibilityState', {configurable:true, value:'hidden'});
			` + observeHiddenSuggestions + `
		}`,
	})
	require.NoError(t, err)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id))
	b.wait(`window.hiddenLoadFinished && !!document.querySelector('#live-artifact-frame[data-review-src]')`)
	b.check(`document.querySelector('#agent-connection-requests').hidden &&
		!document.querySelector('#agent-connection-requests [data-connection-request], dialog[open]')`)
	pending, err := requests.ListArtifactConnectionRequests(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Equal(t, []store.ArtifactConnectionRequest{*request}, pending)

	// A foreground visit in another tab acknowledged this exact suggestion.
	// Release the held frame without showing it again. Keep manual review.
	require.NoError(t, requests.MarkConnectionRequestsSeen(t.Context(), defaultOwnerID, id, []string{request.ID}))
	const resume = `delete document.visibilityState; document.dispatchEvent(new Event('visibilitychange'));`
	b.eval(resume)
	b.wait(`!!document.querySelector('#live-artifact-frame[src]') && !document.querySelector('dialog[open]')`)
	b.run(chromedp.Click(chromedp.CSS("#pip-more")), chromedp.Click(chromedp.CSS("#review-access-open")))
	b.wait(`!!document.querySelector('#access-review[open] [data-connection-request]')`)
	// Dismissal elsewhere also retires the open dialog and menu entry.
	b.eval(`Object.defineProperty(document, 'visibilityState', {configurable:true, value:'hidden'});
		document.dispatchEvent(new Event('visibilitychange'));`)
	require.NoError(t, requests.DeleteArtifactConnectionRequest(t.Context(), defaultOwnerID, id, request.ID))
	b.eval(resume)
	b.wait(`!document.querySelector('dialog[open]') && document.querySelector('#review-access-open').hidden`)
}

// An AI-only declaration has no account rows to refresh at page load.
// A suggestion queued while hidden belongs in the first visible review.
func TestAgentSuggestionDuringHeldReviewBrowser(t *testing.T) {
	ro := newTestRouter(t)
	enableCalendarConnections(ro)
	withPlatformInference(t, ro)
	app := serveInferenceBrowser(t, ro, 0)
	saved := readLibrarySave(t, doWithToken(t, ro, http.MethodPost, "/api/artifacts", libraryGrantForSave(t, ro), map[string]any{
		"title": "Daily plan", "body": "<h1>My plan</h1>",
		"setup": map[string]any{"ai": map[string]string{"reason": "Suggest a title."}},
	}), http.StatusCreated)
	b := newModalBrowser(t, 390)
	_, err := chromedp.Call(b.ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
		Source: `if (top === self) Object.defineProperty(document, 'visibilityState', {configurable:true, value:'hidden'});`,
	})
	require.NoError(t, err)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + saved.Artifact.ID))
	b.wait(`document.readyState === 'complete' && !!document.querySelector('#live-artifact-frame[data-review-src]')`)
	_, err = ro.cfg.Connections.Requests().RequestArtifactConnection(t.Context(), defaultOwnerID, saved.Artifact.ID, "team-calendar", "Plan the day.")
	require.NoError(t, err)
	b.eval(returnToSuggestions)
	b.wait(`!!document.querySelector('#access-review[open] [data-kind=ai]:not([hidden])') &&
		!document.querySelector('#access-review [data-new], #access-review button:disabled')`)
	b.check(`!!document.querySelector('#access-review [data-connection-request]:not([hidden])')`)
}

// MCP acknowledges the dialog as a whole. With a second, built-in
// request for the same service, that row still has to come into view.
func TestMissedSharedServiceBrowser(t *testing.T) {
	ro, _ := managedSignInFixture(t)
	setup := artifactAccountSetup(t, ro, "team-calendar", "team")
	id := setup.ArtifactID
	requests := ro.cfg.Connections.Requests()
	suggestion, err := requests.RequestArtifactConnection(t.Context(), defaultOwnerID, id, setup.Connections[1].Provider, "Show today's updates.")
	require.NoError(t, err)
	app := serveInferenceBrowser(t, ro, 0)
	b := newModalBrowser(t, 390)
	b.run(chromedp.EmulateViewport(390, 440), chromedp.Navigate(app.URL+"/artifacts/"+id))
	b.wait(`document.querySelectorAll('#access-review[open] [data-kind=connection]').length === 2 &&
		!document.querySelector('#access-review [data-new], #access-review button:disabled')`)
	b.check(`!!document.querySelector('#access-review [data-kind=connection][data-unseen-request]')`)
	b.run(chromedp.Reload())
	b.wait(`!!document.querySelector('#access-review[open] [data-kind=connection]:not([hidden]):not([data-unseen-request])')`)
	b.check(`document.querySelectorAll('#access-review [data-kind]:not([hidden])').length === 1 &&
		!document.querySelector('#access-review [data-connection-request]')`)
	pending, err := requests.ListArtifactConnectionRequests(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, suggestion.ID, pending[0].ID)
	require.True(t, pending[0].Seen)
	b.run(chromedp.Reload())
	b.wait(`!!document.querySelector('#live-artifact-frame[src]') && !document.querySelector('dialog[open]')`)
}

// A shared service keeps its MCP confirmation flow. A different suggestion
// can use managed sign-in without rewriting any of the owner's decisions.
func TestMixedAgentReviewBrowser(t *testing.T) {
	ro, opened := managedSignInFixture(t)
	setup := artifactAccountSetup(t, ro, "team-calendar")
	id := setup.ArtifactID
	requests := ro.cfg.Connections.Requests()
	for _, provider := range []string{"team-calendar", "team"} {
		_, err := requests.RequestArtifactConnection(t.Context(), defaultOwnerID, id, provider, "Show today's updates.")
		require.NoError(t, err)
	}
	app := serveInferenceBrowser(t, ro, 0)
	b := newModalBrowser(t, 390)
	b.run(chromedp.EmulateViewport(390, 600), chromedp.Navigate(app.URL+"/artifacts/"+id))
	b.wait(`document.querySelectorAll('#access-review[open] [data-kind=connection]').length === 2 &&
		!document.querySelector('#access-review [data-new], #access-review button:disabled')`)
	b.check(`document.querySelectorAll('#access-review [data-connection-request]').length === 1 &&
		!!document.querySelector('#access-review [aria-label="Review Google Calendar"][href*="setup="]') &&
		!!document.querySelector('#access-review [aria-label="Review Slack"][href*="request="][href*="handoff=review"]')`)
	// The second service is below the fold. Closing the page without
	// scrolling must leave it eligible while retiring the first prompt.
	b.wait(`!document.querySelector('#access-review [data-kind=connection]:not([data-connection-request])[data-unseen-request]')`)
	b.check(`!!document.querySelector('#access-review [data-connection-request][data-unseen-request]')`)
	b.run(chromedp.Reload())
	b.wait(`!!document.querySelector('#access-review[open] [data-connection-request]:not([hidden]):not([data-unseen-request])')`)
	b.check(`document.querySelectorAll('#access-review [data-kind]:not([hidden])').length === 1`)
	pending, err := requests.ListArtifactConnectionRequests(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Len(t, pending, 2)
	for _, request := range pending {
		require.True(t, request.Seen)
	}
	v := ownerReview(t, ro, id)
	require.Equal(t, setup.ID, v.Setup.ID)
	require.Len(t, v.Setup.Connections, 1)
	require.Equal(t, 400, submitReview(t, ro, v, pending[0].ID, "allow").Code)

	// Start from the same Review link that Modify uses. The simulated
	// provider completes sign-in while the link still awaits confirmation.
	follow := func(selector string) { t.Helper(); followConnectionStep(t, b.ctx, selector) }
	follow(`#access-review [aria-label="Review Slack"]`)
	b.run(chromedp.WaitVisible(chromedp.CSS("#connection-name")))
	opened.Store(1) // This fixture succeeds on the second sign-in.
	// A provider refusal is recoverable. Keep the sign-in draft and
	// return destination when the owner switches tabs before retrying.
	b.eval(`{
		window.open = () => ({closed: false, close() {}, location: {replace() {}}});
		const send = window.fetch;
		window.fetch = (url, opts) => {
			if (!String(url).endsWith('/vendor/begin')) return send(url, opts);
			window.fetch = send;
			return Promise.resolve(Response.json({code:'refused',error:'Sign-in refused.'}, {status:403}));
		};
		document.querySelector('#connection-name').value = 'Work Slack';
		document.querySelector('#connection-setup form').requestSubmit();
	}`)
	b.wait(`document.querySelector('.connect-inline-error')?.innerText.includes('Sign-in refused.')`)
	b.eval(`Object.defineProperty(document, 'visibilityState', {configurable:true, value:'hidden'});
		document.dispatchEvent(new Event('visibilitychange'));`)
	b.check(`!document.querySelector('#connection-name').getClientRects().length`)
	b.eval(returnToSuggestions)
	b.wait(`document.querySelector('#connection-name')?.getClientRects().length > 0`)
	b.check(`document.querySelector('#connection-name').value === 'Work Slack'`)
	follow(".connect-submit")
	b.run(chromedp.WaitVisible(chromedp.CSS(".grant-form")))
	b.check(`document.querySelector('.grant-form [data-connections-target=cancel]').href.includes('review_access=connections')`)
	grants, err := ro.cfg.Connections.Grants(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Empty(t, grants)
	follow(".grant-form button")
	b.wait(`!!document.querySelector('#access-review[open] [aria-label="Review Google Calendar"]') &&
		!document.querySelector('#access-review [data-connection-request]')`)
	require.Equal(t, v.Setup.Decisions, ownerReview(t, ro, id).Setup.Decisions)
	pending, err = requests.ListArtifactConnectionRequests(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, "team-calendar", pending[0].Provider)

	// Repairing a linked account resolves its suggestion before the
	// provider returns. The review still has to verify the same owner.
	st := ro.cfg.Store.(*store.SQLiteStore)
	linked, err := st.ListConnectionGrants(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Len(t, linked, 1)
	require.NoError(t, st.MarkVendorConnectionReconnect(t.Context(), defaultOwnerID, linked[0].ConnectionID))
	_, err = requests.RequestArtifactConnection(t.Context(), defaultOwnerID, id, "team", "Restore updates.")
	require.NoError(t, err)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id))
	// Opening in a new tab uses the original href without a click event.
	b.wait(`!!document.querySelector('#access-review[open] [data-connection-request] a[href*="reconnect="]')`)
	repairURL, err := chromedp.Run(b.ctx, chromedp.Evaluate[string](`document.querySelector('#access-review [data-connection-request] a').href`))
	require.NoError(t, err)
	require.Contains(t, repairURL, "handoff=review")
	b.run(chromedp.Navigate(repairURL))
	b.run(chromedp.WaitVisible(chromedp.CSS("#connection-setup h2")))
	b.check(`document.querySelector('#connection-setup h2').innerText.includes('Work Slack')`)
	b.check(`location.search.includes('handoff=review') && !location.search.includes('request=')`)
	b.eval(`Object.defineProperty(document, 'visibilityState', {configurable:true, value:'hidden'});
		document.dispatchEvent(new Event('visibilitychange'));`)
	b.check(`!document.querySelector('#connection-setup').getClientRects().length`)
	b.eval(returnToSuggestions)
	b.wait(`document.querySelector('#connection-setup')?.getClientRects().length > 0`)
	const popup = `window.open = () => ({closed:false, close() {}, location:{replace() {}}});`
	b.eval(popup + `window.fetch = async () => new Response('', {status:401});
		document.querySelector('[data-action="connections#reconnect"]').click();`)
	b.wait(`!document.body.textContent.includes('Work Slack') && document.body.innerText.includes('Couldn’t verify your account.')`)
	require.Equal(t, int32(2), opened.Load())

	b.run(chromedp.Reload())
	b.run(chromedp.WaitVisible(chromedp.CSS("#connection-setup")))
	b.eval(popup)
	follow(`[data-action="connections#reconnect"]`)
	follow("#connection-replacement button")
	b.run(chromedp.WaitVisible(chromedp.CSS("#connection-access h2")))
	b.check(`document.querySelector('#connection-access h2').innerText.includes('Work Slack') &&
		!!document.querySelector('#connection-access a[href*="review_access=connections"]') && !document.querySelector('.grant-form')`)
	repaired, err := st.GetGrantedConnection(t.Context(), defaultOwnerID, id, linked[0].ConnectionID)
	require.NoError(t, err)
	require.Equal(t, "active", repaired.Status)
	pending, err = requests.ListArtifactConnectionRequests(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, "team-calendar", pending[0].Provider)
}
