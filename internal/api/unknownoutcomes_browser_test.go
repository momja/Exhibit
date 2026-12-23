package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

	"github.com/momja/Exhibit/internal/store"
)

// Unknown outcomes, against real commits: each write below is forwarded
// to the server and only its answer is dropped in the page (or never
// sent), so what the server holds is the assertion — never just what
// the page claims. A lost answer may be settled only by asking the
// server again: nothing differing from base or submitted may read as
// Saved until that read, and a resend must never invent a conflict.

// installDropAfterCommit forwards matching requests to the server for
// real, then drops the answer in the page.
func installDropAfterCommit(page round4Page, substr, method string) {
	page.t.Helper()
	page.eval(`
		window.__gateSub = ` + jsQuote(substr) + `;
		window.__gateMethod = ` + jsQuote(method) + `;
		window.__dropped = 0;
		const orig = window.fetch.bind(window);
		window.fetch = async (url, opts = {}) => {
			const u = String(url?.url ?? url);
			const m = (opts?.method || url?.method || 'GET').toUpperCase();
			if (u.includes(window.__gateSub) && m === window.__gateMethod && window.__dropped === 0) {
				await orig(url, opts);
				window.__dropped++;
				throw new TypeError('Failed to fetch');
			}
			return orig(url, opts);
		};
	`)
}

// installHoldAll holds every matching request until released, then
// passes them all through (read-backs and policy refreshes).
func installHoldAll(page round4Page, substr, method string) {
	page.t.Helper()
	page.eval(`
		window.__holdSub = ` + jsQuote(substr) + `;
		window.__holdMethod = ` + jsQuote(method) + `;
		window.__held = [];
		const orig = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			const u = String(url?.url ?? url);
			const m = (opts?.method || url?.method || 'GET').toUpperCase();
			if (u.includes(window.__holdSub) && m === window.__holdMethod) {
				window.__gated = true;
				return new Promise(resolve => window.__held.push(() => resolve(orig(url, opts))));
			}
			return orig(url, opts);
		};
		window.__releaseAll = () => { for (const release of window.__held.splice(0)) release(); };
	`)
}

// installFailOnce answers the next matching request with the given
// status and body, then passes everything through. Failures are
// consumed one at a time so a later phase can run clean.
func installFailOnce(page round4Page, substr, method string, status int, body string) {
	page.t.Helper()
	page.eval(`(() => {
		window.__failOnce = { sub: ` + jsQuote(substr) + `, method: ` + jsQuote(method) + `, left: 1, status: ` + fmt.Sprint(status) + `, body: ` + jsQuote(body) + ` };
		const orig = window.fetch.bind(window);
		window.fetch = async (url, opts = {}) => {
			const u = String(url?.url ?? url);
			const m = (opts?.method || url?.method || 'GET').toUpperCase();
			const f = window.__failOnce;
			if (f && f.left > 0 && u.includes(f.sub) && m === f.method) {
				f.left--;
				return new Response(f.body, { status: f.status, headers: { 'Content-Type': 'application/json' } });
			}
			return orig(url, opts);
		};
	})()`)
}

// installHoldProps holds matching requests until __releaseHeld runs.
// A held request released while __holdFail is set answers 503 (and
// clears it); later ones pass through for real.
func installHoldProps(page round4Page, substr, method string, failFirst bool) {
	page.t.Helper()
	fail := "false"
	if failFirst {
		fail = "true"
	}
	page.eval(`(() => {
		window.__held = [];
		window.__holdFail = ` + fail + `;
		window.__holdSub = ` + jsQuote(substr) + `;
		window.__holdMethod = ` + jsQuote(method) + `;
		const orig = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			const u = String(url?.url ?? url);
			const m = (opts?.method || url?.method || 'GET').toUpperCase();
			if (u.includes(window.__holdSub) && m === window.__holdMethod) {
				return new Promise(resolve => window.__held.push(() => {
					if (window.__holdFail) {
						window.__holdFail = false;
						resolve(new Response(JSON.stringify({ error: 'held failure' }), { status: 503, headers: { 'Content-Type': 'application/json' } }));
					} else {
						resolve(orig(url, opts));
					}
				}));
			}
			return orig(url, opts);
		};
		window.__releaseHeld = () => { for (const release of window.__held.splice(0)) release(); };
	})()`)
}

func otherWriterNote(t *testing.T, r *Router, id, value string, expected *string) {
	t.Helper()
	var exp any
	if expected != nil {
		exp = map[string]any{"value": *expected}
	}
	body, err := json.Marshal(map[string]any{"key": "note", "value": value, "expected": exp, "write": "other-writer-" + value})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPut, "/api/artifacts/"+id+"/state", bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("X-Exhibit-State-Match", "1")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Contains(t, []int{http.StatusOK, http.StatusNoContent}, w.Code, w.Body.String())
}

func openEdit(t *testing.T, tab context.Context, appURL, id, hash string, width int) {
	t.Helper()
	height := 800
	if width == 320 {
		height = 640
	}
	require.NoError(t, chromedp.Do(tab, chromedp.EmulateViewport(int64(width), int64(height)),
		chromedp.Navigate(appURL+"/artifacts/"+id+"/edit"+hash)))
}

func headerStatus(page round4Page) string {
	return page.text(`[data-unsaved-changes-target="status"]`)
}

func headerMessage(page round4Page) string {
	return page.text(`[data-unsaved-changes-target="saveMessageText"]`)
}

func TestLostAnswerOutcomesBrowser(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T, r *Router, page round4Page, appURL string, width int)
	}{
		{
			name: "actions approve lost then untick",
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int) {
				id := createArtifact(t, r, map[string]any{"title": "Lost source", "body": "<html><body>before</body></html>"})
				openEdit(t, page.page, appURL, id, "#source-panel", width)
				page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><body>after landed</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
				installDropAfterCommit(page, "/api/artifacts/", "PATCH")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`window.__dropped === 1 && document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't reach Exhibit to save the source")`)
				require.Contains(t, getArtifactBody(t, r, id), "after landed")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				require.Contains(t, getArtifactBody(t, r, id), "after landed")
			},
		},
		{
			name: "source lost never sent",
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int) {
				id := createArtifact(t, r, map[string]any{"title": "Lost source ns", "body": "<html><body>before</body></html>"})
				openEdit(t, page.page, appURL, id, "#source-panel", width)
				page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><body>after resend</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
				installGate(page, "/api/artifacts/", "PATCH", "nowAbort")
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't reach Exhibit to save the source")`)
				require.Contains(t, getArtifactBody(t, r, id), "before")
				page.eval(`window.__gateSub = '__never__'`)
				require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				require.Contains(t, getArtifactBody(t, r, id), "after resend")
			},
		},
		{
			name: "source with new site lost landed offers review",
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int) {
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
					tab, appURL := round4Tab(t, r)
					page := round4Page{t, tab}
					tc.run(t, r, page, appURL, width)
				})
			}
		})
	}
}

// loseWrite makes the next matching write lose its answer: landed
// forwards it for real and drops the response; never aborts it before
// the server sees it. A write log is installed either way so a later
// phase can prove it sent nothing.
func (p round4Page) evalString(js string) string {
	p.t.Helper()
	v, err := chromedp.Run(p.page, chromedp.Evaluate[string](js))
	require.NoError(p.t, err)
	return v
}

func loseWrite(page round4Page, substr, method string, landed bool) {
	page.t.Helper()
	if landed {
		// One wrapper: log every write, forward the first matching
		// one for real, then drop its answer.
		page.eval(`
			window.__writes = [];
			window.__dropped = 0;
			const origLose = window.fetch.bind(window);
			window.fetch = async (url, opts = {}) => {
				const u = String(url?.url ?? url);
				const m = (opts?.method || url?.method || 'GET').toUpperCase();
				if (m !== 'GET') window.__writes.push(m + ' ' + u);
				if (u.includes(` + jsQuote(substr) + `) && m === ` + jsQuote(method) + ` && window.__dropped === 0) {
					await origLose(url, opts);
					window.__dropped++;
					throw new TypeError('Failed to fetch');
				}
				return origLose(url, opts);
			};
		`)
	} else {
		installGate(page, substr, method, "nowAbort")
	}
}

func loseDone(page round4Page, landed bool) {
	page.t.Helper()
	if !landed {
		page.eval(`window.__gateSub = '__never__'`)
	}
}

func waitLost(page round4Page, landed bool) {
	page.t.Helper()
	if landed {
		page.wait(`window.__dropped === 1`)
	} else {
		page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't reach Exhibit")`)
	}
}

func totalWrites(page round4Page) int {
	page.t.Helper()
	return writeCount(page, "/api/", "PUT") + writeCount(page, "/api/", "DELETE") + writeCount(page, "/api/", "PATCH")
}

func serverNote(t *testing.T, r *Router, id string) (string, bool) {
	t.Helper()
	state, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	v, ok := state["note"]
	return v, ok
}

func otherWriterSource(t *testing.T, r *Router, id, body string) {
	t.Helper()
	rev := getArtifactMetadata(t, r, id)["source_revision"]
	res := doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"body": body, "expected_source_revision": rev})
	require.Equal(t, 200, res.Code, res.Body.String())
}

func setBody(page round4Page, body string) {
	page.t.Helper()
	page.eval(`(() => { const t = document.getElementById('body'); t.value = ` + jsQuote(body) + `; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
}

func setNote(page round4Page, value string) {
	page.t.Helper()
	page.eval(`(() => { const i = document.querySelector('.state-row input'); i.value = ` + jsQuote(value) + `; i.dispatchEvent(new Event('input', { bubbles: true })); })()`)
}

func pressSave(t *testing.T, page round4Page) {
	t.Helper()
	require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
}

// Round 9's three rules, each against the server, at 320 and 1280,
// for a write that landed and one that never arrived: Discard never
// writes; Save reads first after a lost answer and then makes one
// ordinary save; a conflict stays a conflict until the owner reloads.
func TestLostAnswerThreeRulesBrowser(t *testing.T) {
	type scenario struct {
		name string
		body string // the source every scenario starts and shape-checks with
		run  func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool)
	}
	const srcA = "<html><body>alpha</body></html>"
	scenarios := []scenario{
		{
			name: "a delete lost discard writes nothing",
			body: srcA,
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
				page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saved'`)
				page.eval(`document.querySelector('#save-button')?.click()`)
				require.NoError(t, chromedp.Do(page.page, chromedp.Sleep(500*time.Millisecond)))
				require.Contains(t, getArtifactBody(t, r, id), "theirs", "their source survived both saves")
				require.Equal(t, true, getArtifactMetadata(t, r, id)["downloads_approved"])
			},
		},
		{
			name: "c source lost other writer refuses every save",
			body: srcA,
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
					page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't reach Exhibit to save permissions")`)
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int, landed bool) {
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
						tab, appURL := round4Tab(t, r)
						page := round4Page{t, tab}
						sc.run(t, r, page, appURL, width, variant.landed)
					})
				}
			})
		}
	}
}

// Round 10 A: access choices are tracked per control. Another
// writer's decision about a control this tab never touched is
// adopted on refresh, never reapplied; a control this tab did
// touch keeps its wanted value until the server agrees or the
// control disappears.
func accessPolicy(t *testing.T, r *Router, id string) store.ActionPolicy {
	t.Helper()
	policy, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	return policy
}

func otherWriterApproval(t *testing.T, r *Router, id string, modify bool, grants []string) {
	t.Helper()
	a, err := r.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	// A second tab submits against the generation it last read.
	current := accessPolicy(t, r, id)
	if grants == nil {
		grants = []string{}
	}
	res := doJSON(t, r, "PUT", "/api/artifacts/"+id+"/actions/approval", map[string]any{
		"source_revision": a.SourceRevision, "approval": current.Approval, "modify": modify, "grants": grants,
	})
	require.Equal(t, 204, res.Code, res.Body.String())
}

func TestAccessChoicesPerControlBrowser(t *testing.T) {
	grantBox := func(id string) string {
		return `#actions-panel input[name="grant"][value="` + id + `"]`
	}
	type scenario struct {
		name string
		run  func(t *testing.T, r *Router, page round4Page, appURL, id, grantID string, width int)
	}
	setup := func(t *testing.T, r *Router, page round4Page, appURL, id string, width int, modify bool, grants []string) {
		t.Helper()
		otherWriterApproval(t, r, id, modify, grants)
		openEdit(t, page.page, appURL, id, "#actions-panel", width)
		page.wait(`!!document.querySelector('#actions-panel input[name="modify"]')`)
	}
	tickModify := func(page round4Page) {
		page.eval(`document.querySelector('#actions-panel input[name="modify"]').click()`)
		page.wait(`document.querySelector('[data-settings-row="actions-panel"]').dataset.pending === '1'`)
	}
	titleEdit := func(page round4Page) {
		page.eval(`(() => { const t = document.getElementById('title'); t.value = 'Retitled'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	}
	saveAccess := func(t *testing.T, page round4Page) {
		t.Helper()
		require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS(`[data-action="action-settings#save"]`))))
	}
	waitAccessSaved := func(page round4Page) {
		page.wait(`document.querySelector('[data-action-settings-target="status"]').textContent === 'Access saved.'`)
	}
	scenarios := []scenario{
		{
			name: "revoke elsewhere untouched grant stays revoked",
			run: func(t *testing.T, r *Router, page round4Page, appURL, id, grantID string, width int) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL, id, grantID string, width int) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL, id, grantID string, width int) {
				setup(t, r, page, appURL, id, width, false, []string{grantID})
				tickModify(page)
				page.eval(`document.querySelector(` + jsQuote(grantBox(grantID)) + `).click()`)
				page.wait(`!document.querySelector(` + jsQuote(grantBox(grantID)) + `).checked`)
				otherWriterApproval(t, r, id, false, []string{})
				titleEdit(page)
				pressSave(t, page)
				page.wait(`document.querySelector('#actions-panel input[name="modify"]').checked && !document.querySelector(` + jsQuote(grantBox(grantID)) + `).checked`)
				saveAccess(t, page)
				waitAccessSaved(page)
				policy := accessPolicy(t, r, id)
				require.True(t, policy.Modify)
				require.Empty(t, policy.Grants)
			},
		},
		{
			name: "revoke elsewhere failed refresh then retry",
			run: func(t *testing.T, r *Router, page round4Page, appURL, id, grantID string, width int) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL, id, grantID string, width int) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL, id, grantID string, width int) {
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
					tab, appURL := round4Tab(t, r)
					page := round4Page{t, tab}
					sc.run(t, r, page, appURL, id, issued.Grant.ID, width)
				})
			}
		})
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
		run  func(t *testing.T, r *Router, page round4Page, appURL string, width int)
	}{
		{
			name: "other writer adds a key survives",
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int) {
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
			run: func(t *testing.T, r *Router, page round4Page, appURL string, width int) {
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
					tab, appURL := round4Tab(t, r)
					page := round4Page{t, tab}
					tc.run(t, r, page, appURL, width)
				})
			}
		})
	}
}

// A title-only save carries no body, so the server answers with no
// warnings and no footprint change. A site review still waiting
// from an earlier source save (warnings with an unchanged
// footprint) must survive it: only a save that concerned the
// source may replace the pending warnings.
func TestTitleSaveKeepsPendingSourceReviewBrowser(t *testing.T) {
	for _, width := range []int{320, 1280} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			r, _ := newScopedTestRouter(t)
			tab, appURL := round4Tab(t, r)
			page := round4Page{t, tab}
			body := `<html><body><script>fetch("https://corsproxy.io/?u=https://example.com")</script><p>v1</p></body></html>`
			id := createArtifact(t, r, map[string]any{"title": "warn", "body": body})
			openEdit(t, tab, appURL, id, "#source-panel", width)
			setBody(page, strings.Replace(body, "v1", "v2", 1))
			pressSave(t, page)
			page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('Review network access') && document.querySelector('#scan-result').style.display === 'block'`)
			page.eval(`(() => { const t = document.getElementById('title'); t.value = 'Retitled'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
			pressSave(t, page)
			page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes('Review network access') && document.querySelector('#scan-result').style.display === 'block'`)
			require.Contains(t, getArtifactBody(t, r, id), "<p>v2</p>", "the source save landed")
			require.Equal(t, "Retitled", getArtifactTitle(t, r, id), "the title-only save landed too")
		})
	}
}

// The read-back after a source save must not rebase a draft over
// another writer's widget: comparison is offered, and the other
// writer's widget stays on the server until Keep + Save.
func TestReadbackComparesOtherWritersWidgetBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Concurrent home", "body": "<html><body>water</body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	// Load the home editor first (its base), then save only the source
	// with the read-back held.
	openEdit(t, tab, appURL, id, "#home-screen", 320)
	page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
	page.eval(`document.querySelector('[data-settings-row="source-panel"]').click()`)
	page.wait(`!!document.getElementById('body')`)
	page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><body>water v2</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	installHoldAll(page, "/home-widget", "GET")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`window.__gated === true`)
	// While the read-back is held: type the Juice draft, then another
	// writer saves Coffee for real.
	page.eval(`document.querySelector('[data-settings-row="home-screen"]').click()`)
	page.wait(`!!document.querySelector('[data-home-editor-target="editorBody"]:not([hidden])')`)
	editDefinition(page, "Open items", "Juice items")
	doc := doJSON(t, r, "GET", "/api/artifacts/"+id+"/home-widget", nil)
	require.Equal(t, 200, doc.Code)
	var rev struct {
		HomeRevision   string `json:"home_widget_revision"`
		SourceRevision string `json:"source_revision"`
	}
	require.NoError(t, json.Unmarshal(doc.Body.Bytes(), &rev))
	coffee := strings.Replace(serverHomeBody(t, r, id), "Open items", "Coffee items", 1)
	put := doJSON(t, r, "PUT", "/api/artifacts/"+id+"/home-widget", map[string]any{
		"body": coffee, "expected_home_widget_revision": rev.HomeRevision, "expected_source_revision": rev.SourceRevision,
	})
	require.Equal(t, 200, put.Code, put.Body.String())
	page.eval(`window.__releaseAll()`)
	page.wait(`!document.querySelector('[data-home-editor-target="conflict"]').hidden`)
	juice, _ := chromedp.Run(tab, chromedp.Evaluate[string](`document.getElementById('home-definition')?.value || ''`))
	require.Contains(t, juice, "Juice items", "the draft survives word for word")
	require.Contains(t, serverHomeBody(t, r, id), "Coffee items", "the other writer's widget is still on the server")
	// Pressing Save must not silently overwrite it either.
	page.eval(`document.querySelector('[data-home-editor-target="save"]').click()`)
	require.NoError(t, chromedp.Do(tab, chromedp.Sleep(600*time.Millisecond)))
	require.Contains(t, serverHomeBody(t, r, id), "Coffee items")
}

// A held Home read-back belongs to the artifact save: the header stays
// Saving and Save and leave waits for it, then still leaves.
func TestHeldReadbackBlocksSavedAndLeaveBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Held readback", "body": "<html><body>s1</body></html>"})
	putHomeWidget(t, r, id)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	openEdit(t, tab, appURL, id, "#source-panel", 320)
	page.eval(`(() => { const t = document.getElementById('body'); t.value = '<html><body>s2</body></html>'; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	installHoldAll(page, "/home-widget", "GET")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`window.__gated === true`)
	page.wait(`document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Saving…'`)
	page.eval(`document.querySelector('.app-header-actions a')?.click()`)
	page.wait(`!!document.querySelector('dialog[open] [data-action="unsaved-changes#saveAndLeave"]')`)
	page.eval(`document.querySelector('[data-action="unsaved-changes#saveAndLeave"]').click()`)
	require.NoError(t, chromedp.Do(tab, chromedp.Sleep(1200*time.Millisecond)))
	require.True(t, page.evalBool(`location.pathname.includes('/edit')`), "Save and leave waits for the read-back")
	page.eval(`window.__releaseAll()`)
	require.Eventually(t, func() bool {
		path, err := chromedp.Run(tab, chromedp.Evaluate[string](`location.pathname`))
		return err == nil && !strings.Contains(path, "/edit")
	}, 12*time.Second, 200*time.Millisecond, "Save and leave departed after the read-back")
}

// A delayed policy refresh must land before the protection report,
// and discarding the protected draft withdraws the notice everywhere.
func TestDelayedPolicyRefreshThenDiscardBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	require.NoError(t, r.cfg.Store.ImportState(t.Context(), defaultOwnerID, id, map[string]string{"note": `"CONFIRMED"`}, true))
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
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

// A failed restore reports beside its own row, in view with the button.
func TestRestoreFailureBesideRowAt320Browser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Many versions", "body": "<html><body>v1</body></html>"})
	for i := 2; i <= 11; i++ {
		res := doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"body": fmt.Sprintf("<html><body>v%d</body></html>", i)})
		require.Equal(t, 200, res.Code, res.Body.String())
	}
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	openEdit(t, tab, appURL, id, "#versions-panel", 320)
	page.wait(`document.querySelectorAll('[data-action="restore"]').length >= 10`)
	page.eval(`window.confirm = () => true`)
	installGate(page, "/restore", "POST", "nowAbort")
	page.eval(`document.querySelector('[data-action="restore"]').click()`)
	page.wait(`!!document.querySelector('.versions-restore-failure')`)
	rects, err := chromedp.Run(tab, chromedp.Evaluate[string](`(() => {
		const note = document.querySelector('.versions-restore-failure').getBoundingClientRect();
		const btn = document.querySelector('[data-action="restore"]').getBoundingClientRect();
		return [Math.round(note.top), Math.round(note.bottom), Math.round(btn.top), Math.round(btn.bottom)].join(',');
	})()`))
	require.NoError(t, err)
	var top, bottom, btnTop, btnBottom int
	_, err = fmt.Sscanf(rects, "%d,%d,%d,%d", &top, &bottom, &btnTop, &btnBottom)
	require.NoError(t, err)
	require.GreaterOrEqual(t, top, 0)
	require.LessOrEqual(t, bottom, 640, "the failure is visible in the 320x640 viewport")
	require.GreaterOrEqual(t, top, btnTop-4, "the failure sits beside its button, not at the list end")
}

// A failed Agents-privacy save is named Permissions, not the source.
func TestPrivateFailureNamedPermissionsBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Private fail", "body": "<html><body>hi</body></html>"})
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
	openEdit(t, tab, appURL, id, "#security-panel", 320)
	page.eval(`(() => { const s = document.getElementById('agent-state-select'); s.value = 'true'; s.dispatchEvent(new Event('change', { bubbles: true })); })()`)
	page.wait(`!document.querySelector('#save-button').disabled`)
	installGate(page, "/api/artifacts/", "PATCH", "now503")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS("#save-button"))))
	page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't save Permissions")`)
}

// A policy refresh held past the 10s timeout is aborted for real and
// offers Retry; the late answer lands nothing and repeats nothing.
func TestPolicyRefreshTimeoutAbortsBrowser(t *testing.T) {
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	tab, appURL := round4Tab(t, r)
	page := round4Page{t, tab}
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

// A running theme job outranks "Not supported" in the index row from
// the moment it starts.
func TestRunningThemeJobInIndexRowBrowser(t *testing.T) {
	h := newPiHarness(t)
	app := httptest.NewServer(h.router)
	t.Cleanup(app.Close)
	id := createArtifact(t, h.router, map[string]any{"title": "Reading list", "body": "<html><body><h1>Reading list</h1></body></html>"})
	b := newModalBrowser(t, 390)
	b.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "/edit#presentation-panel"))
	b.wait(`!document.querySelector('#presentation-panel').hidden`)
	b.check(`document.querySelector('#presentation-summary-text').textContent.includes('Not supported')`)
	b.run(chromedp.Click(chromedp.CSS("[data-theme-update-target=button]")))
	b.wait(`document.querySelector('[data-theme-update-target=button]:disabled') && document.querySelector('#presentation-summary-text').textContent.includes('Adding theme support')`)
	// The mock agent session is still running in the background and
	// writes under the harness TempDirs: stop it with the agent
	// tests' closeAndWait helper, then wait for its scratch
	// directory to go too (the registry clears before removal
	// finishes) before the test ends and TempDir cleanup runs.
	if s := h.router.cfg.Agent.RunningThemeUpdate(defaultOwnerID, id); s != nil {
		closeAndWait(t, h.router, s.ID)
	}
	require.Eventually(t, func() bool {
		entries, err := os.ReadDir(h.workRoot)
		if err != nil {
			return false
		}
		for _, e := range entries {
			if e.IsDir() && e.Name() != "prompts" {
				return false
			}
		}
		return true
	}, 30*time.Second, 100*time.Millisecond, "the agent session scratch directory is removed before TempDir cleanup")
}
