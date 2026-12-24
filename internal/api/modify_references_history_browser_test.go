package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Real Chromium History exercise over the real handlers, file store, Pi
// runtime and mock provider (Exh-b81t): saved files keep their message order
// and preview/download lazily, browsing makes no inference, cold Continue
// starts off and reuses only an explicit selection, restore can carry the same
// explicit choice, and confirmed removal tombstones every occurrence across
// messages and reloads.

func referenceAwaitJSON(t *testing.T, page *modifyReferencesBrowser, expression string) string {
	t.Helper()
	value, err := chromedp.Run(page.ctx, chromedp.Evaluate[string](expression, chromedp.EvalAwaitPromise))
	require.NoError(t, err)
	return value
}

func referenceAttachmentIDs(t *testing.T, ro *Router, artifactID, sessionID string) (pngID, csvID string) {
	t.Helper()
	require.Eventually(t, func() bool {
		rows, err := ro.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, artifactID, sessionID)
		if err != nil {
			return false
		}
		pngID, csvID = "", ""
		for _, row := range rows {
			if row.Status != store.AttachmentSaved {
				continue
			}
			switch row.Name {
			case "shot.png":
				pngID = row.ID
			case "rows.csv":
				csvID = row.ID
			}
		}
		return pngID != "" && csvID != ""
	}, 15*time.Second, 20*time.Millisecond, "saved History attachments did not appear")
	return pngID, csvID
}

func referenceUserAttachmentIDs(tr *store.Transcript) [][]string {
	var out [][]string
	for _, message := range agent.Messages(tr) {
		if message.Role != "user" || len(message.Attachments) == 0 {
			continue
		}
		ids := make([]string, len(message.Attachments))
		for i, attachment := range message.Attachments {
			ids[i] = attachment.ID
		}
		out = append(out, ids)
	}
	return out
}

func TestModifyReferencesHistoryBrowser(t *testing.T) {
	h := newPiHarness(t)
	ro := h.router
	ro.cfg.ModifyAttachmentsEnabled = true
	id := createArtifact(t, ro, map[string]any{"title": "References History", "body": counterBody})
	capture := &referencePromptCapture{}
	appURL := newModifyReferencesServer(t, ro, capture)
	page, closeBrowser := startReferencesBrowser(t)
	defer closeBrowser()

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
	page.chooseFiles("#modify-attach", []string{pngPath})
	page.wait(`document.querySelectorAll('#modify-attachment-list .modify-attachment-chip.is-draft').length === 1`)
	dropReferenceFile(page, "rows.csv", "text/csv", csvData)
	page.wait(`document.querySelectorAll('#modify-attachment-list .modify-attachment-chip.is-draft').length === 2`)
	page.run(chromedp.Click(chromedp.CSS("#modify-send")))
	page.wait(`new URLSearchParams(location.search).has('saved_session')`)
	sid := page.string(`new URLSearchParams(location.search).get('saved_session')`)
	require.NotEmpty(t, sid)
	t.Cleanup(func() { ro.cfg.Agent.Close(defaultOwnerID, sid) })
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelectorAll('#messages .modify-message-user').length === 1`)

	pngID, csvID := referenceAttachmentIDs(t, ro, id, sid)
	storedPNG := modifyPromptStoredBytes(t, ro, id, sid, pngID)
	pngBase64 := base64.StdEncoding.EncodeToString(storedPNG)
	require.Equal(t, pngData, storedPNG)

	// The original turn projected both files, and neither entered the system prompt.
	firstRequests := agentReferenceRequests(h)
	require.NotEmpty(t, firstRequests)
	for _, request := range firstRequests {
		assert.Equal(t, 1, strings.Count(request, pngBase64), "the PNG appears once per first-turn provider request")
		assert.Equal(t, 1, strings.Count(request, csvMarker), "the CSV appears once per first-turn provider request")
	}
	for _, system := range h.llm.systemPrompts() {
		assert.NotContains(t, system, pngBase64)
		assert.NotContains(t, system, csvMarker)
	}
	providerAfterFirst := len(firstRequests)
	promptsAfterFirst := len(capture.snapshot())
	versionBeforeBrowse, err := ro.cfg.Store.HeadVersionSeq(context.Background(), defaultOwnerID, id)
	require.NoError(t, err)

	// Stop the process so History is genuinely cold, not attached to a live run.
	closeAndWait(t, ro, sid)
	require.Nil(t, ro.cfg.Agent.Get(defaultOwnerID, sid))

	// Reading History uses the real saved-conversation route and makes no
	// inference, starts no process and changes no version.
	page.run(chromedp.Navigate(appURL + "/artifacts/" + id + "?conversation=" + sid))
	page.wait(`document.querySelector('#modify-mode')?.dataset.intent === 'modify' && document.querySelector('#modify-mode').dataset.modifyReadingHistory === 'true' && document.querySelector('#history-view')?.dataset.historyView === 'transcript' && document.querySelector('#history-view').dataset.historySession === ` + fmt.Sprintf("%q", sid) + ` && document.querySelectorAll('#history-messages .modify-attachment').length === 2`)
	page.stable()
	assert.Equal(t, providerAfterFirst, len(agentReferenceRequests(h)), "reading History calls no provider")
	assert.Equal(t, promptsAfterFirst, len(capture.snapshot()), "reading History sends no prompt")
	assert.Nil(t, ro.cfg.Agent.Get(defaultOwnerID, sid), "reading History starts no process")
	versionAfterBrowse, err := ro.cfg.Store.HeadVersionSeq(context.Background(), defaultOwnerID, id)
	require.NoError(t, err)
	assert.Equal(t, versionBeforeBrowse, versionAfterBrowse, "reading History changes no version")

	// The list and transcript are both real swaps into #history.
	page.run(chromedp.Click(chromedp.CSS("#history-view [data-history-list]")))
	page.wait(`document.querySelector('#history-view')?.dataset.historyView === 'list' && !!document.querySelector('#history-view [data-history-transcript=` + fmt.Sprintf("%q", sid) + `]')`)
	page.capture("history-1280-list")
	page.run(chromedp.Click(chromedp.CSS("#history-view [data-history-transcript=" + fmt.Sprintf("%q", sid) + "]")))
	page.wait(`document.querySelector('#history-view')?.dataset.historyView === 'transcript' && document.querySelector('#history-view').dataset.historySession === ` + fmt.Sprintf("%q", sid) + ` && document.querySelectorAll('#history-messages .modify-attachment').length === 2`)
	page.stable()

	require.Equal(t, []string{"shot.png", "rows.csv"}, page.runResult(`[...document.querySelectorAll('#history-messages .msg.user .modify-attachment-open .modify-attachment-name')].map(el => el.textContent)`))

	// The PNG preview resolves its owner-only bytes lazily; the CSV stays a document chip.
	page.eval(fmt.Sprintf(`document.querySelector('#history-messages [data-attachment-id="%s"]')?.scrollIntoView({block: 'center'})`, pngID))
	page.wait(fmt.Sprintf(`(() => {
		const item = document.querySelector('#history-messages [data-attachment-id="%s"]');
		const img = item?.querySelector('img.modify-attachment-thumb');
		return !!img && img.complete && img.naturalWidth > 0 && img.src.startsWith('blob:');
	})()`, pngID))
	assert.False(t, page.bool(fmt.Sprintf(`!!document.querySelector('#history-messages [data-attachment-id="%s"] img.modify-attachment-thumb')`, csvID)))

	// Download uses the same private bytes, with the safe filename and no navigation.
	page.eval(`(() => {
		window.__historyDownload = null;
		HTMLAnchorElement.prototype.click = function() {
			if (this.download) window.__historyDownload = {name: this.download, href: this.href};
		};
	})()`)
	page.run(chromedp.Click(chromedp.CSS(fmt.Sprintf(`#history-messages [data-attachment-id="%s"] [data-attachment-open]`, pngID))))
	page.wait(`window.__historyDownload?.name === 'shot.png' && window.__historyDownload.href.startsWith('blob:')`)
	downloaded := referenceAwaitJSON(t, page, `(async () => {
		const response = await fetch(window.__historyDownload.href);
		const blob = await response.blob();
		const bytes = new Uint8Array(await blob.arrayBuffer());
		let binary = '';
		for (let i = 0; i < bytes.length; i += 0x8000) {
			binary += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
		}
		return JSON.stringify({size: blob.size, type: blob.type, data: btoa(binary)});
	})()`)
	var download struct {
		Size int    `json:"size"`
		Type string `json:"type"`
		Data string `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(downloaded), &download))
	assert.Equal(t, len(storedPNG), download.Size)
	assert.Equal(t, "image/png", download.Type)
	assert.Equal(t, pngBase64, download.Data, "download returned the private PNG bytes")
	assert.Equal(t, providerAfterFirst, len(agentReferenceRequests(h)), "preview and download call no provider")
	assert.Equal(t, promptsAfterFirst, len(capture.snapshot()), "preview and download send no prompt")

	// The desktop History view keeps the original message order and chips.
	page.eval(`document.querySelector('.modify-transcript').scrollTop = 0`)
	page.stable()
	page.capture("history-1280-transcript")

	// A stopped conversation offers reuse initially off, with both files named.
	require.Eventually(t, func() bool {
		return page.bool(`document.querySelectorAll('.history-reuse input[type=checkbox]').length === 2`)
	}, 10*time.Second, 20*time.Millisecond, "the Continue card offered no reuse choices")
	stateRaw := page.string(`JSON.stringify({
		legend: document.querySelector('.history-reuse legend')?.textContent || '',
		choices: [...document.querySelectorAll('.history-reuse input[type=checkbox]')].map(input => ({
			id: input.value, checked: input.checked, label: input.closest('label')?.textContent.trim() || ''
		})),
		use: [...document.querySelectorAll('#history-messages [data-attachment-use]')].map(button => button.getAttribute('aria-pressed')),
		composer: [...document.querySelectorAll('#modify-reply-attachment-list .modify-attachment-chip')].map(chip => chip.dataset.attachmentId || '')
	})`)
	var reuseState struct {
		Legend  string `json:"legend"`
		Choices []struct {
			ID      string `json:"id"`
			Checked bool   `json:"checked"`
			Label   string `json:"label"`
		} `json:"choices"`
		Use      []string `json:"use"`
		Composer []string `json:"composer"`
	}
	require.NoError(t, json.Unmarshal([]byte(stateRaw), &reuseState))
	assert.Equal(t, "Use files from this conversation again", reuseState.Legend)
	require.Len(t, reuseState.Choices, 2)
	assert.Equal(t, pngID, reuseState.Choices[0].ID)
	assert.Equal(t, csvID, reuseState.Choices[1].ID)
	assert.Contains(t, reuseState.Choices[0].Label, "shot.png")
	assert.Contains(t, reuseState.Choices[1].Label, "rows.csv")
	for _, choice := range reuseState.Choices {
		assert.False(t, choice.Checked, "reuse starts off")
	}
	for _, pressed := range reuseState.Use {
		assert.Equal(t, "false", pressed)
	}
	assert.Empty(t, reuseState.Composer, "cold History adds no files before Continue")

	page.viewport(390, 844)
	page.eval(`document.querySelector('.modify-transcript').scrollTop = 0`)
	page.stable()
	page.capture("history-390-transcript")

	// Select only the CSV; selecting stays passive until Continue.
	page.eval(fmt.Sprintf(`document.querySelector('.history-reuse input[value="%s"]').scrollIntoView({block: 'center'})`, csvID))
	page.run(chromedp.Click(chromedp.CSS(fmt.Sprintf(`.history-reuse input[value="%s"]`, csvID))))
	page.wait(fmt.Sprintf(`(() => {
		const csv = document.querySelector('.history-reuse input[value="%s"]');
		const png = document.querySelector('.history-reuse input[value="%s"]');
		const csvUse = document.querySelector('#history-messages [data-attachment-id="%s"] [data-attachment-use]');
		const pngUse = document.querySelector('#history-messages [data-attachment-id="%s"] [data-attachment-use]');
		return csv?.checked && !png?.checked && csvUse?.getAttribute('aria-pressed') === 'true' && pngUse?.getAttribute('aria-pressed') === 'false';
	})()`, csvID, pngID, csvID, pngID))
	assert.Equal(t, providerAfterFirst, len(agentReferenceRequests(h)), "selecting a History file calls no provider")
	assert.Equal(t, promptsAfterFirst, len(capture.snapshot()), "selecting a History file sends no prompt")
	page.stable()
	page.capture("history-390-reuse-csv-selected")

	// Continue resumes the same conversation and stages only the explicit CSV.
	page.run(chromedp.Click(chromedp.CSS("#resume-card [data-resume]")))
	page.wait(`document.querySelector('#modify-mode').dataset.modifyReadingHistory !== 'true' && document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelectorAll('#modify-reply-attachment-list .modify-attachment-chip.is-saved').length === 1`)
	require.Eventually(t, func() bool {
		live := ro.cfg.Agent.Get(defaultOwnerID, sid)
		return live != nil
	}, 10*time.Second, 20*time.Millisecond, "Continue did not resume the stopped conversation")
	assert.Equal(t, csvID, page.string(`document.querySelector('#modify-reply-attachment-list .modify-attachment-chip.is-saved').dataset.attachmentId`))
	assert.Equal(t, []string{"rows.csv"}, page.runResult(`[...document.querySelectorAll('#modify-reply-attachment-list .modify-attachment-name')].map(el => el.textContent)`))
	assert.Equal(t, providerAfterFirst, len(agentReferenceRequests(h)), "Continue alone calls no provider")
	assert.Equal(t, promptsAfterFirst, len(capture.snapshot()), "Continue alone sends no prompt")
	page.capture("history-390-continued-csv")

	// Sending after cold Continue projects the explicit CSV and never the previous PNG.
	page.submitReply("Use only the CSV table")
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelectorAll('#messages .modify-message-user, #messages .msg.user').length === 2`)
	require.Eventually(t, func() bool {
		return len(agentReferenceRequests(h)) > providerAfterFirst
	}, 15*time.Second, 20*time.Millisecond, "the follow-up never reached the provider")
	secondRequests := agentReferenceRequests(h)[providerAfterFirst:]
	require.NotEmpty(t, secondRequests)
	for _, request := range secondRequests {
		assert.NotContains(t, request, pngBase64, "reusing only the CSV must not project the previous PNG")
		assert.Equal(t, 1, strings.Count(request, csvMarker), "the explicit CSV appears once per follow-up provider request")
	}

	// The accepted follow-up is kept with only the CSV, after the original turn.
	require.Eventually(t, func() bool {
		tr, err := ro.cfg.Store.GetTranscript(context.Background(), defaultOwnerID, id, sid)
		if err != nil || tr == nil {
			return false
		}
		groups := referenceUserAttachmentIDs(tr)
		return len(groups) >= 2 && len(groups[0]) == 2 && groups[0][0] == pngID && groups[0][1] == csvID &&
			len(groups[1]) == 1 && groups[1][0] == csvID
	}, 15*time.Second, 20*time.Millisecond, "the second turn was not kept with only the reused CSV")
	tr, err := ro.cfg.Store.GetTranscript(context.Background(), defaultOwnerID, id, sid)
	require.NoError(t, err)
	conversationVersion := tr.VersionSeq
	require.Positive(t, conversationVersion)

	closeAndWait(t, ro, sid)
	require.Eventually(t, func() bool {
		rows, err := ro.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, id, sid)
		return err == nil && len(rows) == 2
	}, 10*time.Second, 20*time.Millisecond)

	// Move the artifact ahead and restore the conversation's version while
	// carrying an explicit reuse choice into the continued conversation.
	providerBeforeRestore := len(agentReferenceRequests(h))
	restoredBody := artifactBody(t, ro, id)
	patchArtifact(t, ro, id, map[string]any{"body": restoredBody + "\n<!-- changed after conversation -->"})
	headAfterExternal, err := ro.cfg.Store.HeadVersionSeq(context.Background(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Greater(t, headAfterExternal, conversationVersion)

	page.run(chromedp.Navigate(appURL + "/artifacts/" + id + "?conversation=" + sid))
	page.wait(`document.querySelector('#history-view')?.dataset.historyView === 'transcript' && document.querySelectorAll('#history-messages .msg.user').length === 2 && document.querySelector('#resume-card')?.dataset.headSeq === ` + fmt.Sprintf("%q", fmt.Sprint(headAfterExternal)) + ` && !!document.querySelector('#resume-card [data-resume][data-rollback]:not([data-rollback="0"])')`)
	page.wait(fmt.Sprintf(`document.querySelectorAll('.history-reuse input[type=checkbox]').length === 1 && document.querySelector('.history-reuse input[type=checkbox]').value === %q && document.querySelector('.history-reuse input[type=checkbox]').checked === false`, csvID))
	page.viewport(1280, 800)
	page.stable()
	require.Equal(t, []string{"shot.png", "rows.csv", "rows.csv"}, page.runResult(`[...document.querySelectorAll('#history-messages .modify-attachment-open .modify-attachment-name')].map(el => el.textContent)`))
	assert.Equal(t, providerBeforeRestore, len(agentReferenceRequests(h)), "loading a stale conversation calls no provider")

	page.eval(`document.querySelector('.history-reuse input[type=checkbox]').scrollIntoView({block: 'center'})`)
	page.run(chromedp.Click(chromedp.CSS(".history-reuse input[type=checkbox]")))
	page.wait(`document.querySelector('.history-reuse input[type=checkbox]').checked === true`)
	page.stable()
	page.capture("history-1280-restore-csv-selected")

	page.run(chromedp.Click(chromedp.CSS(`#resume-card [data-resume][data-rollback]:not([data-rollback="0"])`)))
	page.wait(`document.querySelector('#modify-mode').dataset.modifyReadingHistory !== 'true' && document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelectorAll('#modify-reply-attachment-list .modify-attachment-chip.is-saved').length === 1 && document.querySelector('#modify-reply-attachment-list .modify-attachment-chip.is-saved').dataset.attachmentId === ` + fmt.Sprintf("%q", csvID))
	assert.Equal(t, restoredBody, artifactBody(t, ro, id), "Restore and continue restored the conversation's version")
	assert.Equal(t, providerBeforeRestore, len(agentReferenceRequests(h)), "restore and continue call no provider")
	assert.Equal(t, []string{"rows.csv"}, page.runResult(`[...document.querySelectorAll('#modify-reply-attachment-list .modify-attachment-name')].map(el => el.textContent)`))

	// Sending after Restore + Continue projects the explicitly selected CSV.
	page.submitReply("Use the CSV after restore")
	page.wait(`document.querySelector('#modify-mode').dataset.run === 'idle' && document.querySelectorAll('#messages .modify-message-user, #messages .msg.user').length === 3`)
	require.Eventually(t, func() bool {
		return len(agentReferenceRequests(h)) > providerBeforeRestore
	}, 15*time.Second, 20*time.Millisecond, "the restore-and-continue follow-up never reached the provider")
	thirdRequests := agentReferenceRequests(h)[providerBeforeRestore:]
	require.NotEmpty(t, thirdRequests)
	for _, request := range thirdRequests {
		assert.Equal(t, 1, strings.Count(request, csvMarker), "the explicit CSV appears once per restore follow-up request")
		assert.NotContains(t, request, pngBase64, "the restore follow-up did not project the earlier PNG")
	}
	require.Eventually(t, func() bool {
		tr, err := ro.cfg.Store.GetTranscript(context.Background(), defaultOwnerID, id, sid)
		if err != nil || tr == nil {
			return false
		}
		groups := referenceUserAttachmentIDs(tr)
		return len(groups) >= 3 && len(groups[2]) == 1 && groups[2][0] == csvID
	}, 15*time.Second, 20*time.Millisecond, "the restored follow-up was not kept with the reused CSV")

	closeAndWait(t, ro, sid)
	require.Eventually(t, func() bool {
		rows, err := ro.cfg.Store.ListAttachments(context.Background(), defaultOwnerID, id, sid)
		return err == nil && len(rows) == 2
	}, 10*time.Second, 20*time.Millisecond)

	// Fresh History read shows CSV on all three messages, ready for removal.
	providerBeforeRemoval := len(agentReferenceRequests(h))
	page.run(chromedp.Navigate(appURL + "/artifacts/" + id + "?conversation=" + sid))
	page.wait(`document.querySelector('#history-view')?.dataset.historyView === 'transcript' && document.querySelectorAll('#history-messages .msg.user').length === 3`)
	page.stable()
	require.Equal(t, []string{"shot.png", "rows.csv", "rows.csv", "rows.csv"}, page.runResult(`[...document.querySelectorAll('#history-messages .modify-attachment-open .modify-attachment-name')].map(el => el.textContent)`))
	require.Equal(t, 3, page.boolCount(fmt.Sprintf(`document.querySelectorAll('#history-messages [data-attachment-id="%s"]').length`, csvID)))
	assert.Equal(t, 1, page.boolCount(fmt.Sprintf(`document.querySelectorAll('#history-messages [data-attachment-id="%s"]').length`, pngID)))

	// Removing inside History asks for confirmation, then tombstones every CSV occurrence.
	page.eval(`(() => {
		window.__historyConfirm = '';
		window.confirm = message => { window.__historyConfirm = message; return true; };
	})()`)
	page.run(chromedp.Click(chromedp.CSS(fmt.Sprintf(`#history-messages [data-attachment-id="%s"] [data-attachment-remove]`, csvID))))
	page.wait(fmt.Sprintf(`(() => {
		const items = [...document.querySelectorAll('#history-messages [data-attachment-id="%s"]')];
		return items.length === 3 && items.every(item => item.classList.contains('is-unavailable') && item.dataset.unavailable === 'true') && !document.querySelector('.history-reuse');
	})()`, csvID))
	assert.Contains(t, page.string(`window.__historyConfirm`), "rows.csv")
	assert.Contains(t, page.string(`window.__historyConfirm`), "Earlier replies")
	assert.True(t, page.bool(fmt.Sprintf(`document.querySelector('#history-messages [data-attachment-id="%s"]').dataset.unavailable !== 'true'`, pngID)), "removing CSV leaves the PNG available")
	require.Equal(t, 3, page.boolCount(fmt.Sprintf(`document.querySelectorAll('#history-messages [data-attachment-id="%s"] .modify-attachment-unavailable:not([hidden])').length`, csvID)))
	page.eval(`document.querySelector('.modify-transcript').scrollTop = 0`)
	page.stable()
	page.viewport(390, 844)
	page.capture("history-390-csv-tombstoned")
	assert.Equal(t, http.StatusNotFound, doJSON(t, ro, http.MethodGet,
		"/api/artifacts/"+id+"/transcripts/"+sid+"/attachments/"+csvID, nil).Code)
	assert.Equal(t, providerBeforeRemoval, len(agentReferenceRequests(h)), "removal calls no provider")

	// Reload keeps the tombstone across every message and still calls no inference.
	_, err = chromedp.RunResponse(page.ctx, chromedp.Reload())
	require.NoError(t, err)
	page.wait(`document.querySelector('#history-view')?.dataset.historyView === 'transcript' && document.querySelectorAll('#history-messages .msg.user').length === 3`)
	page.wait(fmt.Sprintf(`(() => {
		const items = [...document.querySelectorAll('#history-messages [data-attachment-id="%s"]')];
		return items.length === 3 && items.every(item => item.dataset.unavailable === 'true' && item.classList.contains('is-unavailable')) && !document.querySelector('.history-reuse');
	})()`, csvID))
	assert.True(t, page.bool(fmt.Sprintf(`document.querySelector('#history-messages [data-attachment-id="%s"]').dataset.unavailable !== 'true'`, pngID)))
	page.stable()
	page.capture("history-390-csv-tombstone-reloaded")
	assert.Equal(t, providerBeforeRemoval, len(agentReferenceRequests(h)), "reload after removal calls no provider")
}

func (b *modifyReferencesBrowser) boolCount(js string) int {
	b.t.Helper()
	value, err := chromedp.Run(b.ctx, chromedp.Evaluate[int](js))
	require.NoError(b.t, err)
	return value
}
