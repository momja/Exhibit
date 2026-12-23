package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/egress"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// The briefing initially declares neither AI nor a connection. The owner
// keeps the same document while a later edit adds both requests.
func openUndeclaredBriefing(t *testing.T) (modalBrowser, *fakeInferenceRuntime, func()) {
	t.Helper()
	ro := newTestRouter(t)
	enableCalendarConnections(ro)
	ro.cfg.Relay.GateFactory = egress.NewForTests
	ai := withPlatformInference(t, ro)
	serveInferenceBrowser(t, ro, 0)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("server request reached the provider without consent")
	}))
	t.Cleanup(upstream.Close)
	body := fmt.Sprintf(`<p>Briefing</p><script>function meetings() { return fetch(%q) }</script>`, upstream.URL+"/events")
	token := libraryGrantForSave(t, ro)
	first := readLibrarySave(t, doWithToken(t, ro, "POST", "/api/artifacts", token, map[string]any{
		"title": "Briefing", "body": body,
	}), http.StatusCreated)
	id := first.Artifact.ID
	require.NoError(t, ro.cfg.Store.SetOriginDecision(t.Context(), defaultOwnerID, id, upstream.URL, store.DecisionAllow, "user"))
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(first.URL))
	waitInArtifactFrame(t, b.ctx, `typeof meetings === 'function'`)
	declare := func() {
		t.Helper()
		readLibrarySave(t, doWithToken(t, ro, "PATCH", "/api/artifacts/"+id, token, map[string]any{
			"body": body, "expected_source_revision": first.Artifact.SourceRevision,
			"expected_setup_revision": readSavedSetup(t, ro, id).DeclarationRevision(),
			"setup": map[string]any{
				"ai":          map[string]string{"reason": "Summarize."},
				"connections": []map[string]string{{"provider": "team-calendar", "reason": "Show meetings."}},
			},
		}), http.StatusOK)
	}
	return b, ai, declare
}

// The running artifact can request undeclared capabilities while the owner
// is opening Review access. Control both response orders without sleeps.
func TestMCPManualReviewPromptTimingBrowser(t *testing.T) {
	b, ai, _ := openUndeclaredBriefing(t)
	frame := chromedp.WithPollingInFrame(liveArtifactFrame(t, b.ctx))
	b.eval(`{
		const fetch = window.fetch;
		let review, grant;
		window.fetch = async (url, options) => {
			const response = await fetch(url, options);
			if (String(url).endsWith('/relay-grant')) await (grant ??= new Promise(r => window.releaseGrant = r));
			if (String(url).endsWith('/setup?check=1')) await (review ??= new Promise(r => window.releaseReview = r));
			return response;
		};
	}`)
	b.run(chromedp.Poll[chromedp.Void](`(meetings().catch(() => window.relayRefused = true), true)`, frame))
	b.wait(`!!window.releaseGrant`)
	b.run(chromedp.Click(chromedp.CSS("#pip-more")), chromedp.Click(chromedp.CSS("#review-access-open")))
	b.wait(`!!window.releaseReview`)
	ask := chromedp.Poll[chromedp.Void](`(window.jigsmith.ai.complete({prompt:'Summarize'}).catch(e => window.aiError = e.code), true)`, frame)
	b.run(ask)
	waitInArtifactFrame(t, b.ctx, `window.aiError === 'not_approved'`)
	// A new site is reported only once per document. Hold that report
	// until the review closes, including the time spent verifying it.
	b.eval(`window.addEventListener('message', e => {
		if (e.data?.__avNetwork && e.data.origin === 'https://dynamic.example.test') window.siteReported = true;
	})`)
	b.run(chromedp.Poll[chromedp.Void](`((new Image()).src='https://dynamic.example.test/photo', true)`, frame))
	b.wait(`window.siteReported`)
	b.check(`!document.querySelector('dialog[open]')`)
	b.eval(`window.releaseReview()`)
	b.wait(`document.getElementById('access-review').open`)
	b.eval(`window.releaseGrant()`)
	waitInArtifactFrame(t, b.ctx, `window.relayRefused`)
	b.check(`document.querySelectorAll('dialog[open]').length === 1 && document.getElementById('access-review').open`)

	// Suppression during review is temporary. A retry can ask normally.
	b.run(chromedp.Click(chromedp.CSS("[data-access-review-target=done]")))
	b.wait(`document.getElementById('net-modal').open && document.getElementById('net-origin').textContent === 'https://dynamic.example.test'`)
	b.run(chromedp.Click(chromedp.CSS("#net-once")))
	b.wait(`!document.querySelector('dialog[open]')`)
	b.run(ask)
	b.wait(`document.getElementById('ai-modal').open`)
	require.Zero(t, ai.calls())
}

// Dropping a private review during an outage must not move its decisions
// into the runtime prompts when the artifact can reach Jigsmith again.
func TestMCPReviewOutageBrowser(t *testing.T) {
	ro := newTestRouter(t)
	enableCalendarConnections(ro)
	ro.cfg.Relay.GateFactory = egress.NewForTests
	app := serveInferenceBrowser(t, ro, 0)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("server request reached the provider without consent")
	}))
	defer upstream.Close()
	id := artifactAccountSetup(t, ro, "team-calendar").ArtifactID
	require.NoError(t, ro.cfg.Store.SetOriginDecision(t.Context(), defaultOwnerID, id, upstream.URL, store.DecisionAllow, "user"))
	require.Equal(t, 200, submitReview(t, ro, ownerReview(t, ro, id), "", "defer").Code)
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id))
	waitInArtifactFrame(t, b.ctx, `document.body?.innerText.includes('My briefing')`)
	frame := chromedp.WithPollingInFrame(liveArtifactFrame(t, b.ctx))
	b.run(chromedp.Click(chromedp.CSS("#pip-more")), chromedp.Click(chromedp.CSS("#review-access-open")))
	b.wait(`document.querySelector('#access-review[open] [data-kind=relay][data-status=deferred]')`)
	b.returnToReviewDuringOutage()
	b.eval(`window.addEventListener('message', e => {
		if (e.data?.__avNetwork && e.data.origin === 'https://calendar.example.test') window.siteReported = true;
	})`)
	b.run(chromedp.Poll[chromedp.Void](`((new Image()).src='https://calendar.example.test/icon', true)`, frame))
	b.wait(`window.siteReported`)
	b.check(`!document.getElementById('net-modal').open`)
	b.run(chromedp.Poll[chromedp.Void](fmt.Sprintf(`(fetch(%q).catch(() => window.relayRefused = true), true)`, upstream.URL), frame))
	waitInArtifactFrame(t, b.ctx, `window.relayRefused`)
	b.check(`!document.querySelector('dialog[open]')`)

	// A different site still gets its normal first-use prompt.
	b.run(chromedp.Poll[chromedp.Void](`((new Image()).src='https://new.example.test/icon', true)`, frame))
	b.wait(`document.getElementById('net-modal').open && document.getElementById('net-origin').textContent==='https://new.example.test'`)
}

// Leave the real host's first-use prompt open, then add the same capability
// to the same HTML and decline it elsewhere. The obsolete Allow button
// cannot submit a call or silently replace the owner's newer decision.
func TestMCPStaleRuntimeApprovalBrowser(t *testing.T) {
	b := newModalBrowser(t, 390)
	ro := newTestRouter(t)
	enableCalendarConnections(ro)
	ro.cfg.Relay.GateFactory = egress.NewForTests
	ai := withPlatformInference(t, ro)
	app := serveInferenceBrowser(t, ro, 0)
	token := libraryGrantForSave(t, ro)
	var hits atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, "meetings")
	}))
	defer upstream.Close()
	for _, item := range []struct {
		kind, action, button, status string
	}{
		{"ai", `window.jigsmith.ai.complete({prompt:"Summarize"})`, "#ai-allow", "#ai-modal [data-permission-status]"},
		{"relay", fmt.Sprintf("fetch(%q).then(r=>r.text())", upstream.URL+"/events"), "[data-relay-host-target=allow]", "[data-relay-host-target=error]"},
	} {
		body := `<p>Morning briefing</p><script>` + item.action + `.then(v=>document.body.dataset.result=v).catch(()=>{});</script>`
		first := readLibrarySave(t, doWithToken(t, ro, "POST", "/api/artifacts", token, map[string]any{"title": "Briefing", "body": body}), 201)
		id := first.Artifact.ID
		if item.kind == "relay" {
			require.NoError(t, ro.cfg.Store.SetOriginDecision(t.Context(), defaultOwnerID, id, upstream.URL, store.DecisionAllow, "user"))
		}
		save := func(setup map[string]any) {
			t.Helper()
			readLibrarySave(t, doWithToken(t, ro, "PATCH", "/api/artifacts/"+id, token, map[string]any{
				"body": body, "setup": setup, "expected_source_revision": first.Artifact.SourceRevision,
				"expected_setup_revision": readSavedSetup(t, ro, id).DeclarationRevision(),
			}), 200)
		}
		open := func() {
			t.Helper()
			b.run(chromedp.Navigate(app.URL + "/artifacts/" + id))
			b.wait(fmt.Sprintf(`document.querySelector(%q)?.closest('dialog')?.open`, item.button))
		}
		open()
		save(map[string]any{"ai": map[string]string{"reason": "Summarize."}, "connections": []map[string]string{{"provider": "team-calendar", "reason": "Show meetings."}}})
		require.Equal(t, http.StatusOK, submitReview(t, ro, ownerReview(t, ro, id), item.kind, "decline").Code)
		b.run(chromedp.Click(chromedp.CSS(item.button)))
		b.wait(fmt.Sprintf(`document.querySelector(%q)?.disabled && document.querySelector(%q)?.textContent.includes("latest version")`, item.button, item.status))
		require.Equal(t, "denied", ownerReview(t, ro, id).Setup.Decisions[item.kind])
		require.Zero(t, ai.calls())
		require.Zero(t, hits.Load())
		if item.kind == "relay" {
			// This document did not originally have a relay row. A new call
			// after the setup-only edit must not open another stale prompt.
			b.run(chromedp.Click(chromedp.CSS(`[data-action="relay-host#decline"]`)))
			b.run(chromedp.Poll[chromedp.Void](`(`+item.action+`.catch(() => window.relayRefused = true), true)`,
				chromedp.WithPollingInFrame(liveArtifactFrame(t, b.ctx))))
			waitInArtifactFrame(t, b.ctx, `window.relayRefused`)
			b.check(`!document.querySelector('dialog[open]')`)
			require.Zero(t, hits.Load())

			save(map[string]any{})
			open()
			b.run(chromedp.Click(chromedp.CSS(item.button)))
			waitInArtifactFrame(t, b.ctx, `document.body.dataset.result==="meetings"`)
			require.EqualValues(t, 1, hits.Load())
		}
	}
}

// Delay both first-use permission reads until a setup-only edit has reached
// this page. Keep the working document, but discard the old prompt choices.
func TestMCPSetupChangeDuringLookupBrowser(t *testing.T) {
	b, ai, declare := openUndeclaredBriefing(t)
	frame := chromedp.WithPollingInFrame(liveArtifactFrame(t, b.ctx))
	b.eval(`{
		const fetch = window.fetch;
		const delayed = new Promise(resolve => window.releaseReads = resolve);
		window.fetch = async (url, options) => {
			const response = await fetch(url, options);
			if (String(url).endsWith('/relay-grant') && !window.relayPending) { window.relayPending = true; await delayed; }
			if (String(url).endsWith('/inference') && !window.aiPending) { window.aiPending = true; await delayed; }
			return response;
		};
		window.addEventListener('message', e => {
			if (e.data?.__avNetwork) window.lastReport = e.data.origin;
		});
	}`)
	b.run(chromedp.Poll[chromedp.Void](`(
		meetings().catch(() => window.relayRefused = true),
		window.jigsmith.ai.complete({prompt:'Summarize'}).catch(e => window.aiError = e.code),
		true)`, frame))
	b.wait(`window.relayPending && window.aiPending`)
	// Queue a second site behind the first, then report a third after the
	// update notice. Neither can be saved against the old setup.
	report := func(origin string) {
		t.Helper()
		b.run(chromedp.Poll[chromedp.Void](fmt.Sprintf(`((new Image()).src=%q, true)`, origin+"/icon"), frame))
		b.wait(fmt.Sprintf(`window.lastReport === %q`, origin))
	}
	report("https://first.example.test")
	b.wait(`document.getElementById('net-modal').open`)
	report("https://queued.example.test")
	declare()
	b.wait(`document.querySelector('[data-access-review-target=notice]:not([hidden])')`)
	b.run(chromedp.Click(chromedp.CSS("#net-once")))
	b.wait(`!document.getElementById('net-modal').open`)
	report("https://new.example.test")
	b.run(chromedp.Poll[chromedp.Void](`(window.jigsmith.ai.available().then(v => window.unavailable = !v.complete), true)`, frame))
	waitInArtifactFrame(t, b.ctx, `window.unavailable`)
	b.check(`!document.getElementById('net-modal').open`)
	b.eval(`window.releaseReads()`)
	waitInArtifactFrame(t, b.ctx, `window.relayRefused && window.aiError === 'not_approved'`)
	b.check(`!document.querySelector('dialog[open]')`)
	require.Zero(t, ai.calls())
}
