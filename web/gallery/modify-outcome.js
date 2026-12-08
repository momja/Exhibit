import { modalFor } from './modal.js';
import { msg } from './messages.js';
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
 * through this file. detail.js answers it because that page owns OPEN_URL, the
 * render token, the relay policy and the state-resync handshake; a second copy
 * of those here is how the two would drift.
 *
 *   document: exhibit:modify-preview-request
 *     {kind: "source"|"state", artifactId, response: Promise<"requested"|
 *       "new-tab-required"|"ignored">}
 */

// A success toast is a fact the person only needs once. Failures, and results
// with an action left to take, stay until dismissed or superseded.
const SUCCESS_NOTICE_MS = 6000;

const WORKING = msg("modify.working");
const NEEDS_ANSWER = msg("modify.outcome.exhibit_needs_your_answer");
const CHANGE_SAVED = msg("modify.outcome.change_saved");
const NOTHING_SAVED = msg("modify.outcome.finished_without_a_save");
const SOME_SAVED = msg("modify.outcome.some_changes_were_saved");
const FAILED = msg("modify.outcome.could_not_finish");
const STOPPED = msg("modify.outcome.stopped");
const MOVED_ON = msg("modify.outcome.artifact_changed_elsewhere");
const BEHIND_HEAD = msg("modify.outcome.the_preview_is_behind_the_artifact");

const PREVIEW_ANSWERS = new Set(['requested', 'new-tab-required', 'ignored']);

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
  // True once this page has said it cannot reload the frame itself, so the
  // load-update action is labelled as the new tab it opens.
  let newTabOnly = false;
  let dismissTimer = null;
  let refreshing = false;
  let restoring = false;
  let disposed = false;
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
    return refreshing || restoring;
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
    showWhen(loadUpdateButton, view.loadUpdate === true || frameStale);
    if (loadUpdateButton && (view.loadUpdate === true || frameStale)) {
      loadUpdateButton.textContent = newTabOnly ? msg("modify.outcome.open_updated_artifact") : msg("modify.outcome.load_update");
    }
    showWhen(versionsLink, view.versionsLink === true);
    showWhen(dismissButton, view.dismiss !== false);
    armDismiss(view.dismissAfter || 0);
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

  // Load update is the deliberate tap §0 item 3 asks for in Use, and the only
  // way forward when the stream was incomplete. Offering it cancels the
  // success toast's timer: a message with something to press is not a message
  // to take away. It also marks the frame stale, so the next outcome keeps the
  // action the frame has not made unnecessary yet.
  function offerLoadUpdate() {
    frameStale = true;
    clearDismiss();
    if (loadUpdateButton) {
      loadUpdateButton.textContent = newTabOnly ? msg("modify.outcome.open_updated_artifact") : msg("modify.outcome.load_update");
    }
    showWhen(loadUpdateButton, true);
  }

  // A reload the page reports as done is the only thing that clears the flag:
  // the frame, not the notice, is what the flag is about.
  function noteReload(answer) {
    if (answer === 'requested') {
      frameStale = false;
      renderedSeq = null;
    }
    return answer;
  }

  // --- talking to the page's reload adapter -------------------------------

  function requestPreview(kind) {
    const detail = { kind, artifactId: artifactId, response: null };
    document.dispatchEvent(new CustomEvent('exhibit:modify-preview-request', { detail }));
    return Promise.resolve(detail.response).then(
      answer => PREVIEW_ANSWERS.has(answer) ? answer : 'ignored',
      () => 'ignored');
  }

  async function loadUpdatedArtifact() {
    refreshing = true;
    try {
      const answer = noteReload(await requestPreview('source'));
      if (answer === 'new-tab-required') newTabOnly = true;
      return answer;
    } finally {
      refreshing = false;
    }
  }

  // A fresh app-origin detail page is the only place a new relay or connection
  // policy can come from. Opening it in another tab leaves this visit, its
  // frame, its session and its draft exactly where they are.
  function openFreshTab() {
    window.open(location.href, '_blank', 'noopener,noreferrer');
  }

  // §0 item 3. Marking (or reading the conversation) means the person is not
  // filling in the artifact, so the saved change is loaded straight away. In
  // Use they may have unsaved work in the frame, so it waits for a tap.
  function marksTheArtifact() {
    return root?.dataset?.intent === 'modify' || root?.dataset?.surface === 'conversation';
  }

  async function catchUpWithSavedChange() {
    if (marksTheArtifact() && await loadUpdatedArtifact() === 'requested') return;
    // Not marking, or no adapter on this page to do it: leave the person the
    // action rather than claiming the frame caught up.
    offerLoadUpdate();
  }

  // A change this page did not send: a version History restored, or a save
  // observed while watching somebody else's run (Exh-xj41). It catches the frame
  // up by the same policy a save follows and takes away any Undo offer, because
  // the head Undo was checked against is no longer the head. It says nothing
  // about a turn: attributing an observed save to this page is exactly what the
  // run accounting must not do.
  async function refreshExternalChange() {
    undoOffer = null;
    showWhen(undoButton, false);
    if (renderedSeq !== null && !frameStale && await readHead() === renderedSeq) return;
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
      ? msg("modify.outcome.remark_numbered", { numbers: numbers.join(', ') })
      : msg("modify.outcome.mark_again");
  }

  // D's admission gate. Recording the baseline here is what makes Undo
  // attributable later: the version this send started from is the only one a
  // restore can safely return to. A marked draft that no longer points at what
  // is on screen is refused with the one action that fixes it; the notes and
  // marks are kept either way.
  async function beforeSend(draft) {
    if (busy()) throw new Error(msg("modify.outcome.finish_the_current_restore_or_refresh"));
    const headSeq = await readHead();
    if (headSeq === null) throw new Error(msg("modify.outcome.check_latest_failed"));
    lastBaseline = { draftId: draft?.id ?? null, headSeq };
    const problem = markProblem(draft, headSeq);
    if (problem?.behind) {
      frameStale = true;
      presentNotice({
        text: BEHIND_HEAD,
        tone: 'warning',
        loadUpdate: true,
        dismiss: true
      });
      throw new Error(msg("modify.outcome.the_preview_changed_since_you_marked"));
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
      undoOffer = null;
      presentWorking(run.stageLabel, run.phase);
      return;
    }
    if (notice && !notice.hidden && notice.dataset?.tone === 'working') dismissNotice();
  }

  // --- outcomes ------------------------------------------------------------

  function anySaved(result) {
    return result.artifactSaved === true || result.widgetSaved === true || result.stateChanged === true;
  }

  // Only a complete stream may report that a turn finished. A save that arrived
  // is still a fact when the stream was incomplete, which is why the two are
  // separate questions.
  function outcomeNotice(result, complete) {
    const saved = anySaved(result);
    if (result.outcome === 'done' && complete) {
      return { text: saved ? CHANGE_SAVED : NOTHING_SAVED, tone: 'success', dismissAfter: SUCCESS_NOTICE_MS };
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
    const versions = await listVersions();
    if (!versions) return null;
    const saved = versions.filter(version => typeof version.seq === 'number' && version.seq > baselineSeq)
      .sort((a, b) => a.seq - b.seq);
    if (!saved.length) return null;
    if (!versions.some(version => version.seq === baselineSeq)) return null;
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

  async function showResult(result) {
    lastResult = result || {};
    undoOffer = null;
    const complete = lastResult.complete !== false;
    const outcome = outcomeNotice(lastResult, complete);
    presentNotice({
      text: outcome.text,
      tone: outcome.tone,
      seeChanges: !!openConversation && !!(lastResult.anchor || lastResult.sessionId),
      dismissAfter: outcome.dismissAfter
    });

    const baselineSeq = baselineFor(lastResult);
    // An incomplete stream (a reconnect, an uncertain admission, a foreign
    // prompt) proves nothing about what did not arrive. Ask the artifact
    // instead of claiming a result, and offer the reload if it moved on.
    let movedOn = false;
    if (!complete && typeof baselineSeq === 'number') {
      const head = await readHead();
      movedOn = head !== null && head > baselineSeq;
    }

    if (lastResult.artifactSaved === true) {
      await catchUpWithSavedChange();
    } else if (movedOn) {
      offerLoadUpdate();
    }

    // Saved data is inlined into the document at render time, so the frame is
    // stale without needing a new body. The resync handshake refreshes it in
    // place where the artifact listens.
    if (lastResult.stateChanged === true) requestPreview('state');

    if (anySaved(lastResult) && complete && !movedOn) {
      undoOffer = await findUndoOffer(lastResult, baselineSeq);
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
      undoCopy.textContent = msg("modify.outcome.restore_confirmation", { version: undoOffer.baselineSeq });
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
        setRestoreStatus(msg("modify.outcome.check_version_failed"));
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
        setRestoreStatus(msg("modify.outcome.restore_failed"));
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
      setRestoreStatus(msg("modify.outcome.restore_unconfirmed"));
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
    const answer = await loadUpdatedArtifact();
    if (answer === 'new-tab-required') {
      offerLoadUpdate();
      openFreshTab();
      return;
    }
    if (answer !== 'requested') return;
    showWhen(loadUpdateButton, false);
    // The change is on screen now, so the toast has nothing left to press
    // unless Undo is still offered.
    if (!undoOffer) armDismiss(SUCCESS_NOTICE_MS);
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
      .catch(() => setRestoreStatus(msg("modify.outcome.restore_failed"))),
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
    if (undoDialog?.open) undoModal?.close();
  }

  return { beforeSend, setRun, showResult, refreshExternalChange, dispose };
}
