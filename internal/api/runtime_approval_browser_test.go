package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/momja/Exhibit/internal/egress"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/require"
)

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
		{"ai", `window.exhibit.ai.complete({prompt:"Summarize"})`, "#ai-allow", "#ai-modal [data-permission-status]"},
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
			save(map[string]any{})
			open()
			b.run(chromedp.Click(chromedp.CSS(item.button)))
			waitInArtifactFrame(t, b.ctx, `document.body.dataset.result==="meetings"`)
			require.EqualValues(t, 1, hits.Load())
		}
	}
}
