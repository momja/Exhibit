import { modalFor } from './modal.js';
import { formatList, msg } from './messages.js';
import { apiFetch } from './api-module.js';

/* Package E of modify mode (Exh-64uv): what a finished turn says, when the
 * preview catches up with the artifact, and the one version Undo this page
 * offers.
 *
 * The three jobs are one module because they are decided by the same two facts,
 * both read at the moment a turn settles:
 *
 *   - whether this visit is marking the artifact (intent "modify", or the
 *     conversation surface open) or merely using it, which decides whether the
 *     frame is reloaded now or after a deliberate tap (§0 item 3); and
 *   - what the artifact's version history says this session did, which decides
 *     whether there is a version to go back to.
 *
 * The shell (package A) owns the markup and calls:
 *
 *   connectModifyOutcome({root, frame, artifactId, marks, openConversation})
 *     -> {beforeSend, setRun, showResult, refreshExternalChange, dispose}
 *
 * Hooks this module drives. Each may be absent while the shell is integrated;
 * anything missing is tolerated rather than thrown over, because the notice is
 * a message, not a precondition for saving.
 *
 *   #modify-notice          the toast container (hidden by default)
 *   #modify-status          the one live region; E writes the outcome line
 *   #modify-view-changes    open the conversation at this turn
 *   #modify-load-update     load the saved change into the frame
 *   #modify-undo            open the restore dialog
 *   #modify-dismiss         hide the notice; the outcome stays in conversation
 *   #modify-versions-link   anchor to the Activity versions panel, shown when a
 *                           restore was refused because the artifact moved on
 *   #modify-undo-dialog     a <dialog data-controller="modal"> with
 *     #modify-undo-copy       the paragraph E fills with "Restore vN? …"
 *     #modify-undo-confirm    the button that restores
 *     [data-modal-dismiss]    on the cancel button, which modal.js closes
 *     [data-permission-status] the dialog's own status line, as the capability
 *                             dialogs have
 *
 * Every frame reload leaves through the document event below rather than
 * through this file. The detail page owns the render token, the API policy
 * and the state-resync handshake.
 *
 *   document: exhibit:modify-preview-request
 *     {kind: "source"|"state", artifactId, response: Promise<"requested"|
 *       "new-tab-required"|"failed"|"ignored">}
 */

// A success toast is a fact the person only needs once. Failures, and results
// with an action left to take, stay until dismissed or superseded.
const SUCCESS_NOTICE_MS = 6000;

const WORKING = msg("modify.working");
const NEEDS_ANSWER = msg("modify.outcome.exhibitNeedsYourAnswer");
const CHANGE_SAVED = msg("modify.outcome.changeSaved");
const THEME_SAVED = msg("modify.outcome.themeSaved");
const NOTHING_SAVED = msg("modify.outcome.finishedWithoutASave");
const SOME_SAVED = msg("modify.outcome.someChangesWereSaved");
const FAILED = msg("modify.outcome.couldNotFinish");
const STOPPED = msg("modify.outcome.stopped");
const MOVED_ON = msg("modify.outcome.artifactChangedElsewhere");
const BEHIND_HEAD = msg("modify.outcome.thePreviewIsBehindTheArtifact");

const PREVIEW_ANSWERS = new Set(['requested', 'new-tab-required', 'failed', 'ignored', 'unchanged']);

export function connectModifyOutcome({ root, frame, artifactId, marks, openConversation }) {
  // `frame` is part of the shell's constructor contract and is deliberately
  // unread: every navigation of it belongs to the detail page's adapter.
  const notice = document.getElementById('modify-notice');
  const statusText = document.getElementById('modify-status');
  const viewChangesButton = document.getElementById('modify-view-changes');
  const loadUpdateButton = document.getElementById('modify-load-update');
  const undoButton = document.getElementById('modify-undo');
  const dismissButton = document.getElementById('modify-dismiss');
  const versionsLink = document.getElementById('modify-versions-link');
  const undoDialog = document.getElementById('modify-undo-dialog');
  const undoCopy = document.getElementById('modify-undo-copy');
  const undoConfirm = document.getElementById('modify-undo-confirm');
  const undoStatus = undoDialog?.querySelector('[data-permission-status]') || null;
  const undoModal = undoDialog ? modalFor(undoDialog) : null;

  // The sequence this send started from, and what the person is currently being
  // told. Both are replaced by the next send, so nothing here can outlive its
  // turn.
  let lastBaseline = null;
  let lastResult = null;
  // The restore this page is prepared to make: {baselineSeq, headSeq}.
  let undoOffer = null;
  let run = { phase: 'idle' };
  let lastRefresh = null;
  let lastRefreshKind = 'source';
  let dismissTimer = null;
  let pendingRefresh = null;
  let restoring = false;
  let disposed = false;
  // What still needs loading into the frame. Source wins over theme because a
  // source reload also applies the newest library theme.
  let pendingSource = false;
  let pendingTheme = false;
  // A library-theme notification that arrived during another refresh waits
  // for its own check rather than being dropped. One pump at a time ends.
  let themeCheckQueued = false;
  let themePump = null;
  const seenThemeRequests = new Set();
  // The frame is behind a body the server has saved. Set whenever a save could
  // not be loaded into it, and only a real source reload clears it: until then
  // every outcome keeps offering the one action that can catch the frame up.
  let frameStale = false;
  // The version the frame was rendered at, for as long as nothing has reloaded
  // it. A conversation attached after a reload replays saves the frame already
  // shows (Exh-f6ok, Exh-j8wc); comparing with the head tells those apart from
  // a change it does not have.
  const renderedAt = Number(root?.dataset?.versionSeq);
  let renderedSeq = Number.isInteger(renderedAt) && renderedAt > 0 ? renderedAt : null;

  function busy() {
    return pendingRefresh !== null || restoring;
  }

  function syncStale() {
    frameStale = pendingSource || pendingTheme;
    return frameStale;
  }

  // --- the notice ---------------------------------------------------------

  function showWhen(element, visible) {
    if (element) element.hidden = !visible;
  }

  function clearDismiss() {
    if (dismissTimer === null) return;
    clearTimeout(dismissTimer);
    dismissTimer = null;
  }

  function armDismiss(delay) {
    clearDismiss();
    if (disposed || !(delay > 0)) return;
    dismissTimer = setTimeout(dismissNotice, delay);
  }

  function dismissNotice() {
    clearDismiss();
    if (notice) notice.hidden = true;
  }

  // One place writes the notice, so no two callers can disagree about which
  // actions are live. Every action is stated rather than toggled, which is also
  // what makes a new run hide a previous turn's Undo. A stale frame is the one
  // exception: its Load update outlives whichever outcome is being presented.
  function presentNotice(view) {
    clearDismiss();
    if (!notice) return;
    notice.hidden = false;
    if (notice.dataset) notice.dataset.tone = view.tone;
    if (statusText) statusText.textContent = view.text;
    showWhen(viewChangesButton, view.seeChanges === true);
    showWhen(undoButton, view.undo === true);
    const needsUpdate = view.loadUpdate === true || frameStale;
    showWhen(loadUpdateButton, needsUpdate);
    if (loadUpdateButton && needsUpdate) {
      loadUpdateButton.textContent = updateLabel();
    }
    showWhen(versionsLink, view.versionsLink === true);
    showWhen(dismissButton, view.dismiss !== false);
    armDismiss(needsUpdate ? 0 : (view.dismissAfter || 0));
  }

  function presentWorking(stageLabel, phase) {
    const label = typeof stageLabel === 'string' ? stageLabel.trim() : '';
    // A question moves the page into the conversation; this is what says why.
    if (phase === 'asking') {
      presentNotice({ text: NEEDS_ANSWER, tone: 'working', dismiss: false });
      return;
    }
    presentNotice({
      text: label ? WORKING + ' ' + label : WORKING,
      tone: 'working',
      dismiss: false
    });
  }

  function updateLabel() {
    if (lastRefresh === 'new-tab-required') return msg('modify.outcome.openNewTab');
    if (lastRefresh === 'failed') return msg('modify.outcome.retryUpdate');
    return msg('modify.outcome.loadUpdate');
  }

  // Load update is the deliberate tap §0 item 3 asks for in Use, and the only
  // way forward when the stream was incomplete. Offering it cancels the
  // success toast's timer: a message with something to press is not a message
  // to take away. It also marks the frame stale, so the next outcome keeps the
  // action the frame has not made unnecessary yet.
  function offerLoadUpdate(status = CHANGE_SAVED) {
    frameStale = true;
    clearDismiss();
    // The button lives inside the outcome notice. A working notice is about to
    // be dismissed at settle, so turn it into a visible outcome that keeps the
    // only way to load the pending update.
    if (notice && (notice.hidden || notice.dataset?.tone === 'working')) {
      notice.hidden = false;
      if (notice.dataset) notice.dataset.tone = 'success';
      if (statusText) statusText.textContent = status;
      showWhen(dismissButton, true);
    }
    if (loadUpdateButton) {
      loadUpdateButton.textContent = updateLabel();
    }
    showWhen(loadUpdateButton, true);
  }

  // --- talking to the page's reload adapter -------------------------------

  function requestPreview(kind, canReplace = null) {
    const detail = { kind, artifactId: artifactId, canReplace, response: null };
    document.dispatchEvent(new CustomEvent('exhibit:modify-preview-request', { detail }));
    return Promise.resolve(detail.response).then(
      answer => PREVIEW_ANSWERS.has(answer) ? answer : 'ignored',
      () => 'ignored');
  }

  async function loadUpdatedArtifact(options = {}) {
    try {
      return await runUpdatedArtifact(options);
    } finally {
      scheduleThemePump();
    }
  }

  async function runUpdatedArtifact({ manual = false, kind = 'source' } = {}) {
    const result = lastResult;
    const timed = dismissTimer !== null || (manual && !undoOffer && run.phase === 'idle');
    clearDismiss();
    const actualKind = kind === 'theme' && pendingSource ? 'source' : kind;
    if (actualKind === 'source') themeCheckQueued = false;
    lastRefreshKind = actualKind;
    const allowed = () => !disposed && (manual || marksTheArtifact());
    const request = requestPreview(actualKind, allowed);
    pendingRefresh = request;
    const answer = await request;
    if (pendingRefresh !== request || disposed) return;
    pendingRefresh = null;
    lastRefresh = answer;
    if (answer === 'unchanged') {
      if (actualKind === 'theme') pendingTheme = false;
      if (!syncStale()) showWhen(loadUpdateButton, false);
      if (timed && !undoOffer && result === lastResult && !frameStale) armDismiss(SUCCESS_NOTICE_MS);
      return;
    }
    if (answer !== 'requested') return offerLoadUpdate();
    pendingSource = false;
    pendingTheme = false;
    syncStale();
    const rendered = Number(frame?.dataset?.renderedVersion);
    renderedSeq = Number.isInteger(rendered) && rendered > 0 ? rendered : null;
    showWhen(loadUpdateButton, false);
    if (timed && !undoOffer && result === lastResult) armDismiss(SUCCESS_NOTICE_MS);
  }

  function scheduleThemePump() {
    if (disposed || !themeCheckQueued || themePump || pendingRefresh !== null || pendingSource) return;
    void Promise.resolve().then(() => {
      if (!disposed && themeCheckQueued && !themePump && pendingRefresh === null && !pendingSource) {
        return pumpThemeRefresh();
      }
      return undefined;
    });
  }

  function pumpThemeRefresh() {
    if (disposed || !themeCheckQueued) return Promise.resolve();
    if (themePump) return themePump;
    if (pendingRefresh !== null || pendingSource) return Promise.resolve();
    const running = (async () => {
      while (!disposed && themeCheckQueued) {
        if (pendingRefresh !== null || pendingSource) return;
        themeCheckQueued = false;
        lastRefresh = null;
        pendingTheme = true;
        syncStale();
        if (!marksTheArtifact()) {
          lastRefreshKind = pendingSource ? 'source' : 'theme';
          offerLoadUpdate(pendingSource ? CHANGE_SAVED : THEME_SAVED);
          return;
        }
        await loadUpdatedArtifact({ kind: 'theme' });
      }
    })();
    const tracked = running.finally(() => {
      if (themePump === tracked) themePump = null;
      if (themeCheckQueued && !disposed) scheduleThemePump();
    });
    themePump = tracked;
    return tracked;
  }

  // Wait for refreshes already in flight — including a pump's follow-up — so
  // settlement compares against the version that refresh actually rendered.
  async function waitForPendingRefresh() {
    while (!disposed) {
      const pending = pendingRefresh;
      if (pending === null) {
        await Promise.resolve();
        if (pendingRefresh === null) return;
        continue;
      }
      await pending;
      await Promise.resolve();
    }
  }

  // §0 item 3. Marking (or reading the conversation) means the person is not
  // filling in the artifact, so the saved change is loaded straight away. In
  // Use they may have unsaved work in the frame, so it waits for a tap.
  function marksTheArtifact() {
    return root?.dataset?.intent === 'modify' ||
      (root?.dataset?.surface === 'conversation' && root?.dataset?.forced !== 'true');
  }

  async function catchUpWithSavedChange() {
    lastRefresh = null;
    pendingSource = true;
    syncStale();
    if (pendingRefresh !== null) {
      await waitForPendingRefresh();
      if (disposed) return;
      // The theme refresh that just finished cleared the shared pending flags;
      // settlement's own catch-up is still owed until the head check decides.
      pendingSource = true;
      syncStale();
    }
    // A refresh that already confirmed this exact head has the body, saved
    // data and library theme the frame needs. Do not replace it again merely
    // because a settle arrived afterwards.
    if (renderedSeq !== null) {
      const head = await readHead();
      if (disposed) return;
      if (head !== null && head === renderedSeq) {
        pendingSource = false;
        if (!syncStale()) showWhen(loadUpdateButton, false);
        scheduleThemePump();
        return;
      }
    }
    pendingSource = true;
    syncStale();
    if (marksTheArtifact()) await loadUpdatedArtifact();
    else {
      pendingRefresh = null;
      offerLoadUpdate();
    }
  }

  // A library theme change is not a new artifact version. Apply the same
  // deliberate-load policy as a save, and let the detail adapter report an
  // unchanged effective theme without replacing the frame. Notifications that
  // arrive during another refresh queue a follow-up check.
  async function refreshLibraryTheme() {
    if (disposed) return;
    themeCheckQueued = true;
    await pumpThemeRefresh();
  }

  function libraryLookChanged(event) {
    if (event.detail?.artifactId && event.detail.artifactId !== artifactId) return;
    const requestId = event.detail?.requestId;
    if (requestId) {
      if (seenThemeRequests.has(requestId)) return;
      seenThemeRequests.add(requestId);
    }
    return refreshLibraryTheme().catch(() => {});
  }
  document.body?.addEventListener('exhibit:library-look-changed', libraryLookChanged);

  // A change this page did not send: a version History restored, or a save
  // observed while watching somebody else's run (Exh-xj41). It catches the frame
  // up by the same policy a save follows and takes away any Undo offer, because
  // the head Undo was checked against is no longer the head. It says nothing
  // about a turn: attributing an observed save to this page is exactly what the
  // run accounting must not do.
  async function refreshExternalChange() {
    undoOffer = null;
    showWhen(undoButton, false);
    if (renderedSeq !== null && !pendingSource && await readHead() === renderedSeq) return;
    await catchUpWithSavedChange();
  }

  // --- reads ---------------------------------------------------------------

  function artifactPath() {
    return '/api/artifacts/' + encodeURIComponent(artifactId);
  }

  function versionsPath() {
    return artifactPath() + '/versions';
  }

  function versionsPanelPath() {
    return '/artifacts/' + encodeURIComponent(artifactId) + '/edit#versions-panel';
  }

  // Null covers a failed request and a malformed answer alike: every caller
  // treats "cannot tell" the same way, which is to offer nothing it cannot
  // verify.
  async function readJSON(path) {
    const response = await apiFetch(path, { headers: { Accept: 'application/json' } })
      .catch(() => null);
    if (!response?.ok) return null;
    return response.json().catch(() => null);
  }

  async function readHead() {
    const artifact = await readJSON(artifactPath());
    return typeof artifact?.version_seq === 'number' ? artifact.version_seq : null;
  }

  async function listVersions() {
    const body = await readJSON(versionsPath());
    return Array.isArray(body?.versions) ? body.versions : null;
  }

  // --- admission -----------------------------------------------------------

  function baselineFor(result) {
    if (typeof result?.startSeq === 'number') return result.startSeq;
    return lastBaseline ? lastBaseline.headSeq : null;
  }

  // Why a marked draft cannot be sent as it is, or null when it can. Two
  // different answers, because they need different actions: a frame showing an
  // older version needs the update loaded; marks from an earlier load of the
  // frame (it reloaded, or the element went away) need marking again, and
  // loading the update would change nothing. A pinned render can lag the head
  // even with no local save (§5), so the frame's version is compared with the
  // head as well as with the draft.
  function markProblem(draft, headSeq) {
    const draftMarks = Array.isArray(draft?.marks) ? draft.marks : [];
    if (!draftMarks.length) return null;
    const live = marks?.getState?.();
    if (!live) return { remark: draftMarks };
    if (typeof live.versionSeq === 'number' && live.versionSeq !== headSeq) return { behind: true };
    const liveByID = new Map((live.marks || []).map(mark => [mark.id, mark]));
    const remark = draftMarks.filter(draftMark => {
      const liveMark = liveByID.get(draftMark.id);
      return live.generation !== draft.frameGeneration || !liveMark || liveMark.detached ||
        liveMark.generation !== draft.frameGeneration ||
        (typeof draft.frameVersionSeq === 'number' && draft.frameVersionSeq !== live.versionSeq);
    });
    return remark.length ? { remark } : null;
  }

  function remarkMessage(remark) {
    const numbers = remark.map(mark => mark.number).filter(number => number != null);
    return numbers.length
      ? msg("modify.outcome.remarkNumbered", { count: numbers.length, numbers: formatList(numbers) })
      : msg("modify.outcome.markAgain", { count: remark.length });
  }

  // D's admission gate. Recording the baseline here is what makes Undo
  // attributable later: the version this send started from is the only one a
  // restore can safely return to. A marked draft that no longer points at what
  // is on screen is refused with the one action that fixes it; the notes and
  // marks are kept either way.
  async function beforeSend(draft) {
    // A text-only follow-up needs the stored head, even if the iframe is
    // still loading. Coordinates must wait for a stable document.
    if (restoring || (pendingRefresh && draft?.marks?.length)) {
      throw new Error(msg('modify.outcome.finishTheCurrentRestoreOrRefresh'));
    }
    const headSeq = await readHead();
    if (headSeq === null) throw new Error(msg("modify.outcome.checkLatestFailed"));
    lastBaseline = { draftId: draft?.id ?? null, headSeq };
    const problem = markProblem(draft, headSeq);
    if (problem?.behind) {
      pendingSource = true;
      syncStale();
      lastRefreshKind = 'source';
      presentNotice({
        text: BEHIND_HEAD,
        tone: 'warning',
        loadUpdate: true,
        dismiss: true
      });
      throw new Error(msg("modify.outcome.thePreviewChangedSinceYouMarked"));
    }
    if (problem) throw new Error(remarkMessage(problem.remark));
    return { headSeq, frameCurrent: true };
  }

  // --- run state -----------------------------------------------------------

  function setRun(next) {
    run = next || { phase: 'idle' };
    const working = run.phase === 'sending' || run.phase === 'working' || run.phase === 'asking';
    if (working) {
      // A new turn makes the previous turn's Undo unsafe, whatever the history
      // says: the head is about to move again.
      lastResult = null;
      undoOffer = null;
      presentWorking(run.stageLabel, run.phase);
      return;
    }
    if (notice && !notice.hidden && notice.dataset?.tone === 'working') {
      if (frameStale) {
        presentNotice({
          text: pendingSource ? CHANGE_SAVED : THEME_SAVED,
          tone: 'success',
          dismissAfter: 0
        });
      } else {
        dismissNotice();
      }
    }
  }

  // --- outcomes ------------------------------------------------------------

  function anySaved(result) {
    return result.artifactSaved === true || result.widgetSaved === true || result.homeWidgetSaved === true || result.stateChanged === true || result.themeSaved === true;
  }

  function themeOnlySaved(result) {
    return result.themeSaved === true && result.permissionSaved !== true && result.artifactSaved !== true &&
      result.widgetSaved !== true && result.homeWidgetSaved !== true && result.stateChanged !== true;
  }

  // Only a complete stream may report that a turn finished. A save that arrived
  // is still a fact when the stream was incomplete, which is why the two are
  // separate questions.
  function outcomeNotice(result, complete) {
    // A permission persists independently of artifact versions. Acknowledge
    // it here, without offering version Undo or refreshing the document.
    const changed = anySaved(result);
    const saved = changed || result.permissionSaved === true;
    if (result.outcome === 'done' && complete) {
      const text = changed ? (themeOnlySaved(result) ? THEME_SAVED : CHANGE_SAVED)
        : saved ? msg("modify.outcome.permissionSaved") : NOTHING_SAVED;
      return { text, tone: 'success', dismissAfter: SUCCESS_NOTICE_MS };
    }
    if (result.outcome === 'stopped') {
      return saved
        ? { text: SOME_SAVED, tone: 'warning', dismissAfter: 0 }
        : { text: STOPPED, tone: 'info', dismissAfter: 0 };
    }
    // failed, unknown, or a "done" whose stream had a gap: none of them may
    // claim the turn finished.
    return { text: saved ? SOME_SAVED : FAILED, tone: 'warning', dismissAfter: 0 };
  }

  // A queued request means the person already has the next change ready, and
  // §2 says Undo is then not offered. A later send clears any offer made here
  // through setRun, so the admission-time phase is not consulted.
  function nothingQueued() {
    return run.queued !== true;
  }

  // §2 Undo, with §0 item 2's no-conditional-restore concession: the interval
  // from the baseline to the head must be exactly this session's own agent
  // saves, and the newest must still be current.
  async function findUndoOffer(result, baselineSeq) {
    if (!result.sessionId || typeof baselineSeq !== 'number') return null;
    if (!nothingQueued()) return null;
    // The interval must contain exactly the versions this turn reported
    // saving. Another tab in the same conversation shares session_id, so its
    // later save can only be told apart by the count this turn observed. A
    // state-only or permission-only change saves no version and never offers
    // a version restore; zero stays zero.
    const expectedSaves = Number.isInteger(result.artifactSaveCount) ? result.artifactSaveCount : 0;
    if (expectedSaves <= 0) return null;
    const versions = await listVersions();
    if (!versions) return null;
    const saved = versions.filter(version => typeof version.seq === 'number' && version.seq > baselineSeq)
      .sort((a, b) => a.seq - b.seq);
    if (!saved.length) return null;
    if (!versions.some(version => version.seq === baselineSeq)) return null;
    if (saved.length !== expectedSaves) return null;
    const ours = saved.every((version, index) =>
      version.origin === 'agent' &&
      version.session_id === result.sessionId &&
      version.seq === baselineSeq + index + 1);
    if (!ours) return null;
    const head = saved[saved.length - 1];
    if (head.current !== true) return null;
    return { baselineSeq, headSeq: head.seq };
  }

  function showMovedOn() {
    undoOffer = null;
    if (versionsLink) versionsLink.href = versionsPanelPath();
    presentNotice({ text: MOVED_ON, tone: 'warning', versionsLink: true, dismiss: true });
  }

  async function showResult(finished) {
    const result = finished || {};
    lastResult = result;
    undoOffer = null;
    const complete = result.complete !== false;
    const outcome = outcomeNotice(result, complete);
    presentNotice({
      text: outcome.text,
      tone: outcome.tone,
      seeChanges: !!openConversation && !!(result.anchor || result.sessionId),
      dismissAfter: outcome.dismissAfter
    });

    const baselineSeq = baselineFor(result);
    // An incomplete stream (a reconnect, an uncertain admission, a foreign
    // prompt) proves nothing about what did not arrive. Ask the artifact
    // instead of claiming a result, refresh it where this page marks the
    // artifact, and otherwise offer the reload if it moved on. A reconciliation
    // whose event coverage timed out or gapped also refreshes authoritatively
    // even when the head cannot be checked.
    const authoritative = result.authoritativeRefresh === true;
    let movedOn = false;
    let refreshedIncomplete = false;
    if ((!complete && typeof baselineSeq === 'number') || authoritative) {
      const head = await readHead();
      if (result !== lastResult) return;
      movedOn = typeof baselineSeq === 'number' && head !== null && head > baselineSeq;
      if ((movedOn || authoritative) && marksTheArtifact()) {
        await catchUpWithSavedChange();
        if (result !== lastResult) return;
        refreshedIncomplete = true;
      }
    }

    if (result.artifactSaved === true) {
      if (!refreshedIncomplete) await catchUpWithSavedChange();
    } else if ((movedOn || authoritative) && !refreshedIncomplete) {
      pendingSource = true;
      syncStale();
      offerLoadUpdate();
    }

    // Saved data is inlined into the document at render time, so the frame is
    // stale without needing a new body. The resync handshake refreshes it in
    // place where the artifact listens.
    if (result.stateChanged === true) requestPreview('state');

    if (result === lastResult && anySaved(result) && complete && !movedOn && !authoritative) {
      const offer = await findUndoOffer(result, baselineSeq);
      if (result !== lastResult) return;
      undoOffer = offer;
      if (undoOffer && undoModal) showUndo();
    }
  }

  // A message with Undo on it is a message the person came back for: taking it
  // away on the success timer would take the one way back with it.
  function showUndo() {
    clearDismiss();
    showWhen(undoButton, true);
  }

  // --- Undo ----------------------------------------------------------------

  function setRestoreStatus(message) {
    if (undoStatus) undoStatus.textContent = message;
  }

  function openRestoreDialog() {
    if (!undoOffer || busy() || !undoModal) return;
    if (undoCopy) {
      undoCopy.textContent = msg("modify.outcome.restoreConfirmation", { version: undoOffer.baselineSeq });
    }
    setRestoreStatus('');
    undoModal.show(undoButton);
  }

  async function currentVersionSeq() {
    const versions = await listVersions();
    if (!versions) return null;
    const current = versions.find(version => version.current === true);
    return current ? current.seq : null;
  }

  async function confirmRestore() {
    const offer = undoOffer;
    if (!offer || restoring) return;
    restoring = true;
    setRestoreStatus('');
    try {
      // Re-read immediately before the write: §0 item 2 accepts the remaining
      // race rather than adding a conditional to the store. A read that fails
      // is not evidence that the artifact moved, so it says what it is.
      const head = await currentVersionSeq();
      if (head === null) {
        setRestoreStatus(msg("modify.outcome.checkVersionFailed"));
        return;
      }
      if (head !== offer.headSeq) {
        undoModal?.close();
        showMovedOn();
        return;
      }
      const response = await apiFetch(artifactPath() + '/versions/' + offer.baselineSeq + '/restore',
        { method: 'POST' }).catch(() => null);
      if (response?.ok) {
        undoOffer = null;
        undoModal?.close();
        await announceRestore(offer);
        return;
      }
      if (response && !response.ok) {
        if (response.status === 409) {
          undoOffer = null;
          undoModal?.close();
          showMovedOn();
          return;
        }
        setRestoreStatus(msg("modify.outcome.restoreFailed"));
        return;
      }
      // No answer at all: the restore may have landed. Look before offering
      // another attempt, so a double restore is not the next thing that happens.
      const reached = await currentVersionSeq();
      if (typeof reached === 'number' && reached > offer.headSeq) {
        undoOffer = null;
        undoModal?.close();
        await announceRestore(offer);
        return;
      }
      setRestoreStatus(msg("modify.outcome.restoreUnconfirmed"));
    } finally {
      restoring = false;
    }
  }

  async function announceRestore(offer) {
    presentNotice({
      text: msg("modify.outcome.restored", { version: offer.baselineSeq }),
      tone: 'success',
      dismissAfter: SUCCESS_NOTICE_MS
    });
    // The restored body is a new document the frame does not have, so it ends
    // where a save ends — except that a restore is never undone here.
    await catchUpWithSavedChange();
  }

  // --- actions -------------------------------------------------------------

  async function clickLoadUpdate() {
    if (busy()) return;
    // Changed frame boundaries or setup require a fresh page. Never reopen
    // this conversation's saved_session, live or transcript parameters.
    if (lastRefresh === 'new-tab-required') {
      window.open('/artifacts/' + encodeURIComponent(artifactId), '_blank', 'noopener,noreferrer');
      return;
    }
    await loadUpdatedArtifact({ manual: true, kind: pendingSource ? 'source' : pendingTheme ? 'theme' : lastRefreshKind });
  }

  const listeners = {
    viewChanges: () => openConversation?.({ anchor: lastResult?.anchor }),
    // Both of these await the network, and a click is not a place to let a
    // rejection escape: the notice and the dialog's own status line are where a
    // failure goes. The promise is returned so a caller — or a test — can tell
    // when the work the click started has finished.
    loadUpdate: () => clickLoadUpdate().catch(() => {}),
    undo: () => openRestoreDialog(),
    dismiss: () => dismissNotice(),
    confirm: () => confirmRestore()
      .catch(() => setRestoreStatus(msg("modify.outcome.restoreFailed"))),
    dialogClosed: () => { setRestoreStatus(''); }
  };

  viewChangesButton?.addEventListener('click', listeners.viewChanges);
  loadUpdateButton?.addEventListener('click', listeners.loadUpdate);
  undoButton?.addEventListener('click', listeners.undo);
  dismissButton?.addEventListener('click', listeners.dismiss);
  undoConfirm?.addEventListener('click', listeners.confirm);
  undoDialog?.addEventListener('modal:closed', listeners.dialogClosed);
  undoDialog?.addEventListener('modal:disconnected', listeners.dialogClosed);

  function dispose() {
    disposed = true;
    document.body?.removeEventListener('exhibit:library-look-changed', libraryLookChanged);
    clearDismiss();
    viewChangesButton?.removeEventListener('click', listeners.viewChanges);
    loadUpdateButton?.removeEventListener('click', listeners.loadUpdate);
    undoButton?.removeEventListener('click', listeners.undo);
    dismissButton?.removeEventListener('click', listeners.dismiss);
    undoConfirm?.removeEventListener('click', listeners.confirm);
    undoDialog?.removeEventListener('modal:closed', listeners.dialogClosed);
    undoDialog?.removeEventListener('modal:disconnected', listeners.dialogClosed);
    undoOffer = null;
    lastBaseline = null;
    lastResult = null;
    seenThemeRequests.clear();
    if (undoDialog?.open) undoModal?.close();
  }

  return { beforeSend, setRun, showResult, refreshExternalChange, dispose };
}
