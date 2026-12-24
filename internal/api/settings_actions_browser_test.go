package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// S3: ticking an Actions grant, then saving source with no actions:
// the pending choice is dropped (said once) and the page goes clean.
func TestActionsPendingDroppedWhenManifestGoesBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)

	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit")))
	page.wait(`!!document.querySelector('[data-settings-row="actions-panel"]')`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-settings-row="actions-panel"]`))))
	page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#actions-panel input[name=modify]"))))
	page.wait(`document.querySelector('[data-settings-row="actions-panel"]')?.dataset.pending === '1'`)
	// Replace the source with one that declares no actions, then Save.
	page.eval(`document.querySelector('[data-settings-row="source-panel"]').click()`)
	page.wait(`!!document.getElementById('body')`)
	page.eval(`(() => {
		const t = document.getElementById('body');
		t.value = '<html><body>no actions here</body></html>';
		t.dispatchEvent(new Event('input', { bubbles: true }));
	})()`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))

	require.Eventually(t, func() bool {
		return strings.Contains(getArtifactBody(t, r, id), "no actions here")
	}, 12*time.Second, 200*time.Millisecond, "the source without actions saved")
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved' &&
		[...document.querySelectorAll('[data-settings-unsaved]')].every(m => m.hidden) &&
		document.querySelector('[data-settings-row="actions-panel"]').hidden`)
	// A5: the notice is in the page-level live message, actually
	// visible (not textContent of the hidden Actions section), the
	// fragment follows the user to the section they are in, and focus
	// lands on that section's heading.
	page.wait(`(() => { const m = document.querySelector('.editor-save-message');
		return m && !m.hidden && m.getClientRects().length > 0 &&
			m.textContent.includes('Your unapplied access choices were removed because the actions changed.'); })()`)
	page.wait(`location.hash === '' || location.hash === '#source-panel'`)
	page.wait(`document.activeElement?.id === 'source-panel-title' ||
		document.activeElement?.dataset?.settingsSection === 'source-panel'`)
	policy, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Equal(t, "", policy.Approval, "nothing was approved on the way through")
}

// A3: the first approval holds the same page lock until the policy
// refresh has landed, so saved data cannot be edited underneath it;
// protection arriving from elsewhere shows the server value, keeps
// Discard, and never presents a draft as saved.
func TestApprovalLocksPageAndProtectionArrivalBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id,
		map[string]string{"demo": `"server value"`}, true))

	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#actions-panel")))
	page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
	page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
	// Hold the approval PUT in flight, then try to edit underneath it.
	page.eval(`
		window.__releaseApproval = null;
		window.__approvalSeen = false;
		const original = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			if (String(url).includes('/actions/approval') && (opts.method || '').toUpperCase() === 'PUT') {
				window.__approvalSeen = true;
				return new Promise(resolve => { window.__releaseApproval = () => resolve(original(url, opts)); });
			}
			return original(url, opts);
		};
	`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
	page.wait(`window.__approvalSeen === true`)
	page.wait(`document.querySelector('main').inert === true && document.getElementById('save-button').disabled === true`)
	// A control swapped in during the freeze (as the policy refresh
	// partial will be) is frozen by the same inert ancestor, without
	// any per-control bookkeeping.
	page.eval(`(() => { const b = document.createElement('button'); b.id = 'swap-probe'; b.textContent = 'probe';
		document.getElementById('actions-panel-body').appendChild(b); b.focus(); })()`)
	probeFocus, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.activeElement?.id || ''`))
	require.NoError(t, err)
	require.NotEqual(t, "swap-probe", probeFocus, "a swapped-in control stays frozen under main.inert")
	page.eval(`window.__releaseApproval()`)
	page.wait(`!!document.querySelector('#action-protected') && !document.querySelector('main').inert &&
		!document.querySelector('[data-action="action-settings#save"]').disabled`)
	policy, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.NotEmpty(t, policy.Approval, "the approval landed on the server")

	// Elsewhere: a fresh artifact, a draft in Saved data, protection
	// arriving from another session.
	id2 := hostedTracker(t, r)
	require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id2,
		map[string]string{"demo": `"server value"`}, true))
	require.NoError(t, chromedp.Do(tab, chromedp.Navigate(appURL+"/artifacts/"+id2+"/edit#state-panel")))
	page.wait(`document.querySelector('#state-add-btn') && !document.querySelector('#state-add-btn').disabled`)
	page.eval(`(() => {
		const input = document.querySelector('.state-row[data-key="demo"] input');
		input.value = 'DRAFT VALUE';
		input.dispatchEvent(new Event('input', { bubbles: true }));
	})()`)
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Unsaved'`)
	dataset, err := chromedp.Run(tab, chromedp.Evaluate[string](`
		(() => { const d = document.querySelector('[data-action-settings-target="summary"]').dataset;
			return JSON.stringify({ source: d.source, approval: d.approval }); })()`))
	require.NoError(t, err)
	var grant struct{ Source, Approval string }
	require.NoError(t, json.Unmarshal([]byte(dataset), &grant))
	put := doJSON(t, r, "PUT", "/api/artifacts/"+id2+"/actions/approval", map[string]any{
		"source_revision": grant.Source, "approval": grant.Approval,
		"suspend": false, "modify": true, "grants": []string{},
	})
	require.Equal(t, 204, put.Code, put.Body.String())
	page.eval(`document.body.dispatchEvent(new CustomEvent('jigsmith:action-policy-changed'))`)
	page.wait(`!!document.querySelector('#action-protected')`)
	// Round 6 (B3): the stranded draft stays visible as read-only text
	// labelled not saved, below the confirmed server value.
	page.wait(`document.querySelector('#state-panel').textContent.includes('server value') &&
		document.querySelector('#state-panel').textContent.includes('DRAFT VALUE') &&
		document.querySelector('#state-panel').textContent.includes('Not saved')`)
	// Discard stays available, with a clear message, and the server
	// value was never replaced by the draft.
	page.wait(`(() => { const c = document.getElementById('state-cancel'); return c && !c.hidden && c.getClientRects().length > 0; })()`)
	require.Contains(t, page.text("#state-status"), "Saved data is now protected. Copy your edits, then discard them.")
	require.NotContains(t, page.text("[data-unsaved-changes-target=\"saveMessageText\"]"), "Saved data is now protected. Copy your edits, then discard them.", "the protection message appears once: beside the rows while this section shows")
	state, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id2)
	require.NoError(t, err)
	require.Equal(t, `"server value"`, state["demo"])
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#state-cancel"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
	require.True(t, strings.Contains(page.text("#state-panel"), "server value"))
}

// 5B-4: a failed approval leaves every control in its correct state —
// unfrozen, the pending tick intact, Save available (the tick is still
// unsaved work), no stale running notice in the header. The refusal
// here is a definite 400: a 5xx is not a refusal (see the next test).
func TestFailedApprovalLeavesControlsCorrectBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#actions-panel")))
	page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
	page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
	page.eval(`
		const original = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			if (String(url).includes('/actions/approval') && (opts.method || '').toUpperCase() === 'PUT') {
				return Promise.resolve(new Response(JSON.stringify({ error: 'approval refused by server' }),
					{ status: 400, headers: { 'Content-Type': 'application/json' } }));
			}
			return original(url, opts);
		};
	`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
	page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent.includes('approval refused by server')`)
	page.wait(`!document.querySelector('main').inert && !document.getElementById('title').disabled &&
		!document.querySelector('[data-action="action-settings#save"]').disabled &&
		document.querySelector('#actions-panel input[name="modify"]').checked &&
		!document.getElementById('save-button').disabled &&
		!(document.querySelector('.editor-save-message')?.textContent || '').includes('Saving')`)
	policy, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Equal(t, "", policy.Approval, "nothing was approved on the way through")
}

// D1: an approval the server commits but answers 503 may have been
// applied, so the page must never look clean: the submitted controls
// stay unresolved, Apply is held, Retry offers a re-read, and unticking
// afterwards is still unsaved work against the landed state.
func TestApproval503AfterCommitKeepsAccessUnresolvedBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#actions-panel")))
	page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
	page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
	page.eval(`
		const original = window.fetch.bind(window);
		window.fetch = async (url, opts = {}) => {
			if (String(url).includes('/actions/approval') && (opts.method || '').toUpperCase() === 'PUT') {
				const committed = await original(url, opts);
				if (!committed.ok) return committed;
				return new Response(JSON.stringify({ error: 'Service Unavailable' }),
					{ status: 503, headers: { 'Content-Type': 'application/json' } });
			}
			return original(url, opts);
		};
	`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
	page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent.includes('confirm your access changes')`)
	policy, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, policy.Modify, "the approval really committed before the 503")
	require.NotEmpty(t, policy.Approval)
	page.wait(`!document.querySelector('main').inert &&
		document.querySelector('[data-action="action-settings#save"]').disabled &&
		!document.querySelector('[data-action-settings-target="retry"]').hidden &&
		document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Unsaved'`)
	// Unticking Modify now must stay unsaved work: the server holds it on.
	page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
	page.wait(`!document.querySelector('#actions-panel input[name="modify"]').checked &&
		document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Unsaved'`)
	// Retry re-reads: Modify comes back ticked from the server and the
	// untick is reapplied over it, still pending; the server is unchanged.
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action-settings-target="retry"]`))))
	page.wait(`document.querySelector('[data-action-settings-target="summary"]')?.dataset.approval &&
		!document.querySelector('[data-action-settings-target="pending"]').hidden &&
		!document.querySelector('#actions-panel input[name="modify"]').checked &&
		document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Unsaved'`)
	policy, err = r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, policy.Modify, "the re-read changed nothing on the server")
}

// A1: for Approve, Pause and a title-only save with pending choices,
// an aborted or 503 Actions refresh keeps the last known controls and
// pending choices, releases the freeze, offers Retry (re-read only),
// and after a successful approval PUT the saved data is protected at
// once. A delayed success lands normally. The server is the proof.
func TestActionsRefreshFailureKeepsLastKnownPolicyBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	// One tab per sub-case: a tab's context is time-boxed, and nine
	// sub-cases on one tab would outlive it.
	setup := func(tab context.Context, page settingsPage, appURL, mode string) string {
		id := hostedTracker(t, r)
		require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id,
			map[string]string{"demo": `"server value"`}, true))
		if mode == "pause" {
			approveTracker(t, r, id)
		}
		require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
			chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#actions-panel")))
		page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
		return id
	}
	policyOf := func(id string) store.ActionPolicy {
		p, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
		require.NoError(t, err)
		return p
	}

	for _, mode := range []string{"approve", "pause", "title"} {
		for _, failure := range []string{"abort", "503", "delayed"} {
			t.Run(mode+"/"+failure, func(t *testing.T) {
				tab, appURL := settingsTab(t, r)
				page := settingsPage{t, tab}
				id := setup(tab, page, appURL, mode)
				page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
				installRefreshMode(page, failure)
				switch mode {
				case "approve":
					require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
				case "pause":
					require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#pause"]`))))
				case "title":
					page.eval(`(() => { const ti = document.getElementById('title'); ti.focus(); ti.value = 'Retitled round6'; ti.dispatchEvent(new Event('input', { bubbles: true })); })()`)
					require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
				}
				page.wait(`window.__refreshSeen >= 1`)

				if failure == "delayed" && mode != "title" {
					// While the delayed refresh is in flight the freeze holds.
					page.wait(`document.querySelector('main').inert === true`)
				}
				if failure == "delayed" {
					if mode == "approve" {
						page.wait(`!!document.querySelector('#action-protected') && !document.querySelector('main').inert`)
						require.NotEmpty(t, policyOf(id).Approval)
						page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent.includes('Actions approved.')`)
					} else if mode == "pause" {
						page.wait(`!document.querySelector('main').inert`)
						page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent.includes('Actions paused.')`)
						require.NotEmpty(t, policyOf(id).Approval)
						require.Equal(t, "", policyOf(id).SourceRevision, "the pause landed on the server")
					} else {
						page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent === ''`)
						require.Equal(t, "Retitled round6", getArtifactTitle(t, r, id))
						require.Equal(t, "", policyOf(id).Approval, "a title save never approves")
					}
					return
				}
				// Abort / 503: the freeze is released, the last known
				// controls survive, and Retry is offered.
				want := map[string]string{
					"approve": "Actions approved. Select Retry to update this section.",
					"pause":   "Actions paused. Select Retry to update this section.",
					"title":   "Couldn't refresh Actions. Your choices are safe. Select Retry.",
				}[mode]
				// The refresh failure is reported once: beside Retry
				// under Actions' own button, in the header under the
				// shared Save (the title mode).
				page.wait(`window.__refreshSeen >= 1 && !document.querySelector('main').inert &&
					(document.querySelector('[data-action-settings-target="status"]')?.textContent.includes(` + jsQuote(want) + `) ||
					 document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes(` + jsQuote(want) + `))`)
				wantChecked := mode != "pause" // pause unticks Modify before submitting
				require.Equal(t, wantChecked, page.evalBool(`document.querySelector('#actions-panel input[name="modify"]').checked`), "the submitted choice is still here")
				require.True(t, page.evalBool(`!!document.querySelector('[data-action-settings-target="summary"]') && !document.querySelector('[data-settings-row="actions-panel"]').hidden`), "the Actions row did not disappear")
				switch mode {
				case "approve":
					require.NotEmpty(t, policyOf(id).Approval, "the approval PUT landed on the server")
					// Protected at once, before any refresh: the Saved
					// data section shows the server value read-only.
					page.eval(`document.querySelector('[data-settings-row="state-panel"]').click()`)
					page.wait(`document.querySelector('#state-panel').textContent.includes('Use the app to edit protected data.')`)
				case "pause":
					require.NotEmpty(t, policyOf(id).Approval)
					require.Equal(t, "", policyOf(id).SourceRevision, "the pause landed on the server")
				case "title":
					require.Equal(t, "Retitled round6", getArtifactTitle(t, r, id), "the title saved")
					require.Equal(t, "", policyOf(id).Approval)
					require.True(t, page.evalBool(`document.querySelector('[data-settings-row="actions-panel"]').dataset.pending === '1'`), "the pending choice is still pending")
				}
				// Retry re-reads only: no second approval PUT.
				page.eval(`window.__refreshMode = 'off'`)
				retry := `[data-action="action-settings#retryRefresh"]`
				page.wait(`!!document.querySelector(` + jsQuote(retry) + `) && !document.querySelector(` + jsQuote(retry) + `).hidden`)
				page.eval(`document.querySelector('[data-settings-row="actions-panel"]').click()`)
				page.wait(`document.body.dataset.currentSettingsSection === 'actions-panel'`)
				require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(retry))))
				page.wait(`window.__refreshSeen >= 2`)
				if mode == "approve" {
					page.wait(`!!document.querySelector('#action-protected')`)
					require.NotEmpty(t, policyOf(id).Approval)
				} else if mode == "title" {
					page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent === ''`)
					require.True(t, page.evalBool(`document.querySelector('#actions-panel input[name="modify"]').checked`), "the pending choice survives the retry too")
				}
			})
		}
	}
}

// B4+B8: a single vanished grant is noticed beside the Actions
// heading, and the notice clears on the next navigation.
func TestVanishedGrantNoticeBesideHeadingBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	r.cfg.MCPURL = "https://agents.example.test/mcp"
	gone := issueAgentGrant(t, r, "Vanishing agent")
	_ = issueAgentGrant(t, r, "Staying agent")
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#actions-panel")))
	page.wait(`!!document.querySelector('#actions-panel input[name="grant"][value="` + gone.Grant.ID + `"]')`)
	page.eval(`document.querySelector('#actions-panel input[name="grant"][value="` + gone.Grant.ID + `"]').click()`)
	page.wait(`document.querySelector('[data-settings-row="actions-panel"]').dataset.pending === '1'`)
	require.NoError(t, r.cfg.Store.DeleteAgentGrant(t.Context(), defaultOwnerID, gone.Grant.ID))
	page.eval(`document.body.dispatchEvent(new CustomEvent('jigsmith:action-policy-changed'))`)
	page.wait(`(() => { const d = document.querySelector('[data-action-settings-target="dropped"]');
		return d && !d.hidden && d.textContent.includes('An agent is no longer available. Its access choice was removed.'); })()`)
	// Beside the heading, not at the foot of the panel.
	near, err := chromedp.Run(tab, chromedp.Evaluate[bool](`(() => {
		const d = document.querySelector('[data-action-settings-target="dropped"]');
		const h = document.getElementById('actions-panel-title');
		return Math.abs(d.getBoundingClientRect().top - h.getBoundingClientRect().bottom) < 300;
	})()`))
	require.NoError(t, err)
	require.True(t, near)
	require.Equal(t, "", page.text(`[data-action-settings-target="status"]`), "not repeated at the panel foot")
	// The next navigation withdraws it.
	page.eval(`document.querySelector('[data-settings-row="source-panel"]').click()`)
	page.wait(`document.querySelector('[data-action-settings-target="dropped"]').hidden === true &&
		document.querySelector('[data-action-settings-target="dropped"]').textContent === ''`)
}

// Rule 2: approve, fail the refresh, untick Modify — the untick is unsaved
// work that survives Retry and applies once the owner presses the button.
func TestActionsApprovalLostRevocationBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"demo": `"v"`}, true))
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#actions-panel")))
	page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
	page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
	installRefreshMode(page, "503")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
	page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent.includes('Actions approved. Select Retry')`)
	// Nothing still says the old state.
	require.Equal(t, "Approved", page.text(`[data-settings-row="actions-panel"] .settings-nav-value`))
	require.Contains(t, page.text(`[data-action-settings-target="summary"]`), "Approved")
	require.Equal(t, "Save access", strings.TrimSpace(page.text(`[data-action="action-settings#save"]`)))
	require.True(t, page.evalBool(`document.querySelector('[data-action="action-settings#save"]').disabled`), "no second submission from the stale generation")
	// Untick Modify: unsaved, pending, checkboxes editable.
	page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Unsaved'`)
	require.True(t, page.evalBool(`!document.querySelector('[data-action-settings-target="pending"]').hidden`), "the pending line shows")
	require.True(t, page.evalBool(`!document.querySelector('#actions-panel input[name="modify"]').disabled`))
	// Retry re-reads only; the untick is still there and still pending.
	page.eval(`window.__refreshMode = 'off'`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#retryRefresh"]`))))
	page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent === 'Actions approved.'`)
	require.False(t, page.evalBool(`document.querySelector('#actions-panel input[name="modify"]').checked`), "Modify is still unticked after Retry")
	require.True(t, page.evalBool(`!document.querySelector('[data-action-settings-target="pending"]').hidden`), "and still pending")
	require.False(t, page.evalBool(`document.querySelector('[data-action="action-settings#save"]').disabled`), "apply is offered again once the generation is known")
	// Pressing the button applies the untick exactly once.
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
	page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent.includes('Access saved.')`)
	policy, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.False(t, policy.Modify, "the server has Modify off")
	require.NotEmpty(t, policy.Approval)
}

// A lost approval response (a real commit whose answer is dropped)
// offers the re-read Retry, never a re-PUT: the server really holds
// the ticked choice, and the re-read settles against it.
func TestActionsLostApprovalResponseBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(390, 900), chromedp.Navigate(appURL+"/artifacts/"+id+"/edit#actions-panel")))
	page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
	page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
	installDropAfterCommit(page, "/actions/approval", "PUT")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
	page.wait(`window.__dropped === 1 && document.querySelector('[data-action-settings-target="status"]').textContent.includes("Couldn't confirm your access changes. Select Retry")`)
	policy, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, policy.Modify, "the approval really committed before its answer was dropped")
	require.True(t, page.evalBool(`!document.querySelector('[data-action-settings-target="retry"]').hidden`), "Retry is offered")
	require.True(t, page.evalBool(`document.querySelector('[data-action="action-settings#save"]').disabled`), "apply stays disabled until the re-read")
	// Retry re-reads only: the ticked choice settles against the
	// server's landed state, with no second PUT (the approval
	// generation the server holds is the one the re-read shows).
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(`[data-action="action-settings#retryRefresh"]`))))
	page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent === '' &&
		document.querySelector('#actions-panel input[name="modify"]').checked &&
		document.querySelector('[data-action-settings-target="pending"]').hidden`)
	generation, err := chromedp.Run(tab, chromedp.Evaluate[string](`document.querySelector('[data-action-settings-target="summary"]').dataset.approval`))
	require.NoError(t, err)
	require.True(t, page.evalBool(`window.__dropped === 1`), "only the lost PUT was ever dropped; no re-PUT")
	require.Equal(t, policy.Approval, generation, "the re-read shows the landed generation")
}

func TestAccessChoicesPerControlBrowser(t *testing.T) {
	grantBox := func(id string) string {
		return `#actions-panel input[name="grant"][value="` + id + `"]`
	}
	type scenario struct {
		name string
		run  func(t *testing.T, r *Router, page settingsPage, appURL, id, grantID string, width int)
	}
	setup := func(t *testing.T, r *Router, page settingsPage, appURL, id string, width int, modify bool, grants []string) {
		t.Helper()
		otherWriterApproval(t, r, id, modify, grants)
		openEdit(t, page.page, appURL, id, "#actions-panel", width)
		page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
	}
	tickModify := func(page settingsPage) {
		page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
		page.wait(`document.querySelector('[data-settings-row="actions-panel"]').dataset.pending === '1'`)
	}
	titleEdit := func(page settingsPage) {
		page.eval(`(() => { const t = document.getElementById('title'); t.value = 'Retitled'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	}
	saveAccess := func(t *testing.T, page settingsPage) {
		t.Helper()
		require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
	}
	waitAccessSaved := func(page settingsPage) {
		page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent === 'Access saved.'`)
	}
	scenarios := []scenario{
		{
			name: "revoke elsewhere untouched grant stays revoked",
			run: func(t *testing.T, r *Router, page settingsPage, appURL, id, grantID string, width int) {
				setup(t, r, page, appURL, id, width, false, []string{grantID})
				tickModify(page)
				otherWriterApproval(t, r, id, false, []string{})
				titleEdit(page)
				pressSave(t, page)
				page.wait(`document.querySelector('#actions-panel input[name="modify"]').checked && !document.querySelector(` + jsQuote(grantBox(grantID)) + `).checked`)
				saveAccess(t, page)
				waitAccessSaved(page)
				policy := accessPolicy(t, r, id)
				require.True(t, policy.Modify)
				require.Empty(t, policy.Grants, "the untouched grant was not resurrected")
			},
		},
		{
			name: "grant elsewhere untouched grant appears",
			run: func(t *testing.T, r *Router, page settingsPage, appURL, id, grantID string, width int) {
				setup(t, r, page, appURL, id, width, false, []string{})
				tickModify(page)
				otherWriterApproval(t, r, id, false, []string{grantID})
				titleEdit(page)
				pressSave(t, page)
				page.wait(`document.querySelector('#actions-panel input[name="modify"]').checked && document.querySelector(` + jsQuote(grantBox(grantID)) + `).checked`)
				saveAccess(t, page)
				waitAccessSaved(page)
				policy := accessPolicy(t, r, id)
				require.True(t, policy.Modify)
				require.Equal(t, []string{grantID}, policy.Grants, "the other writer's grant was not removed")
			},
		},
		{
			name: "pending modify and grant untick revoke elsewhere settles grant",
			run: func(t *testing.T, r *Router, page settingsPage, appURL, id, grantID string, width int) {
				setup(t, r, page, appURL, id, width, false, []string{grantID})
				tickModify(page)
				page.eval(`document.querySelector(` + jsQuote(grantBox(grantID)) + `).click()`)
				page.wait(`!document.querySelector(` + jsQuote(grantBox(grantID)) + `).checked`)
				otherWriterApproval(t, r, id, false, []string{})
				// The wanted choices already show, so only the new approval
				// generation says the refresh has replaced the controls.
				page.eval(`window.__reviewed = document.querySelector('[data-action-settings-target="summary"]').dataset.approval`)
				titleEdit(page)
				pressSave(t, page)
				page.wait(`document.querySelector('[data-action-settings-target="summary"]').dataset.approval !== window.__reviewed && document.querySelector('#actions-panel input[name="modify"]').checked && !document.querySelector(` + jsQuote(grantBox(grantID)) + `).checked`)
				saveAccess(t, page)
				waitAccessSaved(page)
				policy := accessPolicy(t, r, id)
				require.True(t, policy.Modify)
				require.Empty(t, policy.Grants)
			},
		},
		{
			name: "revoke elsewhere failed refresh then retry",
			run: func(t *testing.T, r *Router, page settingsPage, appURL, id, grantID string, width int) {
				setup(t, r, page, appURL, id, width, false, []string{grantID})
				tickModify(page)
				otherWriterApproval(t, r, id, false, []string{})
				installHoldProps(page, "edit-actions", "GET", true)
				titleEdit(page)
				pressSave(t, page)
				page.wait(`window.__held.length === 1`)
				page.eval(`window.__releaseHeld()`)
				page.wait(`!document.querySelector('[data-action-settings-target="retry"]').hidden`)
				require.True(t, page.evalBool(`document.querySelector(`+jsQuote(grantBox(grantID))+`).checked`), "the failed refresh changed nothing on screen")
				page.eval(`document.querySelector('[data-action-settings-target="retry"]').click()`)
				page.wait(`window.__held.length === 1`)
				page.eval(`window.__releaseHeld()`)
				page.wait(`document.querySelector('[data-action-settings-target="retry"]').hidden && document.querySelector('#actions-panel input[name="modify"]').checked && !document.querySelector(` + jsQuote(grantBox(grantID)) + `).checked`)
				require.NotContains(t, headerMessage(page), "Couldn't refresh Actions", "the successful Retry cleared the header failure")
				saveAccess(t, page)
				waitAccessSaved(page)
				policy := accessPolicy(t, r, id)
				require.True(t, policy.Modify)
				require.Empty(t, policy.Grants)
			},
		},
		{
			name: "lost approval then revoke elsewhere retry settles",
			run: func(t *testing.T, r *Router, page settingsPage, appURL, id, grantID string, width int) {
				setup(t, r, page, appURL, id, width, false, []string{grantID})
				tickModify(page)
				installDropAfterCommit(page, "/actions/approval", "PUT")
				saveAccess(t, page)
				page.wait(`window.__dropped === 1 && !document.querySelector('[data-action-settings-target="retry"]').hidden`)
				policy := accessPolicy(t, r, id)
				require.True(t, policy.Modify, "the lost approval landed")
				otherWriterApproval(t, r, id, true, []string{})
				page.eval(`window.__gateSub = '__never__'`)
				page.eval(`document.querySelector('[data-action-settings-target="retry"]').click()`)
				page.wait(`document.querySelector('[data-action-settings-target="retry"]').hidden && document.querySelector('#actions-panel input[name="modify"]').checked && !document.querySelector(` + jsQuote(grantBox(grantID)) + `).checked && document.querySelector('[data-settings-row="actions-panel"]').dataset.pending === '0'`)
				policy = accessPolicy(t, r, id)
				require.True(t, policy.Modify)
				require.Empty(t, policy.Grants, "Retry adopted the revoke; nothing was resubmitted")
			},
		},
		{
			name: "stale approval 409 refreshes and needs another press",
			run: func(t *testing.T, r *Router, page settingsPage, appURL, id, grantID string, width int) {
				setup(t, r, page, appURL, id, width, false, []string{grantID})
				tickModify(page)
				otherWriterApproval(t, r, id, false, []string{})
				saveAccess(t, page)
				page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent.includes('Agent access changed elsewhere. Review the latest choices before saving.') && document.querySelector('#actions-panel input[name="modify"]').checked && !document.querySelector(` + jsQuote(grantBox(grantID)) + `).checked`)
				policy := accessPolicy(t, r, id)
				require.False(t, policy.Modify, "nothing was submitted without another press")
				require.Empty(t, policy.Grants)
				saveAccess(t, page)
				waitAccessSaved(page)
				policy = accessPolicy(t, r, id)
				require.True(t, policy.Modify)
				require.Empty(t, policy.Grants)
			},
		},
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			for _, width := range []int{320, 1280} {
				t.Run(fmt.Sprint(width), func(t *testing.T) {
					r, _ := newScopedTestRouter(t)
					id := hostedTracker(t, r)
					r.cfg.MCPURL = "https://agents.example.test/mcp"
					issued := issueAgentGrant(t, r, "Trail assistant")
					tab, appURL := settingsTab(t, r)
					page := settingsPage{t, tab}
					sc.run(t, r, page, appURL, id, issued.Grant.ID, width)
				})
			}
		})
	}
}

// A delayed policy refresh must land before the protection report,
// and discarding the protected draft withdraws the notice everywhere.
func TestDelayedPolicyRefreshThenDiscardBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"CONFIRMED"`}, true))
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	openEdit(t, tab, appURL, id, "#state-panel", 320)
	page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
	page.eval(`(() => { const i = document.querySelector('.state-row input'); i.value = 'LOCAL CHANGE'; i.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	approveTracker(t, r, id)
	page.eval(`(() => { const t = document.getElementById('title'); t.value = 'After approval'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	installHoldAll(page, "edit-actions", "GET")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`window.__gated === true`)
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saving…'`)
	page.eval(`window.__releaseAll()`)
	const want = "Saved data is now protected. Copy your edits, then discard them."
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent === ` + jsQuote(want))
	require.Equal(t, "", page.text("#state-status"), "the protection message appears once, in the header, not repeated beside the rows")
	page.eval(`document.querySelector('#state-cancel').click()`)
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved' && document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent === ''`)
	state, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	require.Equal(t, `"CONFIRMED"`, state["note"])
}

// A policy refresh held past the 10s timeout is aborted for real and
// offers Retry; the late answer lands nothing and repeats nothing.
func TestPolicyRefreshTimeoutAbortsBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	openEdit(t, tab, appURL, id, "#actions-panel", 320)
	page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
	page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
	installHoldAll(page, "edit-actions", "GET")
	page.eval(`document.querySelector('[data-action="action-settings#save"]').click()`)
	page.wait(`window.__gated === true`)
	require.Eventually(t, func() bool {
		return strings.Contains(page.text(`[data-action-settings-target="status"]`), "Select Retry")
	}, 20*time.Second, 250*time.Millisecond, "the 10s timeout offers Retry")
	before, _ := chromedp.Run(tab, chromedp.Evaluate[string](`document.querySelector('[data-action-settings-target="status"]').textContent + '|' + !document.querySelector('[data-action-settings-target="retry"]').hidden + '|' + document.querySelector('main').inert`))
	page.eval(`window.__releaseAll()`)
	require.NoError(t, chromedp.Do(tab, chromedp.Sleep(1500*time.Millisecond)))
	after, _ := chromedp.Run(tab, chromedp.Evaluate[string](`document.querySelector('[data-action-settings-target="status"]').textContent + '|' + !document.querySelector('[data-action-settings-target="retry"]').hidden + '|' + document.querySelector('main').inert`))
	require.Equal(t, before, after, "the aborted late answer neither lands nor repeats the failure")
	require.Contains(t, after, "false", "the freeze was released")
}
