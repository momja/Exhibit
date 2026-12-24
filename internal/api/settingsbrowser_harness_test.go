package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

func settingsTab(t *testing.T, r *Router) (context.Context, string) {
	t.Helper()
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	app := serveInferenceBrowser(t, r, 0)
	return browserTab(t, browser), app.URL
}

type settingsPage struct {
	t    *testing.T
	page context.Context
}

func (p settingsPage) eval(js string) {
	p.t.Helper()
	require.NoError(p.t, chromedp.Do(p.page, chromedp.Evaluate[chromedp.Void](js)))
}

func (p settingsPage) wait(js string) {
	p.t.Helper()
	require.NoError(p.t, chromedp.Do(p.page, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(12*time.Second))), js)
}

func (p settingsPage) text(selector string) string {
	p.t.Helper()
	text, err := chromedp.Run(p.page, chromedp.Evaluate[string](`document.querySelector(`+jsQuote(selector)+`)?.textContent ?? ''`))
	require.NoError(p.t, err)
	return text
}

func jsQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

const round5Definition = `{"schema":1,"title":"Open items","empty":"No saved report",
	"bindings":{"count":{"key":"report.v1","type":"integer","path":["open"]}},
	"actions":{},"components":{"count":{"kind":"metric","value":"count","unit":"items"}},
	"layouts":{"small":["count"],"medium":["count"],"large":["count"],"extraLarge":["count"]}}`

func putHomeWidget(t *testing.T, r *Router, id string) {
	t.Helper()
	doc := doJSON(t, r, "GET", "/api/artifacts/"+id+"/home-widget", nil)
	require.Equal(t, 200, doc.Code, doc.Body.String())
	var revisions struct {
		HomeRevision   string `json:"home_widget_revision"`
		SourceRevision string `json:"source_revision"`
	}
	require.NoError(t, json.Unmarshal(doc.Body.Bytes(), &revisions))
	put := doJSON(t, r, "PUT", "/api/artifacts/"+id+"/home-widget", map[string]any{
		"body":                          round5Definition,
		"expected_home_widget_revision": revisions.HomeRevision,
		"expected_source_revision":      revisions.SourceRevision,
	})
	require.Equal(t, 200, put.Code, put.Body.String())
}

func serverHomeBody(t *testing.T, r *Router, id string) string {
	t.Helper()
	got := doJSON(t, r, "GET", "/api/artifacts/"+id+"/home-widget", nil)
	require.Equal(t, 200, got.Code, got.Body.String())
	var doc struct {
		Body string `json:"body"`
	}
	require.NoError(t, json.Unmarshal(got.Body.Bytes(), &doc))
	return doc.Body
}

// installRefreshMode fails or delays only the Actions policy refresh
// (the htmx GET of the edit-actions partial); everything else passes
// through to the real server.
func installRefreshMode(page settingsPage, mode string) {
	page.eval(`
		window.__refreshMode = ` + jsQuote(mode) + `;
		window.__refreshSeen = 0;
		const original = window.fetch.bind(window);
		window.fetch = (url, opts = {}) => {
			if (String(url).includes('/partials/edit-actions')) {
				window.__refreshSeen++;
				if (window.__refreshMode === 'abort') {
					return new Promise((_, reject) => setTimeout(() => reject(new TypeError('Failed to fetch')), 60));
				}
				if (window.__refreshMode === '503') {
					return Promise.resolve(new Response('<p>service unavailable</p>', { status: 503, headers: { 'Content-Type': 'text/html' } }));
				}
				if (window.__refreshMode === 'delayed') {
					return new Promise(resolve => setTimeout(() => resolve(original(url, opts)), 700));
				}
				if (window.__refreshMode === 'off') return original(url, opts);
			}
			return original(url, opts);
		};
	`)
}

func (p settingsPage) evalBool(js string) bool {
	p.t.Helper()
	v, err := chromedp.Run(p.page, chromedp.Evaluate[bool](js))
	require.NoError(p.t, err)
	return v
}

func getArtifactTitle(t *testing.T, r *Router, id string) string {
	t.Helper()
	a, err := r.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	return a.Title
}

func serverHomeCompatible(t *testing.T, r *Router, id string) bool {
	t.Helper()
	got := doJSON(t, r, "GET", "/api/artifacts/"+id+"/home-widget", nil)
	require.Equal(t, 200, got.Code, got.Body.String())
	var doc struct {
		Compatible bool `json:"compatible"`
	}
	require.NoError(t, json.Unmarshal(got.Body.Bytes(), &doc))
	return doc.Compatible
}

func containsBoth(t *testing.T, r *Router, id string) bool {
	t.Helper()
	return strings.Contains(getArtifactBody(t, r, id), "both v2") && strings.Contains(serverHomeBody(t, r, id), "Both items")
}

// installGate holds or fails matching fetches and counts every non-GET
// write. Modes: hold503 (release answers 503), hold200 (release passes
// through), holdAbort (release rejects like a dropped connection),
// now503 / nowAbort answer at once.
func installGate(page settingsPage, substr, method, mode string) {
	page.eval(`
		window.__writes = [];
		window.__gateSub = ` + jsQuote(substr) + `;
		window.__gateMethod = ` + jsQuote(method) + `;
		window.__gateMode = ` + jsQuote(mode) + `;
		const orig = window.fetch.bind(window);
		const fail503 = () => new Response(JSON.stringify({ error: 'held failure' }), { status: 503, headers: { 'Content-Type': 'application/json', 'X-Jigsmith-Error': 'true' } });
		window.fetch = (url, opts = {}) => {
			const u = String(url?.url ?? url);
			const m = (opts?.method || url?.method || 'GET').toUpperCase();
			if (m !== 'GET') window.__writes.push(m + ' ' + u);
			if (u.includes(window.__gateSub) && m === window.__gateMethod) {
				window.__gated = true;
				if (window.__gateMode === 'now503') return Promise.resolve(fail503());
				if (window.__gateMode === 'nowAbort') return Promise.reject(new TypeError('Failed to fetch'));
				return new Promise(resolve => {
					window.__releaseGate = () => {
						if (window.__gateMode === 'hold503') resolve(fail503());
						else if (window.__gateMode === 'holdAbort') resolve(Promise.reject(new TypeError('Failed to fetch')));
						else resolve(orig(url, opts));
					};
				});
			}
			return orig(url, opts);
		};
	`)
}

func writeCount(page settingsPage, substr, method string) int {
	page.t.Helper()
	n, err := chromedp.Run(page.page, chromedp.Evaluate[int](`window.__writes.filter(w => w.startsWith(`+jsQuote(method)+`) && w.includes(`+jsQuote(substr)+`)).length`))
	require.NoError(page.t, err)
	return n
}

func activeID(page settingsPage) string {
	page.t.Helper()
	s, err := chromedp.Run(page.page, chromedp.Evaluate[string](`document.activeElement?.id || document.activeElement?.dataset?.homeEditorTarget || document.activeElement?.dataset?.action || ''`))
	require.NoError(page.t, err)
	return s
}

func currentSection(page settingsPage) string {
	page.t.Helper()
	s, err := chromedp.Run(page.page, chromedp.Evaluate[string](`document.body.dataset.currentSettingsSection || ''`))
	require.NoError(page.t, err)
	return s
}

// typeTitle focuses the title field and types, as the owner moving to it
// mid-operation would.
func typeTitle(page settingsPage, text string) {
	page.eval(`(() => { const t = document.getElementById('title'); t.focus(); document.execCommand('insertText', false, ` + jsQuote(text) + `); })()`)
}

// typeMore types without touching focus: whatever completion left focused
// receives the text (or turns a Space into a button press).
func typeMore(page settingsPage, text string) {
	page.eval(`document.execCommand('insertText', false, ` + jsQuote(text) + `)`)
}

func titleValue(page settingsPage) string {
	page.t.Helper()
	s, err := chromedp.Run(page.page, chromedp.Evaluate[string](`document.getElementById('title').value`))
	require.NoError(page.t, err)
	return s
}

func goIndex(page settingsPage) {
	page.eval(`document.querySelector('.app-header-back')?.click()`)
	page.wait(`document.getElementById('title').checkVisibility()`)
}

// finishTyping asserts the shared completion contract, then types on.
func finishTyping(t *testing.T, page settingsPage, wantSection string) {
	t.Helper()
	require.Equal(t, "title", activeID(page), "focus stayed in Title")
	require.Equal(t, wantSection, currentSection(page), "section unchanged")
	typeMore(page, " word")
	require.Contains(t, titleValue(page), "Unfinished word")
}

func editDefinition(page settingsPage, from, to string) {
	page.eval(`(() => { const t = document.getElementById('home-definition'); t.value = t.value.replace(` + jsQuote(from) + `, ` + jsQuote(to) + `); t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
}

func homeRowValue(page settingsPage) string {
	return page.text(`[data-settings-row="home-screen"] .settings-nav-value`)
}

// installDropAfterCommit forwards matching requests to the server for
// real, then drops the answer in the page.
func installDropAfterCommit(page settingsPage, substr, method string) {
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
func installHoldAll(page settingsPage, substr, method string) {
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
func installFailOnce(page settingsPage, substr, method string, status int, body string) {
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
func installHoldProps(page settingsPage, substr, method string, failFirst bool) {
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
						resolve(new Response(JSON.stringify({ error: 'held failure' }), { status: 503, headers: { 'Content-Type': 'application/json', 'X-Jigsmith-Error': 'true' } }));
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
	req.Header.Set("X-Jigsmith-State-Match", "1")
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

func headerStatus(page settingsPage) string {
	return page.text(`[data-unsaved-changes-target="status"]`)
}

func headerMessage(page settingsPage) string {
	return page.text(`[data-unsaved-changes-target="saveMessageText"]`)
}

// loseWrite makes the next matching write lose its answer: landed
// forwards it for real and drops the response; never aborts it before
// the server sees it. A write log is installed either way so a later
// phase can prove it sent nothing.
func (p settingsPage) evalString(js string) string {
	p.t.Helper()
	v, err := chromedp.Run(p.page, chromedp.Evaluate[string](js))
	require.NoError(p.t, err)
	return v
}

func loseWrite(page settingsPage, substr, method string, landed bool) {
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

func loseDone(page settingsPage, landed bool) {
	page.t.Helper()
	if !landed {
		page.eval(`window.__gateSub = '__never__'`)
	}
}

func waitLost(page settingsPage, landed bool) {
	page.t.Helper()
	if landed {
		page.wait(`window.__dropped === 1`)
	} else {
		page.wait(`document.querySelector('[data-unsaved-changes-target="saveMessageText"]').textContent.includes("Couldn't reach Jigsmith")`)
	}
}

func totalWrites(page settingsPage) int {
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

func setBody(page settingsPage, body string) {
	page.t.Helper()
	page.eval(`(() => { const t = document.getElementById('body'); t.value = ` + jsQuote(body) + `; t.dispatchEvent(new Event('input', { bubbles: true })); })()`)
}

func setNote(page settingsPage, value string) {
	page.t.Helper()
	page.eval(`(() => { const i = document.querySelector('.state-row input'); i.value = ` + jsQuote(value) + `; i.dispatchEvent(new Event('input', { bubbles: true })); })()`)
}

func pressSave(t *testing.T, page settingsPage) {
	t.Helper()
	require.NoError(t, chromedp.Do(page.page, chromedp.Click(chromedp.CSS("#save-button"))))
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
