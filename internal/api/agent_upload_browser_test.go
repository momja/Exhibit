package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/dom"
	cdppage "github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/agentscope"
	"github.com/momja/Exhibit/internal/chromium"
	"github.com/momja/Exhibit/internal/chromium/chromiumtest"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/mockllm"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Private conversation attachments through the real Modify page, real Pi
// runtime, local mock provider and real HTTP handlers (Exh-b81t).

type attachmentBrowser struct {
	t   *testing.T
	ctx context.Context
}

func (b attachmentBrowser) run(actions ...chromedp.Action[chromedp.Void]) {
	b.t.Helper()
	require.NoError(b.t, chromedp.Do(b.ctx, actions...))
}

func (b attachmentBrowser) wait(js string) {
	b.t.Helper()
	if err := chromedp.Do(b.ctx, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(25*time.Second))); err != nil {
		state, _ := chromedp.Run(context.WithoutCancel(b.ctx), chromedp.Evaluate[string](`JSON.stringify({
			url: location.href,
			mode: {...document.querySelector('#modify-mode')?.dataset},
			status: document.querySelector('#modify-draft-status')?.textContent,
			replyStatus: document.querySelector('#modify-reply-status')?.textContent,
			notice: document.querySelector('#modify-notice')?.textContent,
			history: document.querySelector('#history')?.innerText?.slice(0, 400),
			messages: [...document.querySelectorAll('#messages > *')].map(n => n.textContent.slice(0, 120)),
			files: [...document.querySelectorAll('#modify-attachments, #modify-reply-attachments')].map(n => ({hidden: n.hidden, text: n.innerText})),
			thumbs: [...document.querySelectorAll('#messages .modify-attachment-thumb')].map(i => ({src: i.src, complete: i.complete, w: i.naturalWidth, h: i.naturalHeight, parent: i.parentElement?.outerHTML?.slice(0,200)})),
			active: [...document.querySelectorAll('#modify-active-attachments > *')].map(n => n.outerHTML.slice(0,200)),
			replyActive: [...document.querySelectorAll('#modify-reply-active-attachments > *')].map(n => n.outerHTML.slice(0,200)),
		})`))
		b.t.Fatalf("waiting for %s: %v\nstate: %s", js, err, state)
	}
}

func (b attachmentBrowser) eval(js string) {
	b.t.Helper()
	b.run(chromedp.Evaluate[chromedp.Void](js))
}

func (b attachmentBrowser) bool(js string) bool {
	b.t.Helper()
	value, err := chromedp.Run(b.ctx, chromedp.Evaluate[bool](js))
	require.NoError(b.t, err)
	return value
}

func (b attachmentBrowser) string(js string) string {
	b.t.Helper()
	value, err := chromedp.Run(b.ctx, chromedp.Evaluate[string](js))
	require.NoError(b.t, err)
	return value
}

func (b attachmentBrowser) viewport(width, height int64) {
	b.t.Helper()
	b.run(chromedp.EmulateViewport(width, height))
	b.stable()
}

func (b attachmentBrowser) stable() {
	b.t.Helper()
	b.wait(`document.fonts?.status === 'loaded' && !document.activeViewTransition && !document.getAnimations().some(a => a.effect?.getTiming().iterations !== Infinity && a.playState === 'running')`)
}

func (b attachmentBrowser) capture(name string) {
	b.t.Helper()
	dir := os.Getenv("EXHIBIT_REVIEW_DIR")
	if dir == "" {
		return
	}
	b.stable()
	require.NoError(b.t, os.MkdirAll(dir, 0755))
	shot, err := chromedp.Run(b.ctx, chromedp.CaptureScreenshot())
	require.NoError(b.t, err)
	require.NoError(b.t, os.WriteFile(filepath.Join(dir, name+".png"), shot, 0644))
}

func (b attachmentBrowser) chooseFiles(buttonSelector string, paths []string) {
	b.t.Helper()
	b.stable()
	_, err := chromedp.Call(b.ctx, cdppage.SetInterceptFileChooserDialog, cdppage.SetInterceptFileChooserDialogParams{Enabled: true})
	require.NoError(b.t, err)
	chooser, err := chromedp.Run(b.ctx, chromedp.WaitEvent(cdppage.FileChooserOpened, nil,
		chromedp.Click(chromedp.CSS(buttonSelector))))
	require.NoError(b.t, err)
	require.NotZero(b.t, chooser.BackendNodeID)
	_, err = chromedp.Call(b.ctx, dom.SetFileInputFiles, dom.SetFileInputFilesParams{
		Files: paths, BackendNodeID: chooser.BackendNodeID,
	})
	require.NoError(b.t, err)
}

func (b attachmentBrowser) submit(text, field, form string, click string) {
	b.t.Helper()
	b.eval(fmt.Sprintf(`(() => {
		const field = document.querySelector(%q);
		field.value = %q;
		field.dispatchEvent(new Event('input', {bubbles: true}));
		document.querySelector(%q).requestSubmit();
	})()`, field, text, form))
}

// assertAttachmentSurfaceLayout checks the picker is visible and clickable and
// every attachment chip is on screen, in its own container, and not covered by
// another element at its centre.
func (b attachmentBrowser) assertAttachmentSurfaceLayout(surface string) {
	b.t.Helper()
	b.assertAttachmentSurfaceLayoutChips(surface, true)
}

func (b attachmentBrowser) assertAttachmentSurfaceLayoutChips(surface string, wantChips bool) {
	b.t.Helper()
	config := map[string]string{
		"artifact":     `{ picker: '#modify-attach', chips: '#modify-draft-attachments .modify-draft-file, #modify-active-attachments .modify-active-attachment', bar: '#modify-attachments' }`,
		"conversation": `{ picker: '#modify-reply-attach', chips: '#modify-reply-draft-attachments .modify-draft-file, #modify-reply-active-attachments .modify-active-attachment', bar: '#modify-reply-attachments' }`,
	}[surface]
	require.NotEmpty(b.t, config)
	js := fmt.Sprintf(`(() => {
		const cfg = %s;
		const surfaceName = %q;
		const picker = document.querySelector(cfg.picker);
		const bar = document.querySelector(cfg.bar);
		const errors = [];
		const describe = el => ({ tag: el.tagName, id: el.id, cls: el.className, rect: el.getBoundingClientRect().toJSON(), hidden: el.hidden, disabled: el.disabled });
		const hit = (el, label) => {
			const r = el.getBoundingClientRect();
			if (el.hidden || el.disabled || getComputedStyle(el).display === 'none') { errors.push(label + ' hidden/disabled: ' + JSON.stringify(describe(el))); return; }
			if (r.width < 1 || r.height < 1 || r.left < -0.5 || r.top < -0.5 || r.right > innerWidth + 0.5 || r.bottom > innerHeight + 0.5) {
				errors.push(label + ' out of viewport: ' + JSON.stringify(describe(el))); return;
			}
			const x = r.left + r.width / 2, y = r.top + r.height / 2;
			const at = document.elementFromPoint(x, y);
			if (!at || !(at === el || el.contains(at))) errors.push(label + ' covered at ' + x + ',' + y + ' by ' + (at ? at.outerHTML.slice(0, 160) : 'none') + ' el=' + JSON.stringify(describe(el)));
		};
		if (!picker) errors.push('missing picker ' + cfg.picker);
		else hit(picker, 'picker ' + surfaceName);
		const chips = [...document.querySelectorAll(cfg.chips)].filter(el => el.getClientRects().length);
		if (%t && !chips.length) errors.push('no visible attachment chips on ' + surfaceName);
		for (const chip of chips) hit(chip, 'chip ' + surfaceName + ' ' + chip.textContent.trim());
		if (bar && bar.getClientRects().length) {
			const r = bar.getBoundingClientRect();
			if (r.left < -0.5 || r.right > innerWidth + 0.5 || r.bottom > innerHeight + 0.5) errors.push('attachment bar out of viewport: ' + JSON.stringify(r));
		}
		return JSON.stringify({ ok: errors.length === 0, errors, chips: chips.map(chip => ({ text: chip.textContent.trim(), rect: chip.getBoundingClientRect().toJSON() })) });
	})()`, config, surface, wantChips)
	raw := b.string(js)
	var result struct {
		OK     bool     `json:"ok"`
		Errors []string `json:"errors"`
	}
	require.NoError(b.t, json.Unmarshal([]byte(raw), &result))
	require.True(b.t, result.OK, "%s/%s layout: %s", surface, b.string("String(innerWidth)"), strings.Join(result.Errors, "; "))
}

// assertAttachmentDisclosure checks the pre-send explanation is visible on the
// given composer surface within the viewport.
func (b attachmentBrowser) assertAttachmentDisclosure(surface string) {
	b.t.Helper()
	selector := map[string]string{
		"artifact":     "#modify-attachments-disclosure",
		"conversation": "#modify-reply-attachments-disclosure",
	}[surface]
	require.NotEmpty(b.t, selector)
	raw := b.string(fmt.Sprintf(`(() => {
		const el = document.querySelector(%q);
		if (!el) return JSON.stringify({ ok: false, why: 'missing' });
		const style = getComputedStyle(el);
		const r = el.getBoundingClientRect();
		const visible = !el.hidden && style.display !== 'none' && style.visibility !== 'hidden' && r.width > 0 && r.height > 0;
		const inViewport = r.left >= -0.5 && r.right <= innerWidth + 0.5 && r.top >= -0.5 && r.bottom <= innerHeight + 0.5;
		const text = el.textContent.replace(/\s+/g, ' ').trim();
		const saysPrivate = text.includes('Private mode') && text.includes('AI provider');
		const saysOutputAndCharges = text.includes('output') && text.includes('charges');
		return JSON.stringify({ ok: visible && inViewport && saysPrivate && saysOutputAndCharges, visible, inViewport, text, r: r.toJSON() });
	})()`, selector))
	var result struct {
		OK bool `json:"ok"`
	}
	require.NoError(b.t, json.Unmarshal([]byte(raw), &result))
	require.True(b.t, result.OK, "%s/%s disclosure: %s", surface, b.string("String(innerWidth)"), raw)
}

func (h *piHarness) recordedTurns() []string {
	h.llm.mu.Lock()
	defer h.llm.mu.Unlock()
	out := make([]string, 0, len(h.llm.turns))
	for _, turn := range h.llm.turns {
		raw, _ := json.Marshal(turn)
		out = append(out, string(raw))
	}
	return out
}

func (h *piHarness) recordedTurnCount() int {
	h.llm.mu.Lock()
	defer h.llm.mu.Unlock()
	return len(h.llm.turns)
}

func (h *piHarness) assertTurnRequests(t *testing.T, from, to int, imageBase64, csvMarker string, imageCount, markerCount int) {
	t.Helper()
	rec := h.llm
	rec.mu.Lock()
	defer rec.mu.Unlock()
	require.GreaterOrEqual(t, len(rec.turns), to)
	for i := from; i < to; i++ {
		raw, _ := json.Marshal(rec.turns[i])
		body := string(raw)
		assert.Equal(t, imageCount, strings.Count(body, imageBase64), "provider request %d image occurrence", i)
		assert.Equal(t, markerCount, strings.Count(body, csvMarker), "provider request %d text marker occurrence", i)
		for _, message := range rec.turns[i] {
			text := messageText(message.Content)
			switch message.Role {
			case "system":
				assert.NotContains(t, text, imageBase64)
				assert.NotContains(t, text, csvMarker)
				assert.NotContains(t, text, "rows.csv")
			case "user":
				assert.NotContains(t, text, csvMarker)
				assert.NotContains(t, text, "rows.csv")
			}
		}
	}
}

func attachmentTestFiles(t *testing.T) (pngPath, csvPath string, pngData []byte) {
	t.Helper()
	dir := t.TempDir()
	pngData = agentUploadTestPNG(t, 12, 12)
	pngPath = filepath.Join(dir, "shot.png")
	require.NoError(t, os.WriteFile(pngPath, pngData, 0600))
	csvPath = filepath.Join(dir, "rows.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte("name,value\nlayout,1\nCSV_FIRST_MARKER\n"), 0600))
	return pngPath, csvPath, pngData
}

func TestModifyAttachmentsEndToEndBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	h := newPiHarness(t)
	ro := h.router
	ro.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, ro, map[string]any{"title": "Attachments", "body": counterBody})

	app := httptest.NewServer(ro)
	renderMux := http.NewServeMux()
	render := httptest.NewServer(renderMux)
	ro.cfg.AppOrigin, ro.cfg.RenderOrigin = app.URL, render.URL
	renderMux.Handle("/", ro.RenderHandler(testRenderStore(ro)))
	t.Cleanup(func() { app.CloseClientConnections(); app.Close(); render.Close() })

	pngPath, csvPath, _ := attachmentTestFiles(t)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	page := attachmentBrowser{t, ctx}

	sessionID := func() string {
		return page.string(`new URLSearchParams(location.search).get('saved_session') || new URLSearchParams(location.search).get('conversation') || ''`)
	}
	waitTurns := func(n int) {
		t.Helper()
		require.Eventually(t, func() bool {
			turns, err := ro.cfg.Store.ListAttachmentTurns(context.Background(), defaultOwnerID, id, sessionID())
			return err == nil && len(turns) == n
		}, 20*time.Second, 50*time.Millisecond, "saved attachment turn %d", n)
	}
	waitUserRows := func(n int) {
		t.Helper()
		page.wait(fmt.Sprintf(`document.querySelectorAll('#messages .modify-message-user').length === %d && document.querySelector('#modify-mode').dataset.run === 'idle'`, n))
	}

	page.run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"))
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify' && document.querySelector('#modify-mode')?.dataset.attachmentsEnabled === 'true'`)
	page.stable()
	page.assertAttachmentSurfaceLayoutChips("artifact", false)

	// Pick the PNG and CSV through the real file chooser, from the compact
	// composer's visible picker.
	page.eval(`(() => {
		const field = document.querySelector('#modify-request');
		field.value = 'Summarize these references';
		field.dispatchEvent(new Event('input', {bubbles: true}));
	})()`)
	page.chooseFiles("#modify-attach", []string{pngPath, csvPath})
	page.wait(`document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 2`)
	assert.True(t, page.bool(`!!document.querySelector('#modify-draft-attachments .modify-draft-thumb')`))
	assert.Contains(t, page.string(`document.querySelector('#modify-draft-attachments').innerText`), "rows.csv")
	page.assertAttachmentSurfaceLayout("artifact")
	page.assertAttachmentDisclosure("artifact")
	page.capture("01-390-composer-files")

	firstRequestStart := h.recordedTurnCount()
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`new URLSearchParams(location.search).has('saved_session')`)
	sid := sessionID()
	require.NotEmpty(t, sid)
	t.Cleanup(func() { ro.cfg.Agent.Close(defaultOwnerID, sid) })
	waitUserRows(1)
	waitTurns(1)
	page.wait(`document.querySelectorAll('#messages .modify-message-user [data-attachment-item]').length === 2 &&
		document.querySelectorAll('#modify-active-attachments .modify-active-attachment').length === 2`)
	firstRequestEnd := h.recordedTurnCount()
	require.Greater(t, firstRequestEnd, firstRequestStart)

	rows, err := ro.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, id, sid)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	byName := map[string]string{}
	for _, row := range rows {
		attachmentPath := "/api/artifacts/" + id + "/transcripts/" + sid + "/attachments/" + row.ID
		w := doJSON(t, ro, http.MethodGet, attachmentPath, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		byName[row.Name] = base64.StdEncoding.EncodeToString(w.Body.Bytes())
	}
	imageBase64, csvMarker := byName["shot.png"], "CSV_FIRST_MARKER"
	require.NotEmpty(t, imageBase64)
	h.assertTurnRequests(t, firstRequestStart, firstRequestEnd, imageBase64, csvMarker, 1, 1)

	// Open the conversation: the accepted user row keeps its previews and
	// named chips, and the follow-up reply carries the active set plus its own
	// visible picker.
	page.run(chromedp.Click(chromedp.CSS("#modify-grabber")))
	page.wait(`document.querySelector('#modify-mode').dataset.surface === 'conversation'`)
	page.wait(`(() => {
		const thumb = document.querySelector('#messages .modify-message-user .modify-attachment-thumb');
		return !!thumb && thumb.complete && thumb.naturalWidth > 0;
	})()`)
	page.stable()
	page.assertAttachmentSurfaceLayout("conversation")
	page.assertAttachmentDisclosure("conversation")
	page.capture("02-390-conversation-accepted")

	// A plain follow-up inherits the live set through multipart omission.
	secondRequestStart := h.recordedTurnCount()
	page.submit("Make the button green", "#modify-reply-text", "#modify-reply", "")
	waitUserRows(2)
	waitTurns(2)
	require.Eventually(t, func() bool {
		return page.bool(`(() => {
			const users = document.querySelectorAll('#messages .modify-message-user');
			const second = users[1];
			const first = users[0];
			return users.length === 2 && second?.querySelector('.modify-attachments.is-inherited') &&
				second.textContent.includes('shot.png') && second.textContent.includes('rows.csv') &&
				!!first?.querySelector('.modify-attachment-thumb') &&
				document.querySelectorAll('#modify-reply-active-attachments .modify-active-attachment').length === 2;
		})()`)
	}, 10*time.Second, 50*time.Millisecond)
	secondRequestEnd := h.recordedTurnCount()
	require.Greater(t, secondRequestEnd, secondRequestStart)
	h.assertTurnRequests(t, secondRequestStart, secondRequestEnd, imageBase64, csvMarker, 1, 1)
	page.assertAttachmentSurfaceLayout("conversation")
	page.capture("03-390-inherited-followup")

	// Reloading recovers the active set and transcript without resubmitting
	// files to the provider.
	reloadStart := h.recordedTurnCount()
	_, err = chromedp.RunResponse(ctx, chromedp.Reload())
	require.NoError(t, err)
	page.wait(`document.querySelector('#modify-mode')?.dataset.attachmentsEnabled === 'true'`)
	page.wait(`document.querySelectorAll('#messages .modify-message-user').length === 2 && document.querySelectorAll('#modify-reply-active-attachments .modify-active-attachment').length === 2`)
	assert.False(t, page.bool(`!!document.querySelector('#messages .modify-message-user .modify-attachment-thumb')`),
		"an off-screen preview waits until it approaches the viewport")
	page.eval(`document.querySelector('#messages .modify-message-user [data-attachment-item]')?.scrollIntoView({ block: 'center' })`)
	page.wait(`(() => { const img = document.querySelector('#messages .modify-message-user .modify-attachment-thumb'); return !!img && img.complete && img.naturalWidth > 0; })()`)
	page.stable()
	assert.Equal(t, reloadStart, h.recordedTurnCount(), "reload/reconnect makes no provider call and resubmits no files")
	page.assertAttachmentSurfaceLayout("conversation")
	page.capture("04-390-reloaded")

	// Desktop and 320px widths keep the picker and chips visible on both
	// composer surfaces.
	page.viewport(1280, 800)
	page.assertAttachmentSurfaceLayout("conversation")
	page.assertAttachmentDisclosure("conversation")
	page.capture("05-1280-conversation-active")
	page.run(chromedp.KeyEvent(kb.Escape))
	page.wait(`document.querySelector('#modify-mode').dataset.surface === 'artifact'`)
	page.stable()
	page.assertAttachmentSurfaceLayout("artifact")
	page.assertAttachmentDisclosure("artifact")
	page.capture("06-1280-composer-active")
	page.run(chromedp.Click(chromedp.CSS("#modify-conversation-open")))
	page.wait(`document.querySelector('#modify-mode').dataset.surface === 'conversation'`)

	page.viewport(320, 640)
	page.assertAttachmentSurfaceLayout("conversation")
	page.assertAttachmentDisclosure("conversation")
	page.capture("07-320-conversation-active")
	page.run(chromedp.KeyEvent(kb.Escape))
	page.wait(`document.querySelector('#modify-mode').dataset.surface === 'artifact'`)
	page.stable()
	page.assertAttachmentSurfaceLayout("artifact")
	page.assertAttachmentDisclosure("artifact")
	page.capture("08-320-composer-active")

	// Back at a phone width, clearing the inherited set sends an explicit empty
	// selection and the next provider turn carries no files.
	page.viewport(390, 844)
	page.run(chromedp.Click(chromedp.CSS("#modify-grabber")))
	page.wait(`document.querySelector('#modify-mode').dataset.surface === 'conversation'`)
	page.run(chromedp.Click(chromedp.CSS("#modify-reply-clear-attachments")))
	page.wait(`document.querySelector('#modify-reply-attachments-empty') && !document.querySelector('#modify-reply-attachments-empty').hidden`)
	page.assertAttachmentDisclosure("conversation")
	clearRequestStart := h.recordedTurnCount()
	page.submit("Now ignore the files", "#modify-reply-text", "#modify-reply", "")
	waitUserRows(3)
	waitTurns(3)
	clearRequestEnd := h.recordedTurnCount()
	require.Greater(t, clearRequestEnd, clearRequestStart)
	h.assertTurnRequests(t, clearRequestStart, clearRequestEnd, imageBase64, csvMarker, 0, 0)
	require.Eventually(t, func() bool {
		return page.bool(`document.querySelectorAll('#modify-reply-active-attachments .modify-active-attachment').length === 0 && document.querySelectorAll('#messages .modify-message-user').length === 3`)
	}, 10*time.Second, 50*time.Millisecond)
	page.capture("09-390-cleared")

	// Close the process. History still shows every turn with its own files,
	// lazily fetched for the owner, and browsing it makes no provider call.
	closeAndWait(t, ro, sid)
	historyStart := h.recordedTurnCount()
	_, err = chromedp.RunResponse(ctx, chromedp.Reload())
	require.NoError(t, err)
	page.wait(`new URLSearchParams(location.search).get('conversation') === ` + fmt.Sprintf("%q", sid) +
		` && document.querySelector('#history-view')?.dataset.historyView === 'transcript'`)
	page.wait(`document.querySelectorAll('#history-messages .msg.user').length === 3`)
	page.eval(`document.querySelector('#history-messages [data-attachment-item]')?.scrollIntoView({ block: 'center' })`)
	page.wait(`(() => {
		const img = document.querySelector('#history-messages .modify-attachment-thumb');
		return !!img && img.complete && img.naturalWidth > 0;
	})()`)
	require.Eventually(t, func() bool {
		return page.bool(`(() => {
			const rows = [...document.querySelectorAll('#history-messages .msg.user')];
			return rows.length === 3 &&
				rows[0].querySelectorAll('[data-attachment-item]').length === 2 &&
				rows[1].querySelector('.modify-attachments.is-inherited') &&
				rows[1].textContent.includes('rows.csv') &&
				rows[2].querySelectorAll('[data-attachment-item]').length === 0 &&
				rows[2].querySelector('[data-attachments]') &&
				document.querySelectorAll('#resume-card [data-reuse-attachment]').length === 0 &&
				!document.querySelector('#resume-card .history-reuse');
		})()`)
	}, 10*time.Second, 50*time.Millisecond)
	page.stable()
	assert.Equal(t, historyStart, h.recordedTurnCount(), "reading History makes no provider request")
	page.capture("10-390-history")

	// Explicit reuse on cold resume: choose only the CSV, continue, and the
	// resumed process starts with no active files but sends the chosen one.
	csvChoice := page.string(`(() => {
		const item = [...document.querySelectorAll('#history-messages [data-attachment-item]')].find(el => el.textContent.includes('rows.csv'));
		return item ? item.dataset.attachmentId : '';
	})()`)
	require.NotEmpty(t, csvChoice)
	page.eval(fmt.Sprintf(`document.querySelector('#history-messages [data-attachment-item][data-attachment-id="%s"] [data-attachment-use]').click()`, csvChoice))
	page.wait(`document.querySelector('#history-messages [data-attachment-item][data-attachment-id="` + csvChoice + `"] [data-attachment-use]')?.getAttribute('aria-pressed') === 'true'`)
	page.eval(`document.querySelector('#resume-card [data-resume][data-rollback="0"]').click()`)
	page.wait(`document.querySelector('#modify-mode').dataset.surface === 'conversation' && !document.querySelector('#modify-mode').dataset.modifyReadingHistory`)
	page.wait(`document.querySelectorAll('#modify-reply-active-attachments .modify-active-attachment').length === 1 && document.querySelector('#modify-reply-active-attachments').textContent.includes('rows.csv')`)
	page.stable()
	page.capture("11-390-cold-resume-reuse")

	reuseRequestStart := h.recordedTurnCount()
	page.submit("Use the CSV again", "#modify-reply-text", "#modify-reply", "")
	waitTurns(4)
	require.Eventually(t, func() bool {
		return page.bool(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelectorAll('#messages .modify-message-user, #messages .msg.user').length === 4`)
	}, 20*time.Second, 50*time.Millisecond)
	reuseRequestEnd := h.recordedTurnCount()
	require.Greater(t, reuseRequestEnd, reuseRequestStart)
	h.assertTurnRequests(t, reuseRequestStart, reuseRequestEnd, imageBase64, csvMarker, 0, 1)
	page.capture("12-390-cold-resume-reuse-sent")

	// Removal from History confirms, tombstones the file across uses, and
	// deletes its bytes while leaving the saved row as an unavailable marker.
	imageID := ""
	for _, row := range rows {
		if row.Name == "shot.png" {
			imageID = row.ID
		}
	}
	require.NotEmpty(t, imageID)
	page.eval(`window.confirm = () => true`)
	page.run(chromedp.Click(chromedp.CSS("#modify-history-open")))
	page.wait(`document.querySelector('#history-view')?.dataset.historyView === 'list'`)
	page.eval(fmt.Sprintf(`document.querySelector('[data-history-transcript="%s"]').click()`, sid))
	page.wait(`document.querySelector('#history-view')?.dataset.historyView === 'transcript'`)
	page.run(chromedp.Click(chromedp.CSS(`#history-messages [data-attachment-item][data-attachment-id="` + imageID + `"] [data-attachment-remove]`)))
	page.wait(fmt.Sprintf(`document.querySelector('#history-messages [data-attachment-item][data-attachment-id="%s"]')?.classList.contains('is-unavailable')`, imageID))
	require.Eventually(t, func() bool {
		att, err := ro.cfg.Store.GetAttachment(context.Background(), defaultOwnerID, id, sid, imageID)
		return err == nil && att != nil && att.Status == "unavailable" && att.BlobID == ""
	}, 10*time.Second, 50*time.Millisecond)
	w := doJSON(t, ro, http.MethodGet, "/api/artifacts/"+id+"/transcripts/"+sid+"/attachments/"+imageID, nil)
	assert.Equal(t, http.StatusNotFound, w.Code)
	page.stable()
	page.capture("13-390-history-removal")
}

func TestModifyAttachmentsDisabledGateBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	h := newPiHarness(t)
	ro := h.router
	ro.cfg.ModifyAttachmentsEnabled = false
	id := createArtifact(t, ro, map[string]any{"title": "No new files", "body": counterBody})

	// A saved attachment from an earlier enabled run remains readable and
	// removable while new uploads are off.
	png := agentUploadTestPNG(t, 4, 4)
	staged := stageTestUpload(t, ro, id, "saved-session", "kept.png", "image/png", png)
	file := `{"type":"message","id":"user-1","message":{"role":"user","content":"Earlier files"}}` + "\n" +
		`{"type":"message","id":"assistant-1","message":{"role":"assistant","content":[{"type":"text","text":"Earlier reply"}]}}` + "\n" +
		agentUploadTranscriptFile(t, "turn-1", false, staged.Summary())
	require.NoError(t, ro.cfg.Store.SaveTranscript(context.Background(), defaultOwnerID, store.Transcript{ArtifactID: id, SessionID: "saved-session", Title: "Earlier", SessionFile: file}))

	app := httptest.NewServer(ro)
	renderMux := http.NewServeMux()
	render := httptest.NewServer(renderMux)
	ro.cfg.AppOrigin, ro.cfg.RenderOrigin = app.URL, render.URL
	renderMux.Handle("/", ro.RenderHandler(testRenderStore(ro)))
	t.Cleanup(func() { app.CloseClientConnections(); app.Close(); render.Close() })

	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	page := attachmentBrowser{t, ctx}

	page.run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/artifacts/"+id+"?conversation=saved-session"))
	page.wait(`document.querySelector('#modify-mode')?.dataset.modifyHistory === 'true' || document.querySelector('#history-view')?.dataset.historyView === 'transcript'`)
	page.wait(`!document.querySelector('#history')?.inert && document.querySelector('#history-view')?.dataset.historyView === 'transcript'`)
	page.wait(`(() => { const img = document.querySelector('#history-messages .modify-attachment-thumb'); return !!img && img.complete && img.naturalWidth > 0; })()`)
	assert.False(t, page.bool(`document.querySelector('#modify-mode').dataset.attachmentsEnabled === 'true'`))
	assert.False(t, page.bool(`!!document.querySelector('#resume-card [data-reuse-attachment]')`), "reuse is hidden when uploads are off")
	assert.True(t, page.bool(`document.querySelector('#modify-mode').dataset.modifyHistory !== 'true' || !document.querySelector('#modify-attach')?.getClientRects().length`))
	page.stable()
	page.capture("14-390-disabled-history")

	// Removal is still available in History with the switch off.
	page.eval(`window.confirm = () => true`)
	page.run(chromedp.Click(chromedp.CSS(`#history-messages [data-attachment-item][data-attachment-id="` + staged.ID + `"] [data-attachment-remove]`)))
	page.wait(fmt.Sprintf(`document.querySelector('#history-messages [data-attachment-item][data-attachment-id="%s"]')?.classList.contains('is-unavailable')`, staged.ID))
	require.Eventually(t, func() bool {
		att, err := ro.cfg.Store.GetAttachment(context.Background(), defaultOwnerID, id, "saved-session", staged.ID)
		return err == nil && att != nil && att.Status == "unavailable"
	}, 10*time.Second, 50*time.Millisecond)

	// The owner's Modify surface has no picker and ordinary text still sends
	// with the legacy JSON prompt shape.
	page.run(chromedp.Navigate(app.URL + "/artifacts/" + id + "?modify=1"))
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify'`)
	page.wait(`document.querySelector('#modify-mode').dataset.attachmentsEnabled !== 'true'`)
	assert.True(t, page.bool(`(() => {
		const attach = document.querySelector('#modify-attach');
		const input = document.querySelector('#modify-file-input');
		const reply = document.querySelector('#modify-reply-attach');
		return attach.hidden && attach.disabled && input.disabled && reply.hidden && reply.disabled;
	})()`))
	page.submit("Make the button green", "#modify-request", "#modify-compose", "")
	page.wait(`new URLSearchParams(location.search).has('saved_session')`)
	sid := page.string(`new URLSearchParams(location.search).get('saved_session')`)
	require.NotEmpty(t, sid)
	t.Cleanup(func() { ro.cfg.Agent.Close(defaultOwnerID, sid) })
	require.Eventually(t, func() bool {
		return page.bool(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelectorAll('#messages .modify-message-user').length === 1`)
	}, 20*time.Second, 50*time.Millisecond)
	page.wait(`!document.querySelector('#modify-mode').dataset.modifyHistory`)
	page.stable()
	page.capture("15-390-disabled-composer")
}

func TestModifyAttachmentRetryAfterLostResponseBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	h := newPiHarness(t)
	ro := h.router
	ro.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, ro, map[string]any{"title": "Retry", "body": counterBody})
	app := httptest.NewServer(ro)
	renderMux := http.NewServeMux()
	render := httptest.NewServer(renderMux)
	ro.cfg.AppOrigin, ro.cfg.RenderOrigin = app.URL, render.URL
	renderMux.Handle("/", ro.RenderHandler(testRenderStore(ro)))
	t.Cleanup(func() { app.CloseClientConnections(); app.Close(); render.Close() })

	_, csvPath, _ := attachmentTestFiles(t)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	page := attachmentBrowser{t, ctx}

	page.run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"))
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify' && document.querySelector('#modify-mode')?.dataset.attachmentsEnabled === 'true'`)
	page.stable()
	page.eval(`(() => {
		const field = document.querySelector('#modify-request');
		field.value = 'Retry this reference';
		field.dispatchEvent(new Event('input', {bubbles: true}));
	})()`)
	page.chooseFiles("#modify-attach", []string{csvPath})
	page.wait(`document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)

	// Let the first multipart prompt reach the real handler and complete, then
	// drop its response before the page sees it. The second send is an exact
	// user retry of the same draft.
	page.eval(`(() => {
		window.__submissionIds = [];
		window.__promptURL = '';
		window.__failNextPrompt = true;
		const original = window.fetch.bind(window);
		window.fetch = async (input, init = {}) => {
			const url = typeof input === 'string' ? input : input.url;
			const method = String(init.method || (typeof input !== 'string' ? input.method : 'GET') || 'GET').toUpperCase();
			if (window.__failNextPrompt && method === 'POST' && /\/api\/agent\/sessions\/[^/]+\/prompt/.test(url)) {
				window.__failNextPrompt = false;
				window.__promptURL = url;
				if (init.body instanceof FormData) {
					try { window.__submissionIds.push(JSON.parse(init.body.get('request')).submission_id); } catch {}
				}
				await original(input, init);
				throw new TypeError('response lost after the server accepted it');
			}
			if (method === 'POST' && /\/api\/agent\/sessions\/[^/]+\/prompt/.test(url) && init.body instanceof FormData) {
				try { window.__submissionIds.push(JSON.parse(init.body.get('request')).submission_id); } catch {}
			}
			return original(input, init);
		};
	})()`)
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#modify-request').value === 'Retry this reference' && document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)
	page.wait(`document.querySelector('#messages').textContent.includes('may not have reached')`)
	page.capture("16-390-retry-unknown")
	promptURL := page.string(`window.__promptURL`)
	sessionID := ""
	if parts := strings.Split(promptURL, "/sessions/"); len(parts) == 2 {
		sessionID = strings.Split(parts[1], "/")[0]
	}
	require.NotEmpty(t, sessionID)
	t.Cleanup(func() { ro.cfg.Agent.Close(defaultOwnerID, sessionID) })

	// Wait for the accepted turn to settle and persist once.
	require.Eventually(t, func() bool {
		turns, err := ro.cfg.Store.ListAttachmentTurns(context.Background(), defaultOwnerID, id, sessionID)
		return err == nil && len(turns) == 1
	}, 20*time.Second, 50*time.Millisecond)
	page.wait(`document.querySelector('#modify-stop').hidden && document.querySelector('#modify-mode').dataset.run === 'idle'`)
	providerTurnsBeforeRetry := h.recordedTurnCount()
	storedBeforeRetry, err := ro.cfg.Store.GetTranscript(context.Background(), defaultOwnerID, id, sessionID)
	require.NoError(t, err)
	require.NotNil(t, storedBeforeRetry)
	userMessagesBefore := 0
	for _, row := range agent.Messages(storedBeforeRetry) {
		if row.Role == "user" {
			userMessagesBefore++
		}
	}
	require.Equal(t, 1, userMessagesBefore)

	// Retry the same draft: the stable submission id replays the recorded 202
	// without staging or prompting again.
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`document.querySelector('#modify-request').value === '' && document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 0`)
	idsRaw := page.string(`JSON.stringify(window.__submissionIds)`)
	var submissionIDs []string
	require.NoError(t, json.Unmarshal([]byte(idsRaw), &submissionIDs))
	require.Len(t, submissionIDs, 2)
	assert.Equal(t, submissionIDs[0], submissionIDs[1], "the exact retry keeps the same submission id")
	assert.Equal(t, providerTurnsBeforeRetry, h.recordedTurnCount(), "replaying the accepted submission makes no second provider turn")
	require.Eventually(t, func() bool {
		turns, err := ro.cfg.Store.ListAttachmentTurns(context.Background(), defaultOwnerID, id, sessionID)
		return err == nil && len(turns) == 1
	}, 5*time.Second, 50*time.Millisecond)
	storedAfterRetry, err := ro.cfg.Store.GetTranscript(context.Background(), defaultOwnerID, id, sessionID)
	require.NoError(t, err)
	userMessagesAfter := 0
	for _, row := range agent.Messages(storedAfterRetry) {
		if row.Role == "user" {
			userMessagesAfter++
		}
	}
	assert.Equal(t, 1, userMessagesAfter, "one accepted row, not a duplicate turn")
	attachments, err := ro.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, id, sessionID)
	require.NoError(t, err)
	assert.Len(t, attachments, 1, "replay stages no second upload")
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#modify-stop').hidden`)
	page.wait(`document.querySelectorAll('#messages .modify-message-user').length === 1`)
	page.stable()
	page.capture("17-390-retry-replayed")

	// The reconciled replay must leave the composer usable: send a fresh change
	// and watch it complete as its own turn.
	providerTurnsAfterReplay := h.recordedTurnCount()
	page.submit("Next change after replay", "#modify-request", "#modify-compose", "")
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#modify-request').value === '' && document.querySelectorAll('#messages .modify-message-user').length === 2`)
	require.Eventually(t, func() bool {
		turns, err := ro.cfg.Store.ListAttachmentTurns(context.Background(), defaultOwnerID, id, sessionID)
		return err == nil && len(turns) == 2
	}, 20*time.Second, 50*time.Millisecond)
	assert.Greater(t, h.recordedTurnCount(), providerTurnsAfterReplay, "a new change after replay reaches the provider once")
	page.stable()
	page.capture("18-390-after-replay-next-change")
}

func TestModifyAttachmentGuardRefusalKeepsDraftBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	h := newPiHarnessWith(t, false, mockGuardrail)
	ro := h.router
	ro.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, ro, map[string]any{"title": "Guard", "body": counterBody})
	app := httptest.NewServer(ro)
	renderMux := http.NewServeMux()
	render := httptest.NewServer(renderMux)
	ro.cfg.AppOrigin, ro.cfg.RenderOrigin = app.URL, render.URL
	renderMux.Handle("/", ro.RenderHandler(testRenderStore(ro)))
	t.Cleanup(func() { app.CloseClientConnections(); app.Close(); render.Close() })

	_, csvPath, _ := attachmentTestFiles(t)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	page := attachmentBrowser{t, ctx}

	page.run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"))
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify' && document.querySelector('#modify-mode')?.dataset.attachmentsEnabled === 'true'`)
	page.stable()
	page.eval(`(() => {
		window.__promptURL = '';
		const original = window.fetch.bind(window);
		window.fetch = async (input, init = {}) => {
			const url = typeof input === 'string' ? input : input.url;
			const method = String(init.method || (typeof input !== 'string' ? input.method : 'GET') || 'GET').toUpperCase();
			if (method === 'POST' && /\/api\/agent\/sessions\/[^/]+\/prompt/.test(url)) window.__promptURL = url;
			return original(input, init);
		};
	})()`)
	page.eval(`(() => {
		const field = document.querySelector('#modify-request');
		field.value = 'mock-policy-violation use this file';
		field.dispatchEvent(new Event('input', {bubbles: true}));
	})()`)
	page.chooseFiles("#modify-attach", []string{csvPath})
	page.wait(`document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#modify-stop').hidden`)
	page.wait(`document.querySelector('#modify-draft-status').textContent.includes('refused by this instance')`)
	page.wait(`document.querySelector('#modify-request').value === 'mock-policy-violation use this file' && document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)
	page.wait(`document.querySelectorAll('#messages .modify-message-user').length === 0`)
	assert.Zero(t, agentTurns(h), "the refused prompt never reached the agent model")
	promptURL := page.string(`window.__promptURL`)
	sessionID := ""
	if parts := strings.Split(promptURL, "/sessions/"); len(parts) == 2 {
		sessionID = strings.Split(parts[1], "/")[0]
	}
	require.NotEmpty(t, sessionID)
	t.Cleanup(func() { ro.cfg.Agent.Close(defaultOwnerID, sessionID) })
	require.Eventually(t, func() bool {
		rows, err := ro.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, id, sessionID)
		return err == nil && len(rows) == 0
	}, 10*time.Second, 50*time.Millisecond, "a guard refusal releases staged upload rows")
	page.stable()
	page.capture("19-390-guard-refused")
}

func TestModifyAttachmentInputUnavailableKeepsDraftBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	h := newPiHarness(t)
	ro := h.router
	ro.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, ro, map[string]any{"title": "Unreadable manifest", "body": counterBody})

	var mu sync.Mutex
	interceptFirst := true
	var interceptedPath string
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/prompt") {
			mu.Lock()
			intercept := interceptFirst
			if intercept {
				interceptFirst = false
				interceptedPath = req.URL.Path
			}
			mu.Unlock()
			if intercept {
				payload, _ := json.Marshal(map[string]string{
					"error": messages.Text(messages.EnglishUS, "server.api.agentUpload.attachmentInputUnavailable"),
					"code":  "attachment_input_unavailable",
				})
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write(payload)
				return
			}
		}
		ro.ServeHTTP(w, req)
	})
	app := attachmentTestApp(t, ro, wrapped)
	_, csvPath, _ := attachmentTestFiles(t)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	page := attachmentBrowser{t, ctx}

	page.run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"))
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify' && document.querySelector('#modify-mode')?.dataset.attachmentsEnabled === 'true'`)
	page.stable()
	page.eval(`(() => {
		const field = document.querySelector('#modify-request');
		field.value = 'Use the unreadable file';
		field.dispatchEvent(new Event('input', {bubbles: true}));
	})()`)
	page.chooseFiles("#modify-attach", []string{csvPath})
	page.wait(`document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#modify-stop').hidden`)
	page.wait(`document.querySelector('#modify-draft-status').textContent.includes('couldn’t be read')`)
	page.wait(`document.querySelector('#modify-request').value === 'Use the unreadable file' && document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)
	assert.Equal(t, "0", page.string(`String(document.querySelectorAll('#messages .modify-message-user').length)`))
	assert.Zero(t, agentTurns(h), "an unavailable manifest starts no turn or provider request")
	mu.Lock()
	promptPath := interceptedPath
	mu.Unlock()
	parts := strings.Split(promptPath, "/sessions/")
	require.Len(t, parts, 2)
	sessionID := strings.Split(parts[1], "/")[0]
	require.NotEmpty(t, sessionID)
	t.Cleanup(func() { ro.cfg.Agent.Close(defaultOwnerID, sessionID) })
	require.Eventually(t, func() bool {
		rows, err := ro.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, id, sessionID)
		return err == nil && len(rows) == 0
	}, 10*time.Second, 50*time.Millisecond, "an unavailable manifest releases staged upload rows")

	// The preserved draft can be sent again as a fresh submission and succeeds.
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#modify-request').value === '' && document.querySelectorAll('#messages .modify-message-user').length === 1`)
	require.Eventually(t, func() bool {
		turns, err := ro.cfg.Store.ListAttachmentTurns(context.Background(), defaultOwnerID, id, sessionID)
		return err == nil && len(turns) == 1
	}, 20*time.Second, 50*time.Millisecond, "the preserved draft retries cleanly")
	assert.Positive(t, agentTurns(h), "the retry reaches the provider")
	page.stable()
	page.capture("28-390-input-unavailable-keeps-draft")
}

func TestAgentTranscriptRendersAttachmentFailureCodes(t *testing.T) {
	rows := []agent.TranscriptMessage{
		{Role: "user", Text: "image turn", AttachmentFailure: "image", Attachments: []agent.AttachmentSummary{{ID: "a1", Name: "shot.png", MimeType: "image/png", Size: 12}}},
		{Role: "user", Text: "context turn", AttachmentFailure: "context"},
		{Role: "user", Text: "projection turn", AttachmentFailure: "projection"},
	}
	html, err := renderPage(messages.EnglishUS, "agentTranscriptRows", rows)
	require.NoError(t, err)
	assert.Contains(t, html, `data-attachment-failure="image"`)
	assert.Contains(t, html, "does not support attached images")
	assert.Contains(t, html, `data-attachment-failure="context"`)
	assert.Contains(t, html, "This request was too large for the model’s context limit. Check for saved changes before retrying with fewer files or a shorter message.")
	assert.NotContains(t, html, "The attachments and request are too large for the model’s context, so this change did not run")
	assert.Contains(t, html, `data-attachment-failure="projection"`)
	assert.Contains(t, html, "could not be added to the agent’s request")
	assert.NotContains(t, html, "attachment_failure")
}

func TestAgentTranscriptRendersMidTurnContextFailureWithToolActivity(t *testing.T) {
	rows := []agent.TranscriptMessage{
		{
			Role: "user", Text: "write then overflow", TurnID: "turn-mid",
			Attachments:       []agent.AttachmentSummary{{ID: "a1", Name: "mid.csv", MimeType: "text/csv", Size: 12}},
			AttachmentFailure: "context",
		},
		{Role: "tool", Text: `Setting saved data key "summary"`},
		{Role: "tool", Text: "Reading saved data"},
	}
	html, err := renderPage(messages.EnglishUS, "agentTranscriptRows", rows)
	require.NoError(t, err)
	assert.Contains(t, html, `data-attachment-failure="context"`)
	assert.Contains(t, html, "This request was too large for the model’s context limit. Check for saved changes before retrying with fewer files or a shorter message.")
	assert.Contains(t, html, "Setting saved data key")
	assert.Contains(t, html, "Reading saved data")
	assert.NotContains(t, html, "This change did not run")
}

// interceptPiHarnessLLM runs intercept before the mock LLM handles each chat
// request, letting a browser test delay one guard screen or one slow turn
// while keeping the harness recorder intact.
func interceptPiHarnessLLM(h *piHarness, intercept func(raw []byte, req *http.Request) bool) {
	h.llm.mu.Lock()
	original := h.llm.inner
	h.llm.mu.Unlock()
	h.llm.inner = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(raw))
		if intercept(raw, req) {
			return
		}
		original.ServeHTTP(w, req)
	})
}

func attachmentTestApp(t *testing.T, ro *Router, handler http.Handler) *httptest.Server {
	t.Helper()
	app := httptest.NewServer(handler)
	renderMux := http.NewServeMux()
	render := httptest.NewServer(renderMux)
	ro.cfg.AppOrigin, ro.cfg.RenderOrigin = app.URL, render.URL
	renderMux.Handle("/", ro.RenderHandler(testRenderStore(ro)))
	t.Cleanup(func() { app.CloseClientConnections(); app.Close(); render.Close() })
	return app
}

func TestModifyAttachmentStopDuringScreeningBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	h := newPiHarnessWith(t, false, mockGuardrail)
	ro := h.router
	ro.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, ro, map[string]any{"title": "Stopped screen", "body": counterBody})

	guardEntered := make(chan struct{})
	guardRelease := make(chan struct{})
	var enteredOnce sync.Once
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(guardRelease) }) }
	defer release()
	interceptPiHarnessLLM(h, func(raw []byte, req *http.Request) bool {
		if bytes.Contains(raw, []byte("You are a usage-policy screen")) {
			enteredOnce.Do(func() { close(guardEntered) })
			select {
			case <-guardRelease:
			case <-req.Context().Done():
				return true
			}
		}
		return false
	})

	app := attachmentTestApp(t, ro, ro)
	_, csvPath, _ := attachmentTestFiles(t)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	page := attachmentBrowser{t, ctx}

	page.run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"))
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify' && document.querySelector('#modify-mode')?.dataset.attachmentsEnabled === 'true'`)
	page.stable()
	page.eval(`(() => {
		const field = document.querySelector('#modify-request');
		field.value = 'Stop this screened change';
		field.dispatchEvent(new Event('input', {bubbles: true}));
	})()`)
	page.chooseFiles("#modify-attach", []string{csvPath})
	page.wait(`document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)

	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	select {
	case <-guardEntered:
	case <-time.After(20 * time.Second):
		t.Fatal("the allowed guard screen never started")
	}
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'sending'`)
	page.eval(`document.querySelector('#modify-stop').click()`)
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#modify-stop').hidden`)
	page.wait(`document.querySelector('#modify-request').value === 'Stop this screened change' && document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)
	page.wait(`document.querySelector('#modify-draft-status').textContent.includes('stopped before the agent accepted')`)
	assert.Equal(t, "0", page.string(`String(document.querySelectorAll('#messages .modify-message-user').length)`),
		"no accepted user row exists")
	assert.Zero(t, agentTurns(h), "the stopped screen never reached the agent model")
	require.Eventually(t, func() bool {
		rows, err := ro.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, id, page.string(`new URLSearchParams(location.search).get('saved_session') || ''`))
		return err == nil && len(rows) == 0
	}, 10*time.Second, 50*time.Millisecond, "the stopped request releases its staged rows")
	release()
	time.Sleep(500 * time.Millisecond)
	assert.Equal(t, "0", page.string(`String(document.querySelectorAll('#messages .modify-message-user').length)`),
		"releasing the delayed screen never resurrects the stopped turn")
	assert.Zero(t, agentTurns(h), "releasing the delayed screen never dispatches the stopped turn to the agent model")
	assert.Equal(t, "Stop this screened change", page.string(`document.querySelector('#modify-request').value`))
	page.stable()
	page.capture("20-390-stop-during-screening")

	// The restored draft is still a fresh intentional send with a new
	// submission id; it must screen, run and draw exactly its own turn.
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#modify-request').value === '' && document.querySelectorAll('#messages .modify-message-user').length === 1`)
	require.Eventually(t, func() bool { return agentTurns(h) > 0 }, 20*time.Second, 50*time.Millisecond,
		"the fresh send after the stopped screen reaches the agent model")
	freshTurns := agentTurns(h)
	time.Sleep(500 * time.Millisecond)
	assert.Equal(t, "1", page.string(`String(document.querySelectorAll('#messages .modify-message-user').length)`),
		"the fresh send draws one user row and no stopped turn appears later")
	assert.Equal(t, freshTurns, agentTurns(h), "the stopped turn never dispatches after the fresh send settles")
	page.stable()
	page.capture("20b-390-fresh-send-after-stopped-screen")
}

func TestModifyAttachmentReplayDoesNotAbortOtherRunningTurnBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	h := newPiHarness(t)
	ro := h.router
	ro.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, ro, map[string]any{"title": "Replay identity", "body": counterBody})

	slowSeen := make(chan struct{})
	slowRelease := make(chan struct{})
	var slowOnce sync.Once
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(slowRelease) }) }
	defer release()
	interceptPiHarnessLLM(h, func(raw []byte, req *http.Request) bool {
		if bytes.Contains(raw, []byte("SLOW_SECOND_TURN")) {
			slowOnce.Do(func() { close(slowSeen) })
			select {
			case <-slowRelease:
			case <-req.Context().Done():
				return true
			}
		}
		return false
	})

	var abortCalls atomic.Int32
	app := attachmentTestApp(t, ro, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasSuffix(req.URL.Path, "/abort") {
			abortCalls.Add(1)
		}
		ro.ServeHTTP(w, req)
	}))

	_, csvPath, _ := attachmentTestFiles(t)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	page := attachmentBrowser{t, ctx}

	page.run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"))
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify' && document.querySelector('#modify-mode')?.dataset.attachmentsEnabled === 'true'`)
	page.stable()
	page.eval(`(() => {
		window.__submissionIds = [];
		window.__promptURL = '';
		window.__failNextPrompt = true;
		const original = window.fetch.bind(window);
		window.fetch = async (input, init = {}) => {
			const url = typeof input === 'string' ? input : input.url;
			const method = String(init.method || (typeof input !== 'string' ? input.method : 'GET') || 'GET').toUpperCase();
			if (window.__failNextPrompt && method === 'POST' && /\/api\/agent\/sessions\/[^/]+\/prompt/.test(url)) {
				window.__failNextPrompt = false;
				window.__promptURL = url;
				if (init.body instanceof FormData) {
					try { window.__submissionIds.push(JSON.parse(init.body.get('request')).submission_id); } catch {}
				}
				await original(input, init);
				throw new TypeError('response lost after the server accepted it');
			}
			if (method === 'POST' && /\/api\/agent\/sessions\/[^/]+\/prompt/.test(url) && init.body instanceof FormData) {
				try { window.__submissionIds.push(JSON.parse(init.body.get('request')).submission_id); } catch {}
			}
			return original(input, init);
		};
	})()`)
	page.eval(`(() => {
		const field = document.querySelector('#modify-request');
		field.value = 'Retry this reference';
		field.dispatchEvent(new Event('input', {bubbles: true}));
	})()`)
	page.chooseFiles("#modify-attach", []string{csvPath})
	page.wait(`document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#modify-request').value === 'Retry this reference'`)
	promptURL := page.string(`window.__promptURL`)
	require.Contains(t, promptURL, "/sessions/")
	sid := strings.Split(strings.Split(promptURL, "/sessions/")[1], "/")[0]
	require.NotEmpty(t, sid)
	t.Cleanup(func() { ro.cfg.Agent.Close(defaultOwnerID, sid) })

	require.Eventually(t, func() bool {
		turns, err := ro.cfg.Store.ListAttachmentTurns(context.Background(), defaultOwnerID, id, sid)
		return err == nil && len(turns) == 1
	}, 20*time.Second, 50*time.Millisecond, "the lost-response turn settles and is recorded")
	s := ro.cfg.Agent.Get(defaultOwnerID, sid)
	require.NotNil(t, s)
	require.Eventually(t, func() bool { return !s.AttachmentState().Running }, 10*time.Second, 25*time.Millisecond)

	// Another tab starts a different turn in the same conversation and keeps it
	// running while this page retries its own lost submission.
	active := s.ActiveAttachments()
	second := map[string]any{
		"message": "SLOW_SECOND_TURN", "submission_id": "second-tab-1",
		"attachment_revision": int(active.AttachmentRevision),
	}
	w := doAgentUploadMultipart(t, ro,
		"/api/agent/sessions/"+sid+"/prompt?idle_only=1&stream_id="+s.StreamID, second, nil)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	select {
	case <-slowSeen:
	case <-time.After(20 * time.Second):
		t.Fatal("the other tab's turn never started")
	}

	// The exact retry replays the original done turn. It must not expose Stop,
	// abort the other turn, or attribute completion through the ticket alone.
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`document.querySelector('#modify-request').value === '' && document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 0`)
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#modify-stop').hidden`)
	time.Sleep(300 * time.Millisecond)
	assert.Equal(t, int32(0), abortCalls.Load(), "the page never issues abort for the unrelated running turn")
	assert.Equal(t, "1", page.string(`String([...document.querySelectorAll('#messages .modify-message-user')].filter(n => n.textContent.includes('Retry this reference')).length)`),
		"the replayed turn draws one user bubble")
	page.stable()
	page.capture("21-390-replay-other-turn")
	release()
}

func TestModifyAttachmentRemovalRetainedLiveReplayBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	h := newPiHarness(t)
	ro := h.router
	ro.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, ro, map[string]any{"title": "Removed live replay", "body": counterBody})

	app := attachmentTestApp(t, ro, ro)
	pngPath, _, _ := attachmentTestFiles(t)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	page := attachmentBrowser{t, ctx}

	page.run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"))
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify' && document.querySelector('#modify-mode')?.dataset.attachmentsEnabled === 'true'`)
	page.stable()
	page.eval(`(() => {
		const field = document.querySelector('#modify-request');
		field.value = 'Show the attached image';
		field.dispatchEvent(new Event('input', {bubbles: true}));
	})()`)
	page.chooseFiles("#modify-attach", []string{pngPath})
	page.wait(`document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`new URLSearchParams(location.search).has('saved_session')`)
	sid := page.string(`new URLSearchParams(location.search).get('saved_session')`)
	require.NotEmpty(t, sid)
	t.Cleanup(func() { ro.cfg.Agent.Close(defaultOwnerID, sid) })
	require.Eventually(t, func() bool {
		turns, err := ro.cfg.Store.ListAttachmentTurns(context.Background(), defaultOwnerID, id, sid)
		return err == nil && len(turns) == 1
	}, 20*time.Second, 50*time.Millisecond)
	page.wait(`document.querySelectorAll('#messages .modify-message-user').length === 1 && document.querySelector('#modify-mode').dataset.run === 'idle'`)
	page.run(chromedp.Click(chromedp.CSS("#modify-grabber")))
	page.wait(`document.querySelector('#modify-mode').dataset.surface === 'conversation'`)
	page.eval(`document.querySelector('#messages .modify-message-user [data-attachment-item]')?.scrollIntoView({ block: 'center' })`)
	page.wait(`(() => { const img = document.querySelector('#messages .modify-attachment-thumb'); return !!img && img.complete && img.naturalWidth > 0; })()`)

	rows, err := ro.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, id, sid)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	attachmentID := rows[0].ID
	w := doJSON(t, ro, http.MethodDelete, "/api/artifacts/"+id+"/transcripts/"+sid+"/attachments/"+attachmentID, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// The removing page and this live page both receive the conversation-scoped
	// tombstone; the existing message chip and active composer chip are marked
	// unavailable and the cached preview is dropped.
	page.wait(fmt.Sprintf(`document.querySelector('#messages [data-attachment-item][data-attachment-id="%s"]')?.classList.contains('is-unavailable')`, attachmentID))
	page.wait(fmt.Sprintf(`document.querySelector('#modify-reply-active-attachments [data-active-attachment-id="%s"]')?.classList.contains('is-unavailable')`, attachmentID))
	page.wait(`!document.querySelector('#messages .modify-attachment-thumb')`)

	// Reopen the untrimmed live session in another tab: retained replay still
	// carries the original user row plus the removal tombstone, so the removed
	// image never reappears as available or fetches a preview.
	ctx2, closeTab2, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab2()
	ctx2, cancel2 := context.WithTimeout(ctx2, 90*time.Second)
	defer cancel2()
	secondPage := attachmentBrowser{t, ctx2}
	secondPage.run(chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(app.URL+"/artifacts/"+id+"?saved_session="+sid))
	secondPage.wait(`document.querySelector('#messages .modify-message-user')`)
	require.Eventually(t, func() bool {
		return secondPage.bool(fmt.Sprintf(`document.querySelector('#messages [data-attachment-item][data-attachment-id="%s"]')?.classList.contains('is-unavailable') === true`, attachmentID))
	}, 15*time.Second, 50*time.Millisecond, "retained replay applies the removal tombstone to the old message")
	require.Eventually(t, func() bool {
		return secondPage.bool(`!document.querySelector('#messages .modify-attachment-thumb')`)
	}, 5*time.Second, 50*time.Millisecond)
	assert.True(t, secondPage.bool(fmt.Sprintf(`document.querySelector('#modify-reply-active-attachments [data-active-attachment-id="%s"]')?.classList.contains('is-unavailable') === true`, attachmentID)))
	secondPage.stable()
	secondPage.capture("22-390-reopened-removed-live")
}

func newAttachmentPiTextOnlyHarness(t *testing.T) *piHarness {
	t.Helper()
	pi, err := exec.LookPath("pi")
	if err != nil {
		t.Skip("pi binary not installed; skipping the attachment model browser test")
	}
	r := newTestRouter(t)
	app := httptest.NewServer(r)
	t.Cleanup(app.Close)
	rec := &transcriptRecorder{inner: mockllm.Handler()}
	llm := httptest.NewServer(rec)
	t.Cleanup(llm.Close)
	const modelID = "attachment-text-only"
	models := fmt.Sprintf(`{
  "providers": {
    "openai": {
      "baseUrl": %q,
      "apiKey": "test",
      "api": "openai-completions",
      "models": [
        {
          "id": %q, "name": "Attachment text only", "reasoning": false,
          "input": ["text"],
          "cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0},
          "contextWindow": 128000, "maxTokens": 8192
        }
      ]
    }
  }
}`, llm.URL, modelID)
	script := filepath.Join(t.TempDir(), "pi-models.sh")
	body := "#!/bin/sh\nmkdir -p \"$HOME/.pi/agent\"\ncat > \"$HOME/.pi/agent/models.json\" <<'EXHIBIT_MODELS'\n" +
		models + "\nEXHIBIT_MODELS\nexec " + pi + " \"$@\"\n"
	require.NoError(t, os.WriteFile(script, []byte(body), 0755))
	creds := agentscope.NewRegistry()
	workRoot := t.TempDir()
	mgr, err := agent.New(agent.Config{
		PiBin: script, WorkRoot: workRoot, APIBaseURL: app.URL,
		Credentials: creds, MockLLMURL: llm.URL,
	}, r.cfg.Store)
	require.NoError(t, err)
	r.cfg.Agent = mgr
	r.cfg.AgentCredentials = creds
	r.cfg.MockEnabled = true
	w := doJSON(t, r, "PUT", "/api/agent/key", map[string]string{
		"provider": "openai", "model": modelID, "api_key": "test",
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	return &piHarness{router: r, llm: rec, workRoot: workRoot}
}

func TestModifyAttachmentProjectionFailureReplayAndHistoryBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	h := newAttachmentPiTextOnlyHarness(t)
	ro := h.router
	ro.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, ro, map[string]any{"title": "Saved projection failure", "body": counterBody})
	app := attachmentTestApp(t, ro, ro)

	pngPath, _, _ := attachmentTestFiles(t)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	page := attachmentBrowser{t, ctx}

	page.run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"))
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify' && document.querySelector('#modify-mode')?.dataset.attachmentsEnabled === 'true'`)
	page.stable()
	page.eval(`(() => {
		window.__promptURL = '';
		window.__failNextPrompt = true;
		const original = window.fetch.bind(window);
		window.fetch = async (input, init = {}) => {
			const url = typeof input === 'string' ? input : input.url;
			const method = String(init.method || (typeof input !== 'string' ? input.method : 'GET') || 'GET').toUpperCase();
			if (window.__failNextPrompt && method === 'POST' && /\/api\/agent\/sessions\/[^/]+\/prompt/.test(url)) {
				window.__failNextPrompt = false;
				window.__promptURL = url;
				await original(input, init);
				throw new TypeError('response lost after the server accepted it');
			}
			return original(input, init);
		};
	})()`)
	page.eval(`(() => {
		const field = document.querySelector('#modify-request');
		field.value = 'Show this unsupported image';
		field.dispatchEvent(new Event('input', {bubbles: true}));
	})()`)
	page.chooseFiles("#modify-attach", []string{pngPath})
	page.wait(`document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#modify-request').value === 'Show this unsupported image'`)
	promptURL := page.string(`window.__promptURL`)
	require.Contains(t, promptURL, "/sessions/")
	sid := strings.Split(strings.Split(promptURL, "/sessions/")[1], "/")[0]
	require.NotEmpty(t, sid)
	t.Cleanup(func() { ro.cfg.Agent.Close(defaultOwnerID, sid) })

	// The real shipping Pi refuses the image before any provider request and
	// persists the safe failure marker on the accepted user row.
	require.Eventually(t, func() bool {
		stored, err := ro.cfg.Store.GetTranscript(context.Background(), defaultOwnerID, id, sid)
		if err != nil || stored == nil {
			return false
		}
		for _, row := range agent.Messages(stored) {
			if row.Role == "user" && row.AttachmentFailure == "image" {
				return true
			}
		}
		return false
	}, 20*time.Second, 50*time.Millisecond, "the projection failure is persisted with the accepted turn")
	assert.Zero(t, h.recordedTurnCount(), "an unsupported image never reaches the provider")

	// Retry the exact lost submission. The replay outcome is failed, not done,
	// so the page never reports successful completion.
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`document.querySelector('#modify-request').value === '' && document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 0`)
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#modify-stop').hidden`)
	require.Eventually(t, func() bool {
		return page.bool(`!document.querySelector('#modify-notice')?.hidden && document.querySelector('#modify-status')?.textContent.includes('finish')`)
	}, 10*time.Second, 50*time.Millisecond, "the failed replay outcome is shown as unfinished")
	assert.Equal(t, "Couldn’t finish", page.string(`document.querySelector('#modify-status').textContent`))
	page.stable()
	page.capture("23-390-projection-failure-replay")

	// Saved History keeps the explanation beside the user row and its image
	// metadata, without any provider text or file bytes.
	closeAndWait(t, ro, sid)
	_, err = chromedp.RunResponse(ctx, chromedp.Navigate(app.URL+"/artifacts/"+id+"?conversation="+sid))
	require.NoError(t, err)
	page.wait(`document.querySelector('#history-view')?.dataset.historyView === 'transcript'`)
	page.wait(`document.querySelector('#history-messages .modify-attachment-failure')`)
	assert.Contains(t, page.string(`document.querySelector('#history-messages .modify-attachment-failure').textContent`),
		"does not support attached images")
	assert.Equal(t, "image", page.string(`document.querySelector('#history-messages .modify-attachment-failure').dataset.attachmentFailure`))
	page.stable()
	page.capture("24-390-projection-failure-history")
}

func TestModifyAttachmentDefinitiveServerFailureRetryBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	h := newPiHarness(t)
	ro := h.router
	ro.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, ro, map[string]any{"title": "Transient staging", "body": counterBody})

	realStore := ro.cfg.Store
	app := attachmentTestApp(t, ro, ro)
	ro.cfg.Store = &transientStageAttachmentsStore{Store: realStore, failNext: true}
	_, csvPath, _ := attachmentTestFiles(t)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	page := attachmentBrowser{t, ctx}

	page.run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"))
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify' && document.querySelector('#modify-mode')?.dataset.attachmentsEnabled === 'true'`)
	page.stable()
	page.eval(`(() => {
		window.__submissionIds = [];
		window.__promptURL = '';
		const original = window.fetch.bind(window);
		window.fetch = async (input, init = {}) => {
			const url = typeof input === 'string' ? input : input.url;
			const method = String(init.method || (typeof input !== 'string' ? input.method : 'GET') || 'GET').toUpperCase();
			if (method === 'POST' && /\/api\/agent\/sessions\/[^/]+\/prompt/.test(url) && init.body instanceof FormData) {
				try { window.__submissionIds.push(JSON.parse(init.body.get('request')).submission_id); } catch {}
				window.__promptURL = url;
			}
			return original(input, init);
		};
	})()`)
	page.eval(`(() => {
		const field = document.querySelector('#modify-request');
		field.value = 'Retry after staging failure';
		field.dispatchEvent(new Event('input', {bubbles: true}));
	})()`)
	page.chooseFiles("#modify-attach", []string{csvPath})
	page.wait(`document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)

	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#modify-request').value === 'Retry after staging failure' && document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)
	assert.Zero(t, agentTurns(h), "the definitive staging failure never reaches Pi")
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`new URLSearchParams(location.search).has('saved_session') && document.querySelector('#modify-request').value === ''`)
	promptURL := page.string(`window.__promptURL`)
	require.Contains(t, promptURL, "/sessions/")
	sid := strings.Split(strings.Split(promptURL, "/sessions/")[1], "/")[0]
	require.NotEmpty(t, sid)
	t.Cleanup(func() { ro.cfg.Agent.Close(defaultOwnerID, sid) })
	require.Eventually(t, func() bool {
		turns, err := realStore.ListAttachmentTurns(context.Background(), defaultOwnerID, id, sid)
		return err == nil && len(turns) == 1
	}, 20*time.Second, 50*time.Millisecond, "the exact retry succeeds on the real server")
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelectorAll('#messages .modify-message-user').length === 1`)
	idsRaw := page.string(`JSON.stringify(window.__submissionIds)`)
	var ids []string
	require.NoError(t, json.Unmarshal([]byte(idsRaw), &ids))
	require.Len(t, ids, 2)
	assert.Equal(t, ids[0], ids[1], "the browser retries the same logical submission id")
	assert.Greater(t, h.recordedTurnCount(), 0, "the retry reaches the model")
	page.stable()
	page.capture("25-390-retry-after-staging-failure")
}

type browserStagePauseStore struct {
	Store
	mu      sync.Mutex
	armed   bool
	entered chan struct{}
	release chan struct{}
}

func (s *browserStagePauseStore) arm() (chan struct{}, chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armed = true
	s.entered = make(chan struct{}, 1)
	s.release = make(chan struct{})
	return s.entered, s.release
}

func (s *browserStagePauseStore) StageAttachments(ctx context.Context, ownerID int64, artifactID, sessionID string, rows []store.NewAttachment, expiresAt time.Time) error {
	s.mu.Lock()
	if s.armed {
		s.armed = false
		entered, release := s.entered, s.release
		s.mu.Unlock()
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		return s.Store.StageAttachments(ctx, ownerID, artifactID, sessionID, rows, expiresAt)
	}
	s.mu.Unlock()
	return s.Store.StageAttachments(ctx, ownerID, artifactID, sessionID, rows, expiresAt)
}

func TestAgentTranscriptRendersExplicitClearAttachmentTurn(t *testing.T) {
	rows := []agent.TranscriptMessage{
		{Role: "user", Text: "Use these files", TurnID: "turn-1", Attachments: []agent.AttachmentSummary{{ID: "att-1", Name: "shot.png", MimeType: "image/png", Size: 10}}},
		{Role: "user", Text: "Use no files", TurnID: "turn-2", Attachments: []agent.AttachmentSummary{}},
	}
	html, err := renderPage(messages.EnglishUS, "agentTranscriptRows", rows)
	require.NoError(t, err)
	assert.Equal(t, 2, strings.Count(html, "data-attachments"), "both attachment turns render a group, including an explicit empty set")
	assert.Contains(t, html, `data-turn-id="turn-1"`)
	assert.Contains(t, html, `data-turn-id="turn-2" hidden`)
}

func TestModifyAttachmentStopDuringUploadAndStagingBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	h := newPiHarness(t)
	ro := h.router
	ro.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, ro, map[string]any{"title": "Stop upload", "body": counterBody})
	realStore := ro.cfg.Store
	app := attachmentTestApp(t, ro, ro)
	paused := &browserStagePauseStore{Store: realStore}
	ro.cfg.Store = paused
	_, csvPath, _ := attachmentTestFiles(t)

	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	page := attachmentBrowser{t, ctx}

	page.run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"))
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify' && document.querySelector('#modify-mode')?.dataset.attachmentsEnabled === 'true'`)
	page.stable()
	page.eval(`(() => {
		window.__prompts = [];
		window.__aborts = [];
		window.__pauseNextPrompt = true;
		window.__releasePausedPrompt = null;
		const original = window.fetch.bind(window);
		window.fetch = async (input, init = {}) => {
			const url = typeof input === 'string' ? input : input.url;
			const method = String(init.method || (typeof input !== 'string' ? input.method : 'GET') || 'GET').toUpperCase();
			const headers = Object.assign({}, init.headers || {});
			const header = name => {
				const key = Object.keys(headers).find(item => item.toLowerCase() === name.toLowerCase());
				return key === undefined ? '' : String(headers[key]);
			};
			let prompt = null;
			let abortRecord = null;
			if (method === 'POST' && /\/api\/agent\/sessions\/[^/]+\/prompt/.test(url) && init.body instanceof FormData) {
				let submissionId = '';
				try { submissionId = JSON.parse(init.body.get('request')).submission_id || ''; } catch {}
				prompt = { url, submissionId, header: header('X-Exhibit-Submission-ID'), status: 0 };
				window.__prompts.push(prompt);
				if (window.__pauseNextPrompt) {
					window.__pauseNextPrompt = false;
					await new Promise(resolve => { window.__releasePausedPrompt = resolve; });
				}
			}
			if (method === 'POST' && /\/api\/agent\/sessions\/[^/]+\/abort/.test(url)) {
				abortRecord = { url, header: header('X-Exhibit-Submission-ID'), status: 0 };
				window.__aborts.push(abortRecord);
			}
			const response = await original(input, init);
			if (prompt) prompt.status = response.status;
			if (abortRecord) abortRecord.status = response.status;
			return response;
		};
	})()`)
	page.eval(`(() => {
		const field = document.querySelector('#modify-request');
		field.value = 'Stop during upload';
		field.dispatchEvent(new Event('input', {bubbles: true}));
	})()`)
	page.chooseFiles("#modify-attach", []string{csvPath})
	page.wait(`document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)

	// Cycle 1: Stop while the multipart body has not reached the server yet.
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'sending' && document.querySelector('#modify-stop').hidden === false && typeof window.__releasePausedPrompt === 'function'`)
	page.eval(`document.querySelector('#modify-stop').click()`)
	page.wait(`window.__aborts.length === 1 && window.__aborts[0].status === 204`)
	page.eval(`window.__releasePausedPrompt()`)
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#modify-stop').hidden`)
	page.wait(`document.querySelector('#modify-request').value === 'Stop during upload' && document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)
	page.wait(`document.querySelector('#modify-draft-status')?.textContent.includes('stopped before the agent accepted')`)
	page.wait(`window.__prompts[0]?.status === 409`)
	assert.Equal(t, "0", page.string(`String(document.querySelectorAll('#messages .modify-message-user').length)`),
		"a stopped upload creates no accepted user row")
	assert.Zero(t, agentTurns(h), "a stopped upload never reaches the provider")

	// Cycle 2: Stop during delayed storage preparation, after the multipart
	// body was parsed but before final admission. Retrying the unchanged draft
	// is an intentional fresh send with a new submission id.
	entered, release := paused.arm()
	page.eval(`window.__pauseNextPrompt = false`)
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	select {
	case <-entered:
	case <-time.After(20 * time.Second):
		t.Fatal("the multipart prompt never reached storage preparation")
	}
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'sending' && document.querySelector('#modify-stop').hidden === false`)
	page.eval(`document.querySelector('#modify-stop').click()`)
	page.wait(`window.__aborts.length === 2 && window.__aborts[1].status === 204`)
	close(release)
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#modify-stop').hidden`)
	page.wait(`document.querySelector('#modify-request').value === 'Stop during upload' && document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)
	page.wait(`document.querySelector('#modify-draft-status')?.textContent.includes('stopped before the agent accepted')`)
	page.wait(`window.__prompts.length === 2 && window.__prompts[1]?.status === 409`)
	assert.Equal(t, "0", page.string(`String(document.querySelectorAll('#messages .modify-message-user').length)`),
		"a stopped staging turn creates no accepted user row")
	assert.Zero(t, agentTurns(h), "a stopped staging turn never reaches the provider")
	assert.True(t, page.bool(`(() => {
		const p0 = window.__prompts[0], p1 = window.__prompts[1], a0 = window.__aborts[0], a1 = window.__aborts[1];
		if (!p0 || !p1 || !a0 || !a1) return false;
		const stream = item => new URL(item.url, location.origin).searchParams.get('stream_id');
		return Boolean(p0.submissionId) && p0.header === p0.submissionId &&
			Boolean(p1.submissionId) && p1.header === p1.submissionId &&
			p0.submissionId !== p1.submissionId &&
			a0.header === p0.submissionId && a1.header === p1.submissionId &&
			Boolean(stream(p0)) && stream(p0) === stream(p1) &&
			a0.url.includes('stream_id=' + encodeURIComponent(stream(p0))) &&
			a1.url.includes('stream_id=' + encodeURIComponent(stream(p1)));
	})()`), "prompts and scoped aborts carry matching submission ids and stream ids, and the fresh send uses a new id")
	require.Eventually(t, func() bool {
		attachments, err := realStore.ListAttachments(context.Background(), defaultOwnerID, id, strings.Split(strings.Split(page.string(`window.__prompts[0].url`), "/sessions/")[1], "/")[0])
		return err == nil && len(attachments) == 0
	}, 10*time.Second, 50*time.Millisecond, "stopped uploads release every staged row")
	promptURL := page.string(`window.__prompts[0].url`)
	sid := strings.Split(strings.Split(promptURL, "/sessions/")[1], "/")[0]
	require.NotEmpty(t, sid)
	t.Cleanup(func() { ro.cfg.Agent.Close(defaultOwnerID, sid) })
	page.stable()
	page.capture("26-390-stop-upload-staging")
}

func TestModifyAttachmentUncertainEvictionPreservesDraftBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	h := newPiHarness(t)
	ro := h.router
	ro.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, ro, map[string]any{"title": "Uncertain eviction", "body": counterBody})

	// The first multipart prompt is answered with a retained uncertain server
	// failure by the real idempotency layer. The test then evicts its detailed
	// outcome through the bounded cache and lets the real router answer the
	// exact retry's expired compact identity.
	var mu sync.Mutex
	firstPrompt := false
	var uncertainSessionID, uncertainSubmissionID string
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/prompt") {
			mu.Lock()
			intercept := !firstPrompt
			if intercept {
				firstPrompt = true
			}
			mu.Unlock()
			if intercept {
				bodyBytes, readErr := io.ReadAll(req.Body)
				req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
				clone := req.Clone(req.Context())
				clone.Body = io.NopCloser(bytes.NewReader(bodyBytes))
				upload, parseErr := parseAgentPromptUpload(clone, messages.EnglishUS)
				sid := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/api/agent/sessions/"), "/prompt")
				s := ro.cfg.Agent.Get(defaultOwnerID, sid)
				if readErr == nil && parseErr == nil && upload != nil && s != nil {
					mu.Lock()
					uncertainSessionID = sid
					uncertainSubmissionID = upload.SubmissionID
					mu.Unlock()
					rec := httptest.NewRecorder()
					serveReq := req.Clone(req.Context())
					serveReq.Body = io.NopCloser(bytes.NewReader(bodyBytes))
					serveReq = withOwnerResolved(ro, serveReq)
					ro.serveIdempotentAgentPrompt(rec, serveReq, s, upload, func(out http.ResponseWriter) agentPromptDelivery {
						writeJSON(out, http.StatusBadGateway, map[string]string{"error": "timed out waiting for pi response"})
						return agentPromptDelivery{turnID: "turn-unproven", deliveryCouldHaveOccurred: true}
					})
					for key, values := range rec.Header() {
						for _, value := range values {
							w.Header().Add(key, value)
						}
					}
					w.WriteHeader(rec.Code)
					_, _ = w.Write(rec.Body.Bytes())
					return
				}
			}
		}
		ro.ServeHTTP(w, req)
	})
	app := attachmentTestApp(t, ro, wrapped)

	_, csvPath, _ := attachmentTestFiles(t)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer closeTab()
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	page := attachmentBrowser{t, ctx}

	page.run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"))
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify' && document.querySelector('#modify-mode')?.dataset.attachmentsEnabled === 'true'`)
	page.stable()
	page.eval(`(() => {
		window.__promptResults = [];
		const original = window.fetch.bind(window);
		window.fetch = async (input, init = {}) => {
			const url = typeof input === 'string' ? input : input.url;
			const method = String(init.method || (typeof input !== 'string' ? input.method : 'GET') || 'GET').toUpperCase();
			const headers = Object.assign({}, init.headers || {});
			const header = name => {
				const key = Object.keys(headers).find(item => item.toLowerCase() === name.toLowerCase());
				return key === undefined ? '' : String(headers[key]);
			};
			let record = null;
			if (method === 'POST' && /\/api\/agent\/sessions\/[^/]+\/prompt/.test(url) && init.body instanceof FormData) {
				let submissionId = '';
				try { submissionId = JSON.parse(init.body.get('request')).submission_id || ''; } catch {}
				record = { submissionId, header: header('X-Exhibit-Submission-ID'), status: 0, replayed: '' };
				window.__promptResults.push(record);
			}
			const response = await original(input, init);
			if (record) {
				record.status = response.status;
				record.replayed = response.headers.get('X-Exhibit-Submission-Replayed') || '';
			}
			return response;
		};
	})()`)
	page.eval(`(() => {
		const field = document.querySelector('#modify-request');
		field.value = 'Uncertain upload';
		field.dispatchEvent(new Event('input', {bubbles: true}));
	})()`)
	page.chooseFiles("#modify-attach", []string{csvPath})
	page.wait(`document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)

	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#modify-request').value === 'Uncertain upload' && document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)
	page.wait(`document.querySelector('#modify-draft-status').textContent.includes('timed out waiting for pi response')`)

	var sid, submissionID string
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		sid, submissionID = uncertainSessionID, uncertainSubmissionID
		return sid != "" && submissionID != ""
	}, 10*time.Second, 20*time.Millisecond)
	t.Cleanup(func() { ro.cfg.Agent.Close(defaultOwnerID, sid) })
	s := ro.cfg.Agent.Get(defaultOwnerID, sid)
	require.NotNil(t, s)
	scope := agentSubmissionScope{ownerID: defaultOwnerID, sessionID: sid, streamID: s.StreamID}
	identity, ok := ro.agentSubmissions.acceptedSubmission(scope, submissionID)
	require.True(t, ok, "the uncertain server failure retained its compact identity")
	assert.True(t, identity.uncertain)
	for i := 0; i < maxAgentSubmissionsPerSession; i++ {
		fillerID := fmt.Sprintf("evict-%d", i)
		rec, role := ro.agentSubmissions.acquire(scope, fillerID, [32]byte{byte(i), 5, 9})
		require.Equal(t, agentSubmissionOwner, role)
		ro.agentSubmissions.complete(scope, fillerID, rec, bufferedAgentResponse{
			header: http.Header{"Content-Type": []string{"application/json"}},
			status: http.StatusAccepted,
		}, "", true)
	}
	ro.agentSubmissions.mu.Lock()
	var detailedStill bool
	if stored := ro.agentSubmissions.sessions[scope]; stored != nil {
		_, detailedStill = stored.records[submissionID]
	}
	ro.agentSubmissions.mu.Unlock()
	require.False(t, detailedStill, "per-stream eviction removed the detailed uncertain outcome")
	identity, ok = ro.agentSubmissions.acceptedSubmission(scope, submissionID)
	require.True(t, ok)
	assert.True(t, identity.uncertain)

	// Exact retry: the real server answers accepted:false with unknown outcome.
	// The composer must keep the words, files and submission identity.
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelector('#modify-request').value === 'Uncertain upload' && document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length === 1`)
	page.wait(`document.querySelector('#modify-draft-status').textContent.includes('The request may not have reached the agent')`)
	page.wait(`document.querySelector('#messages').textContent.includes('The request may not have reached the agent')`)
	require.Eventually(t, func() bool {
		return page.bool(`window.__promptResults?.length === 2`)
	}, 10*time.Second, 20*time.Millisecond)
	var results []struct {
		SubmissionID string `json:"submissionId"`
		Header       string `json:"header"`
		Status       int    `json:"status"`
		Replayed     string `json:"replayed"`
	}
	require.NoError(t, json.Unmarshal([]byte(page.string(`JSON.stringify(window.__promptResults)`)), &results))
	require.Len(t, results, 2)
	assert.Equal(t, results[0].SubmissionID, results[1].SubmissionID,
		"the unproven delivery preserves its submission identity for an exact retry")
	assert.Equal(t, results[0].SubmissionID, results[0].Header)
	assert.Equal(t, results[1].SubmissionID, results[1].Header)
	assert.Equal(t, http.StatusBadGateway, results[0].Status)
	assert.Equal(t, http.StatusAccepted, results[1].Status)
	assert.Equal(t, "true", results[1].Replayed, "the retry reached the replay path")
	assert.Zero(t, agentTurns(h), "the unverified delivery never reached the model")
	assert.Equal(t, "Uncertain upload", page.string(`document.querySelector('#modify-request').value`))
	assert.Equal(t, "1", page.string(`String(document.querySelectorAll('#modify-draft-attachments .modify-draft-file').length)`))
	assert.True(t, page.bool(`document.querySelector('#modify-stop').hidden`), "no phantom turn is stoppable")
	page.stable()
	page.capture("27-390-uncertain-eviction-keeps-draft")
}
