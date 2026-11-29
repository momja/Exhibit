/* Modify mode's agent session: admission, the conversation stream, questions
 * and Stop (Exh-64uv, package D).
 *
 * One artifact, one bounded session, one prompt in flight. Send claims a
 * session prepared by session-preparation.js (eager startup on explicit entry,
 * 90-second deadline, late startup disposed) and admits the change through
 * `beforeSend`, the version preflight package E owns. A second request waits in
 * a single removable slot; it is sent automatically only after a settle that
 * this page can prove was its own, quiet turn. Anything uncertain — a dropped
 * stream, a Stop, a POST whose answer was lost, a prompt this page did not send
 * — holds the slot for the person (design §0.1, §2).
 *
 * The stream is the existing agent session SSE, consumed exactly as
 * web/gallery/agent.js consumes it: a single-use ticket per connection, a fresh
 * ticket per reconnect, exponential backoff. Nothing here needs new events.
 *
 * Two shapes leave this module:
 *   onRun({phase, sessionId, queued, pending, stageLabel?})   — A's run state
 *   onFinished({draftId, sessionId, startSeq, artifactSaved, widgetSaved,
 *               stateChanged, outcome, complete, anchor})     — E's outcome
 * and `submit(draft)` answers `{kind:"accepted"|"queued"|"held"|"rejected",
 * message?}`, which is how C knows whether to clear the submitted text.
 *
 * It also owns the run's own controls, because it owns the run: Stop is live
 * exactly while a turn is in flight, and the queue's Restore/Send exactly while
 * its slot is held for review. Nothing else knows those two facts.
 */
import { apiFetch, apiEventSource } from './api-module.js';
import { createSessionPreparation } from './session-preparation.js';
import { createTranscript, messageTextOf } from './modify-conversation.js';

// --- The prompt contract (design §3) ---------------------------------------
// The person's words travel as `message`; each mark travels as its own
// `snippets` entry, which the server hands to the model as a tool result. The
// bounds below are the contract, not a suggestion: a large selection must not
// turn into an unbounded prompt, and nothing captured inside the artifact is
// ever spliced into the message where the model would read it as instruction.
const MAX_MARKS = 8;
const SNIPPET_BUDGET_BYTES = 64 * 1024;
const MAX_ELEMENTS = 4;
const SELECTOR_MAX_CHARACTERS = 512;
const TEXT_MAX_CHARACTERS = 200;
const OUTER_HTML_MAX_CHARACTERS = 2000;
const CLASS_MAX_CHARACTERS = 80;
const MAX_CLASSES = 8;
const TAG_MAX_CHARACTERS = 40;
const ID_MAX_CHARACTERS = 120;
const SELECTION_INSTRUCTION =
  'Marks refer to the numbered selections; read them with get_selection and prefer small targeted edits.';
const TRIMMED_NOTE = '(Some marked context was trimmed to fit this request.)';

const EVENTS_RETRY_MS = 1000;
const EVENTS_RETRY_MAX_MS = 15000;
const TICKET_REFRESH_TIMEOUT_MS = 10000;
const QUESTION_MOUNT_TIMEOUT_MS = 8000;
const QUESTION_POLL_MS = 80;

const QUEUED_STATUS = 'Sends when this change settles.';
const ASKING_HELD = 'Exhibit is waiting for your answer. Reply to the question first, then send this change.';
const HELD_STATUS = 'Waiting for you to confirm sending this change.';
const UNCERTAIN_STATUS = 'The request may not have reached the agent. Check the conversation before sending it again.';

// --- Small pure helpers ----------------------------------------------------

function clip(value, max) {
  const text = typeof value === 'string' ? value : '';
  return text.length > max ? text.slice(0, max) : text;
}

function clipped(value, max) {
  return (typeof value === 'string' ? value : '').length > max;
}

// The budget is bytes, and a page script has no encoder it can rely on.
function utf8ByteLength(text) {
  let bytes = 0;
  for (const character of text) {
    const code = character.codePointAt(0);
    bytes += code < 0x80 ? 1 : code < 0x800 ? 2 : code < 0x10000 ? 3 : 4;
  }
  return bytes;
}

function finiteOrZero(value) {
  return Number.isFinite(value) ? Math.round(value) : 0;
}

function boundedRect(rect) {
  return {
    x: finiteOrZero(rect?.x), y: finiteOrZero(rect?.y),
    width: finiteOrZero(rect?.width), height: finiteOrZero(rect?.height)
  };
}

function markLabel(mark) {
  return Number.isFinite(mark?.number) ? String(mark.number) : '?';
}

// One descriptor, cut to the field caps. A cut field says so, so the model can
// tell incomplete context from complete context.
function boundedElement(element) {
  if (!element) return null;
  const bounded = {
    selector: clip(element.selector, SELECTOR_MAX_CHARACTERS),
    tag: clip(element.tag, TAG_MAX_CHARACTERS),
    id: clip(element.id, ID_MAX_CHARACTERS),
    classes: (Array.isArray(element.classes) ? element.classes : [])
      .slice(0, MAX_CLASSES).map(name => clip(name, CLASS_MAX_CHARACTERS)),
    text: clip(element.text, TEXT_MAX_CHARACTERS),
    outerHTML: clip(element.outerHTML, OUTER_HTML_MAX_CHARACTERS),
    rect: boundedRect(element.rect),
    coverage: Number.isFinite(element.coverage) ? element.coverage : 0
  };
  const trimmed = clipped(element.selector, SELECTOR_MAX_CHARACTERS)
    || clipped(element.tag, TAG_MAX_CHARACTERS)
    || clipped(element.text, TEXT_MAX_CHARACTERS)
    || clipped(element.outerHTML, OUTER_HTML_MAX_CHARACTERS)
    || (Array.isArray(element.classes)
      && (element.classes.length > MAX_CLASSES || element.classes.some(name => clipped(name, CLASS_MAX_CHARACTERS))));
  if (trimmed) bounded.truncated = true;
  return bounded;
}

// One mark as its own snippet string: its number (the same number the notes and
// the conversation use), the gesture, the viewport region and up to four
// descriptors. A mark that resolved no element is an explicit region-only
// entry rather than an empty list the model has to guess about.
function boundedMark(mark) {
  const elements = (Array.isArray(mark.elements) ? mark.elements : [])
    .slice(0, MAX_ELEMENTS).map(boundedElement).filter(Boolean);
  const bounded = {
    mark: mark.number,
    gesture: clip(mark.gesture, 40) || 'point',
    rect: boundedRect(mark.rect),
    elements
  };
  if (!elements.length) bounded.regionOnly = true;
  return bounded;
}

function buildSnippets(marks) {
  const snippets = [];
  let bytes = 0;
  let trimmed = false;
  for (const mark of marks) {
    const snippet = JSON.stringify(boundedMark(mark));
    const size = utf8ByteLength(snippet);
    if (snippets.length && bytes + size > SNIPPET_BUDGET_BYTES) { trimmed = true; break; }
    snippets.push(snippet);
    bytes += size;
  }
  if (bytes > SNIPPET_BUDGET_BYTES) trimmed = true;
  return { snippets, trimmed };
}

// What the person sees in their own bubble: their words and their notes, not
// the host-generated instruction the model needs.
function spokenText(text, marks) {
  const lines = [];
  if (text) lines.push(text);
  for (const mark of marks) {
    const note = String(mark.note || '').trim();
    if (note) lines.push('Mark ' + markLabel(mark) + ': ' + note);
  }
  return lines.join('\n');
}

// Build the request one draft becomes, or refuse it with a reason the person
// can act on. Refusal keeps the draft; nothing is sent on a guess.
function buildModifyRequest(draft) {
  const text = String(draft?.text || '').trim();
  const marks = (Array.isArray(draft?.marks) ? draft.marks : []).filter(Boolean);
  if (!text && !marks.length) {
    return { ok: false, reason: 'Type what should change, or mark something in the artifact.' };
  }
  const detached = marks.find(mark => mark.detached);
  if (detached) {
    return { ok: false, reason: 'Mark ' + markLabel(detached) + ' points at something that is no longer there. Mark it again.' };
  }
  // A mark needs a note unless the request itself says what to do.
  const carried = marks.filter(mark => text || String(mark.note || '').trim()).slice(0, MAX_MARKS);
  if (!text && !carried.length) return { ok: false, reason: 'Add a note to a mark, or type what should change.' };

  const messageLines = [];
  if (text) messageLines.push(text);
  for (const mark of carried) {
    const note = String(mark.note || '').trim();
    messageLines.push('Mark ' + markLabel(mark) + ': ' + (note || 'see the request above.'));
  }
  if (carried.length) messageLines.push(SELECTION_INSTRUCTION);
  const { snippets, trimmed } = buildSnippets(carried);
  if (trimmed) messageLines.push(TRIMMED_NOTE);
  const message = messageLines.join('\n');
  return {
    ok: true,
    draft,
    request: { draftId: draft?.id ?? null, message, body: { message, snippets } },
    display: spokenText(text, carried)
  };
}

// The server appends the fixed selection notice to a prompt that carries a
// selection, and the echoed message is that same text, so the submitted message
// is a prefix of what comes back.
function carriesSubmittedPrompt(echo, submitted) {
  const normalize = value => String(value || '').replace(/\r\n/g, '\n').trim();
  const left = normalize(echo);
  const right = normalize(submitted);
  if (!right) return !left;
  return left.startsWith(right);
}

// --- The session -----------------------------------------------------------

// onAdmitted(draft) runs when a queued request stops owning its marks: the send
// has carried them into the prompt, or the slot holding them was removed. Either
// way the composer has already dropped their notes, so the pen drops the marks.
// A fresh Send does not call it — the composer clears the marks it accepted.
export function connectModifySession({ root, artifactId, beforeSend, onRun, onFinished,
  onRestoreDraft, onQuestionReady, onAdmitted }) {
  const find = id => root?.querySelector?.('#' + id) || document.getElementById(id);
  const artifact = String(artifactId || '');
  const transcript = createTranscript({ messages: find('messages') });
  const ui = {
    reply: find('modify-reply'),
    stop: find('modify-stop'),
    workspace: find('modify-workspace'),
    queue: find('modify-queue'),
    queuePrompt: find('modify-queue-prompt'),
    queueStatus: find('modify-queue-status'),
    queueRemove: find('modify-queue-remove'),
    queueRestore: find('modify-queue-restore'),
    queueSend: find('modify-queue-send')
  };

  let sessionId = null;
  let startupFailure = 'Could not start an agent session.';
  let phase = 'idle';            // idle | sending | working | asking
  let admitted = null;           // the request this page sent and has not seen settle
  let slot = null;               // { draft, request, display, held, reason }
  let stageLabel = '';
  let leaving = false;
  let disposed = false;
  let gapReported = false;
  let replyBusy = false;
  let replySerial = 0;
  const pendingQuestions = new Map();   // requestId -> true
  const questionPolls = new Map();      // requestId -> timer id
  const listeners = [];

  const preparation = createSessionPreparation({
    async start() {
      const response = await apiFetch('/api/agent/sessions',
        { method: 'POST', body: JSON.stringify({ artifact_id: artifact }) });
      const started = await response.json().catch(() => ({}));
      if (!response.ok) {
        const error = new Error(started.error || 'Could not start an agent session.');
        error.status = response.status;
        throw error;
      }
      return started;
    },
    // An unclaimed session is closed in preparation; a claimed one is this
    // page's to close, which it does on pagehide and on dispose.
    close(session) { closeSession(session?.id); }
  });

  function sessionPath(id = sessionId) {
    return '/api/agent/sessions/' + encodeURIComponent(id);
  }

  function closeSession(id) {
    if (!id) return;
    apiFetch(sessionPath(id), { method: 'DELETE', keepalive: leaving }).catch(() => {});
  }

  function publishRun() {
    if (disposed) return;
    const label = stageLabel;
    stageLabel = '';
    if (typeof onRun !== 'function') return;
    onRun({ phase, sessionId, queued: !!slot, pending: [...pendingQuestions.keys()],
      ...(label ? { stageLabel: label } : {}) });
  }

  function setPhase(next) {
    if (phase === next) return;
    phase = next;
    renderControls();
    publishRun();
  }

  // Stop belongs to the turn, so it is live exactly while one is in flight. It
  // is hidden rather than merely disabled: a control with nothing to stop must
  // not look as though it has.
  function renderControls() {
    if (ui.stop) ui.stop.hidden = phase !== 'sending' && phase !== 'working' && phase !== 'asking';
    // Send on a held row waits for the request in flight; a button that would
    // do nothing is not offered.
    if (ui.queueSend) ui.queueSend.hidden = !slot?.held || !!admitted;
  }

  function syncWorkspace() {
    if (!ui.workspace) return;
    const url = '/agent?artifact=' + encodeURIComponent(artifact)
      + (sessionId ? '&live=' + encodeURIComponent(sessionId) : '');
    ui.workspace.setAttribute('href', url);
  }

  // --- The queued / held slot (design §0.1 item 5, §2) ----------------------

  // The row is the only place a waiting request can be read or acted on, so it
  // states everything about it: what it says, why it is waiting, and the two
  // actions the person has once it is no longer going to send itself.
  function renderSlot() {
    const held = !!slot?.held;
    if (ui.queue) {
      ui.queue.hidden = !slot;
      ui.queue.dataset.held = String(held);
    }
    if (ui.queuePrompt) ui.queuePrompt.textContent = slot?.display || '';
    if (ui.queueStatus) {
      ui.queueStatus.textContent = !slot ? '' : held ? (slot.reason || HELD_STATUS) : QUEUED_STATUS;
    }
    if (ui.queueRestore) ui.queueRestore.hidden = !held;
    renderControls();
  }

  function fillSlot(entry, { held, reason }) {
    slot = { draft: entry.draft, request: entry.request, display: entry.display,
      held, reason: reason || '' };
    renderSlot();
    publishRun();
  }

  function releaseSlot() {
    slot = null;
    renderSlot();
  }

  // The request leaves the queue with whatever it was holding: the marks go with
  // it. Restore is the opposite case — the draft, notes and all, goes back to
  // the composer and its marks stay in the pen.
  function releaseSlotMarks(draft) {
    if (typeof onAdmitted === 'function') onAdmitted(draft);
  }

  // Send a request that has been waiting in the slot. It is no longer the
  // queue's once admission starts, so the row goes first and comes back only
  // if admission could not accept it.
  async function admitSlot(entry) {
    releaseSlot();
    const result = await admit(entry);
    if (result.kind === 'accepted') releaseSlotMarks(entry.draft);
    else if (!slot) fillSlot(entry, { held: true, reason: result.message });
    publishRun();
    return result;
  }

  // A failure of any kind holds the waiting change: nothing advances on a guess
  // about what happened to the request before it (design §2).
  function holdQueuedSlot(reason) {
    if (slot && !slot.held) fillSlot(slot, { held: true, reason });
  }

  // --- Admission ------------------------------------------------------------

  async function gateFor(draft) {
    if (typeof beforeSend !== 'function') return { ok: true, headSeq: draft?.frameVersionSeq ?? null };
    let gate;
    try {
      gate = await beforeSend(draft);
    } catch (refusal) {
      // The preflight refuses with a reason the person can act on.
      return { ok: false, reason: refusal?.message || 'Could not check the artifact’s current version. Try again.' };
    }
    if (!gate || typeof gate !== 'object') {
      return { ok: false, reason: 'Could not check the artifact’s current version. Try again.' };
    }
    const marked = Array.isArray(draft?.marks) && draft.marks.length > 0;
    if (marked) {
      if (!Number.isFinite(gate.headSeq)) {
        return { ok: false, reason: 'Could not check the artifact’s current version. Try again.' };
      }
      // Marks are captured against one document version. A version that is no
      // longer the head means the code they point at may have moved, and old
      // coordinates must never be resolved against new code (design §2, §5).
      const movedOn = gate.frameCurrent === false || draft.marks.some(mark =>
        mark && mark.versionSeq != null && mark.versionSeq !== gate.headSeq);
      if (movedOn) {
        return { ok: false, hold: true,
          reason: 'The artifact changed since you marked it. Load the update and mark again, or send the note without marks.' };
      }
    }
    return { ok: true, headSeq: gate.headSeq ?? draft?.frameVersionSeq ?? null };
  }

  function beginRun(entry, headSeq) {
    admitted = {
      draftId: entry.request.draftId,
      request: entry.request,
      display: entry.display,
      sessionId,
      startSeq: headSeq,
      artifactSaved: false, widgetSaved: false, stateChanged: false,
      complete: true, echoMatched: false, external: false,
      stopRequested: false, failure: false, outcome: null, anchor: null, finished: false
    };
    return admitted;
  }

  // One admission, for a fresh Send and for a held request alike. Returns the
  // answer C and the queue row act on; it never fills the slot itself.
  async function admit(entry) {
    beginRun(entry, null);
    setPhase('sending');
    publishRun();

    const gate = await gateFor(entry.draft);
    if (!gate.ok) {
      admitted = null;
      setPhase('idle');
      holdQueuedSlot(gate.reason);
      publishRun();
      return { kind: gate.hold ? 'held' : 'rejected', message: gate.reason };
    }
    admitted.startSeq = gate.headSeq;

    if (!(await openSession())) {
      admitted = null;
      setPhase('idle');
      holdQueuedSlot(startupFailure);
      publishRun();
      return { kind: 'rejected', message: startupFailure };
    }
    // The first send is what starts the session, so the run learns its id now.
    admitted.sessionId = sessionId;

    let response = null;
    let uncertain = false;
    try {
      response = await apiFetch(sessionPath() + '/prompt',
        { method: 'POST', body: JSON.stringify(entry.request.body) });
    } catch {
      uncertain = true;
    }
    if (uncertain) {
      // Never retried automatically: the request may have landed, and the
      // stream may yet deliver its turn.
      const run = admitted;
      admitted = null;
      run.complete = false;
      run.outcome = 'unknown';
      transcript.addNotice(UNCERTAIN_STATUS);
      holdQueuedSlot(UNCERTAIN_STATUS);
      finishRun(run);
      return { kind: 'held', message: UNCERTAIN_STATUS };
    }
    if (!response.ok) {
      const failure = await response.json().catch(() => ({}));
      admitted = null;
      setPhase('idle');
      holdQueuedSlot('The previous change was not accepted.');
      publishRun();
      return { kind: 'rejected', message: failure.error || 'The agent could not accept this change.' };
    }
    setPhase('working');
    publishRun();
    return { kind: 'accepted' };
  }

  function reportStartFailure(error) {
    startupFailure = error?.message || startupFailure;
    transcript.addError(startupFailure);
    // A missing or refused key is set up in the workspace, not in this page.
    if (error?.status === 412) ui.workspace?.removeAttribute('hidden');
    return startupFailure;
  }

  async function openSession() {
    if (sessionId) return true;
    try {
      const started = await preparation.claim();
      if (!started) return false;      // discarded while the startup was pending
      preparation.release();
      adoptSession(started);
      return true;
    } catch (error) {
      reportStartFailure(error);
      return false;
    }
  }

  // --- Run completion -------------------------------------------------------

  function finishRun(run) {
    if (!run || run.finished) return;
    run.finished = true;
    if (admitted === run) admitted = null;
    const outcome = run.outcome || (run.stopRequested ? 'stopped' : run.failure ? 'failed' : 'done');
    const complete = run.complete && run.echoMatched && !run.external;
    const result = {
      draftId: run.draftId,
      sessionId: run.sessionId,
      startSeq: run.startSeq,
      artifactSaved: run.artifactSaved,
      widgetSaved: run.widgetSaved,
      stateChanged: run.stateChanged,
      outcome,
      complete,
      anchor: run.anchor || transcript.anchor()
    };
    // The server cancels a settled turn's questions.
    pendingQuestions.clear();
    for (const timer of questionPolls.values()) clearTimeout(timer);
    questionPolls.clear();
    // Only a settle this page can prove was its own, clean turn may advance the
    // queued change. A failure, a Stop, an incomplete stream or somebody else's
    // prompt holds it until the person says to send it (design §2).
    if (slot && !slot.held && (outcome !== 'done' || !complete)) {
      fillSlot(slot, { held: true, reason: heldReason(outcome, complete) });
    }
    setPhase('idle');
    publishRun();
    Promise.resolve()
      .then(() => (typeof onFinished === 'function' ? onFinished(result) : undefined))
      .catch(() => {})
      .then(() => maybeAutoAdmit())
      .catch(() => {});
  }

  function heldReason(outcome, complete) {
    if (outcome === 'stopped') return 'You stopped this change.';
    if (outcome === 'failed' || outcome === 'unknown') return 'The previous change did not finish cleanly.';
    if (!complete) return 'The previous change could not be confirmed.';
    return HELD_STATUS;
  }

  async function maybeAutoAdmit() {
    if (disposed || leaving || !slot || slot.held || admitted || phase !== 'idle') return;
    await admitSlot(slot);
  }

  // --- The conversation stream ---------------------------------------------

  let eventSource = null;
  let retryMs = EVENTS_RETRY_MS;
  let retryTimer = null;
  let ticketController = null;

  function closeEvents() {
    if (retryTimer) { clearTimeout(retryTimer); retryTimer = null; }
    if (ticketController) { ticketController.abort(); ticketController = null; }
    if (eventSource) { eventSource.close(); eventSource = null; }
  }

  function connectEvents(ticket) {
    const watching = sessionId;
    const source = apiEventSource(sessionPath(watching) + '/events', ticket);
    eventSource = source;
    const current = () => eventSource === source && sessionId === watching;
    source.onopen = () => {
      if (!current()) return;
      retryMs = EVENTS_RETRY_MS;
      gapReported = false;
    };
    source.onmessage = (event) => {
      if (!current()) return;
      let payload;
      try { payload = JSON.parse(event.data); } catch { return; }
      handleEvent(payload);
    };
    source.onerror = () => { if (current()) reconnectEvents(); };
  }

  // A gap is both a fact about this run and a rule about what may follow it:
  // nothing this page does automatically, and no save or Undo attributable to
  // it (design §0.1 item 1, §5). The reconnect replays the session's backlog,
  // so the turn has to prove itself again — its echo and its settle are
  // re-read in order, and an earlier turn's settle cannot close this one.
  function noteStreamGap() {
    const run = admitted;
    if (run && !run.finished) {
      run.complete = false;
      run.echoMatched = false;
    }
    if (slot && !slot.held) fillSlot(slot, { held: true, reason: 'Held: the connection to the agent dropped.' });
    if (!gapReported) transcript.addNotice('Lost the connection to the agent. Reconnecting…');
    gapReported = true;
    publishRun();
  }

  function reconnectEvents() {
    if (!sessionId || retryTimer || disposed) return;
    noteStreamGap();
    closeEvents();
    const wait = retryMs;
    retryMs = Math.min(retryMs * 2, EVENTS_RETRY_MAX_MS);
    retryTimer = setTimeout(async () => {
      retryTimer = null;
      if (!sessionId) return;
      const watching = sessionId;
      const controller = new AbortController();
      ticketController = controller;
      const timeout = setTimeout(() => controller.abort(), TICKET_REFRESH_TIMEOUT_MS);
      let response = null;
      try {
        response = await apiFetch(sessionPath(watching) + '/ticket',
          { method: 'POST', signal: controller.signal });
      } catch { /* offline, aborted or timed out: try again with more backoff */ }
      clearTimeout(timeout);
      if (ticketController === controller) ticketController = null;
      if (sessionId !== watching) return;
      if (!response || !response.ok) {
        // 404 means the session is gone (closed or reaped): stop retrying.
        if (response && response.status === 404) { handleEvent({ type: 'exhibit_session_closed' }); return; }
        reconnectEvents();
        return;
      }
      const data = await response.json().catch(() => ({}));
      if (data.sse_ticket) connectEvents(data.sse_ticket);
      else reconnectEvents();
    }, wait);
  }

  function adoptSession(started) {
    const previous = sessionId;
    sessionId = started.id;
    pendingQuestions.clear();
    if (previous) {
      transcript.clear();
      transcript.addNotice('This is a new conversation. The earlier messages are in your previous conversation.');
    }
    syncWorkspace();
    document.dispatchEvent(new CustomEvent('exhibit:agent-session-changed',
      { detail: { sessionId, previousSessionId: previous } }));
    connectEvents(started.sse_ticket);
    publishRun();
  }

  function dropSession(reason) {
    if (!sessionId) return;
    const ended = sessionId;
    closeEvents();
    sessionId = null;
    pendingQuestions.clear();
    for (const timer of questionPolls.values()) clearTimeout(timer);
    questionPolls.clear();
    const run = admitted;
    if (run) {
      // The turn may still have committed something; this page cannot know.
      run.complete = false;
      run.outcome = 'unknown';
      finishRun(run);
    }
    syncWorkspace();
    document.dispatchEvent(new CustomEvent('exhibit:agent-session-changed',
      { detail: { sessionId: null, previousSessionId: ended } }));
    if (reason) transcript.addNotice(reason);
    setPhase('idle');
    publishRun();
  }

  function handleEvent(ev) {
    if (!sessionId) return;
    const echo = ev.type === 'message_end' && ev.message?.role === 'user' ? messageTextOf(ev.message) : null;
    const userText = echo === null ? undefined : matchEcho(echo);
    document.dispatchEvent(new CustomEvent('exhibit:agent-event', { detail: { sessionId, event: ev } }));
    transcript.renderEvent(ev, { userText });
    bookkeep(ev);
    if (admitted && !admitted.finished) admitted.anchor = transcript.anchor() || admitted.anchor;
  }

  // The server echoes the prompt this page sent. Anything else that reaches the
  // conversation while a turn is in flight is somebody's external work, and
  // makes this run unfit for automatic sending or Undo (design §4, §5). After a
  // gap the replay re-delivers earlier turns' prompts too, so an unmatched
  // prompt there is not evidence of anything and is left unattributed.
  function matchEcho(text) {
    const run = admitted;
    if (!run || run.finished) return undefined;
    if (run.echoMatched) { noteExternalWork(); return undefined; }
    if (!carriesSubmittedPrompt(text, run.request.message)) {
      if (run.complete) noteExternalWork();
      return undefined;
    }
    run.echoMatched = true;
    return run.display;
  }

  function noteExternalWork() {
    const run = admitted;
    if (!run || run.external) return;
    run.external = true;
    run.complete = false;
    if (slot && !slot.held) fillSlot(slot, { held: true, reason: 'Another request reached this conversation.' });
    transcript.addNotice('Another request reached this conversation. This change will not be sent automatically.');
  }

  function bookkeep(ev) {
    switch (ev.type) {
      case 'agent_start':
        if (admitted && !admitted.finished) setPhase('working');
        break;
      case 'agent_end': {
        if (!admitted || admitted.finished || ev.willRetry) break;
        // Failed messages may be retried automatically; only the last one counts.
        const message = ev.messages?.findLast?.(item => item.role === 'assistant');
        if (message?.stopReason === 'error') admitted.failure = true;
        break;
      }
      case 'agent_settled':
        // A settle closes this run only when it belongs to it: our own turn, or
        // the foreign turn this page saw. A replayed earlier turn's settle in a
        // reconnected backlog is neither (design §0.1 item 1).
        if (admitted && (admitted.echoMatched || admitted.external)) finishRun(admitted);
        break;
      case 'exhibit_questions':
        handleQuestions(ev);
        break;
      case 'exhibit_artifact_saved':
        if (admitted?.echoMatched && ev.artifactId === artifact) admitted.artifactSaved = true;
        break;
      case 'exhibit_widget_saved':
        if (admitted?.echoMatched && (!ev.artifactId || ev.artifactId === artifact)) admitted.widgetSaved = true;
        break;
      case 'exhibit_state_changed':
        if (admitted?.echoMatched && (!ev.artifactId || ev.artifactId === artifact)) admitted.stateChanged = true;
        break;
      case 'exhibit_spend_cap':
      case 'extension_error':
        if (admitted) admitted.failure = true;
        break;
      case 'exhibit_session_closed':
        dropSession('This agent session ended. Your next message starts a new one.');
        break;
    }
  }

  // --- Questions ------------------------------------------------------------

  function handleQuestions(ev) {
    const requestId = ev.requestId;
    if (!requestId) return;
    if (!ev.pending) {
      pendingQuestions.delete(requestId);
      stopQuestionPoll(requestId);
      settleQuestionPhase();
      return;
    }
    pendingQuestions.set(requestId, true);
    if (admitted) setPhase('asking');
    publishRun();
    watchQuestionMount(requestId);
  }

  function settleQuestionPhase() {
    if (!admitted) { setPhase('idle'); publishRun(); return; }
    setPhase(pendingQuestions.size ? 'asking' : 'working');
    publishRun();
  }

  function stopQuestionPoll(requestId) {
    const timer = questionPolls.get(requestId);
    if (timer) clearTimeout(timer);
    questionPolls.delete(requestId);
  }

  // onQuestionReady comes after the form is actually in the page, because A
  // decides both focus and the surface it forces. The retry control is the
  // target when the form could not be loaded.
  function watchQuestionMount(requestId) {
    const watching = sessionId;
    const deadline = Date.now() + QUESTION_MOUNT_TIMEOUT_MS;
    const poll = () => {
      questionPolls.delete(requestId);
      if (disposed || leaving || sessionId !== watching || !pendingQuestions.has(requestId)) return;
      const card = document.getElementById('agent-question-' + requestId);
      if (card?.querySelector?.('[data-question-form]')) {
        onQuestionReady?.({ sessionId: watching, requestId,
          focusTarget: '#agent-question-' + requestId + ' legend' });
        return;
      }
      const loadError = document.getElementById('question-load-error');
      const retry = document.getElementById('question-retry');
      if (retry && loadError && !loadError.hidden) {
        onQuestionReady?.({ sessionId: watching, requestId, focusTarget: '#question-retry' });
        return;
      }
      if (Date.now() >= deadline) return;
      questionPolls.set(requestId, setTimeout(poll, QUESTION_POLL_MS));
    };
    questionPolls.set(requestId, setTimeout(poll, 0));
  }

  function onQuestionResolved(event) {
    const detail = event.detail || {};
    if (!sessionId || detail.sessionId !== sessionId || !detail.requestId) return;
    if (!pendingQuestions.has(detail.requestId)) return;
    pendingQuestions.delete(detail.requestId);
    stopQuestionPoll(detail.requestId);
    settleQuestionPhase();
  }

  // A reply to a waiting agent goes through the question endpoint, never
  // through admission: a second prompt cannot answer a pending question, and a
  // question reply is not a change request.
  async function answerQuestion(entry) {
    const requestId = pendingQuestions.keys().next().value;
    const text = String(entry.draft?.text || '').trim();
    if (!text) return { kind: 'rejected', message: 'Type your answer to the agent’s question.' };
    const detail = { sessionId, requestId, message: text, images: [], snippets: [] };
    document.dispatchEvent(new CustomEvent('exhibit:question-message', { detail }));
    if (!detail.response) return { kind: 'rejected', message: 'The question is still loading. Try again in a moment.' };
    setPhase('asking');
    publishRun();
    try {
      const accepted = await detail.response;
      if (!accepted) return { kind: 'rejected', message: 'Could not send your answer. Try again.' };
      pendingQuestions.delete(requestId);
      stopQuestionPoll(requestId);
      settleQuestionPhase();
      return { kind: 'accepted' };
    } finally {
      publishRun();
    }
  }

  // --- Public surface -------------------------------------------------------

  async function prepare() {
    if (disposed || leaving) return false;
    if (sessionId) return true;
    try {
      await preparation.prepare();
      return true;
    } catch (error) {
      reportStartFailure(error);
      return false;
    }
  }

  async function submit(draft) {
    if (disposed || leaving) return { kind: 'rejected', message: 'This page is closing.' };
    const entry = buildModifyRequest(draft);
    if (!entry.ok) return { kind: 'rejected', message: entry.reason };
    // A question is answered, not queued behind. Asking for a change while the
    // agent waits for an answer would answer the question with the request and
    // drop the marks on the floor, so that case is held instead.
    if (pendingQuestions.size) {
      if (Array.isArray(entry.draft?.marks) && entry.draft.marks.length) {
        return { kind: 'held', message: ASKING_HELD };
      }
      return answerQuestion(entry);
    }
    if (admitted) {
      if (slot) return { kind: 'rejected', message: 'One change is already waiting. Remove it before queueing another.' };
      fillSlot(entry, { held: false });
      return { kind: 'queued' };
    }
    if (slot) return { kind: 'rejected', message: 'A change is already waiting to be sent.' };
    // A fresh send that could not be admitted leaves its draft in the composer:
    // putting a second copy in the queue row would fork the same request in two
    // places, and the composer's copy is the one the person can edit.
    const result = await admit(entry);
    publishRun();
    return result;
  }

  async function stop() {
    const run = admitted;
    if (!sessionId || !run || run.finished) return;
    run.stopRequested = true;
    if (slot && !slot.held) fillSlot(slot, { held: true, reason: 'You stopped this change.' });
    stageLabel = 'Stopping…';
    publishRun();
    try {
      await apiFetch(sessionPath() + '/abort', { method: 'POST' });
    } catch {
      transcript.addError('Could not reach the agent to stop it. It may still be working.');
    }
  }

  // --- Wiring ---------------------------------------------------------------

  function listen(target, type, handler) {
    if (!target?.addEventListener) return;
    target.addEventListener(type, handler);
    listeners.push(() => target.removeEventListener(type, handler));
  }

  function wireReply() {
    const form = ui.reply;
    const input = form?.querySelector?.('textarea');
    if (!input) return;
    const send = async () => {
      const text = String(input.value || '').trim();
      if (!text || replyBusy || disposed) return;
      replyBusy = true;
      try {
        const result = await submit({ id: 'modify-reply-' + (++replySerial), text, marks: [],
          frameGeneration: null, frameVersionSeq: null });
        if (result.kind === 'accepted' || result.kind === 'queued') {
          if (String(input.value || '').trim() === text) input.value = '';
        } else if (result.message) {
          transcript.addError(result.message);
        }
      } finally {
        replyBusy = false;
      }
    };
    listen(form, 'submit', event => { event.preventDefault?.(); return send(); });
    listen(input, 'keydown', event => {
      if (event.key !== 'Enter' || event.shiftKey || event.isComposing) return;
      event.preventDefault?.();
      return send();
    });
    const button = form.querySelector('button[type="submit"], [data-modify-reply-send], button');
    listen(button, 'click', event => { event.preventDefault?.(); return send(); });
  }

  function wireQueue() {
    listen(ui.queueRemove, 'click', () => {
      if (!slot) return;
      const removed = slot;
      releaseSlot();
      releaseSlotMarks(removed.draft);
      publishRun();
    });
    listen(ui.queueRestore, 'click', () => {
      if (!slot) return;
      const entry = slot;
      const restored = typeof onRestoreDraft === 'function' ? onRestoreDraft(entry.draft) : undefined;
      if (restored === false) {
        if (ui.queueStatus) ui.queueStatus.textContent = 'Finish or clear the draft in the composer first.';
        return;
      }
      releaseSlot();
      publishRun();
    });
    listen(ui.queueSend, 'click', async () => {
      if (!slot || admitted || disposed) return;
      await admitSlot(slot);
    });
  }

  function onPageHide() {
    leaving = true;
    closeEvents();
    for (const timer of questionPolls.values()) clearTimeout(timer);
    questionPolls.clear();
    preparation.discard();
    // The chat page's own lifecycle: an unclaimed startup is closed, and a
    // claimed session is released so a busy turn can finish and persist.
    closeSession(sessionId);
  }

  function onPageShow(event) {
    if (!event?.persisted) return;
    leaving = false;
    if (sessionId) reconnectEvents();
  }

  listen(ui.stop, 'click', event => { event.preventDefault?.(); return stop(); });
  listen(document, 'exhibit:question-resolved', onQuestionResolved);
  listen(window, 'pagehide', onPageHide);
  listen(window, 'pageshow', onPageShow);
  wireReply();
  wireQueue();
  syncWorkspace();
  renderControls();
  renderSlot();

  function dispose() {
    if (disposed) return;
    onPageHide();
    disposed = true;
    for (const remove of listeners) remove();
    listeners.length = 0;
    transcript.dispose();
  }

  publishRun();
  return { prepare, submit, dispose };
}
