package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/stretchr/testify/require"

	"github.com/momja/Jigsmith/internal/actionworker"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

func TestHostedActionsBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	r, reg := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	r.cfg.MCPURL = "https://agents.example.test/mcp"
	issued := issueAgentGrant(t, r, "Trail assistant")
	other := issueAgentGrant(t, r, "Trail assistant")
	pi, err := reg.Issue(defaultOwnerID, id, "")
	require.NoError(t, err)
	worker := r.cfg.Actions
	var conflict atomic.Bool
	r.cfg.Actions = actionFunc(func(ctx context.Context, in actionworker.Invocation) (json.RawMessage, error) {
		if conflict.Swap(false) {
			state, err := r.stateStore.GetStateAsViewer(ctx, store.ViewerID(defaultOwnerID), id)
			if err != nil {
				return nil, err
			}
			state["other"] = "owner edit"
			if err := r.cfg.Store.ImportState(ctx, defaultOwnerID, id, state, true); err != nil {
				return nil, err
			}
		}
		return worker.Run(ctx, in)
	})
	app := serveInferenceBrowser(t, r, 0)
	page := app.URL + "/artifacts/" + id
	editor := browserTab(t, browser)
	require.NoError(t, chromedp.Do(editor, chromedp.Navigate(page+"/edit"),
		chromedp.Click(chromedp.CSS(`[data-settings-row="actions-panel"]`)),
		chromedp.Click(chromedp.CSS("#actions-panel input[name=modify]")),
		chromedp.Click(chromedp.CSS(`#actions-panel input[name=grant][value="`+issued.Grant.ID+`"]`))))
	for _, grant := range []store.AgentGrant{issued.Grant, other.Grant} {
		label, err := chromedp.Run(editor, chromedp.Evaluate[string](fmt.Sprintf(
			`document.querySelector('#actions-panel input[value="%s"]').labels[0].innerText`, grant.ID)))
		require.NoError(t, err)
		require.Contains(t, label, "Trail assistant")
		require.Contains(t, label, "Pasted token")
		require.Contains(t, label, grant.ID[:8])
		require.Contains(t, label, messages.Date(messages.EnglishUS, grant.CreatedAt.UTC(), messages.DateTimeUTC))
	}
	for _, width := range []int64{390, 1180} {
		require.NoError(t, chromedp.Do(editor, chromedp.EmulateViewport(width, 980),
			chromedp.Evaluate[chromedp.Void](`document.querySelector('#actions-panel').scrollIntoView({block:'start'})`)))
		ok, err := chromedp.Run(editor, chromedp.Evaluate[bool](`document.documentElement.scrollWidth <= innerWidth`))
		require.NoError(t, err)
		require.True(t, ok)
		if dir := os.Getenv("JIGSMITH_REVIEW_DIR"); dir != "" {
			require.NoError(t, os.MkdirAll(dir, 0755))
			shot, err := chromedp.Run(editor, chromedp.CaptureScreenshot())
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("actions-%d.png", width)), shot, 0644))
		}
	}
	require.NoError(t, chromedp.Do(editor, chromedp.Focus(chromedp.CSS("#actions-panel [data-action='action-settings#save']")), chromedp.KeyEvent(kb.Enter),
		// Focus lands on the apply button beside the confirmation, so
		// both are on screen together (the heading is a panel away).
		chromedp.Poll[chromedp.Void](`!!document.querySelector('#action-protected') && !document.querySelector('#actions-panel').hidden &&
			document.querySelector('#actions-panel [role=status]').textContent === 'Actions approved.' &&
			document.activeElement === document.querySelector('#actions-panel [data-action="action-settings#save"]')`, chromedp.WithPollingTimeout(5*time.Second))))
	p, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, p.Modify)
	require.Equal(t, []string{issued.Grant.ID}, p.Grants)
	checkProtectedStateFeedback(t, editor)

	tab := browserTab(t, browser)
	require.NoError(t, chromedp.Do(tab, chromedp.Navigate(page)))
	frame := trackerFrame(t, tab)
	inFrame := chromedp.FromNode(frame)
	poll := func(js string) {
		t.Helper()
		require.NoError(t, chromedp.Do(tab, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingInFrame(frame), chromedp.WithPollingTimeout(12*time.Second))))
	}
	poll(`!!window.jigsmith?.actions?.call`)
	require.NoError(t, chromedp.Do(tab, chromedp.SendKeys(chromedp.CSS("#note"), "my draft", inFrame)))
	path := "/api/artifacts/" + id + "/actions"
	args := logRunRequest(t, doWithToken(t, r, "GET", path, pi.Token(), nil).Body.String())
	saved := doWithToken(t, r, "POST", path, pi.Token(), args)
	require.Equal(t, 200, saved.Code, saved.Body.String())
	waitRuns(t, tab, frame, 1, "a Modify action reaches the open tracker")
	poll(`document.querySelector('#note').value==='my draft'`)

	submit := chromedp.CSS("#runForm button[type=submit]")
	conflict.Store(true)
	require.NoError(t, chromedp.Do(tab, chromedp.SetValue(chromedp.CSS("#km"), "3", inFrame), chromedp.Click(submit, inFrame)))
	poll(`document.querySelector('#formErr').textContent.includes('data changed')`)
	poll(`document.querySelector('#note').value==='my draft' && document.querySelector('#km').value==='3'`)
	waitRuns(t, tab, frame, 1, "conflict did not save or automatically retry")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(submit, inFrame)))
	waitRuns(t, tab, frame, 2, "the form also runs the hosted handler")
	poll(`document.querySelector('#note').value===''`)
	require.NoError(t, chromedp.Do(tab, chromedp.Click(chromedp.CSS(".r-del"), inFrame)))
	waitRuns(t, tab, frame, 1, "the app-only removal works from the form")
	// The protected-data check above left the editor on Saved data; reopen
	// Actions before pausing from it.
	require.NoError(t, chromedp.Do(editor, chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-settings-row="actions-panel"]').click()`)))
	require.NoError(t, chromedp.Do(editor, chromedp.Focus(chromedp.CSS("#actions-panel .btn-sec")), chromedp.KeyEvent(kb.Enter),
		chromedp.Poll[chromedp.Void](`document.querySelector('#actions-panel .action-status-text').textContent.includes('Paused') &&
			!document.querySelector('#actions-panel').hidden && document.querySelector('#actions-panel [role=status]').textContent === 'Actions paused.'`, chromedp.WithPollingTimeout(5*time.Second))))
	require.Contains(t, doWithToken(t, r, "GET", path, pi.Token(), nil).Body.String(), "approval_required")
}

func TestHostedActionRecipientDraftBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	r := newTestRouter(t)
	r.cfg.Actions = testActionRunner(t)
	s := r.cfg.Store.(*store.SQLiteStore)
	ctx := t.Context()
	// The test server signs the browser in as the first user. The second
	// user's tracker initially gives the recipient a private log.
	viewer, err := s.UpsertUser(ctx, "viewer", "viewer@example.test")
	require.NoError(t, err)
	require.EqualValues(t, defaultOwnerID, viewer.ID)
	owner, err := s.UpsertUser(ctx, "owner", "owner@example.test")
	require.NoError(t, err)
	const id = "shared-tracker"
	require.NoError(t, r.cfg.Blob.Put(ctx, id, strings.NewReader(runTrackerSource(t))))
	require.NoError(t, s.PutArtifact(ctx, &store.Artifact{ID: id, OwnerID: owner.ID, Title: "Shared tracker", SourceBlobID: id, Tier: store.Tier1}))
	_, err = s.CreateGrant(ctx, owner.ID, id, viewer.ID)
	require.NoError(t, err)
	source := store.ContentRevision(id)
	require.NoError(t, s.SetActionPolicy(ctx, owner.ID, id, source, store.ActionPolicy{SourceRevision: source}))
	page := serveInferenceBrowser(t, r, 0).URL + "/artifacts/" + id
	// Use a fresh browsing context for the newly opened shared form. A
	// navigation to the same URL can briefly expose the previous iframe.
	openDraft := func(note string) (context.Context, *chromedp.Node) {
		t.Helper()
		tab := browserTab(t, browser)
		require.NoError(t, chromedp.Do(tab, chromedp.Navigate(page)))
		frame := trackerFrame(t, tab)
		inFrame := chromedp.FromNode(frame)
		require.NoError(t, chromedp.Do(tab,
			chromedp.Poll[chromedp.Void](`!!window.jigsmith?.actions?.call`, chromedp.WithPollingInFrame(frame)),
			chromedp.SetValue(chromedp.CSS("#km"), "3", inFrame),
			chromedp.SetValue(chromedp.CSS("#note"), note, inFrame)))
		return tab, frame
	}
	submit := chromedp.CSS("#runForm button[type=submit]")
	tab, frame := openDraft("private draft")
	require.NoError(t, s.UpdateArtifact(ctx, owner.ID, id, map[string]any{"share_state_mode": store.ShareStateShared}))
	require.NoError(t, chromedp.Do(tab, chromedp.Click(submit, chromedp.FromNode(frame)),
		chromedp.Poll[chromedp.Void](`document.querySelector('#formErr').textContent || !document.querySelector('#note').value`, chromedp.WithPollingInFrame(frame))))
	log, err := s.GetStateAsViewer(ctx, store.ViewerID(owner.ID), id)
	require.NoError(t, err)
	require.Empty(t, log, "the open form cannot move private input into the shared log")
	require.NoError(t, chromedp.Do(tab, chromedp.Poll[chromedp.Void](
		`/reload/i.test(document.querySelector('#formErr').textContent) && document.querySelector('#note').value === 'private draft'`, chromedp.WithPollingInFrame(frame))))
	tab, frame = openDraft("intentionally shared")
	require.NoError(t, chromedp.Do(tab, chromedp.Click(submit, chromedp.FromNode(frame))))
	waitRuns(t, tab, frame, 1, "a newly opened form can write the shared log")
	log, err = s.GetStateAsViewer(ctx, store.ViewerID(owner.ID), id)
	require.NoError(t, err)
	require.Contains(t, fmt.Sprint(log), "intentionally shared")
}

func checkProtectedStateFeedback(t *testing.T, editor context.Context) {
	t.Helper()
	// Hold the inspector's first read until we have seen its loading state.
	require.NoError(t, chromedp.Do(editor, chromedp.Evaluate[chromedp.Void](`(() => {
		const api = window.apiFetch;
		window.apiFetch = (path, opts) => {
			if (!path.endsWith('/state')) return api(path, opts);
			window.apiFetch = api;
			return new Promise(resolve => {
				window.failRead = () => resolve(new Response('', {status: 503, statusText: 'Test outage'}));
			});
		};
	})()`), chromedp.Click(chromedp.CSS(`[data-settings-row="state-panel"]`)),
		chromedp.Poll[chromedp.Void](`!!window.failRead`, chromedp.WithPollingTimeout(5*time.Second))))
	status := func() string {
		t.Helper()
		text, err := chromedp.Run(editor, chromedp.Evaluate[string](`(() => {
			const status = document.querySelector('#state-status');
			return status.getClientRects().length ? status.innerText : '';
		})()`))
		require.NoError(t, err)
		return text
	}
	require.Contains(t, status(), "Loading")
	require.NoError(t, chromedp.Do(editor, chromedp.Evaluate[chromedp.Void](`window.failRead()`),
		chromedp.Poll[chromedp.Void](`document.querySelector('#state-status').textContent.includes("Couldn't load saved data")`, chromedp.WithPollingTimeout(5*time.Second))))
	require.Contains(t, status(), "Couldn't load saved data")
	hidden, err := chromedp.Run(editor, chromedp.Evaluate[bool](`
		['state-save', 'state-cancel', 'state-add-btn'].every(id => !document.getElementById(id).getClientRects().length)`))
	require.NoError(t, err)
	require.True(t, hidden)
}

func TestHeaderSaveSavesOtherSectionsBeforeActionsBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	r, _ := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	app := serveInferenceBrowser(t, r, 0)
	editor := browserTab(t, browser)
	eval := func(js string) {
		t.Helper()
		require.NoError(t, chromedp.Do(editor, chromedp.Evaluate[chromedp.Void](js)))
	}
	wait := func(js string) {
		t.Helper()
		require.NoError(t, chromedp.Do(editor, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(10*time.Second))), js)
	}
	require.NoError(t, chromedp.Do(editor, chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(app.URL+"/artifacts/"+id+"/edit"),
		chromedp.Click(chromedp.CSS(`[data-settings-row="actions-panel"]`)),
		chromedp.Click(chromedp.CSS("#actions-panel input[name=modify]"))))
	eval(`(() => { const el = document.getElementById('title'); el.value = 'Saved before actions'; el.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	eval(`document.body.dispatchEvent(new CustomEvent('jigsmith:show-section', { detail: { id: 'state-panel' } }))`)
	wait(`document.querySelector('#state-add-btn:not([disabled])')`)
	require.NoError(t, chromedp.Do(editor, chromedp.Click(chromedp.CSS("#state-add-details summary")),
		chromedp.SetValue(chromedp.CSS("#state-add-key"), "browserkey"),
		chromedp.Click(chromedp.CSS("#state-add-btn"))))
	eval(`(() => { const input = document.querySelector('.state-row[data-key="browserkey"] input'); input.value = 'browser-note-marker'; input.dispatchEvent(new Event('input', { bubbles: true })); })()`)

	// Save and leave with the same mix: the dialog's Save must save the
	// title and the saved-data field, then stop at Actions — opened, with
	// its choice intact — instead of leaving the page.
	eval(`(() => { const a = Object.assign(document.createElement('a'), { href: '/' }); document.body.appendChild(a); a.click(); })()`)
	wait(`document.querySelector('.editor-leave-dialog')?.open`)
	require.NoError(t, chromedp.Do(editor, chromedp.Click(chromedp.CSS(`[data-action="unsaved-changes#saveAndLeave"]`))))
	wait(`!document.querySelector('.editor-leave-dialog')?.open && !document.querySelector('#actions-panel').hidden &&
		document.querySelector('#actions-panel input[name=modify]').checked &&
		document.querySelector('[data-unsaved-changes-target="status"]').textContent === 'Needs review'`)
	art, err := r.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Equal(t, "Saved before actions", art.Title)
	state, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	require.Contains(t, state["browserkey"], "browser-note-marker")

	// Approve now works: everything else is saved.
	require.NoError(t, chromedp.Do(editor, chromedp.Click(chromedp.CSS(`#actions-panel [data-action="action-settings#save"]`))))
	wait(`!!document.querySelector('#action-protected')`)
	p, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, p.Modify)
}
