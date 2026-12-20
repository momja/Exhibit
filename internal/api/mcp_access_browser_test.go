package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/stretchr/testify/require"
)

// No relay, account directory or built-in agent. An eager script cannot
// trigger a second prompt or spend money when the owner declines.
func TestMCPReviewWithoutConnectionsBrowser(t *testing.T) {
	ro := newTestRouter(t)
	ai := withPlatformInference(t, ro)
	app := serveInferenceBrowser(t, ro, 0)
	token := libraryGrantForSave(t, ro)
	const body = `<p>Available offline</p><script>
	window.exhibit.ai.available().then(a=>document.body.dataset.available=a.complete)
	window.exhibit.ai.complete({prompt:"Hello"}).catch(e=>document.body.dataset.code=e.code)
	</script><img src="https://images.example.test/cover">`
	saved := readLibrarySave(t, doWithToken(t, ro, http.MethodPost, "/api/artifacts", token, map[string]any{
		"title": "Offline notes", "body": body, "setup": map[string]any{"ai": map[string]string{"reason": "Suggest a title."}},
	}), http.StatusCreated)
	id := saved.Artifact.ID
	b := newModalBrowser(t, 390)
	// Emulate a tab opened in the background. Invalidate its original
	// token instead of spending ten minutes waiting for it to expire.
	_, err := chromedp.Call(b.ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
		Source: `if (top === self && !sessionStorage.getItem('foreground')) {
		  Object.defineProperty(document, 'visibilityState', {configurable:true, value:'hidden'});
		}`,
	})
	require.NoError(t, err)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id))
	b.wait(`document.readyState==='complete' && document.visibilityState==='hidden' && !!document.querySelector('[data-review-src]')`)
	b.check(`!document.querySelector('dialog[open]') && !document.querySelector('#live-artifact-frame[src]')`)
	require.True(t, ownerReview(t, ro, id).NeedsReview())
	// A transient failure checking the snapshot must not strand the frame.
	// The write that records presentation independently verifies the review.
	b.eval(`{
		const frame = document.querySelector('[data-review-src]');
		const original = new URL(frame.dataset.reviewSrc);
		original.searchParams.set('t','expired');
		frame.dataset.reviewSrc = original.href;
		const realFetch = window.fetch;
		window.fetch = (url, opts) => {
			if (!String(url).endsWith('/setup?check=1')) return realFetch(url, opts);
			window.fetch = realFetch;
			window.checkFailed = true;
			return Promise.reject(new TypeError('offline'));
		};
		sessionStorage.setItem('foreground','yes');
		delete document.visibilityState;
		document.dispatchEvent(new Event('visibilitychange'));
	}`)
	b.wait(`document.getElementById('access-review')?.open && !document.querySelector('#access-review [data-new]') && !document.activeViewTransition`)
	b.check(`window.checkFailed && !document.querySelector('#live-artifact-frame[src]') && document.activeElement.id==='access-title'`)
	require.Zero(t, ai.calls())
	// Failure keeps the review usable. Retry the same explicit choice.
	b.eval(`window.realFetch = window.fetch; window.fetch = (url, opts) => {
		if (opts?.method === 'PUT' && String(url).endsWith('/setup')) {
		  window.fetch = window.realFetch;
		  return Promise.resolve(new Response('', { status: 503 }));
		}
		return window.realFetch(url,opts);
	}`)
	decline := chromedp.Click(chromedp.CSS("#access-review [data-kind=ai] [data-decision=decline]"))
	b.run(decline)
	b.wait(`!document.querySelector('[data-access-review-target=error]').hidden && !document.querySelector('#access-review button:disabled')`)
	require.True(t, ownerReview(t, ro, id).Items[1].Unanswered)
	b.run(decline)
	b.wait(`!!document.querySelector('[data-kind=ai][data-status=denied]') && document.querySelector('[data-access-review-target=error]').hidden`)
	b.run(chromedp.KeyEvent(kb.Escape))
	b.wait(`!document.getElementById('access-review').open && document.activeElement.id==='pip-more'`)
	waitInArtifactFrame(t, b.ctx, `document.body.dataset.code==='not_approved' && document.body.dataset.available==='false'`)
	b.check(`!document.querySelector('dialog[open]') && !document.getElementById('live-artifact-frame').src.includes('expired') &&
		performance.getEntriesByType('resource').some(e=>e.name.endsWith('/preview'))`)
	v := ownerReview(t, ro, id)
	require.Equal(t, "deferred", v.Items[0].Status)
	require.Equal(t, "denied", v.Items[1].Status)
	b.run(chromedp.Navigate(saved.URL))
	waitInArtifactFrame(t, b.ctx, `document.body.dataset.code==='not_approved'`)
	b.check(`!document.querySelector('dialog[open]')`)
	b.run(chromedp.Click(chromedp.CSS("#pip-more")), chromedp.Click(chromedp.CSS("#review-access-open")))
	b.wait(`document.getElementById('access-review').open && document.activeElement.id==='access-title'`)
	b.run(chromedp.KeyEvent(kb.Escape))
	b.wait(`!document.querySelector('dialog[open]') && document.activeElement.id==='pip-more'`)
	require.Zero(t, ai.calls())
}

// A second tab can already have the unopened review in its HTML when the
// owner chooses Not now. It should go straight to the tool on activation.
func TestMCPBackgroundReviewBrowser(t *testing.T) {
	ro := newTestRouter(t)
	withPlatformInference(t, ro)
	serveInferenceBrowser(t, ro, 0)
	saved := readLibrarySave(t, doWithToken(t, ro, http.MethodPost, "/api/artifacts", libraryGrantForSave(t, ro), map[string]any{
		"title": "Notes", "body": `<p id="notes">Available offline</p>`,
		"setup": map[string]any{"ai": map[string]string{"reason": "Suggest a title."}},
	}), http.StatusCreated)
	background := newModalBrowser(t, 1280)
	_, err := chromedp.Call(background.ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
		Source: `if (top === self && !sessionStorage.getItem('foreground')) {
		  Object.defineProperty(document, 'visibilityState', {configurable:true, value:'hidden'});
		  const show = HTMLDialogElement.prototype.showModal;
		  HTMLDialogElement.prototype.showModal = function() {
		    if (this.id === 'access-review') sessionStorage.setItem('stale-review', 'shown');
		    return show.call(this);
		  };
		}`,
	})
	require.NoError(t, err)
	background.run(chromedp.Navigate(saved.URL + "#notes"))
	background.wait(`document.readyState==='complete' && !!document.querySelector('[data-review-src]')`)
	require.True(t, ownerReview(t, ro, saved.Artifact.ID).NeedsReview())

	ctx, closeTab := chromedp.NewContext(background.ctx)
	defer closeTab()
	first := modalBrowser{t, ctx}
	first.run(chromedp.Navigate(saved.URL))
	first.wait(`document.getElementById('access-review')?.open && !document.querySelector('#access-review [data-new]') && !document.querySelector('#access-review button:disabled')`)
	first.run(chromedp.KeyEvent(kb.Escape))
	first.wait(`!!document.querySelector('#live-artifact-frame[src]') && !document.querySelector('dialog[open]')`)
	require.Equal(t, "deferred", ownerReview(t, ro, saved.Artifact.ID).Items[0].Status)

	_, err = chromedp.Call(background.ctx, page.BringToFront, cdp.Empty{})
	require.NoError(t, err)
	background.eval(`{
		sessionStorage.setItem('foreground','yes');
		delete document.visibilityState;
		document.dispatchEvent(new Event('visibilitychange'));
	}`)
	waitInArtifactFrame(t, background.ctx, `!!document.getElementById('notes')`)
	background.check(`location.hash==='#notes' && !sessionStorage.getItem('stale-review') && !document.querySelector('dialog[open]') &&
		!!document.querySelector('#access-review [data-kind=ai][data-status=deferred]')`)
}

func TestMCPCustomDesignAndOptInBrowser(t *testing.T) {
	ro := newTestRouter(t)
	serveInferenceBrowser(t, ro, 0)
	h := streamArtifactClient(t, ro, libraryGrantForSave(t, ro))
	call := func(tool string, args map[string]any) string {
		t.Helper()
		out, failed := h.call(t, tool, args)
		require.False(t, failed, out)
		return out
	}
	const fixed = `background:#101010;color:#fafafa`
	const custom = `<html><body style="` + fixed + `"><h1>Counter</h1><button id="count">0</button>
	<script>
	const button=document.getElementById('count');
	button.textContent=localStorage.getItem('count')||0;
	button.onclick=()=>{button.textContent=Number(button.textContent)+1;localStorage.setItem('count',button.textContent)}
	</script></body></html>`
	out := call("create_artifact", map[string]any{"title": "Counter", "body": custom})
	var receipt struct {
		ID  string
		URL string `json:"artifact_url"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &receipt))
	h.id = receipt.ID
	require.Equal(t, custom, h.body(t))
	b := newModalBrowser(t, 1280)
	open := func(count string) {
		t.Helper()
		b.run(chromedp.Navigate(receipt.URL))
		waitInArtifactFrame(t, b.ctx, `document.querySelector('h1')?.textContent==='Counter' && document.querySelector('#count')?.textContent==='`+count+`'`)
		b.check(`!document.querySelector('dialog[open]')`)
	}
	open("0")
	b.run(chromedp.Poll[chromedp.Void](`(document.querySelector('#count').click(),true)`, chromedp.WithPollingInFrame(liveArtifactFrame(t, b.ctx))))
	require.Eventually(t, func() bool {
		state, err := ro.cfg.Store.GetStateAsViewer(t.Context(), 1, h.id)
		return err == nil && state["count"] == "1"
	}, 5*time.Second, 100*time.Millisecond)
	// The marker alone is insufficient when a custom palette overrides it.
	edit := func(before, after string) {
		t.Helper()
		out := call("edit_artifact", map[string]any{"edits": []map[string]string{{"oldText": before, "newText": after}}})
		require.Contains(t, out, `"theme_marker":true`)
	}
	edit("<html>", `<html class="exhibit-ui-v1">`)
	open("1")
	const customInk = `getComputedStyle(document.body).color==='rgb(250, 250, 250)'`
	waitInArtifactFrame(t, b.ctx, customInk)
	require.NoError(t, ro.cfg.Store.UpdateArtifact(t.Context(), 1, h.id, map[string]any{"look": "grove"}))
	open("1")
	waitInArtifactFrame(t, b.ctx, customInk)
	edit(fixed, "background:var(--ex-surface);color:var(--ex-ink)")
	open("1")
	waitInArtifactFrame(t, b.ctx, "!("+customInk+")")
	require.Contains(t, h.body(t), strings.Split(custom, "<script>")[1])
	b.run(chromedp.Poll[chromedp.Void](`(document.querySelector('#count').click(),true)`, chromedp.WithPollingInFrame(liveArtifactFrame(t, b.ctx))))
	waitInArtifactFrame(t, b.ctx, `document.querySelector('#count').textContent==='2'`)
}
