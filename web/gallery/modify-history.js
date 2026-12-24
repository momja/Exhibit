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
 * expectedHead, historyMessages, isCurrent}) — this module decides what to show afterwards,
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
import { msg } from './messages.js';
import { modalFor } from './modal.js';
import { eventScope } from './event-scope.js';
import { normalizeSummary } from './modify-attachments.js';
import {
  attachmentGroups, attachmentItems, attachmentsEnabledFor, createAttachmentViews,
  elementsWithData, hasData, summaryFromElement
} from './modify-conversation.js';

const HISTORY_LIST_PATH = '/partials/agent-history?artifact=';
const TRANSCRIPT_PATH = '/partials/agent-transcript?artifact=';
const VIEW_SELECTOR = 'history-view';

export function connectModifyHistory({ root, artifactId, shell = null, session = null, services = null }) {
  const byId = id => document.getElementById(id);
  const attachmentViews = createAttachmentViews({
    artifactId,
    confirm: message => (typeof window !== 'undefined' && typeof window.confirm === 'function' ? window.confirm(message) : false)
  });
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
  // shown is the view last put on screen, so a reload of the same one keeps its
  // place; liveScroll is where the live conversation was left, since History
  // and it share one scroll area.
  const state = { view: 'current', session: null, last: null, shown: null, liveScroll: null, request: 0, busy: false, disposed: false };
  const selectedReuse = new Map();
  let historyRequest = null;
  let previewRequest = null;
  const scroller = () => elements.history?.closest?.('.modify-transcript') || null;
  const listeners = [];

  function listen(target, type, handler, options) {
    if (!target?.addEventListener) return;
    target.addEventListener(type, handler, options);
    listeners.push(() => target.removeEventListener(type, handler, options));
  }

  const listUrl = () => HISTORY_LIST_PATH + encodeURIComponent(artifactId || '');
  const transcriptUrl = sessionId =>
    TRANSCRIPT_PATH + encodeURIComponent(artifactId || '') + '&session=' + encodeURIComponent(sessionId);

  // --- attachments ----------------------------------------------------------
  //
  // History reads saved files with the same controls as the live transcript.
  // Choosing "Use again" only stages an explicit selection here until Continue
  // or Restore: reading changes no draft, and services applies the selection
  // only to the conversation it belongs to.

  function hasResume(view) {
    return elementsWithData(view, 'resume').length > 0;
  }

  function reuseAllowed(view) {
    if (!view || !attachmentsEnabledFor(view)) return false;
    if (hasResume(view)) return true;
    const live = services?.currentConversationId?.();
    return Boolean(live && live === state.session);
  }

  function selectedSummaries(view) {
    if (!view) return [];
    const seen = new Set();
    const out = [];
    for (const item of attachmentItems(view)) {
      const summary = summaryFromElement(item);
      if (!summary || summary.unavailable || seen.has(summary.id) || !selectedReuse.has(summary.id)) continue;
      seen.add(summary.id);
      out.push(summary);
    }
    return out;
  }

  function lastSetSummaries(view) {
    if (!view) return [];
    const groups = attachmentGroups(view);
    const group = groups[groups.length - 1];
    if (!group) return [];
    const seen = new Set();
    const out = [];
    for (const item of attachmentItems(group)) {
      const summary = summaryFromElement(item);
      if (!summary || summary.unavailable || seen.has(summary.id)) continue;
      seen.add(summary.id);
      out.push(summary);
    }
    return out;
  }

  function syncReuseControls(view) {
    if (!view) return;
    const allowed = state.view === 'transcript' && reuseAllowed(view);
    for (const item of attachmentItems(view)) {
      const summary = summaryFromElement(item);
      const use = elementsWithData(item, 'attachmentUse')[0];
      if (!use) continue;
      const show = allowed && !!summary && !summary.unavailable;
      use.hidden = !show;
      if (show) use.removeAttribute?.('hidden');
      else use.setAttribute?.('hidden', '');
      use.setAttribute?.('aria-pressed', String(Boolean(show && summary && selectedReuse.has(summary.id))));
    }
    for (const choice of elementsWithData(view, 'reuseAttachment')) {
      const id = choice.value || choice.dataset?.reuseAttachment;
      choice.checked = selectedReuse.has(id);
    }
  }

  function addReuseChooser(view) {
    if (!view) return;
    for (const old of elementsWithData(view, 'reuseChooser')) old.remove?.();
    if (state.view !== 'transcript' || !reuseAllowed(view)) return;
    const card = view.querySelector?.('#resume-card') || byId('resume-card');
    if (!card) return;
    const summaries = lastSetSummaries(view);
    if (!summaries.length) return;
    const doc = view.ownerDocument?.createElement ? view.ownerDocument
      : (typeof document !== 'undefined' ? document : null);
    if (!doc?.createElement) return;
    const fieldset = doc.createElement('fieldset');
    fieldset.className = 'history-reuse';
    fieldset.setAttribute?.('data-reuse-chooser', '');
    if (fieldset.dataset) fieldset.dataset.reuseChooser = '';
    const legend = doc.createElement('legend');
    legend.textContent = msg('modify.history.reuseLegend');
    fieldset.appendChild(legend);
    for (const summary of summaries) {
      const label = doc.createElement('label');
      label.className = 'history-reuse-choice';
      const input = doc.createElement('input');
      input.type = 'checkbox';
      input.value = summary.id;
      input.setAttribute?.('data-reuse-attachment', summary.id);
      if (input.dataset) input.dataset.reuseAttachment = summary.id;
      input.checked = selectedReuse.has(summary.id);
      const name = doc.createElement('span');
      name.textContent = summary.name;
      label.appendChild(input);
      label.appendChild(name);
      fieldset.appendChild(label);
    }
    const first = card.firstElementChild || card.firstChild || card.children?.[0] || null;
    if (typeof card.insertBefore === 'function') card.insertBefore(fieldset, first);
    else card.appendChild(fieldset);
  }

  function toggleReuse(view, summary) {
    if (!summary || summary.unavailable || !reuseAllowed(view)) return;
    if (selectedReuse.has(summary.id)) selectedReuse.delete(summary.id);
    else selectedReuse.set(summary.id, summary);
    syncReuseControls(view);
  }

  function hydrateAttachments(view) {
    if (!view) return;
    const sessionId = state.session || view.dataset?.historySession || '';
    if (sessionId) attachmentViews.hydrate(view, sessionId);
    syncReuseControls(view);
    addReuseChooser(view);
  }

  // ------------------------------------------------------------ what is showing
  //
  // One root attribute pair says it, and the stylesheet does the rest: the live
  // conversation and the reply controls give way to the fragment, and the two
  // header controls swap places. data-modify-reading-history is also what
  // modify-services.js reads to bring the current conversation back before a
  // send, so the words the send carries are not posted from behind a transcript.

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
  function readView(view) {
    if (!view) return null;
    const kind = view.dataset?.historyView;
    if (kind !== 'list' && kind !== 'transcript') return null;
    const artifact = view.dataset?.historyArtifact;
    if (artifact !== artifactId) return null;
    return { kind, session: view.dataset?.historySession || null };
  }

  function syncView() {
    const found = readView(byId(VIEW_SELECTOR));
    if (!found) return showFailure();
    state.view = found.kind;
    state.session = found.session;
    state.last = { kind: found.kind, session: found.session };
    apply();
    attachmentViews.clear();
    hydrateAttachments(byId(VIEW_SELECTOR));
    setInert(elements.history, false);
    setFeedback('');
    focus(byId(VIEW_SELECTOR));
    // A list or a saved conversation is read from its start, not from wherever
    // the live transcript had been scrolled to. The same one arriving again (a
    // choice re-read after the artifact moved) keeps its place: its card and
    // warning are at the end, where the person was.
    const same = state.shown?.kind === found.kind && state.shown?.session === found.session;
    state.shown = { kind: found.kind, session: found.session };
    const area = scroller();
    if (area && !same) area.scrollTop = 0;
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
    setFeedback(saved ? msg("modify.history.couldNotLoadThatConversation") : msg("modify.history.couldNotLoadYourEarlierConversations"), { retry: true });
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

  function isCurrent(request) {
    return !state.disposed && request === state.request;
  }

  function invalidateView() {
    state.request++;
    historyRequest?.request.abort();
    historyRequest = null;
    setInert(elements.history, true);
    closeVersionPreview();
    return state.request;
  }

  async function requestFragment(url, wanted, request) {
    const htmx = globalThis.htmx;
    const target = elements.history;
    if (!htmx?.ajax || !target) return false;
    // htmx carries ajax options on its request context. A distinct key per
    // attempt also distinguishes retries and repeated GETs of the same URL.
    const attempt = {};
    const events = eventScope();
    let context;
    let incomingView;
    const owns = event => event.detail.ctx.modifyHistoryRequest === attempt;
    events.on(document, 'htmx:before:request', event => {
      if (!owns(event)) return;
      if (!isCurrent(request)) {
        event.preventDefault();
        return;
      }
      context = historyRequest = event.detail.ctx;
    });
    events.on(document, 'htmx:after:request', event => {
      if (owns(event) && !isCurrent(request)) event.preventDefault();
    });
    events.on(document, 'htmx:before:swap', event => {
      if (!owns(event)) return;
      if (isCurrent(request) && target.isConnected !== false && event.detail.ctx.response.status === 200) {
        const task = event.detail.tasks.find(task => task.type === 'main' && task.target === target);
        const view = task?.fragment.querySelector('#' + VIEW_SELECTOR);
        const found = readView(view);
        if (found?.kind === wanted.kind && found.session === wanted.session) incomingView = view;
      }
      if (!incomingView) event.preventDefault();
    });
    try {
      await htmx.ajax('GET', url, {
        source: target, target, swap: 'innerHTML', modifyHistoryRequest: attempt
      });
      return Boolean(incomingView && incomingView === byId(VIEW_SELECTOR));
    } catch {
      return false;
    } finally {
      events.disconnect();
      if (historyRequest === context) historyRequest = null;
    }
  }

  // A conversation is written down just after its run settles, so a transcript
  // asked for in that moment can answer 404 — the row is not there yet. Asking
  // again a moment later is the whole fix, and it is bounded: three tries over
  // about three seconds, then the panel says it could not be read (Exh-xj41).
  //
  // The conversation list is rows that already exist, so it fails at once.
  const TRANSCRIPT_TRIES = 3;
  const TRANSCRIPT_RETRY_MS = 1000;

  function wait(ms) {
    return new Promise(resolve => setTimeout(resolve, ms));
  }

  // Reads one view, and for a transcript keeps asking while the answer is nothing
  // and the person is still waiting for that conversation. A newer request (or a
  // closed panel) ends the retries: its answer is no longer wanted.
  async function requestView(url, next, request) {
    const tries = next.kind === 'transcript' ? TRANSCRIPT_TRIES : 1;
    for (let attempt = 1; attempt <= tries; attempt++) {
      if (!isCurrent(request)) return false;
      if (await requestFragment(url, next, request)) return true;
      if (attempt === tries || !isCurrent(request)) return false;
      await wait(TRANSCRIPT_RETRY_MS * attempt);
    }
    return false;
  }

  async function load(url, next) {
    if (state.disposed) return false;
    const sameTranscript = next.kind === 'transcript' && state.session === next.session;
    if (!sameTranscript) selectedReuse.clear();
    const request = invalidateView();
    // A conversation that is not laid out (the person is on the artifact) has
    // no place to keep; it comes back at its newest turn instead.
    if (state.view === 'current') {
      const area = scroller();
      state.liveScroll = area && area.clientHeight !== 0 ? area.scrollTop : null;
    }
    state.view = next.kind;
    state.session = next.session ?? null;
    state.last = { kind: next.kind, session: next.session ?? null };
    setFeedback('');
    apply();
    // Reading opens the panel and asks for nothing else: no preparation, no
    // session start, no ticket. The shell only moves the surface.
    shell?.openConversation?.({ source: 'history' });
    const arrived = await requestView(url, next, request);
    if (!isCurrent(request)) return false;
    return arrived ? syncView() : showFailure();
  }

  // ------------------------------------------------------- continuing a conversation

  async function continueConversation(button) {
    if (state.busy || state.disposed || elements.history?.inert || state.view !== 'transcript') return false;
    const conversationId = button?.dataset?.resume || '';
    if (!conversationId || conversationId !== state.session) return false;
    if (typeof session?.resume !== 'function') {
      setStatus(msg("modify.history.thisConversationCannotBeContinuedOn"));
      return false;
    }
    const card = button.closest?.('#resume-card') || null;
    const view = byId(VIEW_SELECTOR);
    const reuse = selectedSummaries(view);
    const request = state.request;
    const result = await resolveResume({
      conversationId,
      rollbackTo: Number(button.dataset?.rollback) || 0,
      // The head the card was rendered against; null when the fragment did not
      // say, which the session may treat as "check it yourself".
      expectedHead: Number(card?.dataset?.headSeq) || null,
      // The server-rendered messages themselves: a continued conversation starts
      // from what the person was reading, not from a re-fetch of them.
      historyMessages: byId('history-messages'),
      isCurrent: () => isCurrent(request)
    });
    if (!isCurrent(request)) return false;
    switch (result.kind) {
      case 'continued':
      case 'observing':
        // The live transcript has been adopted; it is the current conversation
        // again, read from its newest turn, and History's own control is where
        // focus goes back to.
        unlock();
        if (reuse.length) services?.reuseAttachments?.(state.session, reuse);
        showCurrent({ toNewest: true });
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
        await reloadChoice(result.message || msg("modify.history.theRestoreMayNotHaveCompleted"));
        return false;
      default:
        unlock();
        setStatus(result.message || msg("modify.session.couldNotContinueThatConversation"));
        return false;
    }
  }

  // One decision at a time, and nothing enabled until its answer is known: a
  // stale head or an uncertain restore has to be read before another restore can
  // be pressed.
  async function resolveResume(request) {
    state.busy = true;
    lock(true);
    setStatus(msg("modify.history.starting"));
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
    const loading = load(transcriptUrl(saved), { kind: 'transcript', session: saved });
    const request = state.request;
    if (await loading && isCurrent(request)) {
      setStatus(message || '');
    }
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

  function beginVersionPreview(event) {
    const { ctx } = event.detail;
    const trigger = ctx.sourceElement;
    if (ctx.target !== elements.slot || !trigger.matches('[data-history-preview]')) return;
    if (state.disposed || elements.history.inert || !versionModal?.show(trigger)) {
      event.preventDefault();
      return;
    }
    previewRequest = ctx;
    // htmx dispatches on document if the source has already been detached.
    const events = eventScope();
    events.on(document, 'htmx:before:swap', event => {
      if (event.detail.ctx === ctx && (previewRequest !== ctx || !elements.dialog.open)) {
        event.preventDefault();
      }
    });
    events.on(document, 'htmx:finally:request', event => {
      if (event.detail.ctx !== ctx) return;
      events.disconnect();
      if (previewRequest === ctx) previewRequest = null;
    });
  }

  function closeVersionPreview() {
    if (versionModal?.close()) return;
    elements.dialog?.close?.();
    clearVersionPreview();
  }

  function clearVersionPreview() {
    previewRequest?.request.abort();
    previewRequest = null;
    elements.slot?.replaceChildren?.();
  }

  // ------------------------------------------------------------------ views

  function showCurrent({ focus: restoreFocus = false, toNewest = false } = {}) {
    if (state.view === 'current') return false;
    state.view = 'current';
    state.shown = null;
    selectedReuse.clear();
    // Anything still in flight no longer decides anything about this panel.
    invalidateView();
    attachmentViews.clear();
    apply();
    // Back where it was left, or at its newest turn when it has just become a
    // different conversation.
    const area = scroller();
    if (area) area.scrollTop = toNewest || state.liveScroll == null ? area.scrollHeight ?? 0 : state.liveScroll;
    state.liveScroll = null;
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
  // read, a list to go back to, and a decision about a conversation.
  // Navigation goes through this module's single loader so
  // whatever arrives is guarded, focused and retried by the same code.
  listen(elements.history, 'click', async event => {
    if (state.view === 'current' || elements.history.inert) return;
    const target = event.target;
    const view = byId(VIEW_SELECTOR);
    if (await attachmentViews.handleClick(event, {
      root: view || elements.history,
      sessionId: state.session,
      onUse: summary => {
        toggleReuse(view, summary);
        if (view) syncReuseControls(view);
      },
      onRemoved: summary => {
        selectedReuse.delete(summary.id);
        setFeedback('');
        const current = byId(VIEW_SELECTOR);
        if (current) {
          addReuseChooser(current);
          syncReuseControls(current);
        }
      },
      onError: message => setFeedback(message, { retry: false })
    })) return;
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
  });
  listen(elements.history, 'htmx:before:request', beginVersionPreview);

  listen(elements.history, 'change', event => {
    let choice = event.target;
    while (choice && !hasData(choice, 'reuseAttachment')) choice = choice.parentElement || choice.parent;
    if (!choice) return;
    const view = byId(VIEW_SELECTOR);
    const id = choice.value || choice.dataset?.reuseAttachment;
    const summary = attachmentItems(view).map(summaryFromElement).find(item => item?.id === id);
    if (!summary || summary.unavailable) return;
    if (choice.checked) selectedReuse.set(id, summary);
    else selectedReuse.delete(id);
    syncReuseControls(view);
  });

  listen(document, 'jigsmith:attachment-removed', event => {
    const detail = event?.detail || {};
    if (detail.artifactId !== artifactId) return;
    const id = String(detail.attachmentId || '');
    if (!id) return;
    services?.reportAttachmentRemoval?.([id]);
    if (state.view !== 'transcript') return;
    if (detail.sessionId && state.session && detail.sessionId !== state.session) return;
    selectedReuse.delete(id);
    const view = byId(VIEW_SELECTOR);
    if (!view) return;
    attachmentViews.markUnavailable(view, id);
    addReuseChooser(view);
    syncReuseControls(view);
  });

  listen(document, 'jigsmith:attachment-reuse', event => {
    const detail = event?.detail || {};
    if (detail.artifactId !== artifactId) return;
    const sessionId = detail.sessionId;
    const summary = normalizeSummary(detail.summary);
    if (!sessionId || !summary || summary.unavailable) return;
    if (services?.currentConversationId?.() !== sessionId) return;
    services.reuseAttachments?.(sessionId, summary);
  });

  listen(elements.slot, 'click', event => {
    if (event.target?.closest?.('[data-action="close-version-viewer"]')) closeVersionPreview();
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
    invalidateView();
    attachmentViews.dispose();
    selectedReuse.clear();
    for (const off of listeners) off();
    listeners.length = 0;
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
