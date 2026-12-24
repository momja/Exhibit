package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

func TestLostAnswerOutcomesBrowser(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T, r *Router, page settingsPage, appURL string, width int)
	}{
		{
			name: "actions approve lost then untick",
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int) {
				id := hostedTracker(t, r)
				openEdit(t, page.page, appURL, id, "#actions-panel", width)
				page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
				page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
				page.wait(`document.querySelector('[data-settings-row="actions-panel"]')?.dataset.pending === '1'`)
				installDropAfterCommit(page, "/actions/approval", "PUT")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
				page.wait(`window.__dropped === 1 && !document.querySelector('[data-action-settings-target="retry"]').hidden`)
				policy, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
				require.NoError(t, err)
				require.True(t, policy.Modify, "the approval really landed on the server")
				// Untick while the outcome is unknown: still unsaved work.
				page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Unsaved'`)
				require.True(t, page.evalBool(`!document.querySelector('[data-action-settings-target="pending"]').hidden`), "the untick is pending, not nothing")
				// Retry re-reads only; the untick survives it.
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS(`[data-action-settings-target="retry"]`))))
				page.wait(`document.querySelector('[data-action-settings-target="retry"]').hidden && !document.querySelector('#actions-panel input[name="modify"]').checked`)
				require.True(t, page.evalBool(`!document.querySelector('[data-action-settings-target="pending"]').hidden`), "still pending against the landed state")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
				page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent === 'Access saved.'`)
				policy, err = r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
				require.NoError(t, err)
				require.False(t, policy.Modify, "applying the untick turns Modify off for real")
			},
		},
		{
			name: "source lost landed",
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int) {
				id := createArtifact(t, r, map[string]any{"title": "Lost source", "body": "<html><body>before</body></html>"})
				openEdit(t, page.page, appURL, id, "#source-panel", width)
				page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><body>after landed</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
				installDropAfterCommit(page, "/api/artifacts/", "PATCH")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`window.__dropped === 1 && document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't reach Jigsmith to save the source")`)
				require.Contains(t, getArtifactBody(t, r, id), "after landed")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				require.Contains(t, getArtifactBody(t, r, id), "after landed")
			},
		},
		{
			name: "source lost never sent",
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int) {
				id := createArtifact(t, r, map[string]any{"title": "Lost source ns", "body": "<html><body>before</body></html>"})
				openEdit(t, page.page, appURL, id, "#source-panel", width)
				page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><body>after resend</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
				installGate(page, "/api/artifacts/", "PATCH", "nowAbort")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't reach Jigsmith to save the source")`)
				require.Contains(t, getArtifactBody(t, r, id), "before")
				page.eval(`window.__gateSub = '__never__'`)
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				require.Contains(t, getArtifactBody(t, r, id), "after resend")
			},
		},
		{
			name: "source with new site lost landed offers review",
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int) {
				id := createArtifact(t, r, map[string]any{"title": "Lost site", "body": "<html><body>plain</body></html>"})
				openEdit(t, page.page, appURL, id, "#source-panel", width)
				page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><head><script src="https://new.example.com/x.js"></script></head><body>plain</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
				installDropAfterCommit(page, "/api/artifacts/", "PATCH")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`window.__dropped === 1`)
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`!!document.querySelector('[data-network-review-heading]') && document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('Review network access')`)
				art, err := r.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
				require.NoError(t, err)
				require.NotContains(t, art.NetworkAllowlist, "https://new.example.com", "the new site was not silently allowed")
			},
		},
		{
			name: "home widget lost landed",
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int) {
				id := createArtifact(t, r, map[string]any{"title": "Lost home", "body": "<html><body>hi</body></html>"})
				putHomeWidget(t, r, id)
				openEdit(t, page.page, appURL, id, "#home-screen", width)
				page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
				editDefinition(page, "Open items", "Lost items")
				page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
				installDropAfterCommit(page, "/home-widget", "PUT")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`window.__dropped === 1`)
				require.Contains(t, serverHomeBody(t, r, id), "Lost items")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				require.True(t, page.evalBool(`document.querySelector('[data-home-editor-target="conflict"]').hidden`), "own landed text is never shown as a newer version")
				require.Contains(t, serverHomeBody(t, r, id), "Lost items")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, width := range []int{320, 1280} {
				t.Run(fmt.Sprint(width), func(t *testing.T) {
					r, _ := newScopedTestRouter(t)
					tab, appURL := settingsTab(t, r)
					page := settingsPage{t, tab}
					tc.run(t, r, page, appURL, width)
				})
			}
		})
	}
}

// Round 9's three rules, each against the server, at 320 and 1280,
// for a write that landed and one that never arrived: Discard never
// writes; Save reads first after a lost answer and then makes one
// ordinary save; a conflict stays a conflict until the owner reloads.
func TestLostAnswerThreeRulesBrowser(t *testing.T) {
	type scenario struct {
		name string
		body string // the source every scenario starts and shape-checks with
		run  func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool)
	}
	const srcA = "<html><body>alpha</body></html>"
	scenarios := []scenario{
		{
			name: "a delete lost discard writes nothing",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "a1", "body": srcA})
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"A"`}, true))
				openEdit(t, page.page, appURL, id, "#state-panel", width)
				page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
				page.eval(`document.querySelector('.state-row .ph-trash').closest('button').click()`)
				page.wait(`!!document.querySelector('.state-undo')`)
				loseWrite(page, "/state", "DELETE", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				before, hadBefore := serverNote(t, r, id)
				writes := totalWrites(page)
				page.eval(`document.querySelector('#state-cancel').click()`)
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				require.Equal(t, writes, totalWrites(page), "Discard sent no write")
				after, hadAfter := serverNote(t, r, id)
				require.Equal(t, hadBefore, hadAfter, "Discard left the server as the lost write left it")
				require.Equal(t, before, after)
				if hadAfter {
					require.Equal(t, "A", page.evalString(`document.querySelector('.state-row input')?.value`))
				} else {
					require.True(t, page.evalBool(`!document.querySelector('.state-row')`))
				}
			},
		},
		{
			name: "a edit lost discard via leave dialog writes nothing",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "a2", "body": srcA})
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"A"`}, true))
				openEdit(t, page.page, appURL, id, "#state-panel", width)
				page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
				setNote(page, "B")
				loseWrite(page, "/state", "PUT", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				want := `"A"`
				if landed {
					want = `"B"`
				}
				v, ok := serverNote(t, r, id)
				require.True(t, ok)
				require.Equal(t, want, v)
				page.eval(`document.querySelector('.app-header-actions a')?.click()`)
				page.wait(`!!document.querySelector('dialog[open] [data-action="unsaved-changes#discard"]')`)
				page.eval(`document.querySelector('[data-action="unsaved-changes#discard"]').click()`)
				require.Eventually(t, func() bool {
					path, err := chromedp.Run(page.page, chromedp.Evaluate[string](`location.pathname`))
					return err == nil && !strings.Contains(path, "/edit")
				}, 12*time.Second, 200*time.Millisecond, "the leave Discard left the editor")
				v, ok = serverNote(t, r, id)
				require.True(t, ok)
				require.Equal(t, want, v, "leaving by Discard replayed nothing")
			},
		},
		{
			name: "a delete lost undo discard writes nothing",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "a3", "body": srcA})
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"A"`}, true))
				openEdit(t, page.page, appURL, id, "#state-panel", width)
				page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
				page.eval(`document.querySelector('.state-row .ph-trash').closest('button').click()`)
				page.wait(`!!document.querySelector('.state-undo')`)
				loseWrite(page, "/state", "DELETE", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				page.eval(`document.querySelector('.state-undo').click()`)
				page.wait(`!!document.querySelector('.state-row input')`)
				before, hadBefore := serverNote(t, r, id)
				writes := totalWrites(page)
				page.eval(`document.querySelector('#state-cancel').click()`)
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				require.Equal(t, writes, totalWrites(page), "Discard after Undo sent no write")
				after, hadAfter := serverNote(t, r, id)
				require.Equal(t, hadBefore, hadAfter)
				require.Equal(t, before, after)
			},
		},
		{
			name: "b title only lost other writer source survives",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "Orig", "body": srcA})
				openEdit(t, page.page, appURL, id, "", width)
				page.eval(`(() => { const t = document.getElementById('title'); t.value = 'Mine'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
				loseWrite(page, "/api/artifacts/", "PATCH", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				otherWriterSource(t, r, id, "<html><body>theirs</body></html>")
				pressSave(t, page)
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				page.eval(`document.querySelector('#save-button')?.click()`)
				require.NoError(t, chromedp.Do(page.page, chromedp.Sleep(500*time.Millisecond)))
				require.Contains(t, getArtifactBody(t, r, id), "theirs", "their source survived both saves")
				require.Equal(t, "Mine", getArtifactTitle(t, r, id))
			},
		},
		{
			name: "b permission only lost other writer source survives",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "Perm", "body": srcA})
				openEdit(t, page.page, appURL, id, "#security-panel", width)
				page.eval(`document.getElementById('dl-select').click()`)
				page.wait(`!document.querySelector('#save-button').disabled`)
				loseWrite(page, "/api/artifacts/", "PATCH", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				otherWriterSource(t, r, id, "<html><body>theirs</body></html>")
				pressSave(t, page)
				if landed {
					page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				} else {
					// The permission was chosen for the old source, so it
					// must not be granted to the new one.
					page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('The code changed since you opened this page. Reload, then set permissions again.')`)
				}
				require.Contains(t, getArtifactBody(t, r, id), "theirs", "their source survived")
				require.Equal(t, landed, getArtifactMetadata(t, r, id)["downloads_approved"])
			},
		},
		{
			name: "c source lost other writer refuses every save",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "c", "body": srcA})
				openEdit(t, page.page, appURL, id, "#source-panel", width)
				setBody(page, "<html><body>mine</body></html>")
				loseWrite(page, "/api/artifacts/", "PATCH", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				otherWriterSource(t, r, id, "<html><body>theirs</body></html>")
				for i := 0; i < 3; i++ {
					pressSave(t, page)
					page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('changed elsewhere') && document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Needs review'`)
					require.Contains(t, getArtifactBody(t, r, id), "theirs", "save %d kept their source", i+1)
				}
				// Putting the old text back is still not Saved while the
				// record stands: the server holds a third value.
				setBody(page, srcA)
				pressSave(t, page)
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Needs review'`)
				require.NoError(t, chromedp.Do(page.page, chromedp.Sleep(400*time.Millisecond)))
				require.NotEqual(t, "Saved", headerStatus(page))
				require.Contains(t, getArtifactBody(t, r, id), "theirs")
			},
		},
		{
			name: "d source lost typed more and data deletion one save",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "d", "body": srcA})
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"A"`}, true))
				openEdit(t, page.page, appURL, id, "#source-panel", width)
				setBody(page, "<html><body>mine</body></html>")
				loseWrite(page, "/api/artifacts/", "PATCH", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				setBody(page, "<html><body>mine newer</body></html>")
				page.eval(`document.querySelector('[data-settings-row="state-panel"]').click()`)
				page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
				page.eval(`document.querySelector('.state-row .ph-trash').closest('button').click()`)
				page.wait(`!!document.querySelector('.state-undo')`)
				pressSave(t, page)
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				require.Contains(t, getArtifactBody(t, r, id), "mine newer", "one Save press sent the newer text")
				_, had := serverNote(t, r, id)
				require.False(t, had, "the staged deletion ran in the same Save")
			},
		},
		{
			name: "e data lost other writer value conflict then discard shows theirs",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "e", "body": srcA})
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"A"`}, true))
				openEdit(t, page.page, appURL, id, "#state-panel", width)
				page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
				setNote(page, "B")
				loseWrite(page, "/state", "PUT", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"C"`}, true))
				pressSave(t, page)
				page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('changed elsewhere')`)
				require.NotEqual(t, "Saved", headerStatus(page), "never Saved against their value")
				v, ok := serverNote(t, r, id)
				require.True(t, ok)
				require.Equal(t, `"C"`, v)
				page.eval(`document.querySelector('#state-cancel').click()`)
				page.wait(`document.querySelector('.state-row input')?.value === 'C'`)
				require.Equal(t, "C", page.evalString(`document.querySelector('.state-row input')?.value`), "Discard shows their value")
			},
		},
		{
			name: "f discard while offline keeps draft",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "f", "body": srcA})
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"A"`}, true))
				openEdit(t, page.page, appURL, id, "#state-panel", width)
				page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
				setNote(page, "B")
				loseWrite(page, "/state", "PUT", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				before, _ := serverNote(t, r, id)
				if landed {
					installGate(page, "/state", "GET", "nowAbort")
				} else {
					// Retarget the gate the lost write used: a second
					// wrapper would redeclare its fetch binding.
					page.eval(`window.__gateSub = '/state'; window.__gateMethod = 'GET'; window.__gateMode = 'nowAbort'`)
				}
				writes := totalWrites(page)
				page.eval(`document.querySelector('#state-cancel').click()`)
				page.wait(`document.querySelector('#state-status').textContent.includes("Couldn't check what was saved")`)
				require.Equal(t, writes, totalWrites(page), "the failed Discard wrote nothing")
				require.Equal(t, "B", page.evalString(`document.querySelector('.state-row input')?.value`), "the draft is still here")
				after, _ := serverNote(t, r, id)
				require.Equal(t, before, after)
			},
		},
		{
			name: "b downloads lost then off retry 503 installs landed first",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "b1", "body": srcA})
				openEdit(t, page.page, appURL, id, "#security-panel", width)
				page.eval(`document.getElementById('dl-select').click()`)
				page.wait(`!document.querySelector('#save-button').disabled`)
				loseWrite(page, "/api/artifacts/", "PATCH", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				page.eval(`document.getElementById('dl-select').click()`)
				installFailOnce(page, "/api/artifacts/", "PATCH", 503, `{"error":"Gateway Timeout"}`)
				pressSave(t, page)
				if landed {
					page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't reach Jigsmith to save permissions")`)
					require.NotContains(t, headerMessage(page), "Gateway Timeout")
					require.NotEqual(t, "Saved", headerStatus(page))
					require.Equal(t, true, getArtifactMetadata(t, r, id)["downloads_approved"], "the landed value is installed before the failed retry")
					require.True(t, page.evalBool(`!document.querySelector('#dl-select').checked`), "the draft stays off")
					pressSave(t, page)
					page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				}
				require.Equal(t, false, getArtifactMetadata(t, r, id)["downloads_approved"])
			},
		},
		{
			name: "b source lost back to old retry 503 installs landed first",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				mine := "<html><body>mine</body></html>"
				id := createArtifact(t, r, map[string]any{"title": "b2", "body": srcA})
				openEdit(t, page.page, appURL, id, "#source-panel", width)
				setBody(page, mine)
				loseWrite(page, "/api/artifacts/", "PATCH", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				setBody(page, srcA)
				installFailOnce(page, "/api/artifacts/", "PATCH", 503, `{"error":"Gateway Timeout"}`)
				pressSave(t, page)
				if landed {
					page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't save the source. Try again.")`)
					require.NotContains(t, headerMessage(page), "Gateway Timeout")
					require.Contains(t, getArtifactBody(t, r, id), "mine", "the landed source is the confirmed base")
					pressSave(t, page)
					page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				}
				require.Equal(t, srcA, getArtifactBody(t, r, id))
			},
		},
		{
			name: "b source lost back to old invalid site 400 keeps landed",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "b3", "body": srcA})
				openEdit(t, page.page, appURL, id, "#source-panel", width)
				setBody(page, "<html><body>mine</body></html>")
				loseWrite(page, "/api/artifacts/", "PATCH", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				setBody(page, srcA)
				page.eval(`document.querySelector('[data-settings-row="security-panel"]').click()`)
				page.wait(`!!document.querySelector('#al-add-input')`)
				page.eval(`document.getElementById('al-add-input').value = 'bad'; document.getElementById('al-add-btn').click()`)
				pressSave(t, page)
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Needs review'`)
				if landed {
					require.Contains(t, getArtifactBody(t, r, id), "mine", "the 400 did not lose the landed source")
				} else {
					require.Equal(t, srcA, getArtifactBody(t, r, id))
				}
				require.Equal(t, srcA, page.evalString(`document.getElementById('body').value`), "the draft source survives")
			},
		},
		{
			name: "b ordinary 409 old text back title change deletion stays",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				_ = landed
				id := createArtifact(t, r, map[string]any{"title": "b4", "body": srcA})
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"A"`}, true))
				openEdit(t, page.page, appURL, id, "#source-panel", width)
				setBody(page, "<html><body>mine</body></html>")
				page.eval(`document.querySelector('[data-settings-row="state-panel"]').click()`)
				page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
				page.eval(`document.querySelector('.state-row .ph-trash').closest('button').click()`)
				page.wait(`!!document.querySelector('.state-undo')`)
				otherWriterSource(t, r, id, "<html><body>theirs</body></html>")
				pressSave(t, page)
				page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('changed elsewhere') && document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Needs review'`)
				_, had := serverNote(t, r, id)
				require.True(t, had, "the 409 stopped the staged deletion")
				setBody(page, srcA)
				page.eval(`(() => { const t = document.getElementById('title'); t.value = 'After409'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
				pressSave(t, page)
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Needs review'`)
				require.NoError(t, chromedp.Do(page.page, chromedp.Sleep(400*time.Millisecond)))
				_, had = serverNote(t, r, id)
				require.True(t, had, "the deletion does not run while the conflict stands")
				require.Contains(t, getArtifactBody(t, r, id), "theirs")
				require.Equal(t, "b4", getArtifactTitle(t, r, id), "the title save was refused with the conflict")
			},
		},
		{
			name: "b ordinary data 409 old text back then discard shows server",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				_ = landed
				id := createArtifact(t, r, map[string]any{"title": "b5", "body": srcA})
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"A"`}, true))
				openEdit(t, page.page, appURL, id, "#state-panel", width)
				page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
				setNote(page, "B")
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"C"`}, true))
				pressSave(t, page)
				page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('changed elsewhere')`)
				setNote(page, "A")
				pressSave(t, page)
				require.NoError(t, chromedp.Do(page.page, chromedp.Sleep(500*time.Millisecond)))
				require.NotEqual(t, "Saved", headerStatus(page), "retyping the old value is not Saved against their value")
				v, ok := serverNote(t, r, id)
				require.True(t, ok)
				require.Equal(t, `"C"`, v)
				page.eval(`document.querySelector('#state-cancel').click()`)
				page.wait(`document.querySelector('.state-row input')?.value === 'C'`)
				require.Equal(t, "C", page.evalString(`document.querySelector('.state-row input')?.value`), "Discard reads the server after an ordinary 409")
			},
		},
		{
			name: "b data aba lost other writer restores base new write stores",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "b6", "body": srcA})
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"A"`}, true))
				openEdit(t, page.page, appURL, id, "#state-panel", width)
				page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
				setNote(page, "B")
				loseWrite(page, "/state", "PUT", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				if landed {
					expected := `"B"`
					otherWriterNote(t, r, id, `"A"`, &expected)
				}
				pressSave(t, page)
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				v, ok := serverNote(t, r, id)
				require.True(t, ok)
				require.Equal(t, `"B"`, v, "the new write stored B for real, no old receipt")
			},
		},
		{
			name: "b crlf source lost save saves again",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				crlf := "<html>\r\n<body>alpha</body>\r\n</html>"
				id := createArtifact(t, r, map[string]any{"title": "b7", "body": crlf})
				require.Contains(t, getArtifactBody(t, r, id), "\r\n", "the server kept the CRLF source")
				openEdit(t, page.page, appURL, id, "#source-panel", width)
				setBody(page, "<html>\n<body>mine</body>\n</html>")
				loseWrite(page, "/api/artifacts/", "PATCH", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				pressSave(t, page)
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				require.Contains(t, getArtifactBody(t, r, id), "mine")
			},
		},
		{
			name: "b landed source lists site in permissions",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "b8", "body": srcA})
				openEdit(t, page.page, appURL, id, "#source-panel", width)
				setBody(page, `<html><head><script src="https://new.example.com/x.js"></script></head><body>plain</body></html>`)
				loseWrite(page, "/api/artifacts/", "PATCH", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				pressSave(t, page)
				page.wait(`!!document.querySelector('[data-network-review-heading]')`)
				page.eval(`document.querySelector('[data-settings-row="security-panel"]').click()`)
				page.wait(`document.querySelector('#origin-awaiting')?.textContent.includes('new.example.com')`)
				art, err := r.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
				require.NoError(t, err)
				require.NotContains(t, art.NetworkAllowlist, "https://new.example.com")
			},
		},
		{
			name: "b landed look applies page theme",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "b9", "body": portableMarkedExportBody})
				openEdit(t, page.page, appURL, id, "#presentation-panel", width)
				page.wait(`!!document.querySelector('#artifact-themes input[value="grove"]')`)
				page.eval(`document.querySelector('#artifact-themes input[value="grove"]').click()`)
				loseWrite(page, "/api/artifacts/", "PATCH", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				pressSave(t, page)
				page.wait(`document.documentElement.dataset.galleryTheme === 'grove' && document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				require.Equal(t, "grove", getArtifactMetadata(t, r, id)["look"])
			},
		},
		{
			name: "b signed out during reconcile read",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "b10", "body": srcA})
				openEdit(t, page.page, appURL, id, "#source-panel", width)
				setBody(page, "<html><body>mine</body></html>")
				loseWrite(page, "/api/artifacts/", "PATCH", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				installFailOnce(page, "body=true", "GET", 401, `{"error":"unauthorized"}`)
				pressSave(t, page)
				page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("You're signed out")`)
				pressSave(t, page)
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				require.Contains(t, getArtifactBody(t, r, id), "mine")
			},
		},
		{
			name: "c home discard held read typing cannot replace",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "c1", "body": srcA})
				openEdit(t, page.page, appURL, id, "#home-screen", width)
				page.wait(`!document.querySelector('[data-home-editor-target="choices"]').hidden`)
				page.eval(`document.querySelector('[data-action="home-editor#writeJson"]').click()`)
				page.wait(`!document.querySelector('[data-home-editor-target="editorBody"]').hidden`)
				page.eval(`(() => { const t = document.getElementById('home-definition'); t.value = ` + jsQuote(strings.Replace(round5Definition, "Open items", "Juice items", 1)) + `; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
				page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
				loseWrite(page, "/home-widget", "PUT", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				page.eval(`document.querySelector('[data-home-editor-target="backToChoices"]').click()`)
				page.wait(`!document.querySelector('[data-home-editor-target="discardDraft"]').hidden`)
				installHoldProps(page, "/home-widget", "GET", false)
				page.eval(`document.querySelector('[data-home-editor-target="discardDraft"]').click()`)
				page.wait(`window.__held.length === 1`)
				require.True(t, page.evalBool(`document.querySelector('#home-screen').inert === true`), "the Home controls are held during the Discard read")
				page.eval(`document.querySelector('[data-action="home-editor#writeJson"]').click()`)
				_, _ = chromedp.Run(page.page, chromedp.SendKeys(chromedp.CSS("#home-definition"), "Tea"))
				page.eval(`window.__releaseHeld()`)
				page.wait(`document.querySelector('[data-home-editor-target="status"]')?.textContent.includes('Draft discarded')`)
				shown := page.evalString(`document.getElementById('home-definition').value`)
				require.NotContains(t, shown, "Tea", "typing attempted during the held read never lands")
				if landed {
					require.Contains(t, shown, "Juice items", "Discard shows what the server holds")
				} else {
					require.NotContains(t, shown, "Juice items")
				}
			},
		},
		{
			name: "c home discard failed read shows beside button",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				_ = landed
				id := createArtifact(t, r, map[string]any{"title": "c2", "body": srcA})
				openEdit(t, page.page, appURL, id, "#home-screen", width)
				page.wait(`!document.querySelector('[data-home-editor-target="choices"]').hidden`)
				page.eval(`document.querySelector('[data-action="home-editor#writeJson"]').click()`)
				page.wait(`!document.querySelector('[data-home-editor-target="editorBody"]').hidden`)
				page.eval(`(() => { const t = document.getElementById('home-definition'); t.value = ` + jsQuote(strings.Replace(round5Definition, "Open items", "Juice items", 1)) + `; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
				page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
				loseWrite(page, "/home-widget", "PUT", true)
				pressSave(t, page)
				waitLost(page, true)
				loseDone(page, true)
				page.eval(`document.querySelector('[data-home-editor-target="backToChoices"]').click()`)
				page.wait(`!document.querySelector('[data-home-editor-target="discardDraft"]').hidden`)
				installHoldProps(page, "/home-widget", "GET", true)
				page.eval(`document.querySelector('[data-home-editor-target="discardDraft"]').click()`)
				page.wait(`window.__held.length === 1`)
				page.eval(`window.__releaseHeld()`)
				page.wait(`!document.querySelector('[data-home-editor-target="discardStatus"]').hidden && document.querySelector('[data-home-editor-target="discardStatus"]').textContent.includes("Couldn't check the saved widget. Your draft is still here. Try Discard again.")`)
				require.Contains(t, page.evalString(`document.getElementById('home-definition').value`), "Juice items", "the draft is still here")
			},
		},
		{
			name: "c home save recovery read failure stops",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "c3", "body": srcA})
				putHomeWidget(t, r, id)
				openEdit(t, page.page, appURL, id, "#home-screen", width)
				page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
				editDefinition(page, "Open items", "Lost items")
				page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
				loseWrite(page, "/home-widget", "PUT", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				editDefinition(page, "Lost items", "Newer items")
				writes := writeCount(page, "/home-widget", "PUT")
				installFailOnce(page, "/home-widget", "GET", 503, `{"error":"held failure"}`)
				pressSave(t, page)
				page.wait(`document.querySelector('[data-home-editor-target="saveStatus"]').textContent.includes("Couldn't check the saved widget. Your edits are still here. Try again.") || document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't check the saved widget. Your edits are still here. Try again.")`)
				require.Equal(t, writes, writeCount(page, "/home-widget", "PUT"), "no PUT went out with the old revision")
				if landed {
					require.Contains(t, serverHomeBody(t, r, id), "Lost items")
				} else {
					require.Contains(t, serverHomeBody(t, r, id), "Open items")
				}
				pressSave(t, page)
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				require.Contains(t, serverHomeBody(t, r, id), "Newer items")
			},
		},
		{
			name: "c home header save with comparison open",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				_ = landed
				id := createArtifact(t, r, map[string]any{"title": "c4", "body": srcA})
				putHomeWidget(t, r, id)
				openEdit(t, page.page, appURL, id, "#home-screen", width)
				page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
				editDefinition(page, "Open items", "Mine items")
				page.wait(`!document.querySelector('[data-home-editor-target="save"]').disabled`)
				doc := doJSON(t, r, "GET", "/api/artifacts/"+id+"/home-widget", nil)
				var revs struct {
					HomeRevision   string `json:"home_widget_revision"`
					SourceRevision string `json:"source_revision"`
				}
				require.NoError(t, json.Unmarshal(doc.Body.Bytes(), &revs))
				put := doJSON(t, r, "PUT", "/api/artifacts/"+id+"/home-widget", map[string]any{
					"body":                          strings.Replace(round5Definition, "Open items", "Theirs items", 1),
					"expected_home_widget_revision": revs.HomeRevision, "expected_source_revision": revs.SourceRevision,
				})
				require.Equal(t, 200, put.Code, put.Body.String())
				pressSave(t, page)
				page.wait(`!document.querySelector('[data-home-editor-target="conflict"]').hidden`)
				pressSave(t, page)
				page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('Compare widget versions before saving.')`)
				require.NotContains(t, headerMessage(page), "Some changes were not saved")
			},
		},
		{
			// D3: a local Discard whose deciding read is still out must
			// hold the whole section operation, so a header Save waits
			// instead of writing underneath the discard.
			name: "d3 state discard held read blocks a header save write",
			body: srcA,
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int, landed bool) {
				id := createArtifact(t, r, map[string]any{"title": "d3", "body": srcA})
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"A"`}, true))
				openEdit(t, page.page, appURL, id, "#state-panel", width)
				page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
				setNote(page, "B")
				loseWrite(page, "/state", "PUT", landed)
				pressSave(t, page)
				waitLost(page, landed)
				loseDone(page, landed)
				// Hold only the next state GET (the Discard read); later GETs pass.
				page.eval(`(() => {
					window.__heldGet = [];
					const orig = window.fetch.bind(window);
					let held = false;
					window.fetch = (url, opts = {}) => {
						const u = String(url?.url ?? url);
						const m = (opts?.method || url?.method || 'GET').toUpperCase();
						if (!held && u.includes('/state') && m === 'GET') {
							held = true;
							return new Promise(resolve => window.__heldGet.push(() => resolve(orig(url, opts))));
						}
						return orig(url, opts);
					};
					window.__releaseGet = () => { for (const release of window.__heldGet.splice(0)) release(); };
				})()`)
				writes := totalWrites(page)
				page.eval(`document.querySelector('#state-cancel').click()`)
				page.wait(`window.__heldGet.length === 1`)
				pressSave(t, page)
				time.Sleep(time.Second)
				require.Equal(t, writes, totalWrites(page), "no write was sent while the Discard read was outstanding")
				page.eval(`window.__releaseGet()`)
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				require.Equal(t, writes, totalWrites(page), "Discard itself wrote nothing")
				want := `"A"`
				if landed {
					want = `"B"`
				}
				v, ok := serverNote(t, r, id)
				require.True(t, ok)
				require.Equal(t, want, v, "the server holds exactly what the lost write left")
			},
		},
	}
	for _, sc := range scenarios {
		for _, variant := range []struct {
			name   string
			landed bool
		}{{"landed", true}, {"never arrived", false}} {
			t.Run(sc.name+" "+variant.name, func(t *testing.T) {
				for _, width := range []int{320, 1280} {
					t.Run(fmt.Sprint(width), func(t *testing.T) {
						r, _ := newScopedTestRouter(t)
						tab, appURL := settingsTab(t, r)
						page := settingsPage{t, tab}
						sc.run(t, r, page, appURL, width, variant.landed)
					})
				}
			})
		}
	}
}

// Erase all is guarded by what this page last confirmed: a key
// another writer added since load survives, and an unanswered
// write is first decided by a read (never resent) — a third value
// refuses the erase and erases nothing.
func TestEraseAllGuardBrowser(t *testing.T) {
	const srcA = "<html><body>alpha</body></html>"
	cases := []struct {
		name string
		run  func(t *testing.T, r *Router, page settingsPage, appURL string, width int)
	}{
		{
			name: "other writer adds a key survives",
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int) {
				id := createArtifact(t, r, map[string]any{"title": "erase-guard", "body": srcA})
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"A"`}, true))
				openEdit(t, page.page, appURL, id, "#state-panel", width)
				page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"A"`, "theirs": `"keep"`}, true))
				page.eval(`window.confirm = () => true`)
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#state-erase"))))
				page.wait(`document.querySelector('#state-status').textContent.includes('changed elsewhere')`)
				state, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id)
				require.NoError(t, err)
				require.Equal(t, `"keep"`, state["theirs"], "their key survives an erase this page never confirmed")
				require.Equal(t, `"A"`, state["note"])
			},
		},
		{
			name: "lost answer then erase succeeds",
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int) {
				for _, landed := range []bool{true, false} {
					id := createArtifact(t, r, map[string]any{"title": "erase-lost", "body": srcA})
					require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"A"`}, true))
					openEdit(t, page.page, appURL, id, "#state-panel", width)
					page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
					setNote(page, "B")
					loseWrite(page, "/state", "PUT", landed)
					pressSave(t, page)
					waitLost(page, landed)
					loseDone(page, landed)
					page.eval(`window.confirm = () => true`)
					require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#state-erase"))))
					page.wait(`document.querySelector('#state-status').textContent.includes('erased')`)
					state, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id)
					require.NoError(t, err)
					require.Empty(t, state, "erase after a lost answer (landed=%t) erased everything", landed)
				}
			},
		},
		{
			name: "lost answer then other writer value refuses erase",
			run: func(t *testing.T, r *Router, page settingsPage, appURL string, width int) {
				id := createArtifact(t, r, map[string]any{"title": "erase-conflict", "body": srcA})
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"A"`}, true))
				openEdit(t, page.page, appURL, id, "#state-panel", width)
				page.wait(`document.querySelector('#state-add-btn:not([disabled])')`)
				setNote(page, "B")
				loseWrite(page, "/state", "PUT", true)
				pressSave(t, page)
				waitLost(page, true)
				require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"C"`}, true))
				page.eval(`window.confirm = () => true`)
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#state-erase"))))
				page.wait(`document.querySelector('#state-status').textContent.includes('changed elsewhere')`)
				state, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id)
				require.NoError(t, err)
				require.Equal(t, `"C"`, state["note"], "the conflict refused the erase; their value stands")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, width := range []int{320, 1280} {
				t.Run(fmt.Sprint(width), func(t *testing.T) {
					r, _ := newScopedTestRouter(t)
					tab, appURL := settingsTab(t, r)
					page := settingsPage{t, tab}
					tc.run(t, r, page, appURL, width)
				})
			}
		})
	}
}

// A failed Agents-privacy save is named Permissions, not the source.
func TestPrivateFailureNamedPermissionsBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Private fail", "body": "<html><body>hi</body></html>"})
	tab, appURL := settingsTab(t, r)
	page := settingsPage{t, tab}
	openEdit(t, tab, appURL, id, "#security-panel", 320)
	page.eval(`(() => { const s = document.getElementById('agent-state-select'); s.value = 'true'; s.dispatchEvent(new Event('change', { bubbles: true })); })()`)
	page.wait(`!document.querySelector('#save-button').disabled`)
	installGate(page, "/api/artifacts/", "PATCH", "now503")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't save Permissions")`)
}
