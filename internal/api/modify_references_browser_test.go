package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/dom"
	cdppage "github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Private Modify references through the real page, real Pi runtime, mock
// provider and real HTTP handlers (Exh-b81t). History controls are exercised
// separately; this covers the live composer, follow-up and reload contract.

type referenceCapturedPrompt struct {
	Path         string
	RawQuery     string
	ContentType  string
	SubmissionID string
	Body         []byte
}

type referencePromptCapture struct {
	mu      sync.Mutex
	prompts []referenceCapturedPrompt
}

func (c *referencePromptCapture) add(r *http.Request, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prompts = append(c.prompts, referenceCapturedPrompt{
		Path: r.URL.Path, RawQuery: r.URL.RawQuery,
		ContentType:  r.Header.Get("Content-Type"),
		SubmissionID: r.Header.Get(agentSubmissionIDHeader),
		Body:         append([]byte(nil), body...),
	})
}

func (c *referencePromptCapture) snapshot() []referenceCapturedPrompt {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]referenceCapturedPrompt(nil), c.prompts...)
}

type referenceMultipartFile struct {
	Name        string
	ContentType string
	Data        []byte
}

type referencePromptParts struct {
	Captured referenceCapturedPrompt
	Request  map[string]any
	Files    []referenceMultipartFile
}

func parseReferencePrompt(t *testing.T, captured referenceCapturedPrompt) referencePromptParts {
	t.Helper()
	mediaType, params, err := mime.ParseMediaType(captured.ContentType)
	require.NoError(t, err)
	require.Equal(t, "multipart/form-data", mediaType)
	require.NotEmpty(t, params["boundary"])
	reader := multipart.NewReader(bytes.NewReader(captured.Body), params["boundary"])
	out := referencePromptParts{Captured: captured}
	requests := 0
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		data, err := io.ReadAll(part)
		require.NoError(t, err)
		switch part.FormName() {
		case "request":
			requests++
			require.NoError(t, json.Unmarshal(data, &out.Request))
		case "files":
			out.Files = append(out.Files, referenceMultipartFile{
				Name: part.FileName(), ContentType: part.Header.Get("Content-Type"), Data: data,
			})
		default:
			t.Fatalf("unexpected multipart part %q", part.FormName())
		}
	}
	require.Equal(t, 1, requests)
	return out
}

func newModifyReferencesServer(t *testing.T, ro *Router, capture *referencePromptCapture) string {
	t.Helper()
	var handler http.Handler = ro
	if capture != nil {
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/prompt") {
				capture.add(r, []byte(readBodyKeep(r)))
			}
			ro.ServeHTTP(w, r)
		})
	}
	app := httptest.NewServer(handler)
	renderMux := http.NewServeMux()
	render := httptest.NewServer(renderMux)
	ro.cfg.AppOrigin, ro.cfg.RenderOrigin = app.URL, render.URL
	renderMux.Handle("/", ro.RenderHandler(testRenderStore(ro)))
	t.Cleanup(func() { app.CloseClientConnections(); app.Close(); render.Close() })
	return app.URL
}

type modifyReferencesBrowser struct {
	t   *testing.T
	ctx context.Context
}

func startReferencesBrowser(t *testing.T) (*modifyReferencesBrowser, func()) {
	t.Helper()
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	return &modifyReferencesBrowser{t, ctx}, func() { cancel(); closeTab() }
}

func (b *modifyReferencesBrowser) run(actions ...chromedp.Action[chromedp.Void]) {
	b.t.Helper()
	require.NoError(b.t, chromedp.Do(b.ctx, actions...))
}

func (b *modifyReferencesBrowser) eval(js string) {
	b.t.Helper()
	b.run(chromedp.Evaluate[chromedp.Void](js))
}

func (b *modifyReferencesBrowser) bool(js string) bool {
	b.t.Helper()
	value, err := chromedp.Run(b.ctx, chromedp.Evaluate[bool](js))
	require.NoError(b.t, err)
	return value
}

func (b *modifyReferencesBrowser) string(js string) string {
	b.t.Helper()
	value, err := chromedp.Run(b.ctx, chromedp.Evaluate[string](js))
	require.NoError(b.t, err)
	return value
}

func (b *modifyReferencesBrowser) wait(js string) {
	b.t.Helper()
	if err := chromedp.Do(b.ctx, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(30*time.Second))); err != nil {
		state, _ := chromedp.Run(context.WithoutCancel(b.ctx), chromedp.Evaluate[string](`JSON.stringify({
			url: location.href,
			mode: {...document.querySelector('#modify-mode')?.dataset},
			status: document.querySelector('#modify-draft-status')?.textContent,
			replyStatus: document.querySelector('#modify-reply-status')?.textContent,
			request: document.querySelector('#modify-request')?.value,
			reply: document.querySelector('#modify-reply-text')?.value,
			draft: document.querySelector('#modify-attachment-list')?.innerText,
			replyDraft: document.querySelector('#modify-reply-attachment-list')?.innerText,
			messages: [...document.querySelectorAll('#messages > *')].map(n => n.textContent.slice(0, 100)),
		})`))
		b.t.Fatalf("waiting for %s: %v\nstate: %s", js, err, state)
	}
}

func (b *modifyReferencesBrowser) stable() {
	b.t.Helper()
	b.wait(`location.href === 'about:blank' || (document.fonts?.status === 'loaded' && !document.activeViewTransition && !document.getAnimations().some(a => a.effect?.getTiming().iterations !== Infinity && a.playState === 'running'))`)
}

func (b *modifyReferencesBrowser) viewport(width, height int64) {
	b.t.Helper()
	b.run(chromedp.EmulateViewport(width, height))
	if b.bool(`location.href !== 'about:blank'`) {
		b.stable()
	}
}

func (b *modifyReferencesBrowser) capture(name string) {
	b.t.Helper()
	dir := os.Getenv("JIGSMITH_REVIEW_DIR")
	if dir == "" {
		return
	}
	b.stable()
	require.NoError(b.t, os.MkdirAll(dir, 0755))
	shot, err := chromedp.Run(b.ctx, chromedp.CaptureScreenshot())
	require.NoError(b.t, err)
	require.NoError(b.t, os.WriteFile(filepath.Join(dir, name+".png"), shot, 0644))
}

func (b *modifyReferencesBrowser) chooseFiles(button string, paths []string) {
	b.t.Helper()
	b.stable()
	_, err := chromedp.Call(b.ctx, cdppage.SetInterceptFileChooserDialog, cdppage.SetInterceptFileChooserDialogParams{Enabled: true})
	require.NoError(b.t, err)
	chooser, err := chromedp.Run(b.ctx, chromedp.WaitEvent(cdppage.FileChooserOpened, nil,
		chromedp.Click(chromedp.CSS(button))))
	require.NoError(b.t, err)
	require.NotZero(b.t, chooser.BackendNodeID)
	_, err = chromedp.Call(b.ctx, dom.SetFileInputFiles, dom.SetFileInputFilesParams{
		Files: paths, BackendNodeID: chooser.BackendNodeID,
	})
	require.NoError(b.t, err)
}

func (b *modifyReferencesBrowser) submitReply(text string) {
	b.t.Helper()
	b.eval(fmt.Sprintf(`(() => {
		const field = document.querySelector('#modify-reply-text');
		field.value = %q;
		field.dispatchEvent(new Event('input', {bubbles: true}));
		document.querySelector('#modify-reply').requestSubmit();
	})()`, text))
}

func (b *modifyReferencesBrowser) openConversation() {
	b.t.Helper()
	b.eval(`(() => {
		const control = [...document.querySelectorAll('#modify-conversation-open, #modify-grabber')]
			.find(el => !el.hidden && el.getClientRects().length);
		if (!control) throw new Error('no visible conversation opener');
		control.click();
	})()`)
	b.wait(`document.querySelector('#modify-mode').dataset.surface === 'conversation'`)
}

func (b *modifyReferencesBrowser) attachmentBarErrors(bar, list, picker, disclosure, chipClass string, count int) []string {
	b.t.Helper()
	raw := b.string(fmt.Sprintf(`(() => {
		const bar = document.querySelector(%q), list = document.querySelector(%q);
		const picker = document.querySelector(%q), disclosure = document.querySelector(%q);
		const errors = [];
		const visible = el => !!el && !el.hidden && getComputedStyle(el).display !== 'none' && el.getClientRects().length > 0;
		if (!visible(bar)) errors.push('bar not visible');
		if (!visible(picker)) errors.push('picker not visible');
		if (bar) {
			const r = bar.getBoundingClientRect();
			if (r.left < -0.5 || r.right > innerWidth + 0.5 || r.top < -0.5 || r.bottom > innerHeight + 0.5)
				errors.push('bar outside viewport ' + JSON.stringify(r) + ' pill=' + JSON.stringify(document.querySelector('#modify-pill')?.getBoundingClientRect()) + ' pip=' + JSON.stringify(document.querySelector('#pip')?.getBoundingClientRect()));
		}
		if (!visible(disclosure)) errors.push('disclosure not visible');
		else if (!disclosure.textContent.includes('Private mode') || !disclosure.textContent.includes('AI provider') || !disclosure.textContent.includes('charges'))
			errors.push('disclosure wording missing');
		const chips = [...(list?.querySelectorAll('.modify-attachment-chip') || [])];
		if (chips.length !== %d) errors.push('chips ' + chips.length + ' != %d');
		for (const chip of chips) {
			if (!visible(chip)) errors.push('chip hidden ' + chip.textContent.trim());
			const r = chip.getBoundingClientRect();
			if (r.left < -0.5 || r.right > innerWidth + 0.5) errors.push('chip outside width ' + JSON.stringify(r));
			if (%q && !chip.classList.contains(%q)) errors.push('chip class ' + chip.className);
		}
		if (document.documentElement.scrollWidth > innerWidth + 0.5)
			errors.push('horizontal overflow ' + document.documentElement.scrollWidth + ' > ' + innerWidth);
		return JSON.stringify(errors);
	})()`, bar, list, picker, disclosure, count, count, chipClass, chipClass))
	var errors []string
	require.NoError(b.t, json.Unmarshal([]byte(raw), &errors))
	return errors
}

func (b *modifyReferencesBrowser) assertAttachmentBar(surface, bar, list, picker, disclosure, chipClass string, count int) {
	b.t.Helper()
	errors := b.attachmentBarErrors(bar, list, picker, disclosure, chipClass, count)
	require.Empty(b.t, errors, "%s %dpx: %s", surface, b.width(), strings.Join(errors, "; "))
}

func (b *modifyReferencesBrowser) width() int {
	b.t.Helper()
	value, err := chromedp.Run(b.ctx, chromedp.Evaluate[int](`innerWidth`))
	require.NoError(b.t, err)
	return value
}

func agentReferenceRequests(h *piHarness) []string {
	h.llm.mu.Lock()
	defer h.llm.mu.Unlock()
	var out []string
	for _, turn := range h.llm.turns {
		if len(turn) == 0 || !strings.Contains(messageText(turn[0].Content), "You are the artifact builder") {
			continue
		}
		raw, _ := json.Marshal(turn)
		out = append(out, string(raw))
	}
	return out
}

func assertAgentReferencePayloads(t *testing.T, h *piHarness, from int, pngBase64, csvMarker string, want bool) int {
	t.Helper()
	all := agentReferenceRequests(h)
	requests := all[from:]
	require.NotEmpty(t, requests)
	found := false
	for _, request := range requests {
		if want {
			if strings.Contains(request, pngBase64) || strings.Contains(request, csvMarker) {
				found = true
			}
			assert.Equal(t, 1, strings.Count(request, pngBase64), "image bytes appear exactly once per provider request")
			assert.Equal(t, 1, strings.Count(request, csvMarker), "CSV text appears exactly once per provider request")
		} else {
			assert.NotContains(t, request, pngBase64, "cleared turn has no image bytes")
			assert.NotContains(t, request, csvMarker, "cleared turn has no CSV text")
		}
	}
	if want {
		require.True(t, found, "the provider saw the attached image and CSV")
	}
	return len(all)
}

func referenceFiles(t *testing.T) (pngPath string, pngData, csvData []byte) {
	t.Helper()
	dir := t.TempDir()
	pngData = modifyTestPNG(t, 24, 24)
	pngPath = filepath.Join(dir, "shot.png")
	require.NoError(t, os.WriteFile(pngPath, pngData, 0600))
	csvData = []byte("name,value\nlayout,1\nCSV_REFERENCE_MARKER\n")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "rows.csv"), csvData, 0600))
	return pngPath, pngData, csvData
}

func dropReferenceFile(b *modifyReferencesBrowser, name, mimeType string, data []byte) {
	b.t.Helper()
	b.eval(fmt.Sprintf(`(() => {
		const bytes = Uint8Array.from(atob(%q), c => c.charCodeAt(0));
		const dataTransfer = new DataTransfer();
		dataTransfer.items.add(new File([bytes], %q, { type: %q }));
		const form = document.querySelector('#modify-compose');
		for (const type of ['dragenter', 'dragover', 'drop']) {
			form.dispatchEvent(new DragEvent(type, { bubbles: true, cancelable: true, dataTransfer }));
		}
	})()`, base64.StdEncoding.EncodeToString(data), name, mimeType))
}

func TestModifyReferencesBrowser(t *testing.T) {
	h := newPiHarness(t)
	ro := h.router
	ro.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, ro, map[string]any{"title": "References", "body": counterBody})
	capture := &referencePromptCapture{}
	appURL := newModifyReferencesServer(t, ro, capture)
	browser, closeBrowser := startReferencesBrowser(t)
	defer closeBrowser()
	page := browser

	pngPath, pngData, csvData := referenceFiles(t)
	csvMarker := "CSV_REFERENCE_MARKER"
	page.viewport(1280, 800)
	page.run(chromedp.Navigate(appURL + "/artifacts/" + id + "?modify=1"))
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify' && document.querySelector('#modify-conversation')?.dataset.attachmentsEnabled === 'true'`)
	page.stable()
	page.eval(`(() => {
		const field = document.querySelector('#modify-request');
		field.value = 'Summarize these references';
		field.dispatchEvent(new Event('input', {bubbles: true}));
	})()`)

	// Real file picker for the PNG, then a dropped CSV file.
	page.chooseFiles("#modify-attach", []string{pngPath})
	page.wait(`document.querySelectorAll('#modify-attachment-list .modify-attachment-chip.is-draft').length === 1`)
	dropReferenceFile(page, "rows.csv", "text/csv", csvData)
	page.wait(`document.querySelectorAll('#modify-attachment-list .modify-attachment-chip.is-draft').length === 2`)
	require.Equal(t, []string{"shot.png", "rows.csv"}, page.runResult(`[...document.querySelectorAll('#modify-attachment-list .modify-attachment-chip .modify-attachment-name')].map(el => el.textContent)`))
	require.True(t, page.bool(`(() => { const img = document.querySelector('#modify-attachment-list .modify-attachment-thumb'); return !!img && img.complete && img.naturalWidth > 0; })()`))
	require.False(t, page.bool(`document.querySelector('#modify-send').disabled`))
	page.assertAttachmentBar("artifact", "#modify-attachments", "#modify-attachment-list", "#modify-attach", "#modify-attachments-disclosure", "is-draft", 2)
	page.capture("01-1280-composer-draft")

	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`new URLSearchParams(location.search).has('saved_session')`)
	sid := page.string(`new URLSearchParams(location.search).get('saved_session')`)
	require.NotEmpty(t, sid)
	t.Cleanup(func() { ro.cfg.Agent.Close(defaultOwnerID, sid) })
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelectorAll('#messages .modify-message-user').length === 1 && document.querySelectorAll('#modify-attachment-list .modify-attachment-chip.is-saved').length === 2`)

	prompts := capture.snapshot()
	require.Len(t, prompts, 1)
	first := parseReferencePrompt(t, prompts[0])
	require.Equal(t, "/api/agent/sessions/"+sid+"/prompt", first.Captured.Path)
	query, err := url.ParseQuery(first.Captured.RawQuery)
	require.NoError(t, err)
	assert.Equal(t, "1", query.Get("idle_only"))
	require.NotEmpty(t, query.Get("stream_id"))
	assert.True(t, agent.ValidSubmissionID(first.Captured.SubmissionID))
	assert.Equal(t, "Summarize these references", first.Request["message"])
	assert.Equal(t, float64(0), first.Request["attachment_revision"])
	assert.Equal(t, []any{map[string]any{"file": float64(0)}, map[string]any{"file": float64(1)}}, first.Request["attachments"])
	require.Len(t, first.Files, 2)
	assert.Equal(t, "shot.png", first.Files[0].Name)
	assert.Equal(t, "image/png", first.Files[0].ContentType)
	assert.Equal(t, pngData, first.Files[0].Data)
	assert.Equal(t, "rows.csv", first.Files[1].Name)
	assert.Equal(t, "text/csv", first.Files[1].ContentType)
	assert.Equal(t, csvData, first.Files[1].Data)

	live := ro.cfg.Agent.Get(defaultOwnerID, sid)
	require.NotNil(t, live)
	var ids []string
	require.Eventually(t, func() bool {
		attachments, revision, _ := modifyPromptTicketState(t, ro, sid, live.StreamID, "")
		if len(attachments) != 2 || revision != 1 {
			return false
		}
		ids = []string{attachments[0].ID, attachments[1].ID}
		return true
	}, 15*time.Second, 20*time.Millisecond)
	waitModifyPromptSaved(t, ro, id, sid, ids)
	pngBase64 := base64.StdEncoding.EncodeToString(modifyPromptStoredBytes(t, ro, id, sid, ids[0]))
	providerBeforeFollowup := assertAgentReferencePayloads(t, h, 0, pngBase64, csvMarker, true)
	for _, system := range h.llm.systemPrompts() {
		assert.NotContains(t, system, pngBase64)
		assert.NotContains(t, system, csvMarker)
	}

	page.openConversation()
	page.wait(`document.querySelectorAll('#modify-reply-attachment-list .modify-attachment-chip.is-saved').length === 2`)
	page.assertAttachmentBar("conversation", "#modify-reply-attachments", "#modify-reply-attachment-list", "#modify-reply-attach", "#modify-reply-attachments-disclosure", "is-saved", 2)
	page.capture("02-1280-conversation-active")

	// A plain follow-up inherits the active set: IDs only, no new file parts.
	page.submitReply("Make the header smaller")
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelectorAll('#messages .modify-message-user').length === 2 && document.querySelectorAll('#modify-reply-attachment-list .modify-attachment-chip.is-saved').length === 2`)
	prompts = capture.snapshot()
	require.Len(t, prompts, 2)
	second := parseReferencePrompt(t, prompts[1])
	require.NotEqual(t, first.Captured.SubmissionID, second.Captured.SubmissionID)
	assert.True(t, agent.ValidSubmissionID(second.Captured.SubmissionID))
	assert.Equal(t, "Make the header smaller", second.Request["message"])
	assert.Equal(t, float64(1), second.Request["attachment_revision"])
	assert.Equal(t, []any{map[string]any{"id": ids[0]}, map[string]any{"id": ids[1]}}, second.Request["attachments"])
	require.Empty(t, second.Files)
	require.Eventually(t, func() bool { return len(agentReferenceRequests(h)) > providerBeforeFollowup }, 15*time.Second, 20*time.Millisecond)
	providerBeforeClear := assertAgentReferencePayloads(t, h, providerBeforeFollowup, pngBase64, csvMarker, true)

	page.viewport(390, 844)
	page.assertAttachmentBar("conversation", "#modify-reply-attachments", "#modify-reply-attachment-list", "#modify-reply-attach", "#modify-reply-attachments-disclosure", "is-saved", 2)
	page.capture("03-390-conversation-inherited")

	// Reload recovers the same ordered active set without calling the provider.
	providerBeforeReload := len(agentReferenceRequests(h))
	promptsBeforeReload := len(capture.snapshot())
	_, err = chromedp.RunResponse(page.ctx, chromedp.Reload())
	require.NoError(t, err)
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify' && document.querySelector('#modify-conversation')?.dataset.attachmentsEnabled === 'true'`)
	if !page.bool(`document.querySelector('#modify-mode').dataset.surface === 'conversation'`) {
		page.openConversation()
	}
	page.wait(`document.querySelector('#modify-mode').dataset.surface === 'conversation' && document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelectorAll('#modify-reply-attachment-list .modify-attachment-chip.is-saved').length === 2`)
	require.Equal(t, providerBeforeReload, len(agentReferenceRequests(h)), "reload must not call the provider")
	require.Equal(t, promptsBeforeReload, len(capture.snapshot()), "reload must not submit files")
	active, revision, _ := modifyPromptTicketState(t, ro, sid, live.StreamID, "")
	require.Len(t, active, 2)
	assert.Equal(t, ids[0], active[0].ID)
	assert.Equal(t, ids[1], active[1].ID)
	assert.Equal(t, uint64(1), revision)
	page.assertAttachmentBar("conversation", "#modify-reply-attachments", "#modify-reply-attachment-list", "#modify-reply-attach", "#modify-reply-attachments-disclosure", "is-saved", 2)
	page.capture("04-390-reloaded-active")

	page.viewport(320, 640)
	page.assertAttachmentBar("conversation", "#modify-reply-attachments", "#modify-reply-attachment-list", "#modify-reply-attach", "#modify-reply-attachments-disclosure", "is-saved", 2)
	page.capture("05-320-conversation-active")
	page.eval(`document.activeElement?.blur?.()`)
	page.run(chromedp.KeyEvent(kb.Escape))
	page.wait(`document.querySelector('#modify-mode').dataset.surface === 'artifact'`)
	page.stable()
	page.capture("06-320-composer-active")
	if errs := page.attachmentBarErrors("#modify-attachments", "#modify-attachment-list", "#modify-attach", "#modify-attachments-disclosure", "is-saved", 2); len(errs) > 0 {
		// Known layout failure at 320px on the artifact surface: reported, not
		// hidden by editing production here. Continue so the clear flow still runs.
		t.Errorf("artifact 320px: %s", strings.Join(errs, "; "))
	}

	// Clear sends an explicit empty selection; the next provider request has no files.
	page.viewport(390, 844)
	page.openConversation()
	page.wait(`document.querySelectorAll('#modify-reply-attachment-list .modify-attachment-chip.is-saved').length === 2`)
	page.run(chromedp.Click(chromedp.CSS("#modify-reply-clear-attachments")))
	page.wait(`!document.querySelector('#modify-reply-attachments-empty').hidden && document.querySelectorAll('#modify-reply-attachment-list .modify-attachment-chip').length === 0`)
	assert.Contains(t, page.string(`document.querySelector('#modify-reply-attachments-empty').textContent`), "No files will be sent")
	page.assertAttachmentBar("conversation", "#modify-reply-attachments", "#modify-reply-attachment-list", "#modify-reply-attach", "#modify-reply-attachments-disclosure", "", 0)
	page.capture("07-390-cleared")

	page.submitReply("Now ignore the files")
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelectorAll('#messages .modify-message-user').length === 3 && document.querySelectorAll('#modify-reply-attachment-list .modify-attachment-chip').length === 0`)
	prompts = capture.snapshot()
	require.Len(t, prompts, 3)
	clearPrompt := parseReferencePrompt(t, prompts[2])
	assert.Equal(t, "Now ignore the files", clearPrompt.Request["message"])
	assert.Equal(t, float64(1), clearPrompt.Request["attachment_revision"])
	assert.Equal(t, []any{}, clearPrompt.Request["attachments"])
	require.Empty(t, clearPrompt.Files)
	require.Eventually(t, func() bool { return len(agentReferenceRequests(h)) > providerBeforeClear }, 15*time.Second, 20*time.Millisecond)
	assertAgentReferencePayloads(t, h, providerBeforeClear, pngBase64, csvMarker, false)
	active, revision, _ = modifyPromptTicketState(t, ro, sid, live.StreamID, "")
	assert.Empty(t, active)
	assert.Equal(t, uint64(2), revision)

}

func (b *modifyReferencesBrowser) runResult(js string) []string {
	b.t.Helper()
	value, err := chromedp.Run(b.ctx, chromedp.Evaluate[[]string](js))
	require.NoError(b.t, err)
	return value
}

func TestModifyReferencesGuardRefusalKeepsDraftBrowser(t *testing.T) {
	h := newPiHarnessWith(t, false, mockGuardrail)
	ro := h.router
	ro.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, ro, map[string]any{"title": "Guard", "body": counterBody})
	capture := &referencePromptCapture{}
	appURL := newModifyReferencesServer(t, ro, capture)
	page, closeBrowser := startReferencesBrowser(t)
	defer closeBrowser()
	pngPath, _, _ := referenceFiles(t)
	before := storageUsed(t, ro)

	page.viewport(390, 844)
	page.run(chromedp.Navigate(appURL + "/artifacts/" + id + "?modify=1"))
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify' && document.querySelector('#modify-conversation')?.dataset.attachmentsEnabled === 'true'`)
	page.eval(`(() => {
		const field = document.querySelector('#modify-request');
		field.value = 'mock-policy-violation use this reference';
		field.dispatchEvent(new Event('input', {bubbles: true}));
	})()`)
	page.chooseFiles("#modify-attach", []string{pngPath})
	page.wait(`document.querySelectorAll('#modify-attachment-list .modify-attachment-chip.is-draft').length === 1`)
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`document.querySelector('#modify-draft-status').textContent.includes('usage policy') && document.querySelectorAll('#modify-attachment-list .modify-attachment-chip.is-draft').length === 1`)
	assert.Contains(t, page.string(`document.querySelector('#modify-request').value`), "mock-policy-violation")
	assert.Equal(t, "shot.png", page.string(`document.querySelector('#modify-attachment-list .modify-attachment-chip .modify-attachment-name').textContent`))
	prompts := capture.snapshot()
	require.Len(t, prompts, 1)
	parts := parseReferencePrompt(t, prompts[0])
	assert.Equal(t, "mock-policy-violation use this reference", parts.Request["message"])
	require.Len(t, parts.Files, 1)
	sid := strings.Split(strings.TrimPrefix(parts.Captured.Path, "/api/agent/sessions/"), "/prompt")[0]
	require.NotEmpty(t, sid)
	t.Cleanup(func() { ro.cfg.Agent.Close(defaultOwnerID, sid) })
	rows, err := ro.cfg.Store.ListAttachments(t.Context(), defaultOwnerID, id, sid)
	require.NoError(t, err)
	assert.Empty(t, rows, "a refused upload leaves no staged row")
	assert.Equal(t, before, storageUsed(t, ro), "a refused upload releases its bytes")
	assert.Zero(t, agentTurns(h), "the blocked turn never reached the agent model")
	assert.False(t, page.bool(`document.querySelector('#modify-send').disabled`), "the retained draft is still sendable")
	page.capture("08-390-guard-refusal-draft")
}

func TestModifyReferencesDisabledByDefaultBrowser(t *testing.T) {
	h := newPiHarness(t)
	ro := h.router
	require.False(t, ro.cfg.ModifyAttachmentsEnabled, "the opt-in defaults off")
	id := createArtifact(t, ro, map[string]any{"title": "Disabled", "body": counterBody})
	capture := &referencePromptCapture{}
	appURL := newModifyReferencesServer(t, ro, capture)
	page, closeBrowser := startReferencesBrowser(t)
	defer closeBrowser()

	page.viewport(390, 844)
	page.run(chromedp.Navigate(appURL + "/artifacts/" + id + "?modify=1"))
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify'`)
	page.wait(`document.querySelector('#modify-conversation').dataset.attachmentsEnabled !== 'true'`)
	assert.True(t, page.bool(`(() => {
		const attach = document.querySelector('#modify-attach');
		const input = document.querySelector('#modify-file-input');
		const reply = document.querySelector('#modify-reply-attach');
		const replyInput = document.querySelector('#modify-reply-file-input');
		return attach.hidden && attach.disabled && input.disabled && reply.hidden && reply.disabled && replyInput.disabled;
	})()`))
	page.eval(`(() => {
		const field = document.querySelector('#modify-request');
		field.value = 'Make the button purple';
		field.dispatchEvent(new Event('input', {bubbles: true}));
	})()`)
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`new URLSearchParams(location.search).has('saved_session') && document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelectorAll('#messages .modify-message-user').length === 1`)
	sid := page.string(`new URLSearchParams(location.search).get('saved_session')`)
	t.Cleanup(func() { ro.cfg.Agent.Close(defaultOwnerID, sid) })
	prompts := capture.snapshot()
	require.Len(t, prompts, 1)
	assert.True(t, strings.HasPrefix(prompts[0].ContentType, "application/json"), prompts[0].ContentType)
	assert.Empty(t, prompts[0].SubmissionID)
	var body map[string]any
	require.NoError(t, json.Unmarshal(prompts[0].Body, &body))
	assert.Equal(t, "Make the button purple", body["message"])
	rows, err := ro.cfg.Store.ListAttachments(t.Context(), defaultOwnerID, id, sid)
	require.NoError(t, err)
	assert.Empty(t, rows)
	page.capture("09-390-disabled")
}
