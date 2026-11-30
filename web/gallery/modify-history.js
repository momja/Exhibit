/* Modify's History panel (Exh-xj41): the conversations this artifact has kept,
 * read beside the live one without leaving it.
 *
 * The panel has two views and one scroll area. The current conversation is
 * always there, hidden but never emptied while History is open, so a draft, a
 * queued request, a pending question and every answer already given survive the
 * detour. History itself is the two server-rendered fragments the app has always
 * had (agent-conversation.tmpl, transcripts.go): the list, and one saved
 * conversation with the card that decides how it continues. This module only
 * swaps them in, says which view is showing, and puts focus where the view
 * begins.
 *
 * Three rules shape it.
 *
 * Reading is passive. Opening History starts no session, sends no prompt and
 * restores nothing: the fragments are owner-scoped GETs, and an observation of a
 * preview is a version document that writes nothing. The one thing here that
 * changes anything is a click on the card's own Continue button, and that is
 * delegated, unsullied, to the session's resume({conversationId, rollbackTo,
 * expectedHead, historyMessages}) — this module decides what to show afterwards,
 * never what to send.
 *
 * The head a card was rendered against travels with it (data-head-seq), because
 * the choice is made against what the person was shown: a server that has moved
 * on since must refuse rather than restore a version they did not see.
 *
 * Nothing here may act on a stale result. Requests are numbered, so an answer
 * that arrives after the person moved to another conversation, closed History or
 * left the page decides nothing; a late swap cannot reopen a closed version
 * preview, and a second Continue cannot be pressed while the first is unanswered.
 */
import { modalFor } from './modal.js';

const HISTORY_LIST_PATH = '/partials/agent-history?artifact=';
const TRANSCRIPT_PATH = '/partials/agent-transcript?artifact=';
const VIEW_SELECTOR = 'history-view';
const HISTORY_TARGET = '#history';
const COPY_COPIED = 'Copied';
const COPY_FAILED = 'Could not copy. Select the text and copy manually.';
const COPY_STATUS_MS = 2000;

export function connectModifyHistory({ root, artifactId, shell = null, session = null }) {
  const byId = id => document.getElementById(id);
  const elements = {
    open: byId('modify-history-open'),
    close: byId('modify-history-close'),
    history: byId('history'),
    live: byId('modify-current-conversation'),
    draft: byId('modify-draft'),
    send: byId('modify-send'),
    feedback: byId('modify-history-feedback'),
    message: byId('modify-history-message'),
    retry: byId('modify-history-retry'),
    dialog: byId('modify-version-dialog'),
    slot: byId('modify-version-viewer-slot')
  };
  const versionModal = elements.dialog ? modalFor(elements.dialog) : null;
  const state = { view: 'current', session: null, last: null, request: 0, busy: false, disposed: false };
  const listeners = [];
  const timers = new Set();

  function listen(target, type, handler, options) {
    if (!target?.addEventListener) return;
    target.addEventListener(type, handler, options);
    listeners.push(() => target.removeEventListener(type, handler, options));
  }

  const listUrl = () => HISTORY_LIST_PATH + encodeURIComponent(artifactId || '');
  const transcriptUrl = sessionId =>
    TRANSCRIPT_PATH + encodeURIComponent(artifactId || '') + '&session=' + encodeURIComponent(sessionId);

  // ------------------------------------------------------------ what is showing
  //
  // One root attribute pair says it, and the stylesheet does the rest: the live
  // conversation and the reply controls give way to the fragment, and the two
  // header controls swap places. data-modify-reading-history is also the flag
  // the session reads to refuse a send while a saved conversation is being read.

  function apply() {
    const reading = state.view !== 'current';
    if (root?.dataset) {
      root.dataset.modifyHistoryView = state.view;
      if (reading) root.dataset.modifyReadingHistory = 'true';
      else delete root.dataset.modifyReadingHistory;
    }
    elements.open?.setAttribute('aria-expanded', String(reading));
    // Held, not cleared: History takes no input from the live conversation, the
    // floating draft status or the pill's Send, and everything they carry is
    // still there when the person comes back.
    setInert(elements.live, reading);
    setInert(elements.draft, reading);
    setInert(elements.send, reading);
  }

  function setInert(element, inert) {
    if (!element) return;
    try { element.inert = inert; } catch { /* an engine without inert still hides by CSS */ }
  }

  // The fragment says what it is, so a view is read from the markup that arrived
  // rather than assumed from the request that asked for it. It also says which
  // artifact it was rendered for: a fragment about another one is not this
  // panel's to show, and is treated as one that did not arrive.
  function readView() {
    const view = byId(VIEW_SELECTOR);
    if (!view) return null;
    const kind = view.dataset?.historyView;
    if (kind !== 'list' && kind !== 'transcript') return null;
    const artifact = view.dataset?.historyArtifact;
    if (artifact && artifact !== artifactId) return null;
    return { kind, session: view.dataset?.historySession || null };
  }

  function syncView() {
    const found = readView();
    if (!found) return showFailure();
    state.view = found.kind;
    state.session = found.session;
    state.last = { kind: found.kind, session: found.session };
    apply();
    setFeedback('');
    focus(byId(VIEW_SELECTOR));
    return true;
  }

  function focus(element) {
    element?.focus?.({ preventScroll: false });
  }

  // ---------------------------------------------------------------- feedback
  //
  // A fragment that did not arrive leaves nothing to read, so the panel says so
  // in one place and offers the request again. It is the same request: a retry
  // re-asks for the last view, never for a new one.

  function setFeedback(text, { retry = false } = {}) {
    if (elements.message) elements.message.textContent = text || '';
    if (elements.feedback) elements.feedback.hidden = !text;
    if (elements.retry) elements.retry.hidden = !(text && retry);
  }

  function showFailure() {
    const saved = state.last?.kind === 'transcript';
    setFeedback(saved ? 'Could not load that conversation.' : 'Could not load your earlier conversations.', { retry: true });
    return false;
  }

  // What a result says to the person. The card has its own live region; a
  // conversation that cannot be continued at all has none, and then the panel's
  // own line carries the words.
  function setStatus(text) {
    const status = byId('resume-status');
    if (status) {
      status.textContent = text || '';
      return;
    }
    setFeedback(text || '');
  }

  // ------------------------------------------------------------------- loading

  async function requestFragment(url) {
    const htmx = globalThis.htmx;
    if (!htmx?.ajax) return false;
    try {
      await htmx.ajax('GET', url, { target: HISTORY_TARGET, swap: 'innerHTML' });
    } catch {
      return false;
    }
    return Boolean(byId(VIEW_SELECTOR));
  }

  async function load(url, next) {
    const request = ++state.request;
    state.view = next.kind;
    state.session = next.session ?? null;
    state.last = { kind: next.kind, session: next.session ?? null };
    setFeedback('');
    apply();
    // Reading opens the panel and asks for nothing else: no preparation, no
    // session start, no ticket. The shell only moves the surface.
    shell?.openConversation?.({ source: 'history' });
    const arrived = await requestFragment(url);
    if (state.disposed || request !== state.request) return false;
    return arrived ? syncView() : showFailure();
  }

  // ------------------------------------------------------- continuing a conversation

  async function continueConversation(button) {
    if (state.busy || state.disposed) return false;
    const conversationId = button?.dataset?.resume || '';
    if (!conversationId) return false;
    if (typeof session?.resume !== 'function') {
      setStatus('This conversation cannot be continued on this page.');
      return false;
    }
    const card = button.closest?.('#resume-card') || null;
    const result = await resolveResume({
      conversationId,
      rollbackTo: Number(button.dataset?.rollback) || 0,
      // The head the card was rendered against; null when the fragment did not
      // say, which the session may treat as "check it yourself".
      expectedHead: Number(card?.dataset?.headSeq) || null,
      // The server-rendered messages themselves: a continued conversation starts
      // from what the person was reading, not from a re-fetch of them.
      historyMessages: byId('history-messages')
    });
    if (state.disposed || !result) return false;
    switch (result.kind) {
      case 'continued':
      case 'observing':
        // The live transcript has been adopted; it is the current conversation
        // again, and History's own control is where focus goes back to.
        unlock();
        showCurrent();
        focus(elements.open);
        return true;
      case 'stale':
        // The artifact moved while the person was deciding. The choice is
        // re-read against the new head before another attempt can be made.
        await reloadChoice(result.message);
        return false;
      case 'uncertain':
        // The answer was lost, so the artifact may or may not have moved. Check
        // where it is and show the choice again; never retry it.
        await reloadChoice(result.message || 'The restore may not have completed. Check the artifact before trying again.');
        return false;
      default:
        unlock();
        setStatus(result.message || 'That conversation was not continued.');
        return false;
    }
  }

  // One decision at a time, and nothing enabled until its answer is known: a
  // stale head or an uncertain restore has to be read before another restore can
  // be pressed.
  async function resolveResume(request) {
    state.busy = true;
    lock(true);
    setStatus('Starting…');
    let result;
    try {
      result = await session.resume(request);
    } catch {
      // Nothing was heard back, so nothing about the artifact is known: that is
      // the uncertain case, not a refusal.
      result = { kind: 'uncertain' };
    }
    state.busy = false;
    return result || { kind: 'rejected' };
  }

  async function reloadChoice(message) {
    const saved = state.session;
    if (!saved) {
      unlock();
      setStatus(message || '');
      return;
    }
    await load(transcriptUrl(saved), { kind: 'transcript', session: saved });
    if (state.disposed) return;
    setStatus(message || '');
  }

  function resumeButtons() {
    return Array.from(document.querySelectorAll?.('#resume-card [data-resume]') || []);
  }

  function lock(locked) {
    for (const button of resumeButtons()) button.disabled = locked;
  }

  function unlock() {
    lock(false);
  }

  // ---------------------------------------------------------- looking at a version
  //
  // The card's Preview vN is htmx markup: the existing versionViewer fragment is
  // swapped into this page's slot, and this module opens the modal that holds it.
  // The live frame behind the dialog keeps its node and its src, so closing a
  // preview costs no reload of what the person was working in.

  function openVersionPreview(trigger) {
    if (state.disposed || !elements.dialog || elements.dialog.open) return;
    if (versionModal) versionModal.show(trigger);
    else elements.dialog.showModal?.();
  }

  function closeVersionPreview() {
    if (versionModal?.close()) return;
    elements.dialog?.close?.();
    clearVersionPreview();
  }

  function clearVersionPreview() {
    elements.slot?.replaceChildren?.();
  }

  function versionPreviewOpen() {
    return Boolean(elements.dialog?.open);
  }

  // ---------------------------------------------------------------- copy
  //
  // A saved conversation is text a person may want: its assistant messages carry
  // the Copy row the shared template draws, and the Markdown source is on the
  // same node. The workspace's message-actions.js binds to that page's #pane-chat
  // and never runs here, so this panel handles the one action its own fragment
  // carries. (If a single root-agnostic binding replaces it later, delete this.)

  async function copyMessage(button) {
    const message = button.closest?.('.agent-message');
    const content = message?.querySelector?.('[data-message-content]');
    const status = message?.querySelector?.('.message-action-status');
    const text = content?.querySelector?.('[data-message-source]')?.dataset?.messageSource ?? content?.textContent ?? '';
    try {
      await writeClipboard(text);
    } catch {
      if (status) status.textContent = COPY_FAILED;
      return;
    }
    if (!status) return;
    status.textContent = COPY_COPIED;
    const timer = setTimeout(() => {
      timers.delete(timer);
      if (status.textContent === COPY_COPIED) status.textContent = '';
    }, COPY_STATUS_MS);
    timers.add(timer);
  }

  async function writeClipboard(text) {
    if (navigator.clipboard?.writeText) return navigator.clipboard.writeText(text);
    // Self-hosted HTTP origins may lack the secure-context Clipboard API.
    const field = document.createElement('textarea');
    field.value = text;
    field.setAttribute('readonly', '');
    field.style.position = 'fixed';
    field.style.opacity = '0';
    document.body.appendChild(field);
    try {
      field.select();
      if (!document.execCommand('copy')) throw new Error('Copy unavailable');
    } finally {
      field.remove();
    }
  }

  // ------------------------------------------------------------------ views

  function showCurrent({ focus: restoreFocus = false } = {}) {
    if (state.view === 'current') return false;
    state.view = 'current';
    // Anything still in flight no longer decides anything about this panel.
    state.request++;
    apply();
    setFeedback('');
    if (restoreFocus) focus(elements.open);
    return true;
  }

  // ------------------------------------------------------------------ wire up

  listen(elements.open, 'click', () => load(listUrl(), { kind: 'list', session: null }));
  listen(elements.close, 'click', () => showCurrent({ focus: true }));
  listen(elements.retry, 'click', () => {
    if (state.last?.kind === 'transcript' && state.last.session) {
      return load(transcriptUrl(state.last.session), { kind: 'transcript', session: state.last.session });
    }
    return load(listUrl(), { kind: 'list', session: null });
  });

  // One delegated listener for everything a fragment carries: a conversation to
  // read, a list to go back to, a decision about a conversation, a version to
  // look at, and copy. Navigation goes through this module's single loader so
  // whatever arrives is guarded, focused and retried by the same code.
  listen(elements.history, 'click', async event => {
    const target = event.target;
    const resume = target?.closest?.('[data-resume]');
    if (resume) {
      await continueConversation(resume);
      return;
    }
    if (target?.closest?.('[data-history-list]')) {
      await showList();
      return;
    }
    const transcript = target?.closest?.('[data-history-transcript]');
    if (transcript) {
      await showTranscript(transcript.dataset?.historyTranscript);
      return;
    }
    if (target?.closest?.('[data-history-preview]')) {
      openVersionPreview(target.closest('[data-history-preview]'));
      return;
    }
    const copy = target?.closest?.('[data-message-action]');
    if (copy) await copyMessage(copy);
  });

  listen(elements.slot, 'click', event => {
    if (event.target?.closest?.('[data-action="close-version-viewer"]')) closeVersionPreview();
  });
  // A late swap into a preview that has been closed must not leave a frame
  // running behind a closed dialog.
  listen(elements.slot, 'htmx:after:swap', () => {
    if (!versionPreviewOpen()) clearVersionPreview();
  });
  listen(elements.dialog, 'modal:closed', clearVersionPreview);

  const history = {
    showList: () => load(listUrl(), { kind: 'list', session: null }),
    showTranscript: sessionId =>
      sessionId ? load(transcriptUrl(sessionId), { kind: 'transcript', session: String(sessionId) }) : Promise.resolve(false),
    showCurrent,
    dispose
  };

  // The list is also what the module exposes, so the delegated handler above can
  // reach it before the returned handle exists.
  function showList() {
    return history.showList();
  }

  function showTranscript(sessionId) {
    return history.showTranscript(sessionId);
  }

  function dispose() {
    state.disposed = true;
    for (const off of listeners) off();
    listeners.length = 0;
    for (const timer of timers) clearTimeout(timer);
    timers.clear();
    closeVersionPreview();
    clearVersionPreview();
    if (root?.dataset) {
      delete root.dataset.modifyHistoryView;
      delete root.dataset.modifyReadingHistory;
    }
    setInert(elements.live, false);
    setInert(elements.draft, false);
    setInert(elements.send, false);
  }

  return history;
}
