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
 * The stream is the existing agent session SSE: a single-use ticket per
 * connection, a fresh ticket per reconnect, exponential backoff.
 *
 * Two shapes leave this module:
 *   onRun({phase, sessionId, queued, pending, stageLabel?})   — A's run state
 *   onFinished({draftId, sessionId, startSeq, artifactSaved, widgetSaved, homeWidgetSaved,
 *               stateChanged, permissionSaved, themeSaved, outcome, complete, anchor})     — E's outcome
 * and `submit(draft)` answers `{kind:"accepted"|"queued"|"held"|"rejected",
 * message?}`, which is how C knows whether to clear the submitted text.
 *
 * It also owns the run's own controls, because it owns the run: Stop is live
 * exactly while a turn is in flight, and the queue's Restore/Send exactly while
 * its slot is held for review. Nothing else knows those two facts.
 *
 * Two entry points besides Send (Exh-xj41, package C) read a conversation
 * instead of writing one:
 *
 *   attachExisting(sessionId)  watch a run the server validated and another tab
 *                              started, through the same ticket/SSE path, which
 *                              creates no session and deletes none; and
 *   resume({conversationId, rollbackTo, expectedHead, historyMessages})
 *                              continue a kept conversation, restoring a version
 *                              first when History asked for one.
 *
 * Private mode (Exh-uf6a): the server holds a conversation's choice about
 * saved data, and `privacy` (modify-privacy.js) shows what it reports — on a
 * start, an attach, a continue, a ticket, and the `exhibit_privacy` line that
 * opens every stream and follows every change. `setPrivate(enabled)` is the
 * toggle's press: it changes the choice of this page's conversation, starting
 * one first if there is none. Each request remembers what the toggle meant when
 * the person sent it and the prompt names that (`expect_private_state`); the
 * server refuses a prompt sent under anything else, and the request is held to
 * send again. A press still on its way settles before a prompt leaves, so the
 * ordinary press-then-send is not refused.
 *
 * An observer owns nothing: it never prompts, never queues and never Stops, so
 * `submit` answers a pending question (lead decision 2) and refuses everything
 * else. That ownership is stated in every `onRun` payload (`observing`), so the
 * shell's chrome and this module cannot disagree about who is driving.
 */
import { rememberConnectionChat, returningConnectionChat, finishConnectionReview } from './connection-return.js';
import { formatList, msg } from './messages.js';
import { apiFetch, apiEventSource } from './api-module.js';
import { createSessionPreparation } from './session-preparation.js';
import { createTranscript, messageTextOf } from './modify-conversation.js';
import { requestID } from './request-id.js';
import {
  createAttachmentViews, normalizeSummaries, releaseAttachmentFiles
} from './modify-attachments.js';

// --- The prompt contract (design §3) ---------------------------------------
// The person's words travel as `message`; each mark travels as its own
// `snippets` entry, which the server hands to the model as a tool result. The
// bounds below are the contract, not a suggestion: a large selection must not
// turn into an unbounded prompt, and nothing captured inside the artifact is
// ever spliced into the message where the model would read it as instruction.
const MAX_MARKS = 8;
// A mark may carry a bounded raster of what it points at (Exh-xj41, package E).
// The API's limits are the ones below (internal/api/agentprompt.go); an image
// over them is dropped rather than failing the whole request, because the words
// and the descriptors are still a complete request.
const MAX_IMAGES = 8;
const MAX_IMAGE_BYTES = 5 * 1024 * 1024;
const MAX_TOTAL_IMAGE_BYTES = 16 * 1024 * 1024;
const MARK_IMAGE_MIME = 'image/png';
const SNIPPET_BUDGET_BYTES = 64 * 1024;
const MAX_ELEMENTS = 4;
const SELECTOR_MAX_CHARACTERS = 512;
const TEXT_MAX_CHARACTERS = 200;
const OUTER_HTML_MAX_CHARACTERS = 2000;
const CLASS_MAX_CHARACTERS = 80;
const MAX_CLASSES = 8;
const TAG_MAX_CHARACTERS = 40;
const ID_MAX_CHARACTERS = 120;
// The one note a marked request may carry beyond the person's words: some of the
// marks did not fit the snippet budget, and the model should know that the
// picture it has is partial. It is not the person's sentence — transcripts strip
// it, server and page alike.
const TRIMMED_NOTE = '(Some marked context was trimmed to fit this request.)';

const EVENTS_RETRY_MS = 1000;
const EVENTS_RETRY_MAX_MS = 15000;
const TICKET_REFRESH_TIMEOUT_MS = 10000;
const PROMPT_TIMEOUT_MS = 60000;
const COVERAGE_TIMEOUT_MS = 10000;
const PRIVACY_CHANGE_TIMEOUT_MS = 10000;
const QUESTION_MOUNT_TIMEOUT_MS = 8000;
const QUESTION_POLL_MS = 80;

const QUEUED_STATUS = msg("modify.session.sendsWhenThisChangeSettles");
const ASKING_HELD = msg("modify.session.exhibitIsWaitingForYourAnswer");
const HELD_STATUS = msg("modify.session.waitingForYouToConfirmSending");
const UNCERTAIN_STATUS = msg("modify.session.theRequestMayNotHaveReached");

const OBSERVING_NOTICE = msg("modify.session.watchingAConversationAnotherTabIs");
const RELOADED_NOTICE = msg("modify.session.reconnectedToYourConversation");
const OBSERVING_READ_ONLY = msg("modify.session.thisConversationIsBeingRunSomewhere");
const SHARED_BUSY = msg("modify.session.thatConversationIsStillRunningIn");
const SWITCH_BUSY = msg("modify.session.finishOrStopTheChangeIn");
const SWITCH_PENDING = msg("modify.session.switchInProgress");
const HISTORY_READ_ONLY = msg('modify.session.historyReadOnly');
const PAGE_CLOSING = msg("modify.session.thisPageIsClosing");
const SLOT_BUSY = msg("modify.session.removeOrRestoreTheWaitingChange");
const ASKING_BUSY = msg("modify.session.answerOrSkipExhibitSQuestion");
const STALE_CHOICE = msg("modify.session.theArtifactChangedSinceYouChose");
const RESTORE_UNCERTAIN = msg("modify.session.theRestoreMayNotHaveFinished");
const CREATE_UNCERTAIN = msg("modify.session.couldNotTellWhetherThatConversation");
const OBSERVER_LOST = msg("modify.session.lostTheConnectionToThisConversation");
// A watched run keeps retrying a short while, because the tab running it may be
// reconnecting too. After this many failures the conversation is over here:
// the person can still read what was kept of it.
const OBSERVER_RECONNECT_LIMIT = 3;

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

// What a base64 string decodes to, without decoding it: the caps are on the
// decoded image, and the encoded text is what the page already holds.
function base64DecodedBytes(data) {
  const padding = data.endsWith('==') ? 2 : data.endsWith('=') ? 1 : 0;
  return Math.floor(data.length * 3 / 4) - padding;
}

// The rasters that travel with a request: one per mark that has one, in mark
// order, within the API's three caps. A mark whose image is too large is left
// out and its descriptor still describes the target, so nothing is lost but the
// picture.
function buildImages(marks) {
  const images = [];
  let total = 0;
  for (const mark of marks) {
    if (images.length >= MAX_IMAGES) break;
    const image = mark?.image;
    if (!image || typeof image.data !== 'string' || !image.data) continue;
    const mimeType = typeof image.mimeType === 'string' ? image.mimeType : MARK_IMAGE_MIME;
    if (mimeType !== MARK_IMAGE_MIME) continue;
    const bytes = base64DecodedBytes(image.data);
    if (bytes <= 0 || bytes > MAX_IMAGE_BYTES) continue;
    if (total + bytes > MAX_TOTAL_IMAGE_BYTES) continue;
    total += bytes;
    images.push({ data: image.data, mime_type: mimeType });
  }
  return images;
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

// What the person sees in their own bubble: their words, and a note only if a
// mark carries one (the compact field has none — a mark is context).
function spokenText(text, marks) {
  const lines = [];
  if (text) lines.push(text);
  for (const mark of marks) {
    const note = String(mark.note || '').trim();
    if (note) lines.push(msg("modify.session.markNote", { mark: markLabel(mark), note }));
  }
  return lines.join('\n');
}

// Build the request one draft becomes, or refuse it with a reason the person
// can act on. Refusal keeps the draft; nothing is sent on a guess.
//
// The words are the request. Marks are context the person pointed at, so they
// are carried beside the text rather than as lines of their own. Nothing here
// says what a mark means to the model: the server appends its own selection
// notice to a prompt that carries one, and that is where the model is told the
// marks are numbered (Exh-xj41). An instruction composed here would travel as
// the person's own message — it was, and every transcript, observer tab and
// conversation title read it back as something they had typed.
function buildModifyRequest(draft) {
  const text = String(draft?.text || '').trim();
  const marks = (Array.isArray(draft?.marks) ? draft.marks : []).filter(Boolean);
  // Marks without words are not a request: the field keeps Send disabled until
  // there are words, and this refuses anything that reaches the session anyway.
  if (!text) return { ok: false, reason: msg("modify.session.typeWhatShouldChange") };
  const detached = marks.find(mark => mark.detached);
  if (detached) {
    return { ok: false, reason: msg("modify.session.markDetached", { mark: markLabel(detached) }) };
  }
  const carried = marks.slice(0, MAX_MARKS);

  const messageLines = [text];
  for (const mark of carried) {
    const note = String(mark.note || '').trim();
    if (note) messageLines.push(msg("modify.session.markNote", { mark: markLabel(mark), note }));
  }
  const { snippets, trimmed } = buildSnippets(carried);
  // The trimmed note is a paragraph of its own, the shape the server's notices
  // take, so transcripts can show the person's words without it.
  const message = messageLines.join('\n') + (trimmed ? '\n\n' + TRIMMED_NOTE : '');
  const images = buildImages(carried);
  const body = { message, images, snippets };
  if (draft.connectionId) body.connection_id = draft.connectionId;
  const files = Array.isArray(draft?.files) ? draft.files.filter(item => item && item.file) : [];
  let attachmentIds;
  if (draft?.attachmentIds !== undefined) {
    attachmentIds = Array.isArray(draft.attachmentIds) ? draft.attachmentIds.map(String) : [];
  }
  if (files.length && attachmentIds === undefined) attachmentIds = [];
  const attachmentSummaries = normalizeSummaries(draft?.attachmentSummaries);
  return {
    ok: true,
    draft,
    request: { draftId: draft?.id ?? null, message, body, files, attachmentIds, attachmentSummaries },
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

function submissionReplayed(response) {
  try {
    return String(response?.headers?.get?.('X-Exhibit-Submission-Replayed') || '').trim().toLowerCase() === 'true';
  } catch {
    return false;
  }
}

// --- The session -----------------------------------------------------------

// onAdmitted(draft) runs when a queued request stops owning its marks: the send
// has carried them into the prompt, or the slot holding them was removed. Either
// way the composer has already dropped their notes, so the pen drops the marks.
// A fresh Send does not call it — the composer clears the marks it accepted.
//
// onObserverEnded(sessionId) runs once when a watched conversation can no longer
// be watched (its stream closed or expired) or when the person asks for its
// saved transcript. onExternalChange() runs when something changed the artifact
// without this page sending it — a confirmed restore, or a save observed while
// watching — so package E can catch the frame up.

// The zone get_current_time answers in (Exh-yv8y), read at send time so a
// queued prompt reports where the person is when it actually goes out.
function browserTimeZone() {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || '';
  } catch {
    return '';
  }
}

export function connectModifySession({ root, artifactId, beforeSend, onRun, onFinished,
  onRestoreDraft, hasConnection, onQuestionReady, onAdmitted, onObserverEnded, onExternalChange, onConnectionReady,
  onAttachments, onReuseAttachments, hasDraftAttachments, privacy, readDiagnostics }) {
  const find = id => root?.querySelector?.('#' + id) || document.getElementById(id);
  const artifact = String(artifactId || '');
  const attachmentViews = createAttachmentViews({
    artifactId: artifact,
    confirm: message => window.confirm(message)
  });
  const transcript = createTranscript({
    messages: find('messages'),
    attachmentViews,
    sessionId: () => sessionId
  });
  const ui = {
    connections: find('agent-connection-requests'),
    returnDraft: find('modify-return-draft'),
    returnMessage: find('modify-return-message'),
    returnRestore: find('modify-return-restore'),
    reply: find('modify-reply'),
    stop: find('modify-stop'),
    workspace: find('modify-workspace'),
    savedConversation: find('modify-view-saved-conversation'),
    queue: find('modify-queue'),
    queuePrompt: find('modify-queue-prompt'),
    queueFiles: find('modify-queue-files'),
    queueStatus: find('modify-queue-status'),
    queueRemove: find('modify-queue-remove'),
    queueRestore: find('modify-queue-restore'),
    queueSend: find('modify-queue-send')
  };

  let sessionId = null;
  let conversationId = null;    // the stored conversation's id, kept across a resumed process
  let activeAttachments = [];
  let attachmentRevision = 0;
  // Only an uncertain attempt that has not been definitively answered keeps a
  // fresh-send memo. Queued entries carry their own logical state; rejected
  // drafts never touch this memo.
  let uncertainSubmission = null;
  const ATTACHMENTS_CHANGED = msg("modify.session.attachmentsChanged");
  // Owner of the stream: this page sends through it, or merely watches it.
  let observing = false;
  let observedRunning = false;
  let observedSettled = false;
  let observedThrough = 0;       // running state from the ticket covers events through this sequence
  let observedIdlePending = false;
  let observerRetries = 0;
  let observerEnded = null;      // the session id onObserverEnded has already named
  let reloadedOwn = false;       // watching this page's own conversation after a reload
  let remembered = null;         // the session the address names (saved_session)
  let departingReview = null;    // the review this document left for
  let earlierReply = null;       // a reply the composer could not accept yet
  let watchedEnded = null;       // the conversation last watched, for its kept transcript
  let switching = null;          // a pending attach or resume owns this token
  const preparedCandidates = new Map(); // saved conversation ID -> process this page started
  let startupFailure = msg("modify.session.couldNotStartAnAgentSession");
  let phase = 'idle';            // idle | sending | working | asking
  let admitted = null;           // the request this page sent and has not seen settle
  let slot = null;               // { draft, request, display, held, reason }
  let admittingEntry = null;     // the queued entry whose send is still awaiting its acknowledgement
  let stageLabel = '';
  let leaving = false;
  let disposed = false;
  let gapReported = false;
  let replyBusy = false;
  let replySerial = 0;
  const pendingQuestions = new Map();   // requestId -> { kind, turnId, run }
  const questionPolls = new Map();      // requestId -> timer id
  const savedThemes = new Set();        // theme interaction requests already announced
  const listeners = [];

  const preparation = createSessionPreparation({
    async start() {
      const response = await apiFetch('/api/agent/sessions',
        { method: 'POST', body: JSON.stringify({ artifact_id: artifact }) });
      const started = await response.json().catch(() => ({}));
      if (!response.ok) {
        const error = new Error(started.error || msg("modify.session.couldNotStartAnAgentSession"));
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

  // --- Logical submissions and outcome event coverage ----------------------
  // One send keeps its submission identity, original baseline and sticky
  // coverage as it moves through the queue, uncertain retries and exact
  // replays. Outcome-relevant stream events are also retained in a bounded
  // ordered log so events that arrive before HTTP acceptance, or while no run
  // is admitted, can still be attributed to the exact turn once it is known.
  const EVENT_LOG_LIMIT = 256;
  const recentEvents = [];
  let eventSequence = 0;
  let droppedEventSequence = 0;

  function freshCoverage() {
    return { gapped: false, external: false, ambiguous: false };
  }

  function newLogicalState() {
    return {
      submissionPrepared: false,
      submissionId: undefined,
      submissionRevision: 0,
      submissionBaseKey: '',
      submissionSession: null,
      submissionStream: null,
      submissionFiles: [],
      submissionWire: null,
      retryOfUncertain: false,
      baselineSeq: null,
      watchStartSeq: null,
      started: false,
      coverage: freshCoverage()
    };
  }

  function coverageIntact(logical) {
    const coverage = logical?.coverage;
    return !coverage?.gapped && !coverage?.external && !coverage?.ambiguous;
  }

  function markLogicalCoverage(logical, flag) {
    if (!logical?.coverage || logical.coverage[flag]) return false;
    logical.coverage[flag] = true;
    return true;
  }

  function markRunCoverage(run, flag) {
    if (!run) return false;
    const changed = markLogicalCoverage(run.logical, flag);
    if (changed || !coverageIntact(run.logical)) run.complete = false;
    if (flag === 'gapped') run.gapped = true;
    if (flag === 'external') run.external = true;
    if (flag === 'gapped' || flag === 'ambiguous') run.gapProofPending = true;
    return changed;
  }

  function pendingStartedLogicals() {
    const list = [];
    const add = logical => {
      if (logical?.started && !list.includes(logical)) list.push(logical);
    };
    add(admitted?.logical);
    add(slot?.logical);
    add(uncertainSubmission?.logical);
    return list;
  }

  function markPendingCoverage(flag) {
    for (const logical of pendingStartedLogicals()) markLogicalCoverage(logical, flag);
    const run = admitted;
    if (run && run.logical?.started) {
      markRunCoverage(run, flag);
      run.complete = false;
    }
  }

  function resetSubmissionAttempt(entry) {
    const logical = entry?.logical;
    if (!logical) return;
    if (uncertainSubmission?.logical === logical) uncertainSubmission = null;
    Object.assign(logical, newLogicalState());
    entry.submissionId = undefined;
    entry.retryOfUncertain = false;
    entry.attachmentRevision = Number.isFinite(attachmentRevision) ? attachmentRevision : 0;
  }

  function rememberUncertain(entry) {
    const logical = entry?.logical;
    if (!logical?.submissionPrepared || !logical.submissionId) return;
    logical.retryOfUncertain = true;
    entry.retryOfUncertain = true;
    logical.submissionSession = logical.submissionSession || sessionId || null;
    uncertainSubmission = {
      baseKey: logical.submissionBaseKey,
      session: logical.submissionSession,
      logical
    };
  }

  function clearUncertain(entry) {
    const logical = entry?.logical;
    if (logical && uncertainSubmission?.logical === logical) uncertainSubmission = null;
  }

  function readFileBytes(file) {
    if (!file || typeof file.arrayBuffer !== 'function') return Promise.resolve(null);
    return Promise.resolve(file.arrayBuffer())
      .then(buffer => new Uint8Array(buffer), () => null);
  }

  function sameBytes(left, right) {
    if (left === right) return true;
    if (!left || !right || left.length !== right.length) return false;
    for (let index = 0; index < left.length; index++) {
      if (left[index] !== right[index]) return false;
    }
    return true;
  }

  function snapshotSubmissionFiles(files) {
    return (files || []).map(item => ({
      id: item.id, name: item.name, mimeType: item.mimeType, size: item.size,
      file: item.file, bytes: null
    }));
  }

  function submissionFilesState(entry, logical) {
    const current = entry?.request?.files || [];
    const saved = Array.isArray(logical?.submissionFiles) ? logical.submissionFiles : [];
    if (current.length !== saved.length) return false;
    let needsBytes = false;
    for (let index = 0; index < current.length; index++) {
      const item = current[index];
      const original = saved[index];
      if (item.id !== original.id || item.name !== original.name
          || item.mimeType !== original.mimeType || item.size !== original.size) {
        return false;
      }
      if (item.file !== original.file) needsBytes = true;
    }
    return needsBytes ? 'read' : true;
  }

  async function submissionFilesMatch(entry, logical) {
    const current = entry?.request?.files || [];
    const saved = Array.isArray(logical?.submissionFiles) ? logical.submissionFiles : [];
    if (current.length !== saved.length) return false;
    for (let index = 0; index < current.length; index++) {
      const item = current[index];
      const original = saved[index];
      if (item.id !== original.id || item.name !== original.name
          || item.mimeType !== original.mimeType || item.size !== original.size) {
        return false;
      }
      if (item.file === original.file) continue;
      if (!original.bytes) original.bytes = await readFileBytes(original.file);
      const bytes = await readFileBytes(item.file);
      if (!original.bytes || !bytes || !sameBytes(bytes, original.bytes)) return false;
    }
    return true;
  }

  function bindSubmission(entry, logical, { reused = false } = {}) {
    if (reused) {
      const memo = uncertainSubmission;
      entry.logical = logical;
      logical.submissionPrepared = true;
      logical.submissionSession = logical.submissionSession || sessionId || null;
      if (memo?.logical === logical) memo.session = memo.session || sessionId || null;
      logical.retryOfUncertain = true;
      entry.submissionId = logical.submissionId;
      entry.attachmentRevision = logical.submissionRevision;
      entry.retryOfUncertain = true;
      return;
    }
    entry.submissionId = logical.submissionId;
    entry.attachmentRevision = logical.submissionRevision;
    entry.retryOfUncertain = Boolean(logical.retryOfUncertain);
    if (!logical.submissionSession && sessionId) logical.submissionSession = sessionId;
    if (uncertainSubmission?.logical === logical && !uncertainSubmission.session && sessionId) {
      uncertainSubmission.session = sessionId;
    }
  }

  function createSubmission(entry, logical, baseKey) {
    uncertainSubmission = null;
    const revision = Number.isFinite(entry.attachmentRevision)
      ? entry.attachmentRevision
      : (Number.isFinite(attachmentRevision) ? attachmentRevision : 0);
    logical.submissionPrepared = true;
    logical.submissionId = requestID();
    logical.submissionRevision = revision;
    logical.submissionBaseKey = baseKey;
    logical.submissionSession = sessionId || null;
    logical.submissionStream = streamId || null;
    logical.submissionFiles = snapshotSubmissionFiles(entry.request.files || []);
    logical.submissionWire = null;
    logical.retryOfUncertain = false;
    entry.submissionId = logical.submissionId;
    entry.attachmentRevision = revision;
    entry.retryOfUncertain = false;
  }

  function ensureSubmission(entry) {
    const logical = entry.logical || (entry.logical = newLogicalState());
    if (!usesMultipart(entry)) {
      logical.submissionPrepared = true;
      entry.submissionId = null;
      entry.retryOfUncertain = false;
      return;
    }
    const baseKey = JSON.stringify(submissionKeyParts(entry));
    if (logical.submissionPrepared && logical.submissionBaseKey === baseKey) {
      const state = submissionFilesState(entry, logical);
      if (state === true) {
        bindSubmission(entry, logical);
        return;
      }
      if (state === 'read') {
        return submissionFilesMatch(entry, logical).then(matches => {
          if (matches) { bindSubmission(entry, logical); return; }
          logical.submissionPrepared = false;
          logical.submissionWire = null;
          createSubmission(entry, logical, baseKey);
        });
      }
      // The same logical entry cannot silently change bytes under one id.
      logical.submissionPrepared = false;
      logical.submissionWire = null;
    }
    const memo = uncertainSubmission;
    const changedSession = Boolean(memo?.session && sessionId && memo.session !== sessionId);
    const changedStream = Boolean(memo?.logical?.submissionWire?.streamId && streamId
      && memo.logical.submissionWire.streamId !== streamId);
    if (memo && !changedSession && !changedStream && memo.baseKey === baseKey) {
      const state = submissionFilesState(entry, memo.logical);
      if (state === true) {
        bindSubmission(entry, memo.logical, { reused: true });
        return;
      }
      if (state === 'read') {
        return submissionFilesMatch(entry, memo.logical).then(matches => {
          if (matches) {
            bindSubmission(entry, memo.logical, { reused: true });
            return;
          }
          createSubmission(entry, logical, baseKey);
        });
      }
    }
    createSubmission(entry, logical, baseKey);
  }

  function freezeSubmissionWire(entry, query, expected) {
    const logical = entry.logical;
    if (!logical) return null;
    if (logical.submissionWire) return logical.submissionWire;
    const payload = {
      ...entry.request.body,
      time_zone: browserTimeZone(),
      ...expected,
      submission_id: entry.submissionId,
      attachment_revision: entry.attachmentRevision
    };
    if (entry.request.attachmentIds !== undefined) payload.attachment_ids = entry.request.attachmentIds;
    const savedFiles = Array.isArray(logical.submissionFiles) ? logical.submissionFiles : [];
    const files = (entry.request.files || []).map((item, index) => {
      const saved = savedFiles[index];
      return {
        name: saved?.name ?? item.name,
        file: saved?.file ?? item.file
      };
    });
    logical.submissionWire = {
      streamId: streamId || '',
      query: String(query),
      payload: JSON.stringify(payload),
      files
    };
    return logical.submissionWire;
  }

  function attachmentFingerprint(list) {
    return JSON.stringify(normalizeSummaries(list).map(summary => [
      summary.id, summary.name, summary.mime_type, summary.size, Boolean(summary.unavailable)
    ]));
  }

  function publishAttachments() {
    if (typeof onAttachments !== 'function') return;
    onAttachments({
      attachments: activeAttachments.map(summary => ({ ...summary })),
      attachment_revision: attachmentRevision
    });
  }

  function applyAttachmentList(list, revision, { reset = false, revisionKnown = true } = {}) {
    const next = normalizeSummaries(list);
    const rev = Number(revision);
    const hasRevision = revisionKnown && Number.isFinite(rev);
    if (!reset && hasRevision && rev < attachmentRevision) return false;
    const nextRevision = hasRevision ? rev : (reset ? 0 : attachmentRevision);
    const sameList = attachmentFingerprint(next) === attachmentFingerprint(activeAttachments);
    // A revision names one set. Two reports for the same revision cannot
    // disagree, and holding the set this page already saw keeps a stale or
    // out-of-order snapshot from replacing it until the server names a newer
    // revision.
    if (!reset && hasRevision && rev === attachmentRevision && !sameList) return false;
    const changed = reset || nextRevision !== attachmentRevision || !sameList;
    activeAttachments = next;
    attachmentRevision = nextRevision;
    if (changed) {
      if (!reset) noteQueuedAttachmentChange();
      publishAttachments();
    } else if (reset) {
      publishAttachments();
    }
    return changed;
  }

  function reportAttachments(source, { reset = false } = {}) {
    if (!source || typeof source !== 'object') {
      if (reset) applyAttachmentList([], 0, { reset: true });
      return;
    }
    const hasList = Array.isArray(source.attachments);
    const rawRevision = source.attachment_revision;
    const revision = Number(rawRevision);
    const hasRevision = rawRevision !== undefined && rawRevision !== null && Number.isFinite(revision);
    if (reset) {
      applyAttachmentList(hasList ? source.attachments : [], hasRevision ? revision : 0, { reset: true });
      return;
    }
    if (!hasList && !hasRevision) return;
    applyAttachmentList(hasList ? source.attachments : activeAttachments,
      hasRevision ? revision : attachmentRevision, { reset: false, revisionKnown: hasRevision });
  }

  function attachmentsState() {
    return {
      attachments: activeAttachments.map(summary => ({ ...summary })),
      attachment_revision: attachmentRevision
    };
  }

  function noteQueuedAttachmentChange() {
    if (!slot || slot.held) return;
    fillSlot(slot, { held: true, reason: ATTACHMENTS_CHANGED, review: true });
    publishRun();
  }

  function usesMultipart(entry) {
    // A follow-up whose conversation has an active set (or has ever moved its
    // revision) must speak the attachment contract even when it only carries
    // words and inherits the set: omitting attachment_ids is what inherits.
    return Boolean(entry?.request?.files?.length
      || entry?.request?.attachmentIds !== undefined
      || entry?.hadActiveAttachments
      || (Number.isFinite(entry?.attachmentRevision) && entry.attachmentRevision > 0));
  }

  function submissionKeyParts(entry) {
    const body = entry.request.body;
    return {
      draftId: entry.request.draftId,
      message: body.message,
      snippets: body.snippets,
      connection_id: body.connection_id || '',
      images: (body.images || []).map(image => [image.mime_type, String(image.data || '')]),
      attachmentIds: entry.request.attachmentIds ?? null,
      inherited: entry.request.attachmentIds === undefined,
      attachments: (entry.frozenAttachments || []).map(summary => [summary.id, summary.name, summary.mime_type, summary.size, Boolean(summary.unavailable)]),
      privacyIntent: typeof entry.privacyIntent === 'boolean' ? entry.privacyIntent : null,
      files: (entry.request.files || []).map(item => [item.id, item.name, item.mimeType, item.size])
    };
  }

  // Admission refusals the server only produces after it has looked up this
  // submission's idempotency record. Anything else — including a 400 or 413
  // from reading/parsing a multipart body, or a generic 409/422 after an earlier
  // uncertain send — cannot prove the original submission was not accepted, so
  // the identity and frozen wire request must survive until the server names a
  // definite refusal.
  const DEFINITIVE_ADMISSION_REFUSAL_CODES = new Set([
    'attachment_guard_refused',
    'attachment_input_unavailable',
    'attachment_stopped',
    'attachment_changed',
    'attachments_changed',
    'privacy_changed',
    'attachment_missing',
    'attachment_unavailable',
    'attachment_corrupt',
    'attachment_in_use',
    'attachment_not_found',
    'attachments_disabled',
    'storage_quota_exceeded'
  ]);

  function isDefinitiveSubmissionRefusal(response, failure, { afterUncertain = false } = {}) {
    const status = Number(response?.status);
    if (!(status >= 400 && status < 500)) return false;
    const code = typeof failure?.code === 'string' ? failure.code.toLowerCase() : '';
    if (code === 'submission_conflict') return false;
    if (DEFINITIVE_ADMISSION_REFUSAL_CODES.has(code)) return true;
    // A first send's busy/precondition refusal (409) or handled-input refusal
    // (422) is definitive. After a previous uncertain delivery, though, the
    // same status does not prove the original never landed: only a named
    // refusal above can retire its submission id.
    return !afterUncertain && (status === 409 || status === 422);
  }

  function attachmentConflict(body) {
    if (!body || typeof body !== 'object') return false;
    if (body.code === 'privacy_changed' || body.code === 'attachment_guard_refused'
      || body.code === 'attachment_input_unavailable') return false;
    const code = String(body.code || '').toLowerCase();
    if (code.includes('attach') || code === 'upload_too_large') return true;
    if (Number.isFinite(Number(body.limit_bytes))) return true;
    return Array.isArray(body.attachments) && Number.isFinite(Number(body.attachment_revision));
  }

  function attachmentsHeld(entry) {
    // An exact retry of an uncertain submission must reach the server with
    // its original body so a recorded outcome can replay. If the first request
    // never landed, the server's revision conflict answers instead.
    const reconciling = Boolean(entry.retryOfUncertain
      && uncertainSubmission?.logical === entry.logical);
    if (!reconciling && entry.attachmentRevision !== attachmentRevision) return true;
    if (!reconciling && entry.request?.attachmentIds === undefined && Array.isArray(entry.frozenAttachments)) {
      return attachmentFingerprint(entry.frozenAttachments) !== attachmentFingerprint(activeAttachments);
    }
    return false;
  }

  function draftForReview(entry) {
    const draft = entry?.draft || {};
    if (draft.attachmentIds !== undefined) return draft;
    const frozen = normalizeSummaries(entry?.frozenAttachments);
    const changed = entry?.attachmentRevision !== attachmentRevision
      || attachmentFingerprint(frozen) !== attachmentFingerprint(activeAttachments);
    if (!changed) return draft;
    // A queued draft meant the set it was written against. Once the live set
    // moves, restoring it must keep that intended selection explicitly rather
    // than silently inheriting files the person has not reviewed.
    return {
      ...draft,
      attachmentIds: frozen.map(summary => summary.id),
      attachmentSummaries: frozen.map(summary => ({ ...summary }))
    };
  }

  function closeSession(id) {
    if (!id) return;
    apiFetch(sessionPath(id), { method: 'DELETE', keepalive: leaving }).catch(() => {});
  }

  function publishRun() {
    if (disposed) return;
    if (ui.returnDraft) ui.returnDraft.hidden = !earlierReply || earlierReply.sessionId !== sessionId;
    const reviewing = phase === 'asking' && pendingQuestions.values().next().value?.kind === 'permission';
    const label = stageLabel || (reviewing ? msg('modify.session.permissionReview') : '');
    stageLabel = '';
    if (typeof onRun !== 'function') return;
    onRun({ phase, sessionId, queued: !!slot, pending: [...pendingQuestions.keys()],
      observing, ...(label ? { stageLabel: label } : {}) });
  }

  // Save and connection-request notices are body-level facts about this
  // artifact, so the panel's htmx fragments refresh whether this page sent the
  // turn or is watching one. Filtered here, because a session's events name the
  // artifact it is bound to and this page owns exactly one.
  function notifyPage(type, detail = {}) {
    const body = document.body;
    if (!body?.dispatchEvent) return;
    body.dispatchEvent(new CustomEvent(type, { detail: { artifactId: artifact, ...detail } }));
  }

  function announceSavedTheme(requestId) {
    if (requestId) {
      if (savedThemes.has(requestId)) return;
      savedThemes.add(requestId);
    }
    notifyPage('exhibit:library-look-changed', requestId ? { requestId } : {});
  }

  function rememberThemeSaved(event) {
    const requestId = event.detail?.requestId;
    if (requestId) savedThemes.add(requestId);
  }

  function setPhase(next) {
    if (phase === next) return;
    phase = next;
    renderControls();
    publishRun();
  }

  // Stop belongs to the turn, so it is live exactly while one is in flight. It
  // is hidden rather than merely disabled: a control with nothing to stop must
  // not look as though it has. An observer has nothing to stop by definition.
  function renderControls() {
    const run = admitted;
    const replayLocked = Boolean(run && (run.reconciling || run.replayPending || run.stopBlocked));
    if (ui.stop) ui.stop.hidden = observing || replayLocked || (phase !== 'sending' && phase !== 'working' && phase !== 'asking');
    // Send on a held row waits for the request in flight; a button that would
    // do nothing is not offered. A change held because its files moved must be
    // restored and reviewed before it can be sent, so Send is not offered on it.
    if (ui.queueSend) ui.queueSend.hidden = !slot?.held || slot.attachmentReview || !!admitted || observing || !!switching || Boolean(admittingEntry);
  }

  // --- The queued / held slot (design §0.1 item 5, §2) ----------------------

  // The row is the only place a waiting request can be read or acted on, so it
  // states everything about it: what it says, why it is waiting, and the two
  // actions the person has once it is no longer going to send itself.
  function slotAttachmentNames(entry) {
    if (Array.isArray(entry?.attachmentNames)) return entry.attachmentNames;
    const names = [];
    const frozen = Array.isArray(entry?.frozenAttachments) ? entry.frozenAttachments : null;
    if (frozen) {
      for (const summary of frozen) names.push(summary.name || summary.id);
    } else {
      const draft = entry?.draft || {};
      if (Array.isArray(entry?.request?.attachmentIds)) {
        const summaries = Array.isArray(draft.attachmentSummaries) ? draft.attachmentSummaries : [];
        for (const id of entry.request.attachmentIds) {
          const summary = summaries.find(item => item.id === id);
          names.push(summary?.name || id);
        }
      } else if (entry?.request?.attachmentIds === undefined && !(entry?.request?.files?.length)) {
        for (const summary of activeAttachments) names.push(summary.name);
      }
    }
    for (const item of entry?.request?.files || entry?.draft?.files || []) names.push(item.name);
    return names;
  }

  function renderSlot() {
    const held = !!slot?.held;
    const admitting = Boolean(slot && admittingEntry);
    if (ui.queue) {
      ui.queue.hidden = !slot;
      ui.queue.dataset.held = String(held);
    }
    if (ui.queuePrompt) ui.queuePrompt.textContent = slot?.display || '';
    if (ui.queueFiles) {
      const names = slot?.attachmentNames || [];
      ui.queueFiles.hidden = names.length === 0;
      ui.queueFiles.textContent = names.length ? formatList(names) : '';
    }
    if (ui.queueStatus) {
      ui.queueStatus.textContent = !slot ? '' : admitting ? msg("modify.sending")
        : held ? (slot.reason || HELD_STATUS) : QUEUED_STATUS;
    }
    if (ui.queueRestore) ui.queueRestore.hidden = !held || admitting;
    if (ui.queueRemove) ui.queueRemove.disabled = admitting;
    renderControls();
  }

  function fillSlot(entry, { held, reason, review = entry?.attachmentReview === true }) {
    slot = {
      ...entry,
      held, reason: reason || '',
      attachmentReview: Boolean(review),
      attachmentRevision: Number.isFinite(entry.attachmentRevision) ? entry.attachmentRevision : attachmentRevision,
      attachmentNames: Array.isArray(entry.attachmentNames) ? entry.attachmentNames : slotAttachmentNames(entry)
    };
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

  // Send a request that has been waiting in the slot. The entry stays reserved
  // in the slot until its acknowledgement proves acceptance: a delayed or failed
  // response body must not leave an empty queue that another draft can fill,
  // because the queued draft and its files would then have no way back.
  async function admitSlot(entry) {
    if (admittingEntry) return { kind: 'held', message: UNCERTAIN_STATUS };
    admittingEntry = entry;
    renderSlot();
    let result;
    try {
      result = await admit(entry);
    } finally {
      if (admittingEntry === entry) admittingEntry = null;
    }
    if (disposed || leaving) return result;
    if (result.kind === 'accepted') {
      if (slot) releaseSlot();
      releaseSlotMarks(entry.draft);
    } else {
      fillSlot(entry, { held: true, reason: result.message, review: Boolean(result.review) });
    }
    renderSlot();
    publishRun();
    return result;
  }

  // A failure of any kind holds the waiting change: nothing advances on a guess
  // about what happened to the request before it (design §2).
  function holdQueuedSlot(reason) {
    if (slot && !slot.held) fillSlot(slot, { held: true, reason });
  }

  // --- Admission ------------------------------------------------------------

  function admissionRefusal() {
    if (disposed || leaving || suspended) return PAGE_CLOSING;
    if (switching) return SWITCH_PENDING;
    if (root?.dataset?.modifyReadingHistory === 'true') return HISTORY_READ_ONLY;
    return null;
  }

  async function gateFor(draft) {
    if (typeof beforeSend !== 'function') return { ok: true, headSeq: draft?.frameVersionSeq ?? null };
    let gate;
    try {
      gate = await beforeSend(draft);
    } catch (refusal) {
      // The preflight refuses with a reason the person can act on.
      return { ok: false, reason: refusal?.message || msg("modify.session.checkLatestFailed") };
    }
    if (!gate || typeof gate !== 'object') {
      return { ok: false, reason: msg("modify.session.checkLatestFailed") };
    }
    const marked = Array.isArray(draft?.marks) && draft.marks.length > 0;
    if (marked) {
      if (!Number.isFinite(gate.headSeq)) {
        return { ok: false, reason: msg("modify.session.checkLatestFailed") };
      }
      // Marks are captured against one document version. A version that is no
      // longer the head means the code they point at may have moved, and old
      // coordinates must never be resolved against new code (design §2, §5).
      const movedOn = gate.frameCurrent === false || draft.marks.some(mark =>
        mark && mark.versionSeq != null && mark.versionSeq !== gate.headSeq);
      if (movedOn) {
        return { ok: false, hold: true,
          reason: msg("modify.session.theArtifactChangedSinceYouMarked") };
      }
    }
    return { ok: true, headSeq: gate.headSeq ?? draft?.frameVersionSeq ?? null };
  }

  function beginRun(entry, headSeq) {
    const logical = entry.logical || (entry.logical = newLogicalState());
    if (logical.watchStartSeq === null) logical.watchStartSeq = eventSequence;
    admitted = {
      draftId: entry.request.draftId,
      request: entry.request,
      display: entry.display,
      sessionId,
      startSeq: Number.isFinite(logical.baselineSeq) ? logical.baselineSeq : headSeq,
      artifactSaved: false, artifactSaveCount: 0,
      widgetSaved: false, homeWidgetSaved: false, stateChanged: false,
      themeSaved: false, permissionSaved: false,
      complete: coverageIntact(logical), echoMatched: false, external: false, gapped: false,
      stopRequested: false, failure: false, outcome: null, anchor: null, finished: false,
      turnId: '', ownedTurnIds: new Set(), gapProofPending: false,
      replayPending: false, stopBlocked: false,
      reconciling: false, replayed: false, acceptedReplay: false,
      reconcileOutcome: '', reconcileRunningTurnId: '', reconcileSettleSeen: false,
      reconcileProvenRunning: false, reconcileForeignRunning: false,
      reconcileTicketPending: false, proofPending: false,
      reconcileResponseOutcome: '', reconcileResponseRunningTurnId: '',
      foldTerminalSeen: false, settleThisPass: null,
      coverageTargetSeq: 0, pendingTerminalOutcome: '', pendingTerminalTicketPending: false,
      coverageTimer: null, authoritativeRefresh: false, proofSerial: 0,
      submissionId: entry.submissionId || '', attachmentAware: usesMultipart(entry),
      logical, processedEventSeq: logical.watchStartSeq, externalNoticed: false,
      streamId: ''
    };
    return admitted;
  }

  // Fresh and queued requests share the same admission and version checks.
  async function admit(entry) {
    const refusal = admissionRefusal();
    if (refusal) return rejectedSwitch(refusal);
    if (observing && !reclaimReloaded()) return { kind: 'rejected', message: OBSERVING_READ_ONLY };
    const run = beginRun(entry, null);
    setPhase('sending');
    publishRun();

    const gate = await gateFor(entry.draft);
    const gateRefusal = admissionRefusal();
    if (admitted !== run) return rejectedSwitch(gateRefusal || msg("modify.session.theConversationChangedTryAgain"));
    if (gateRefusal || !gate.ok) {
      admitted = null;
      setPhase('idle');
      holdQueuedSlot(gateRefusal || gate.reason);
      publishRun();
      return { kind: !gateRefusal && gate.hold ? 'held' : 'rejected', message: gateRefusal || gate.reason };
    }
    entry.logical.started = true;
    if (!Number.isFinite(entry.logical.baselineSeq)) entry.logical.baselineSeq = gate.headSeq;
    run.startSeq = entry.logical.baselineSeq;

    const opened = await openSession();
    const startRefusal = admissionRefusal();
    if (admitted !== run) return rejectedSwitch(startRefusal || msg("modify.session.theConversationChangedTryAgain"));
    if (!opened || startRefusal) {
      admitted = null;
      setPhase('idle');
      holdQueuedSlot(startRefusal || startupFailure);
      publishRun();
      return rejectedSwitch(startRefusal || startupFailure);
    }
    if (run.stopRequested) return holdUnsent(msg("modify.session.youStoppedThisChange"));
    // The first send is what starts the session, so the run learns its id now.
    run.sessionId = sessionId;
    const query = new URLSearchParams({ idle_only: '1' });
    if (streamId) query.set('stream_id', streamId);

    // A privacy change still on its way settles first, so a press made before
    // this left is what the turn runs under. Whether it took is the server's
    // to say: the prompt names what the person meant, below.
    await privacyWrite;
    if (disposed || leaving) return rejectedSwitch(PAGE_CLOSING);
    if (admitted !== run || sessionId !== run.sessionId) {
      return rejectedSwitch(msg("modify.session.theConversationChangedTryAgain"));
    }
    if (run.stopRequested) return holdUnsent(msg("modify.session.youStoppedThisChange"));
    if (entry.logical.submissionSession === null && sessionId) {
      entry.logical.submissionSession = sessionId;
    }
    const pendingSubmission = ensureSubmission(entry);
    if (pendingSubmission && typeof pendingSubmission.then === 'function') await pendingSubmission;
    const afterUncertainSend = Boolean(entry.retryOfUncertain
      && uncertainSubmission?.logical === entry.logical);
    if (attachmentsHeld(entry)) {
      admitted = null;
      setPhase('idle');
      publishRun();
      return { kind: 'held', message: ATTACHMENTS_CHANGED, review: true };
    }
    if (usesMultipart(entry)) {
      run.submissionId = entry.submissionId || '';
      run.attachmentAware = true;
      run.streamId = streamId || '';
      if (entry.retryOfUncertain) {
        // A retry may replay an already accepted turn. Do not expose Stop,
        // attribute another turn's events, or advance the queue until the
        // exact turn identity and outcome are known.
        run.reconciling = true;
        run.replayPending = true;
        run.stopBlocked = true;
        renderControls();
      }
    }
    const expected = typeof entry.privacyIntent === 'boolean' ? { expect_private_state: entry.privacyIntent } : {};
    let response = null;
    let promptResult = null;
    let uncertain = false;
    let transportFailed = false;
    let failure = null;
    try {
      const zone = browserTimeZone();
      let url = sessionPath() + '/prompt?' + query;
      let options = { method: 'POST', body: JSON.stringify({ ...entry.request.body, time_zone: zone, ...expected }) };
      if (usesMultipart(entry)) {
        const FormDataCtor = typeof window !== 'undefined' && typeof window.FormData === 'function'
          ? window.FormData
          : (typeof FormData === 'function' ? FormData : null);
        if (!FormDataCtor) throw new Error(msg("modify.sendFailed"));
        const form = new FormDataCtor();
        const wire = freezeSubmissionWire(entry, query, expected);
        form.append('request', wire.payload);
        for (const item of wire.files || []) form.append('files', item.file, item.name);
        url = sessionPath() + '/prompt?' + (wire.query || query);
        options = {
          method: 'POST', body: form,
          headers: { 'X-Exhibit-Submission-ID': entry.submissionId }
        };
      }
      const request = boundedJsonRequest(url, options, {
        timeoutMs: PROMPT_TIMEOUT_MS,
        registry: activePromptRequests,
        run,
        readErrorBody: true,
        readSuccessBody: headers => isAttachmentRun(run) || submissionReplayed(headers),
        onResponse(headers) {
          if (!headers?.ok || disposed || leaving || sessionId !== run.sessionId || admitted !== run) return;
          const replayed = submissionReplayed(headers);
          if (replayed) {
            run.acceptedReplay = true;
            run.reconciling = true;
            run.replayPending = true;
            run.stopBlocked = true;
            renderControls();
          }
          rememberSession(run.sessionId);
          if (phase === 'sending') setPhase('working');
        }
      });
      run.submission = request.headers;
      promptResult = await request.promise;
      response = promptResult?.response || null;
      transportFailed = Boolean(promptResult?.timedOut || promptResult?.cancelled);
      if (!response) {
        uncertain = true;
      } else if (transportFailed) {
        // A timed-out or cancelled acknowledgement may have reached the server
        // even when a response status arrived before its body stalled. Preserve
        // the frozen submission identity and take the uncertain path; an
        // attachment 202 still passes through acknowledgement handling below so
        // an accepted replay finishes as an unconfirmed replay.
        if (!response.ok || !isAttachmentRun(run)) response = null;
        uncertain = true;
      } else if (!response.ok) {
        const raw = promptResult?.bodyRead ? promptResult.data : {};
        failure = raw && typeof raw === 'object' ? raw : {};
      }
    } catch {
      uncertain = true;
    }
    if (uncertain) {
      rememberUncertain(entry);
    } else if (response && !response.ok) {
      if (isDefinitiveSubmissionRefusal(response, failure, { afterUncertain: afterUncertainSend })) clearUncertain(entry);
      else rememberUncertain(entry);
    }
    if (disposed || leaving || sessionId !== run.sessionId) {
      if (response?.ok && !transportFailed) clearUncertain(entry);
      return response?.ok && !transportFailed ? { kind: 'accepted' } : rejectedSwitch(PAGE_CLOSING);
    }
    if (response?.ok) {
      const replayed = submissionReplayed(response);
      if (replayed) {
        // Until the replay names the exact accepted turn and its fresh
        // runtime outcome, this page must not expose Stop or attribute a
        // settlement to the retried submission.
        run.acceptedReplay = true;
        run.reconciling = true;
        run.replayPending = true;
        run.stopBlocked = true;
        renderControls();
      }
      rememberSession(run.sessionId);
      // SSE can settle or open a question before the prompt response arrives.
      if (admitted === run && phase === 'sending') setPhase('working');
      let accepted = {};
      let acknowledgementRead = true;
      if (!promptResult?.bodyRead) {
        accepted = {};
        acknowledgementRead = false;
      } else {
        accepted = promptResult.data;
        if (!accepted || typeof accepted !== 'object') {
          accepted = {};
          acknowledgementRead = false;
        }
      }
      const unaccepted = acknowledgementRead && accepted?.accepted === false;
      const acceptedTurnId = replayTurnID(accepted?.turn_id);
      // An attachment acknowledgement is only acceptance once it names the
      // exact accepted turn; an unreadable or incomplete replay cannot prove
      // that the original request was accepted at all.
      const acknowledgementComplete = acknowledgementRead && accepted?.accepted === true
        && (!isAttachmentRun(run) || Boolean(acceptedTurnId));
      if (unaccepted || (replayed && !acknowledgementComplete)) {
        rememberUncertain(entry);
        if (replayed) {
          if (admitted === run && !disposed && !leaving) finishUnacceptedReplay(run);
          return { kind: 'held', message: UNCERTAIN_STATUS, replayed: true };
        }
        if (admitted === run && !disposed && !leaving) {
          admitted = null;
          run.complete = false;
          run.outcome = 'unknown';
          transcript.addNotice(UNCERTAIN_STATUS);
          holdQueuedSlot(UNCERTAIN_STATUS);
          finishRun(run);
        }
        return { kind: 'held', message: UNCERTAIN_STATUS };
      }
      if (replayed) {
        if (acceptedTurnId) clearUncertain(entry);
        else rememberUncertain(entry);
        if (admitted === run && !disposed && !leaving) {
          await reconcileReplayedRun(run, accepted);
        }
        return { kind: 'accepted', replayed: true };
      }
      if (isAttachmentRun(run)) {
        if (!acknowledgementComplete) {
          rememberUncertain(entry);
          // Acceptance without an exact turn identity cannot prove completion;
          // leave the run unconfirmed, hold any queued work, and keep the
          // draft and its frozen submission identity for an exact retry.
          if (admitted === run && !disposed && !leaving) {
            admitted = null;
            run.complete = false;
            run.outcome = 'unknown';
            transcript.addNotice(UNCERTAIN_STATUS);
            holdQueuedSlot(UNCERTAIN_STATUS);
            finishRun(run);
          }
          return { kind: 'held', message: UNCERTAIN_STATUS };
        }
        if (run.reconciling) {
          // The retry was a fresh acceptance, not a replay. Its turn identity
          // now makes the events buffered while it was pending attributable.
          run.reconciling = false;
          run.replayPending = false;
          run.stopBlocked = false;
        }
        clearUncertain(entry);
        run.turnId = acceptedTurnId;
        rememberRunTurn(run, acceptedTurnId);
        processRunEvents(run);
        if (admitted === run && !run.finished && run.gapProofPending) ensureAttachmentGapProof();
        if (admitted === run && !run.finished) {
          renderControls();
          publishRun();
        }
        return { kind: 'accepted' };
      }
      clearUncertain(entry);
      return { kind: 'accepted' };
    }
    if (admitted !== run) return { kind: 'held', message: UNCERTAIN_STATUS };
    if (uncertain) {
      // Never retried automatically: the request may have landed, and the
      // stream may yet deliver its turn.
      rememberUncertain(entry);
      admitted = null;
      run.complete = false;
      run.outcome = 'unknown';
      transcript.addNotice(UNCERTAIN_STATUS);
      holdQueuedSlot(UNCERTAIN_STATUS);
      finishRun(run);
      return { kind: 'held', message: UNCERTAIN_STATUS };
    }
    const usedSubmissionId = entry.logical?.submissionId ?? entry.submissionId ?? null;
    if (isDefinitiveSubmissionRefusal(response, failure, { afterUncertain: afterUncertainSend })) {
      resetSubmissionAttempt(entry);
      run.logical = entry.logical;
    }
    if (failure.code === 'attachment_guard_refused' && admitted === run && !disposed && !leaving) {
      // The screen refused this attachment-aware prompt before any turn
      // started, so there is no Pi settle to wait for. End the run and leave
      // the draft and its files with the person, tied to this submission.
      admitted = null;
      run.finished = true;
      setPhase('idle');
      holdQueuedSlot(failure.error || msg('modify.session.attachmentRefusedByPolicy'));
      publishRun();
      return {
        kind: 'refused',
        code: 'attachment_guard_refused',
        submissionId: usedSubmissionId,
        message: failure.error || msg('modify.session.attachmentRefusedByPolicy')
      };
    }
    if (failure.code === 'attachment_input_unavailable' && admitted === run && !disposed && !leaving) {
      // Pi reported the input as handled but started no turn because the
      // attachment manifest could not be read. Finish cleanly so the next
      // send is not blocked, and keep the draft and its files.
      admitted = null;
      run.finished = true;
      setPhase('idle');
      const message = failure.error || msg('modify.session.attachmentInputUnavailable');
      holdQueuedSlot(message);
      publishRun();
      return {
        kind: 'refused',
        code: 'attachment_input_unavailable',
        submissionId: usedSubmissionId,
        message
      };
    }
    if (failure.code === 'attachment_stopped' && admitted === run && !disposed && !leaving) {
      // Stop reached this send while its attached files were still being
      // screened, before Pi accepted the turn. There is no settlement to wait
      // for: finish the run as stopped and leave the draft and files here.
      run.complete = false;
      run.stopRequested = true;
      run.outcome = 'stopped';
      finishRun(run);
      return {
        kind: 'refused',
        code: 'attachment_stopped',
        submissionId: usedSubmissionId,
        message: failure.error || msg('modify.session.youStoppedThisChange')
      };
    }
    if (failure.code === 'privacy_changed' && admitted === run && !disposed && !leaving) {
      // The conversation is held to something the toggle did not show when the
      // person sent this: show what it is, and keep the request.
      reportPrivacy(failure);
      return holdUnsent(msg("modify.session.privacyChangeHeldThisMessage"));
    }
    if (attachmentConflict(failure) && admitted === run && !disposed && !leaving) {
      // The conversation's attached files moved, or the server refused an
      // upload. Show what it says and the authoritative set, then hold the
      // change for review; a retry starts from what the person has seen.
      reportAttachments(failure);
      admitted = null;
      setPhase('idle');
      publishRun();
      const code = String(failure.code || '').toLowerCase();
      const missing = code.includes('missing') || code.includes('unavailable')
        || /unavailable|missing/i.test(String(failure.error || ''));
      const message = missing ? msg('modify.session.missingAttachment')
        : (failure.error || (code.includes('changed') ? ATTACHMENTS_CHANGED
          : msg('modify.session.attachmentSendFailed')));
      return { kind: 'held', message, review: true };
    }
    if (admitted === run && !disposed && !leaving) {
      admitted = null;
      setPhase('idle');
      holdQueuedSlot(msg("modify.session.thePreviousChangeWasNotAccepted"));
      publishRun();
    }
    return rejectedSwitch(failure.error || msg("modify.session.theAgentCouldNotAcceptThis"));
  }

  // A request that did not leave goes back to wait, saying why.
  function holdUnsent(reason) {
    admitted = null;
    setPhase('idle');
    holdQueuedSlot(reason);
    publishRun();
    return rejectedSwitch(reason);
  }

  // The toggle's press. It changes this page's conversation, which starts one
  // first if there is none, as sending would; a watching page changes the
  // conversation it watches, since privacy only ever protects. The answer, and
  // the event every watching page hears, carry what the server now holds the
  // conversation to. If the change did not land, the toggle keeps showing what
  // it showed and the conversation says so.
  //
  // `privacyWrite` is the change on its way, published before anything is
  // awaited, so a prompt that leaves after the press — even one whose startup
  // began first — waits for it to settle.
  //
  // A press belongs to the conversation it was made in, or, made with none, to
  // the one it starts. Moving to another conversation, or to none, starts the
  // toggle over (`startPrivacyOver`): the press is forgotten, nothing waits for
  // it, and a press still waiting for its startup is not made at all.
  let privacyWrite = Promise.resolve();
  let privacyEpoch = 0;
  function setPrivate(enabled) {
    if (disposed) return Promise.resolve();
    privacyWrite = changePrivacy(enabled, privacyEpoch);
    return privacyWrite;
  }

  function startPrivacyOver(value, at) {
    privacyEpoch++;
    privacyWrite = Promise.resolve();
    privacy?.adopt(value, at);
  }

  async function changePrivacy(enabled, epoch) {
    if (!sessionId && !(await openSession())) {
      if (!disposed && epoch === privacyEpoch) transcript.addNotice(privacyNotChanged(enabled));
      return;
    }
    if (disposed || epoch !== privacyEpoch) return;
    const id = sessionId;
    const stream = streamId;
    // From the moment the change is asked for it may land, whatever becomes of
    // the answer, so the conversation is in use like one that has had a
    // prompt: the address names it, and a reload comes back to it rather than
    // closing it and the choice with it.
    if (!observing) rememberSession(id);
    const current = () => !disposed && epoch === privacyEpoch && sessionId === id && streamId === stream;
    let { answer, refused } = await askPrivacy(id, stream,
      { method: 'PUT', body: JSON.stringify({ private_state: enabled }) });
    // No answer at all: the change may have landed even so. Ask what holds
    // rather than say it failed.
    if (!answer && !refused && current()) ({ answer } = await askPrivacy(id, stream, { method: 'GET' }));
    if (!current()) return;
    if (answer) privacy?.settle(answer.private_state, answer.privacy_revision);
    // Whatever this request's fate, the toggle may already show the change:
    // from the answer, the stream, or another tab's press. In doubt it shows
    // neither, and a refusal leaves the earlier change as unknown as it was.
    if (!privacy?.doubted && privacy?.enabled === enabled) return;
    if ((answer || refused) && !privacy?.doubted) {
      transcript.addNotice(privacyNotChanged(enabled));
      return;
    }
    privacy?.doubt();
    transcript.addNotice(msg("modify.session.privacyUnconfirmed"));
  }

  // What a start, a ticket, a refused prompt or the stream says the
  // conversation is held to. While a change's outcome is in doubt it may
  // predate that change, so it only shows the server can be reached: ask again.
  function reportPrivacy({ private_state: value, privacy_revision: at }, prepared) {
    if (privacy?.show(value, at, prepared) === false) void resolvePrivacyDoubt();
  }

  function reportPreparation(started) {
    reportPrivacy(started, { id: started.stream_id || started.id, period: started.preview_period });
  }

  // A press made while this asks leaves the question behind, and its own
  // answer decides.
  async function resolvePrivacyDoubt() {
    if (!sessionId) return;
    const write = privacyWrite;
    const { answer } = await askPrivacy(sessionId, streamId, { method: 'GET' });
    if (answer && !disposed && privacyWrite === write) privacy.settle(answer.private_state, answer.privacy_revision);
  }

  // One request about this conversation's privacy. It names the process as
  // well as the conversation: a continued conversation keeps its id, and
  // neither a change nor its answer may cross to the process that replaced
  // this one. One that takes too long is given up, so messages waiting on it
  // are not held. `answer` is what the server reports; `refused` is the
  // server's definite no. Neither means the outcome is unknown: no response,
  // or a 5xx, which a proxy may send after the change was made.
  const privacyRequests = new Set();
  async function askPrivacy(id, stream, options) {
    const controller = new AbortController();
    const request = { controller, timeout: setTimeout(() => controller.abort(), PRIVACY_CHANGE_TIMEOUT_MS) };
    privacyRequests.add(request);
    try {
      const response = await apiFetch(sessionPath(id) + '/privacy?' + new URLSearchParams({ stream_id: stream || '' }),
        { ...options, signal: controller.signal });
      if (!response.ok) return response.status >= 500 ? {} : { refused: true };
      const answer = await response.json();
      return typeof answer?.private_state === 'boolean' ? { answer } : {};
    } catch {
      return {};
    } finally {
      clearTimeout(request.timeout);
      privacyRequests.delete(request);
    }
  }

  function privacyNotChanged(enabled) {
    return enabled ? msg("modify.session.privateNotApplied") : msg("modify.session.privateOffNotApplied");
  }

  function reportStartFailure(error) {
    startupFailure = error?.message || startupFailure;
    transcript.addError(startupFailure);
    // A missing or refused key is set up in Settings (Exh-mwgn), not here.
    if (error?.status === 412 && ui.workspace) ui.workspace.hidden = false;
    return startupFailure;
  }

  // A press and a send can both need the conversation at once; they
  // share one startup rather than each adopting the same session.
  let opening = null;
  function openSession() {
    if (sessionId) return Promise.resolve(true);
    opening ||= claimSession().finally(() => { opening = null; });
    return opening;
  }

  async function claimSession() {
    try {
      const started = await preparation.claim();
      if (!started) return false;      // discarded while the startup was pending
      if (admissionRefusal()) {
        preparation.discard();
        return false;
      }
      preparation.release();
      adoptSession(started);
      return true;
    } catch (error) {
      if (!disposed && !leaving) reportStartFailure(error);
      return false;
    }
  }

  // --- Run completion -------------------------------------------------------

  function rememberRunTurn(run, turnId) {
    const id = replayTurnID(turnId);
    if (!run || !id) return;
    if (!run.ownedTurnIds) run.ownedTurnIds = new Set();
    run.ownedTurnIds.add(id);
  }

  function runOwnsTurn(run, turnId) {
    const id = replayTurnID(turnId);
    if (!run || !id) return false;
    if (run.turnId === id) return true;
    return Boolean(run.ownedTurnIds?.has(id));
  }

  function knownRunTurnId(run) {
    if (!run) return '';
    if (run.turnId) return run.turnId;
    if (run.ownedTurnIds?.size === 1) return [...run.ownedTurnIds][0];
    return '';
  }

  // An interaction belongs to the turn that owns it. A later turn's question
  // must survive an earlier turn's delayed acceptance and settlement, along
  // with its polling timer and place in the asking phase.
  function releaseTurnInteractions(run) {
    const ownedTurns = new Set(run?.ownedTurnIds || []);
    if (run?.turnId) ownedTurns.add(run.turnId);
    for (const [requestId, pending] of [...pendingQuestions]) {
      const ownedTurn = Boolean(pending.turnId && ownedTurns.has(pending.turnId));
      const ownedRun = pending.run === run;
      if (ownedTurn || ownedRun) {
        pendingQuestions.delete(requestId);
        stopQuestionPoll(requestId);
      }
    }
  }

  function finishRun(run) {
    if (!run || run.finished) return;
    run.finished = true;
    run.proofSerial = (run.proofSerial || 0) + 1;
    run.proofPending = false;
    cancelTicketRequestsForRun(run);
    if (run.attachmentAware) cancelPromptRequestsForRun(run);
    if (pendingProofRun === run) pendingProofRun = null;
    clearRunCoverageTimer(run);
    run.coverageTargetSeq = 0;
    run.pendingTerminalOutcome = '';
    run.pendingTerminalTicketPending = false;
    if (admitted === run) admitted = null;
    const outcome = run.outcome || (run.stopRequested ? 'stopped' : run.failure ? 'failed' : 'done');
    const complete = run.complete && coverageIntact(run.logical)
      && (run.echoMatched || run.replayed) && !run.logical.coverage.external;
    const result = {
      draftId: run.draftId,
      sessionId: run.sessionId,
      startSeq: run.startSeq,
      artifactSaved: run.artifactSaved,
      artifactSaveCount: run.artifactSaveCount,
      widgetSaved: run.widgetSaved,
      homeWidgetSaved: run.homeWidgetSaved,
      stateChanged: run.stateChanged,
      permissionSaved: !!run.permissionSaved,
      themeSaved: run.themeSaved,
      ...(run.authoritativeRefresh ? { authoritativeRefresh: true } : {}),
      outcome,
      complete,
      anchor: run.anchor || transcript.anchor()
    };
    // The server cancels a settled turn's questions, not another turn's.
    releaseTurnInteractions(run);
    // Only a settle this page can prove was its own, clean turn may advance the
    // queued change. A failure, a Stop, an incomplete stream or somebody else's
    // prompt holds it until the person says to send it (design §2).
    if (slot && !slot.held && (outcome !== 'done' || !complete)) {
      fillSlot(slot, { held: true, reason: heldReason(outcome, complete) });
    }
    setPhase(pendingQuestions.size ? 'asking' : 'idle');
    publishRun();
    Promise.resolve()
      .then(() => (!disposed && !leaving ? onFinished?.(result) : undefined))
      .catch(() => {})
      .then(() => maybeAutoAdmit())
      .catch(() => {});
  }

  function heldReason(outcome, complete) {
    if (outcome === 'stopped') return msg("modify.session.youStoppedThisChange");
    if (outcome === 'failed' || outcome === 'unknown') return msg("modify.session.thePreviousChangeDidNotFinish");
    if (!complete) return msg("modify.session.thePreviousChangeCouldNotBe");
    return HELD_STATUS;
  }

  async function maybeAutoAdmit() {
    if (disposed || leaving || !slot || slot.held || admitted || phase !== 'idle' || admittingEntry) return;
    const refusal = admissionRefusal();
    if (refusal) {
      holdQueuedSlot(refusal);
      return;
    }
    await admitSlot(slot);
  }

  // --- The conversation stream ---------------------------------------------

  let eventSource = null;
  let retryMs = EVENTS_RETRY_MS;
  let retryTimer = null;
  const activeTicketRequests = new Set();
  const activePromptRequests = new Set();
  // The replay cursor (Exh-j8wc): which process the stream belongs to, the last
  // retained event this page applied, and the transcript prefix it installed
  // and has not yet seen confirmed. A reconnect asks for what came after the
  // cursor, so nothing already on screen is drawn twice.
  let streamId = null;
  let lastSequence = 0;
  let attachmentRows = null;
  let pendingProofRun = null;    // an attachment run whose exact terminal proof is being retried
  let suspended = false;         // in the back-forward cache: the session is kept

  function beginStream(started) {
    streamId = started?.stream_id ?? null;
    lastSequence = Number(started?.transcript_since) || 0;
    attachmentRows = null;
    pendingProofRun = null;
  }

  function streamQuery({ turnId = '' } = {}) {
    const query = new URLSearchParams({ since: String(lastSequence) });
    if (streamId) query.set('stream_id', streamId);
    if (attachmentRows !== null) query.set('attach', '1');
    if (turnId) query.set('turn_id', turnId);
    return '?' + query;
  }

  // A bounded request covers its response body as well as its headers under
  // one deadline. The returned promise settles on timeout or cancellation even
  // if the fetch implementation ignores the abort signal, so a stalled proof
  // or acknowledgement cannot keep a run or waiter pending past its deadline.
  // Callers may settle a successful response on its headers with
  // readSuccessBody; error bodies and acknowledgements still wait within it.
  function boundedJsonRequest(url, options, {
    timeoutMs, registry, run = null, readErrorBody = false, readSuccessBody = true, onResponse = null
  }) {
    const controller = new AbortController();
    let settled = false;
    let headersResolved = false;
    let resolveRequest;
    let resolveHeaders;
    const promise = new Promise(resolve => { resolveRequest = resolve; });
    const headers = new Promise(resolve => { resolveHeaders = resolve; });
    const resolveHeadersOnce = value => {
      if (headersResolved) return;
      headersResolved = true;
      resolveHeaders(value);
    };
    let request = null;
    let response = null;
    const settle = result => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      if (request) registry.delete(request);
      resolveHeadersOnce(result?.response || null);
      resolveRequest(result);
    };
    const timer = setTimeout(() => {
      controller.abort();
      settle({ response, data: null, timedOut: true });
    }, timeoutMs);
    request = {
      controller, run,
      cancel() {
        controller.abort();
        settle({ response, data: null, cancelled: true });
      }
    };
    registry.add(request);
    void (async () => {
      try {
        response = await apiFetch(url, { ...options, signal: controller.signal });
      } catch {
        settle({ response: null, data: null });
        return;
      }
      if (settled) return;
      if (!response) {
        settle({ response: null, data: null });
        return;
      }
      resolveHeadersOnce(response);
      if (onResponse) onResponse(response);
      if (!response.ok && !readErrorBody) {
        settle({ response, data: null });
        return;
      }
      const waitForBody = !response.ok
        || (typeof readSuccessBody === 'function' ? readSuccessBody(response) : readSuccessBody);
      if (!waitForBody) {
        settle({ response, data: null });
        return;
      }
      try {
        const data = await response.json();
        if (settled) return;
        settle({ response, data, bodyRead: true });
      } catch {
        if (!settled) settle({ response, data: null, bodyFailed: true });
      }
    })();
    return { promise, headers, cancel: request.cancel };
  }

  function requestTicket(url, { run = null } = {}) {
    const request = boundedJsonRequest(url, { method: 'POST' }, {
      timeoutMs: TICKET_REFRESH_TIMEOUT_MS,
      registry: activeTicketRequests,
      run
    });
    return {
      cancel: request.cancel,
      headers: request.headers,
      promise: request.promise.then(result => {
        if (!result?.response?.ok) return result;
        const data = result.data && typeof result.data === 'object' ? result.data : null;
        return { ...result, data };
      })
    };
  }

  function cancelTicketRequestsForRun(run) {
    if (!run) return;
    for (const request of [...activeTicketRequests]) {
      if (request.run === run) request.cancel();
    }
  }

  function cancelPromptRequestsForRun(run) {
    if (!run) return;
    for (const request of [...activePromptRequests]) {
      if (request.run === run) request.cancel();
    }
  }

  function cancelPromptRequests() {
    for (const request of [...activePromptRequests]) request.cancel();
  }

  function closeEvents() {
    if (retryTimer) { clearTimeout(retryTimer); retryTimer = null; }
    for (const request of [...activeTicketRequests]) request.cancel();
    if (eventSource) { eventSource.close(); eventSource = null; }
  }

  function connectEvents(ticket) {
    const watching = sessionId;
    if (suspended) return;
    const source = apiEventSource(sessionPath(watching) + '/events' + streamQuery(), ticket);
    eventSource = source;
    // The role is not part of the stream's identity: a watched conversation
    // that becomes this page's own (after its turn settles, or a reload's)
    // keeps reading the same stream. Every change of conversation closes it.
    const current = () => eventSource === source && sessionId === watching;
    source.onopen = () => {
      if (!current()) return;
      retryMs = EVENTS_RETRY_MS;
      observerRetries = 0;
      gapReported = false;
    };
    const receive = (event) => {
      if (!current()) return;
      const attachment = event.type === 'exhibit_attachment';
      let payload;
      try { payload = JSON.parse(event.data); } catch { return; }
      // Once an event has been applied the prefix is confirmed; a later stream
      // cannot replace rows the page may have built on.
      if (attachment && attachmentRows === null) return;
      // What the conversation is held to is ordered by its own revision, not
      // the cursor: the line that opens every stream carries no id.
      if (payload?.type === 'exhibit_privacy') {
        reportPrivacy(payload);
        if (!event.lastEventId) return;
      }
      if (payload?.type === 'exhibit_message') {
        // A coalesced Markdown snapshot carries no id of its own: it updates an
        // open block without advancing the cursor.
        if (transcript.assistantOpen()) handleEvent(payload);
        return;
      }
      const sequence = Number(event.lastEventId);
      const previousSequence = lastSequence;
      if (sequence > 0) {
        if (sequence <= lastSequence) return;
        lastSequence = sequence;
        if (sequence > previousSequence + 1) {
          const covered = admitted;
          if (covered && !covered.finished && isAttachmentRun(covered)) {
            markRunCoverage(covered, 'ambiguous');
            covered.authoritativeRefresh = true;
            if (covered.coverageTargetSeq > 0) failPendingCoverage('ambiguous');
          }
          ensureAttachmentGapProof();
        }
      }
      if (attachment) {
        // Retention passed the prefix's cursor between the ticket and this
        // stream: the server's settled rows replace the ones installed.
        if (typeof payload === 'string') {
          transcript.replaceRows(attachmentRows, payload);
          announceThemeMarkup(payload);
        }
        attachmentRows = null;
        // Replacement can skip the settle newer than the ticket's state. Read
        // a fresh state before making this conversation writable.
        if (observing && sequence > observedThrough) reconnectEvents({ quiet: true });
        else completeObservedReplay();
        advanceRunCoverage();
        return;
      }
      if (sequence > 0) attachmentRows = null;
      handleEvent(payload, sequence);
      completeObservedReplay();
      advanceRunCoverage();
    };
    source.onmessage = receive;
    if (attachmentRows !== null) source.addEventListener?.('exhibit_attachment', receive);
    source.onerror = () => { if (current()) reconnectEvents(); };
  }

  // A gap is both a fact about this run and a rule about what may follow it:
  // nothing this page does automatically, and no save or Undo attributable to
  // it (design §0.1 item 1, §5). The reconnect resumes after the cursor
  // (Exh-j8wc), so what this page already read about the turn — its echo
  // included — stands, and only what came after is replayed.
  function noteStreamGap() {
    markPendingCoverage('gapped');
    const run = admitted;
    if (run && !run.finished) {
      run.complete = false;
      run.gapped = true;
      if (isAttachmentRun(run)) run.authoritativeRefresh = true;
    }
    if (slot && !slot.held) fillSlot(slot, { held: true, reason: msg("modify.session.heldAfterDisconnect") });
    if (!gapReported) transcript.addNotice(msg("modify.session.lostTheConnectionToTheAgent"));
    gapReported = true;
    failPendingCoverage('gapped');
    publishRun();
  }

  function unresolvedAttachmentRun() {
    const run = admitted;
    return run && !run.finished && isAttachmentRun(run) ? run : null;
  }

  // A reconnect or retention gap can hide this turn's own settlement while the
  // stream is idle. Remember the coverage loss even before the HTTP response
  // names the exact turn, then ask that turn for its outcome as soon as it is
  // known, so a proven terminal result can finish (incomplete) and refresh.
  function ensureAttachmentGapProof() {
    const run = admitted;
    if (!run || run.finished || !isAttachmentRun(run)) return;
    run.gapProofPending = true;
    if (!run.turnId) return;
    pendingProofRun = run;
    if (run.proofPending || retryTimer || !eventSource || suspended || disposed || leaving) return;
    void requestAttachmentProof(run, { requireOutcome: true });
  }

  // An accepted exact retry replays the recorded 202 without starting a new
  // turn. Its response and the turn-scoped ticket snapshot both name the exact
  // accepted turn and the runtime's fresh outcome for it; a session-wide
  // running flag cannot say whose turn is running. Only a matching turn
  // identity and a known outcome or matching settle may finish the run or
  // expose Stop; anything else stays incomplete and holds the queue.
  const REPLAY_OUTCOMES = new Set(['running', 'done', 'failed', 'stopped']);

  function replayTurnID(value) {
    return typeof value === 'string' ? value.trim() : '';
  }

  function replayOutcome(value) {
    const outcome = typeof value === 'string' ? value.trim().toLowerCase() : '';
    return REPLAY_OUTCOMES.has(outcome) || outcome === 'unknown' ? outcome : 'unknown';
  }

  function eventTurnID(ev) {
    if (!ev || typeof ev !== 'object') return '';
    if (ev.type === 'message_end') return replayTurnID(ev.message?.turn_id);
    return replayTurnID(ev.turn_id ?? ev.turnId);
  }

  const TERMINAL_OUTCOMES = new Set(['done', 'failed', 'stopped']);

  function exactTerminalOutcome(value) {
    const outcome = typeof value === 'string' ? value.trim().toLowerCase() : '';
    return TERMINAL_OUTCOMES.has(outcome) ? outcome : '';
  }

  function isAttachmentRun(run) {
    return Boolean(run?.attachmentAware);
  }

  // --- Outcome-relevant events ---------------------------------------------
  // The stream is the only source of what a turn saved. These helpers retain
  // the events in arrival order, then replay the slice since the logical send
  // started whenever the exact accepted turn identity becomes known. Tagged
  // events belong to their turn; legacy untagged save effects are only taken
  // inside an unambiguous matching echo boundary.

  function isEffectKind(kind) {
    return kind === 'artifact_saved' || kind === 'widget_saved'
      || kind === 'home_widget_saved' || kind === 'state_changed'
      || kind === 'permission' || kind === 'theme';
  }

  // A save event still refreshes the preview and reports its kind, but only a
  // save that actually created a version counts toward version Undo. Older
  // events omitted versionCreated and keep their version-creating meaning.
  function recordVersionSave(run, kind, versionCreated = true) {
    if (!run) return;
    if (kind === 'artifact_saved') run.artifactSaved = true;
    else if (kind === 'widget_saved') run.widgetSaved = true;
    else if (kind === 'home_widget_saved') run.homeWidgetSaved = true;
    else return;
    if (versionCreated !== false) {
      run.artifactSaveCount = (Number.isInteger(run.artifactSaveCount) ? run.artifactSaveCount : 0) + 1;
    }
  }

  function isForeignWorkKind(kind) {
    return kind === 'echo' || kind === 'settled' || kind === 'agent_end'
      || kind === 'failure' || isEffectKind(kind);
  }

  function eventOutcomeKind(ev) {
    switch (ev?.type) {
      case 'message_end':
        if (ev.message?.role !== 'user') return null;
        return { kind: 'echo', text: messageTextOf(ev.message) };
      case 'agent_settled':
        return { kind: 'settled', rawOutcome: ev.turn_outcome };
      case 'agent_end':
        if (ev.willRetry) return null;
        return {
          kind: 'agent_end',
          failed: ev.messages?.findLast?.(item => item.role === 'assistant')?.stopReason === 'error'
        };
      case 'exhibit_artifact_saved':
        return {
          kind: 'artifact_saved', matches: ev.artifactId === artifact,
          versionCreated: ev.versionCreated !== false
        };
      case 'exhibit_widget_saved':
        return {
          kind: 'widget_saved', matches: !ev.artifactId || ev.artifactId === artifact,
          versionCreated: ev.versionCreated !== false
        };
      case 'exhibit_home_widget_saved':
        return {
          kind: 'home_widget_saved', matches: ev.artifactId === artifact,
          versionCreated: ev.versionCreated !== false
        };
      case 'exhibit_state_changed':
        return { kind: 'state_changed', matches: !ev.artifactId || ev.artifactId === artifact };
      case 'exhibit_interaction':
        if (ev.kind === 'theme') {
          if (ev.state !== 'completed' && ev.deliveryPending !== true && ev.committed !== true) return null;
          return { kind: 'theme', saved: true };
        }
        if (ev.kind !== 'permission') return null;
        return {
          kind: 'permission',
          saved: Boolean(ev.decisionCommitted && !ev.pending && ev.state !== 'cancelled')
        };
      case 'exhibit_spend_cap':
      case 'extension_error':
        return { kind: 'failure' };
      default:
        return null;
    }
  }

  function markDroppedEventCoverage() {
    const run = admitted;
    if (run && isAttachmentRun(run) && run.logical?.started && !run.finished) {
      const processed = Number.isFinite(run.processedEventSeq)
        ? run.processedEventSeq : run.logical.watchStartSeq;
      if (!Number.isFinite(processed) || droppedEventSequence > processed) {
        markRunCoverage(run, 'ambiguous');
        run.authoritativeRefresh = true;
      }
    }
    for (const logical of pendingStartedLogicals()) {
      if (logical === admitted?.logical) continue;
      if (Number.isFinite(logical.watchStartSeq) && droppedEventSequence > logical.watchStartSeq) {
        markLogicalCoverage(logical, 'ambiguous');
      }
    }
  }

  function captureOutcomeEvent(ev) {
    const outcome = eventOutcomeKind(ev);
    if (!outcome) return null;
    const record = { seq: ++eventSequence, turnId: eventTurnID(ev), ...outcome };
    recentEvents.push(record);
    if (recentEvents.length > EVENT_LOG_LIMIT) {
      const dropped = recentEvents.shift();
      droppedEventSequence = Math.max(droppedEventSequence, dropped.seq);
      markDroppedEventCoverage();
    }
    return record;
  }

  function observePendingRecord(record) {
    const pending = pendingStartedLogicals().filter(logical => logical !== admitted?.logical);
    if (!pending.length) return;
    if (!record.turnId && (record.kind === 'echo' || record.kind === 'settled')) {
      for (const logical of pending) markLogicalCoverage(logical, 'external');
    }
  }

  function observeCapturedEvent(record) {
    if (!record) return;
    const run = admitted;
    if (run && !run.finished && isAttachmentRun(run)) {
      if (run.turnId) {
        processRunEvents(run);
        return;
      }
      if (!record.turnId && (record.kind === 'echo' || record.kind === 'settled')) {
        noteExternalWork(run);
      }
      return;
    }
    if (!run || !isAttachmentRun(run)) observePendingRecord(record);
  }

  function applyAttachmentEvent(run, record) {
    switch (record.kind) {
      case 'echo':
        if (!run.echoMatched && carriesSubmittedPrompt(record.text, run.request.message)) {
          run.echoMatched = true;
        }
        break;
      case 'settled':
        run.reconcileSettleSeen = true;
        run.foldTerminalSeen = true;
        run.settleThisPass = record;
        break;
      case 'agent_end':
        if (record.failed && (!run.reconciling || run.reconcileProvenRunning)) run.failure = true;
        break;
      case 'failure':
        if (!run.reconciling || run.reconcileProvenRunning) run.failure = true;
        break;
      case 'artifact_saved':
        if (record.matches) recordVersionSave(run, 'artifact_saved', record.versionCreated);
        break;
      case 'widget_saved':
        if (record.matches) recordVersionSave(run, 'widget_saved', record.versionCreated);
        break;
      case 'home_widget_saved':
        if (record.matches) recordVersionSave(run, 'home_widget_saved', record.versionCreated);
        break;
      case 'state_changed':
        if (record.matches) run.stateChanged = true;
        break;
      case 'permission':
        if (record.saved) run.permissionSaved = true;
        break;
      case 'theme':
        if (record.saved) run.themeSaved = true;
        break;
    }
  }

  function unambiguousEchoBoundary(run) {
    return Boolean(run?.echoMatched && coverageIntact(run.logical));
  }

  function applyRunRecord(run, record) {
    if (record.matches === false) return;
    if (record.turnId) {
      if (record.turnId !== run.turnId) {
        if (isForeignWorkKind(record.kind)) noteExternalWork(run);
        return;
      }
      applyAttachmentEvent(run, record);
      return;
    }
    if (record.kind === 'echo' || record.kind === 'settled') {
      noteExternalWork(run);
      return;
    }
    if (record.kind === 'agent_end' || record.kind === 'failure' || isEffectKind(record.kind)) {
      if (run.foldTerminalSeen) markRunCoverage(run, 'ambiguous');
      else if (unambiguousEchoBoundary(run)) applyAttachmentEvent(run, record);
      else markRunCoverage(run, 'ambiguous');
    }
  }

  function clearRunCoverageTimer(run) {
    if (run?.coverageTimer) {
      clearTimeout(run.coverageTimer);
      run.coverageTimer = null;
    }
  }

  function armRunCoverageTimeout(run) {
    if (!run || run.finished || run.coverageTimer) return;
    run.coverageTimer = setTimeout(() => {
      run.coverageTimer = null;
      if (!run || run.finished || admitted !== run) return;
      run.authoritativeRefresh = true;
      markRunCoverage(run, 'ambiguous');
      concludePendingAttachmentTerminal(run);
    }, COVERAGE_TIMEOUT_MS);
  }

  function concludePendingAttachmentTerminal(run) {
    if (!run || run.finished) return;
    const outcome = exactTerminalOutcome(run.pendingTerminalOutcome);
    if (!outcome) {
      finishAttachmentUnverified(run);
      return;
    }
    const ticketPending = run.pendingTerminalTicketPending;
    run.coverageTargetSeq = 0;
    run.pendingTerminalOutcome = '';
    run.pendingTerminalTicketPending = false;
    clearRunCoverageTimer(run);
    finishAttachmentTurn(run, outcome, { ticketPending });
  }

  function requestAttachmentTerminal(run, outcome, { ticketPending = false, requiredSeq = 0 } = {}) {
    if (!run || run.finished) return;
    const normalized = exactTerminalOutcome(outcome);
    if (!normalized) {
      finishAttachmentUnverified(run);
      return;
    }
    const required = Number.isFinite(requiredSeq) ? Math.max(0, requiredSeq) : 0;
    const target = Math.max(run.coverageTargetSeq || 0, required);
    if (target > lastSequence) {
      run.coverageTargetSeq = target;
      run.pendingTerminalOutcome = normalized;
      run.pendingTerminalTicketPending = ticketPending;
      run.complete = run.complete && coverageIntact(run.logical);
      run.reconciling = true;
      run.stopBlocked = true;
      armRunCoverageTimeout(run);
      if (admitted === run) {
        renderControls();
        publishRun();
      }
      return;
    }
    run.coverageTargetSeq = 0;
    run.pendingTerminalOutcome = '';
    run.pendingTerminalTicketPending = false;
    clearRunCoverageTimer(run);
    finishAttachmentTurn(run, normalized, { ticketPending });
  }

  function advanceRunCoverage() {
    const run = admitted;
    if (!run || run.finished || run.coverageTargetSeq <= 0) return;
    if (lastSequence < run.coverageTargetSeq) return;
    processRunEvents(run);
    if (run.finished) return;
    if (run.coverageTargetSeq > 0 && lastSequence >= run.coverageTargetSeq) {
      concludePendingAttachmentTerminal(run);
    }
  }

  function failPendingCoverage(flag = 'ambiguous') {
    const run = admitted;
    if (!run || run.finished || run.coverageTargetSeq <= 0) return;
    run.authoritativeRefresh = true;
    markRunCoverage(run, flag);
    concludePendingAttachmentTerminal(run);
  }

  function processRunEvents(run) {
    if (!run || !isAttachmentRun(run) || !run.turnId || run.finished) return;
    if (!Number.isFinite(run.processedEventSeq)) {
      run.processedEventSeq = Number.isFinite(run.logical.watchStartSeq)
        ? run.logical.watchStartSeq : 0;
    }
    if (droppedEventSequence > run.processedEventSeq) {
      markRunCoverage(run, 'ambiguous');
      run.authoritativeRefresh = true;
      run.processedEventSeq = droppedEventSequence;
    }
    run.settleThisPass = null;
    for (const record of recentEvents) {
      if (record.seq <= run.processedEventSeq) continue;
      run.processedEventSeq = record.seq;
      applyRunRecord(run, record);
      if (run.finished) return;
    }
    if (run.pendingTerminalOutcome) {
      if (lastSequence >= run.coverageTargetSeq) concludePendingAttachmentTerminal(run);
      return;
    }
    const settle = run.settleThisPass;
    run.settleThisPass = null;
    if (!settle) return;
    const outcome = exactTerminalOutcome(settle.rawOutcome);
    if (outcome) {
      requestAttachmentTerminal(run, outcome, {
        requiredSeq: run.coverageTargetSeq || 0,
        ticketPending: Boolean(run.reconcileTicketPending && (run.acceptedReplay || run.replayed))
      });
    } else {
      // A settlement without an exact terminal outcome is never guessed as
      // success. Ask for this exact turn's fresh server outcome instead.
      void requestAttachmentProof(run);
    }
  }

  function noteForeignRunning(run, runningTurnId) {
    if (run && runningTurnId && run.turnId && runningTurnId !== run.turnId) {
      run.reconcileForeignRunning = true;
    }
  }

  function holdReconciledQueue(run, outcome, complete, foreign, ticketPending) {
    if (!slot || slot.held) return;
    const reason = foreign ? msg("modify.session.anotherRequestReachedThisConversation")
      : (complete ? HELD_STATUS : heldReason(outcome, complete));
    if (foreign || ticketPending || outcome !== 'done' || !complete) {
      fillSlot(slot, { held: true, reason });
    }
  }

  function finishReconciledRun(run, outcome, { ticketPending = false } = {}) {
    if (!run || run.finished) return;
    run.reconciling = true;
    run.replayPending = false;
    run.stopBlocked = true;
    run.replayed = true;
    run.acceptedReplay = true;
    const normalized = replayOutcome(outcome);
    if (normalized === 'done') {
      run.outcome = 'done';
      run.complete = run.complete && coverageIntact(run.logical);
    } else if (normalized === 'failed') {
      run.outcome = 'failed';
      run.failure = true;
      run.complete = false;
    } else if (normalized === 'stopped') {
      run.outcome = 'stopped';
      run.complete = false;
    } else {
      run.outcome = 'unknown';
      run.complete = false;
    }
    holdReconciledQueue(run, run.outcome, run.complete,
      Boolean(run.reconcileForeignRunning), ticketPending);
    finishRun(run);
  }

  function finishUnverifiedReplay(run, { ticketPending = false } = {}) {
    if (!run || run.finished) return;
    run.reconciling = true;
    run.replayPending = false;
    run.stopBlocked = true;
    run.replayUnverified = true;
    run.complete = false;
    run.outcome = 'unknown';
    holdReconciledQueue(run, 'unknown', false,
      Boolean(run.reconcileForeignRunning), ticketPending);
    finishRun(run);
  }

  function finishFreshAttachmentRun(run, outcome) {
    if (!run || run.finished) return;
    const normalized = exactTerminalOutcome(outcome);
    if (normalized === 'done') {
      run.outcome = 'done';
      run.complete = run.complete && coverageIntact(run.logical);
    } else if (normalized === 'failed') {
      run.outcome = 'failed';
      run.failure = true;
      run.complete = false;
    } else if (normalized === 'stopped') {
      run.outcome = 'stopped';
      run.complete = false;
    } else {
      run.outcome = 'unknown';
      run.complete = false;
    }
    finishRun(run);
  }

  function finishAttachmentTurn(run, outcome, { ticketPending = false } = {}) {
    if (!run || run.finished) return;
    const normalized = exactTerminalOutcome(outcome);
    if (run.acceptedReplay || run.replayed) {
      finishReconciledRun(run, normalized || 'unknown', { ticketPending });
    } else {
      finishFreshAttachmentRun(run, normalized);
    }
  }

  function finishAttachmentUnverified(run) {
    if (!run || run.finished) return;
    if (run.acceptedReplay || run.replayed) finishUnverifiedReplay(run);
    else finishFreshAttachmentRun(run, 'unknown');
  }

  function finishUnacceptedReplay(run) {
    if (!run || run.finished) return;
    run.reconciling = true;
    run.replayPending = false;
    run.stopBlocked = true;
    run.replayUnverified = true;
    run.unacceptedReplay = true;
    run.complete = false;
    run.outcome = 'unknown';
    transcript.addNotice(UNCERTAIN_STATUS);
    if (slot && !slot.held) fillSlot(slot, { held: true, reason: UNCERTAIN_STATUS });
    finishRun(run);
  }

  function applyAttachmentTicketSnapshot(run, data, proofSerial = null) {
    if (!run || run.finished) return;
    if (proofSerial !== null && (run.proofSerial || 0) !== proofSerial) return;
    const ticketTurnId = replayTurnID(data?.turn_id);
    if (ticketTurnId && ticketTurnId !== run.turnId) {
      finishAttachmentUnverified(run);
      return;
    }
    const hasTicketOutcome = typeof data?.turn_outcome === 'string';
    const outcome = hasTicketOutcome ? replayOutcome(data.turn_outcome) : 'unknown';
    const terminalKnown = Boolean(exactTerminalOutcome(run.pendingTerminalOutcome))
      || Boolean(exactTerminalOutcome(run.reconcileOutcome));
    if (outcome === 'running' && terminalKnown) return;
    const hasRunningID = data?.running_turn_id !== undefined && data?.running_turn_id !== null;
    const runningTurnId = hasRunningID
      ? replayTurnID(data.running_turn_id) : run.reconcileResponseRunningTurnId;
    run.reconcileOutcome = outcome;
    run.reconcileRunningTurnId = runningTurnId;
    const rawTicketSeq = Number(data?.stream_sequence);
    const ticketSeq = data?.stream_sequence !== undefined && data?.stream_sequence !== null
      && Number.isFinite(rawTicketSeq) ? Math.max(0, rawTicketSeq) : 0;
    noteForeignRunning(run, runningTurnId);
    processRunEvents(run);
    if (run.finished) return;
    if (proofSerial !== null && (run.proofSerial || 0) !== proofSerial) return;
    if (outcome === 'done' || outcome === 'failed' || outcome === 'stopped') {
      requestAttachmentTerminal(run, outcome, { ticketPending: false, requiredSeq: ticketSeq });
      return;
    }
    if (outcome === 'running' && runningTurnId === run.turnId) {
      run.reconcileProvenRunning = true;
      if (run.acceptedReplay || run.replayed) {
        run.replayPending = false;
        run.stopBlocked = true;
        run.replayed = true;
        run.complete = run.complete && coverageIntact(run.logical);
      }
      if (admitted === run && !run.finished) {
        setPhase(pendingQuestions.size ? 'asking' : 'working');
        renderControls();
        publishRun();
      }
      // A matching settlement without an exact outcome is not proof of
      // completion; keep waiting for the turn's own terminal event or ticket.
      return;
    }
    finishAttachmentUnverified(run);
  }

  async function requestAttachmentProof(run, { requireOutcome = false } = {}) {
    if (!run || run.finished || !isAttachmentRun(run) || !run.turnId || run.proofPending) return;
    run.proofPending = true;
    const serial = (run.proofSerial || 0) + 1;
    run.proofSerial = serial;
    const watching = sessionId;
    const process = streamId;
    const originalSource = eventSource;
    const ticket = requestTicket(
      sessionPath(watching) + '/ticket' + streamQuery({ turnId: run.turnId }),
      { run });
    const result = await ticket.promise;
    const response = result?.response || null;
    const data = result?.data || null;
    const current = () => !disposed && !leaving && !run.finished && admitted === run
      && sessionId === watching && streamId === process && (run.proofSerial || 0) === serial;
    if (!current()) return;
    run.proofPending = false;
    if (response && (response.status === 404 || response.status === 409)) {
      handleEvent({ type: 'exhibit_session_closed' });
      return;
    }
    if (!data?.sse_ticket) {
      pendingProofRun = run;
      reconnectEvents({ quiet: true });
      return;
    }
    reportPrivacy(data);
    reportAttachments(data);
    if (requireOutcome && typeof data.turn_outcome !== 'string') {
      pendingProofRun = run;
      reconnectEvents({ quiet: true });
      return;
    }
    applyAttachmentTicketSnapshot(run, data, serial);
    if ((run.proofSerial || 0) !== serial || run.finished) return;
    if ((!eventSource || eventSource === originalSource) && !disposed && !leaving) {
      closeEvents();
      connectEvents(data.sse_ticket);
    }
    if (pendingProofRun === run) pendingProofRun = null;
  }

  async function reconcileReplayedRun(run, accepted) {
    if (!sessionId || run.finished) return;
    const acceptedTurnId = replayTurnID(accepted?.turn_id);
    const identityMatches = Boolean(acceptedTurnId) && (!run.turnId || run.turnId === acceptedTurnId);
    if (!identityMatches) {
      if (acceptedTurnId && !run.turnId) run.turnId = acceptedTurnId;
      finishUnverifiedReplay(run);
      return;
    }
    run.turnId = acceptedTurnId;
    rememberRunTurn(run, acceptedTurnId);
    run.reconciling = true;
    run.replayPending = true;
    run.stopBlocked = true;
    run.reconcileTicketPending = true;
    processRunEvents(run);

    const responseOutcome = replayOutcome(accepted?.turn_outcome);
    const responseRunningId = replayTurnID(accepted?.running_turn_id);
    run.reconcileResponseOutcome = responseOutcome;
    run.reconcileResponseRunningTurnId = responseRunningId;
    run.reconcileOutcome = responseOutcome;
    run.reconcileRunningTurnId = responseRunningId;
    noteForeignRunning(run, responseRunningId);
    if (responseOutcome === 'unknown') {
      finishUnverifiedReplay(run);
      return;
    }
    if (run.finished) return;
    if (responseOutcome === 'running' && responseRunningId === run.turnId) {
      run.reconcileProvenRunning = true;
      run.replayPending = false;
      run.stopBlocked = true;
      run.replayed = true;
      run.complete = run.complete && coverageIntact(run.logical);
      if (admitted === run) {
        setPhase(pendingQuestions.size ? 'asking' : 'working');
        renderControls();
        publishRun();
      }
    }

    const watching = sessionId;
    const process = streamId;
    const originalSource = eventSource;
    run.proofPending = true;
    const ticket = requestTicket(sessionPath(watching) + '/ticket' + streamQuery({ turnId: acceptedTurnId }),
      { run });
    const result = await ticket.promise;
    run.proofPending = false;
    if (disposed || leaving || run.finished || sessionId !== watching || streamId !== process) return;
    const response = result?.response || null;
    const data = result?.data || null;
    if (response && (response.status === 404 || response.status === 409)) {
      handleEvent({ type: 'exhibit_session_closed' });
      return;
    }
    if (!data?.sse_ticket) {
      if (!run.finished) {
        pendingProofRun = run;
        reconnectEvents({ quiet: true });
      }
      return;
    }
    run.reconcileTicketPending = false;
    reportPrivacy(data);
    reportAttachments(data);
    if (!run.finished) applyAttachmentTicketSnapshot(run, data);
    if ((!eventSource || eventSource === originalSource) && !disposed && !leaving) {
      closeEvents();
      connectEvents(data.sse_ticket);
    }
    if (pendingProofRun === run) pendingProofRun = null;
  }

  function reconnectEvents({ quiet = false } = {}) {
    if (suspended || !sessionId || retryTimer || disposed || leaving) return;
    if (observing) {
      observedSettled = false;
      observedIdlePending = false;
    }
    if (!quiet) noteStreamGap();
    closeEvents();
    const gapProofRun = unresolvedAttachmentRun();
    if (gapProofRun && !pendingProofRun) pendingProofRun = gapProofRun;
    // A watched run is over here once its stream stops coming back: this page
    // may not start it again, and must not delete it either.
    if (observing && ++observerRetries > OBSERVER_RECONNECT_LIMIT) {
      const ended = sessionId;
      endObservation(OBSERVER_LOST);
      reportObservationEnded(ended);
      return;
    }
    const wait = retryMs;
    retryMs = Math.min(retryMs * 2, EVENTS_RETRY_MAX_MS);
    retryTimer = setTimeout(async () => {
      retryTimer = null;
      if (!sessionId) return;
      const watching = sessionId;
      const proofTicketRun = pendingProofRun && admitted === pendingProofRun && !pendingProofRun.finished
        ? pendingProofRun : null;
      // Every exact-turn ticket fetch takes a fresh proof serial. A newer
      // reconnect proof supersedes any older exact-turn proof still in flight,
      // so its late running snapshot cannot overwrite this response.
      let proofPendingSerial = null;
      if (proofTicketRun) {
        proofTicketRun.proofPending = true;
        proofPendingSerial = (proofTicketRun.proofSerial || 0) + 1;
        proofTicketRun.proofSerial = proofPendingSerial;
      }
      const ticket = requestTicket(
        sessionPath(watching) + '/ticket' +
          streamQuery(proofTicketRun ? { turnId: proofTicketRun.turnId } : {}),
        { run: proofTicketRun });
      const result = await ticket.promise;
      if (result?.cancelled || sessionId !== watching || disposed || leaving) return;
      const response = result?.response || null;
      const data = result?.data || null;
      const clearProofPending = () => {
        if (proofTicketRun && proofPendingSerial !== null
            && (proofTicketRun.proofSerial || 0) === proofPendingSerial) {
          proofTicketRun.proofPending = false;
        }
      };
      if (!response || !response.ok) {
        clearProofPending();
        // 404 means the session is gone (closed or reaped), and 409 that the
        // native app now runs the conversation (Exh-uf6a): either way it is
        // no longer this page's, so stop retrying.
        if (response && (response.status === 404 || response.status === 409)) {
          handleEvent({ type: 'exhibit_session_closed' });
          return;
        }
        reconnectEvents();
        return;
      }
      if (!data?.sse_ticket) { clearProofPending(); reconnectEvents(); return; }
      reportPrivacy(data);
      reportAttachments(data);
      const proofRun = pendingProofRun && admitted === pendingProofRun && !pendingProofRun.finished
        ? pendingProofRun : null;
      const proofIsCurrent = Boolean(proofRun)
        && (proofPendingSerial === null
          ? !proofRun.proofPending
          : (proofRun.proofSerial || 0) === proofPendingSerial);
      if (proofIsCurrent && typeof data.turn_outcome === 'string') {
        proofRun.proofPending = false;
        proofRun.reconcileTicketPending = false;
        applyAttachmentTicketSnapshot(proofRun, data, proofPendingSerial);
      } else {
        clearProofPending();
      }
      if (pendingProofRun && (pendingProofRun.finished || admitted !== pendingProofRun)) pendingProofRun = null;
      else if (proofRun && proofIsCurrent) pendingProofRun = null;
      if (observing) readObservedSnapshot(data);
      connectEvents(data.sse_ticket);
      completeObservedReplay();
    }, wait);
  }

  // A pending question belongs after the conversation that led to it. After an
  // observer's reset the replay rebuilds that conversation below the surviving
  // card (the questions module's, kept with any half-written answer), so each
  // replayed event moves the card back to the end.
  function keepQuestionsLast() {
    const list = find('messages');
    const cards = Array.from(list?.querySelectorAll?.('.agent-questions[data-pending="true"]') || []);
    for (const card of cards) {
      if (card.parentNode !== list || list.lastElementChild === card) continue;
      // Moving a node takes focus out of it; an answer being typed keeps its
      // focus and caret.
      const active = document.activeElement;
      const inside = active && card.contains?.(active);
      const start = inside ? active.selectionStart : null;
      const end = inside ? active.selectionEnd : null;
      list.appendChild(card);
      if (inside) {
        active.focus?.({ preventScroll: true });
        if (start != null) active.setSelectionRange?.(start, end);
      }
    }
  }

  // What an observer's transcript is before any of its stream has been read:
  // the settled rows the attachment carried, then what this page is doing.
  function announceThemeMarkup(html) {
    if (typeof html === 'string' && html.includes('data-theme-outcome="saved"')) {
      notifyPage('exhibit:library-look-changed');
    }
  }

  function installObservedTranscript(attached, notice) {
    transcript.clear();
    const html = attached?.transcript_html || '';
    attachmentRows = transcript.installRows(html);
    announceThemeMarkup(html);
    transcript.addNotice(notice);
  }

  // The page's address names the conversation it is sending into, so a reload
  // can attach to the same running process instead of closing it (Exh-f6ok).
  // Only a conversation this page owns is recorded; watching one leaves the
  // address it arrived with.
  function rememberSession(id) {
    const location = window.location;
    if (!location?.href || typeof window.history?.replaceState !== 'function') return;
    let url;
    try { url = new URL(location.href); } catch { return; }
    if (id) {
      url.searchParams.delete('live');
      url.searchParams.delete('conversation');
      url.searchParams.set('saved_session', id);
    } else {
      url.searchParams.delete('saved_session');
    }
    if (url.href !== location.href) window.history.replaceState(window.history.state, '', url);
    remembered = id || null;
  }

  function adoptSession(started) {
    const previous = sessionId;
    sessionId = started.id;
    conversationId = started.id;
    if (previous) uncertainSubmission = null;
    // A new conversation is the one a press made with none was for, so that
    // press carries on; one replacing another conversation starts over.
    if (previous) startPrivacyOver(started.private_state, started.privacy_revision);
    else reportPreparation(started);
    reportAttachments(started, { reset: true });
    beginStream(started);
    if (remembered && remembered !== sessionId) rememberSession(null);
    clearQuestions();
    if (previous) {
      attachmentViews.clear();
      transcript.clear();
      transcript.addNotice(msg("modify.session.thisIsANewConversationThe"));
    }
    document.dispatchEvent(new CustomEvent('exhibit:agent-session-changed',
      { detail: { sessionId, previousSessionId: previous } }));
    connectEvents(started.sse_ticket);
    publishRun();
  }

  // Leaving the observer role, or never entering it: what a watched stream said
  // about its turn is not a fact about the next one.
  function leaveObservation() {
    observing = false;
    reloadedOwn = false;
    observedRunning = false;
    observedSettled = false;
    observedThrough = 0;
    observedIdlePending = false;
    observerRetries = 0;
    if (ui.savedConversation) ui.savedConversation.hidden = true;
  }

  function clearQuestions() {
    pendingQuestions.clear();
    for (const timer of questionPolls.values()) clearTimeout(timer);
    questionPolls.clear();
    savedThemes.clear();
  }

  // Watch a conversation this page did not start (Exh-xj41). Its transcript is
  // whatever the stream replays, which is why the retained backlog has to be
  // rich enough to rebuild a turn; nothing is created, prompted or deleted.
  //
  // A reload of this page's own conversation (Exh-f6ok) attaches the same way,
  // because the turn it left running is still the process's, but the session
  // stays this page's: once that turn has settled the page writes to it again.
  function adoptObserved(id, attached, { reloaded = false } = {}) {
    const previous = sessionId;
    const owned = previous && !observing;
    closeEvents();
    leaveObservation();
    sessionId = id;
    conversationId = id;
    uncertainSubmission = null;
    observing = true;
    reloadedOwn = reloaded;
    startPrivacyOver(attached.private_state, attached.privacy_revision);
    reportAttachments(attached, { reset: true });
    observerEnded = null;
    watchedEnded = null;
    clearQuestions();
    beginStream(attached);
    attachmentViews.clear();
    installObservedTranscript(attached, reloaded ? RELOADED_NOTICE : OBSERVING_NOTICE);
    if (reloaded) rememberSession(id);
    else if (remembered) rememberSession(null);
    document.dispatchEvent(new CustomEvent('exhibit:agent-session-changed',
      { detail: { sessionId, previousSessionId: previous } }));
    releasePrevious(previous, owned);
    readObservedSnapshot(attached);
    renderControls();
    connectEvents(attached.sse_ticket);
    completeObservedReplay();
    publishRun();
  }

  // A reloaded page takes its conversation back once no turn of it is running:
  // its own Stop and Send return, and the session is closed with the page again.
  function reclaimReloaded() {
    if (!observing || !reloadedOwn || !observedSettled || switching || pendingQuestions.size || !eventSource) return false;
    leaveObservation();
    renderControls();
    publishRun();
    return true;
  }

  // Continue a kept conversation in the session the server has just resumed.
  // The transcript is seeded from the server-rendered messages History was
  // showing — the authenticated render of what was persisted — so they are
  // cloned rather than rebuilt, and the new turn appends to them.
  function adoptResumed(started, historyMessages, conversation = null) {
    const previous = sessionId;
    const owned = previous && !observing;
    closeEvents();
    leaveObservation();
    sessionId = started.id;
    conversationId = conversation || started.id;
    uncertainSubmission = null;
    startPrivacyOver(started.private_state, started.privacy_revision);
    reportAttachments(started, { reset: true });
    beginStream(started);
    clearQuestions();
    attachmentViews.clear();
    transcript.clear();
    // The process's own starting transcript is the boundary its replay begins
    // after (Exh-j8wc), so it is what the conversation shows; History's render
    // of the same messages is the fallback when the server sent none.
    if (typeof started.transcript_html === 'string' && started.transcript_html.trim()) {
      attachmentRows = transcript.installRows(started.transcript_html);
      announceThemeMarkup(started.transcript_html);
    } else {
      transcript.seed(historyMessages);
    }
    rememberSession(sessionId);
    document.dispatchEvent(new CustomEvent('exhibit:agent-session-changed',
      { detail: { sessionId, previousSessionId: previous } }));
    releasePrevious(previous, owned);
    renderControls();
    connectEvents(started.sse_ticket);
    setPhase('idle');
    publishRun();
  }

  // One conversation in place of another: a startup this page began for a
  // conversation nobody sent into is no longer needed, and a session this page
  // owned is closed the way the page used to close its own chat when it moved on
  // (Exh-xj41). What this page was only *watching* is somebody else's, and the
  // candidate that was just adopted is the one being continued — neither is ever
  // deleted here.
  function releasePrevious(previous, owned) {
    preparation.discard();
    // A resume can hand back the session this page was already in, so the
    // adopted id itself is never closed.
    if (owned && previous && previous !== sessionId) closeSession(previous);
  }

  // Stop watching, keeping what the transcript has and offering the kept
  // conversation in its place. The session itself is untouched: it belongs to
  // whoever is running it.
  function endObservation(reason) {
    if (!observing || !sessionId) return;
    const ended = sessionId;
    watchedEnded = ended;
    closeEvents();
    if (remembered === ended) rememberSession(null);
    leaveObservation();
    sessionId = null;
    conversationId = null;
    uncertainSubmission = null;
    pendingProofRun = null;
    startPrivacyOver();
    reportAttachments({}, { reset: true });
    clearQuestions();
    document.dispatchEvent(new CustomEvent('exhibit:agent-session-changed',
      { detail: { sessionId: null, previousSessionId: ended } }));
    if (reason) {
      // Nothing more can arrive here, but what was kept of the conversation
      // can still be read, and that is the way on.
      transcript.addNotice(reason);
      if (ui.savedConversation) ui.savedConversation.hidden = false;
    }
    refreshExternalChange();
    setPhase('idle');
    publishRun();
  }

  // Named once per watched conversation, whichever way it ended, so a shell that
  // opens the kept transcript in answer cannot be asked to open it twice. The
  // person's own View saved conversation press is the exception: it is a fresh
  // instruction, and it reaches the shell even after the stream already did.
  function reportObservationEnded(sessionIdToReport, forced = false) {
    const ended = sessionIdToReport || sessionId || watchedEnded;
    if (!ended) return;
    if (!forced && observerEnded === ended) return;
    observerEnded = ended;
    if (typeof onObserverEnded === 'function') onObserverEnded(ended);
  }

  function dropSession(reason) {
    if (!sessionId) return;
    const ended = sessionId;
    closeEvents();
    sessionId = null;
    conversationId = null;
    uncertainSubmission = null;
    pendingProofRun = null;
    startPrivacyOver();
    reportAttachments({}, { reset: true });
    clearQuestions();
    const run = admitted;
    if (run) {
      // The turn may still have committed something; this page cannot know.
      run.complete = false;
      run.outcome = 'unknown';
      finishRun(run);
    }
    if (remembered === ended) rememberSession(null);
    document.dispatchEvent(new CustomEvent('exhibit:agent-session-changed',
      { detail: { sessionId: null, previousSessionId: ended } }));
    if (reason) transcript.addNotice(reason);
    setPhase('idle');
    publishRun();
  }

  function handleEvent(ev, sequence = 0) {
    if (!sessionId) return;
    const echo = ev.type === 'message_end' && ev.message?.role === 'user' ? messageTextOf(ev.message) : null;
    const userText = echo === null ? undefined : matchEcho(echo, ev);
    const record = captureOutcomeEvent(ev);
    observeCapturedEvent(record);
    document.dispatchEvent(new CustomEvent('exhibit:agent-event', { detail: { sessionId, event: ev } }));
    transcript.renderEvent(ev, { userText });
    if (observing) keepQuestionsLast();
    bookkeep(ev, observing && sequence > 0 && sequence <= observedThrough);
    if (admitted && !admitted.finished) admitted.anchor = transcript.anchor() || admitted.anchor;
  }

  // The server echoes the prompt this page sent. Anything else that reaches the
  // conversation while a turn is in flight is somebody's external work, and
  // makes this run unfit for automatic sending or Undo (design §4, §5). After a
  // gap the replay re-delivers earlier turns' prompts too, so an unmatched
  // prompt there is not evidence of anything and is left unattributed.
  //
  // While a retry is being reconciled its exact turn identity comes only from
  // the replay response, never from matching words: another turn can echo the
  // same text. Such echoes are buffered by their own turn id until that id is
  // known, and only the matching id can complete or be attributed to the run.
  function matchEcho(text, ev = null) {
    const run = admitted;
    if (!run || run.finished) return undefined;
    const turn = eventTurnID(ev);
    if (isAttachmentRun(run)) {
      if (!run.turnId || !turn || turn !== run.turnId) return undefined;
      if (run.echoMatched) return undefined;
      if (!carriesSubmittedPrompt(text, run.request.message)) return undefined;
      run.echoMatched = true;
      rememberRunTurn(run, turn);
      return run.display;
    }
    if (run.echoMatched) {
      noteExternalWork();
      return undefined;
    }
    if (!carriesSubmittedPrompt(text, run.request.message)) {
      if (run.complete) noteExternalWork();
      return undefined;
    }
    run.echoMatched = true;
    rememberRunTurn(run, turn);
    return run.display;
  }

  function noteExternalWork() {
    const run = admitted;
    if (!run) return;
    markRunCoverage(run, 'external');
    run.complete = false;
    if (run.externalNoticed) return;
    run.externalNoticed = true;
    if (slot && !slot.held) fillSlot(slot, { held: true, reason: msg("modify.session.anotherRequestReachedThisConversation") });
    transcript.addNotice(msg("modify.session.anotherRequestReachedThisConversationThis"));
  }

  // Watching a live conversation in another tab never volunteers that
  // tab's preview. Check again after the cross-frame round trip, when the
  // person could have stopped the turn or changed their privacy choice.
  async function answerDiagnostics(event) {
    const run = admitted;
    const stream = streamId;
    const since = privacy?.diagnosticsSince?.(event.privacy_revision);
    const current = () => !disposed && !leaving && !suspended && !observing && stream && stream === streamId &&
      run?.echoMatched && admitted === run && run.sessionId === sessionId && !run.finished &&
      coverageIntact(run.logical) &&
      !run.stopRequested && since === privacy.diagnosticsSince(event.privacy_revision);
    if (since == null || !readDiagnostics || !current()) return;
    try {
      // Two tabs can submit identical text. An echo may arrive before the
      // losing tab gets its busy response. Only the accepted page can reply.
      if (!(await run.submission)?.ok || !current()) return;
      const result = await readDiagnostics(since);
      if (!result || !current()) return;
      await apiFetch(sessionPath() + '/diagnostics?' + new URLSearchParams({ stream_id: stream }), {
        method: 'POST', headers: { 'X-Exhibit-State-Channel': result.channel },
        body: JSON.stringify({ request_id: event.request_id, preview: result.preview })
      });
    } catch {
      // The server bounds the wait and reports unavailable. Never retry a
      // read against another document.
    }
  }

  function bookkeep(ev, historical) {
    switch (ev.type) {
      case 'exhibit_attachments':
        reportAttachments(ev);
        break;
      case 'exhibit_attachment_removed':
        applyAttachmentTombstone(ev.attachment_id, null, { fromStream: true });
        break;
      case 'exhibit_diagnostics_requested':
        void answerDiagnostics(ev);
        break;
      case 'agent_start':
        if (admitted && !admitted.finished) {
          if (!isAttachmentRun(admitted) ||
              (admitted.turnId && !(admitted.reconciling && !admitted.reconcileProvenRunning))) {
            setPhase('working');
          }
        }
        // A replayed start is how an observer learns the run is still going.
        else if (observing && !historical) { observedRunning = true; observedSettled = false; setPhase('working'); }
        break;
      case 'agent_end': {
        if (!admitted || admitted.finished || ev.willRetry) break;
        if (isAttachmentRun(admitted)) break;
        // A provider failure before the retry's turn identity is proven cannot
        // belong to it: another turn may have ended. Only attribute it after
        // the exact replay turn is known to be the running turn.
        if (admitted.reconciling && !admitted.reconcileProvenRunning) break;
        const turn = eventTurnID(ev);
        if (turn && admitted.turnId && turn !== admitted.turnId) break;
        // Failed messages may be retried automatically; only the last one counts.
        const message = ev.messages?.findLast?.(item => item.role === 'assistant');
        if (message?.stopReason === 'error') admitted.failure = true;
        break;
      }
      case 'exhibit_stream_gap':
        // Retention dropped events this page never read. The block being
        // streamed may come back whole in what follows, and the run cannot be
        // vouched for: its echo may be among what was lost (design §0.1 item 1).
        transcript.dropOpenAssistant();
        transcript.addNotice(msg("modify.session.someEarlierLiveUpdatesAreNo"));
        markPendingCoverage('gapped');
        if (admitted && !admitted.finished) {
          admitted.complete = false;
          admitted.gapped = true;
          if (isAttachmentRun(admitted)) admitted.authoritativeRefresh = true;
        }
        failPendingCoverage('gapped');
        ensureAttachmentGapProof();
        // What was lost may include a turn's start. A watching page assumes one
        // is running until a settle says otherwise, so a reload never sends
        // into it.
        if (observing && !historical) {
          observedRunning = true;
          observedSettled = false;
          setPhase('working');
        }
        break;
      case 'agent_settled': {
        const run = admitted;
        if (isAttachmentRun(run)) break;
        if (run && !run.finished && (run.echoMatched || run.external || run.gapped || run.replayed)) finishRun(run);
        else if (observing && !historical) noteObservedSettle();
        break;
      }
      case 'exhibit_interaction':
        if (!isAttachmentRun(admitted) && admitted?.echoMatched && ev.kind === 'permission'
            && ev.decisionCommitted && !ev.pending && ev.state !== 'cancelled') {
          admitted.permissionSaved = true;
        }
        handleInteraction(ev);
        // Let the interaction settle and the shell restore its prior surface
        // before the refresh policy decides whether automatic loading is
        // allowed (Use mode must wait for a deliberate Load update).
        if (ev.kind === 'theme' && (ev.state === 'completed' || ev.deliveryPending === true || ev.committed === true)) {
          if (!isAttachmentRun(admitted) && admitted?.echoMatched) admitted.themeSaved = true;
          announceSavedTheme(ev.requestId);
        }
        break;
      case 'exhibit_artifact_saved':
        if (ev.artifactId === artifact) {
          notifyPage('exhibit:artifact-saved');
        }
        if (!isAttachmentRun(admitted) && admitted?.echoMatched && ev.artifactId === artifact) {
          recordVersionSave(admitted, 'artifact_saved', ev.versionCreated !== false);
        }
        break;
      case 'exhibit_widget_saved':
        if (!isAttachmentRun(admitted) && admitted?.echoMatched
            && (!ev.artifactId || ev.artifactId === artifact)) {
          recordVersionSave(admitted, 'widget_saved', ev.versionCreated !== false);
        }
        break;
      case 'exhibit_home_widget_saved':
        if (ev.artifactId === artifact) {
          notifyPage('exhibit:home-widget-saved');
          if (!isAttachmentRun(admitted) && admitted?.echoMatched) {
            recordVersionSave(admitted, 'home_widget_saved', ev.versionCreated !== false);
          }
        }
        break;
      case 'exhibit_state_changed':
        if (!isAttachmentRun(admitted) && admitted?.echoMatched
            && (!ev.artifactId || ev.artifactId === artifact)) {
          admitted.stateChanged = true;
        }
        break;
      case 'exhibit_connection_requested':
        if (ev.artifactId === artifact) {
          if (!historical) revealRequest = ev.requestId;
          notifyPage('exhibit:connection-requested');
        }
        break;
      case 'exhibit_spend_cap':
      case 'extension_error':
        if (admitted && !isAttachmentRun(admitted)) admitted.failure = true;
        break;
      case 'exhibit_session_closed':
        if (observing) {
          const watched = sessionId;
          endObservation(msg("modify.session.thisConversationEndedWhatWasKept"));
          reportObservationEnded(watched);
        } else {
          dropSession(msg("modify.session.thisAgentSessionEndedYourNext"));
        }
        break;
    }
  }

  function readObservedSnapshot(data) {
    if (typeof data.running !== 'boolean') return;
    observedThrough = Math.max(lastSequence, Number(data.stream_sequence) || 0);
    observedRunning = data.running;
    observedSettled = false;
    observedIdlePending = !data.running;
    if (observedRunning) settleQuestionPhase();
  }

  function completeObservedReplay() {
    if (!observing || !observedIdlePending || lastSequence < observedThrough) return;
    observedIdlePending = false;
    markObservedIdle();
  }

  function refreshExternalChange() {
    if (!disposed && !leaving && !suspended) onExternalChange?.();
  }

  // A settle or idle snapshot is a chance to check the head even if retention
  // discarded the save. The outcome service compares against its frame baseline.
  function markObservedIdle() {
    observedRunning = false;
    observedSettled = true;
    settleQuestionPhase();
    refreshExternalChange();
  }

  function noteObservedSettle() {
    markObservedIdle();
    reclaimReloaded();
  }

  // --- Questions and other interactions ------------------------------------

  // Every typed interaction the agent waits on (questions, a private API
  // connector approval) is the run's asking phase; agent-interactions.js mounts
  // its card. Only a question can be answered from the reply box: free text is
  // never an approval (Exh-leka, #317).
  function handleInteraction(ev) {
    const requestId = ev.requestId;
    if (!requestId) return;
    if (!ev.pending || ev.blocking === false) {
      pendingQuestions.delete(requestId);
      stopQuestionPoll(requestId);
      settleQuestionPhase();
      return;
    }
    const existing = pendingQuestions.get(requestId);
    const explicitTurn = eventTurnID(ev);
    const run = admitted && !admitted.finished ? admitted : null;
    const ownerRun = explicitTurn
      ? (run && runOwnsTurn(run, explicitTurn) ? run : null)
      : (existing ? (existing.run === run ? run : existing.run) : run);
    const turnId = explicitTurn || existing?.turnId || knownRunTurnId(ownerRun) || '';
    pendingQuestions.set(requestId, {
      kind: ev.kind || existing?.kind || 'questions',
      turnId,
      run: ownerRun
    });
    if (admitted || observing) setPhase('asking');
    publishRun();
    watchQuestionMount(requestId);
  }

  // After a question settles the run is whatever it was: a turn in flight, an
  // observed turn still going, or nothing.
  function settleQuestionPhase() {
    if (pendingQuestions.size) setPhase('asking');
    else if (admitted || (observing && observedRunning)) setPhase('working');
    else setPhase('idle');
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
      const card = document.getElementById('agent-interaction-' + requestId);
      if (card?.querySelector?.('form')) {
        onQuestionReady?.({ sessionId: watching, requestId,
          focusTarget: '#agent-interaction-' + requestId + (card.querySelector?.('legend') ? ' legend' : '') });
        return;
      }
      const loadError = document.getElementById('interaction-load-error');
      const retry = document.getElementById('interaction-retry');
      if (retry && loadError && !loadError.hidden) {
        onQuestionReady?.({ sessionId: watching, requestId, focusTarget: '#interaction-retry' });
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
    const requestId = [...pendingQuestions].find(([, pending]) => pending.kind === 'questions')?.[0];
    if (!requestId) return { kind: 'rejected', message: msg("modify.session.respondToExhibitSRequestIn") };
    const text = String(entry.draft?.text || '').trim();
    if (!text) return { kind: 'rejected', message: msg("modify.session.typeYourAnswerToTheAgent") };
    const detail = { sessionId, requestId, message: text, images: [], snippets: [] };
    const process = streamId;
    document.dispatchEvent(new CustomEvent('exhibit:question-message', { detail }));
    if (!detail.response) return { kind: 'rejected', message: msg("modify.session.theQuestionIsStillLoadingTry") };
    setPhase('asking');
    publishRun();
    try {
      const accepted = await detail.response;
      if (!accepted) return { kind: 'rejected', message: msg("modify.session.couldNotSendYourAnswerTry") };
      if (!disposed && !leaving && sessionId === detail.sessionId && streamId === process) {
        pendingQuestions.delete(requestId);
        stopQuestionPoll(requestId);
        settleQuestionPhase();
      }
      return { kind: 'accepted' };
    } finally {
      publishRun();
    }
  }

  // --- Public surface -------------------------------------------------------

  async function prepare() {
    if (admissionRefusal() || observing) return false;
    if (sessionId) return true;
    try {
      const started = await preparation.prepare();
      // The toggle shows what the prepared conversation will be held to while
      // it is still the one a send would claim: the default may have changed
      // since the page was drawn.
      if (started && !sessionId && !observing && !disposed) {
        reportPreparation(started);
        reportAttachments(started, { reset: true });
      }
      return !!started && !admissionRefusal();
    } catch (error) {
      if (!admissionRefusal()) reportStartFailure(error);
      return false;
    }
  }

  async function submit(draft, options = {}) {
    const refusal = admissionRefusal();
    if (refusal) return rejectedSwitch(refusal);
    const entry = buildModifyRequest(draft);
    if (!entry.ok) return { kind: 'rejected', message: entry.reason };
    entry.logical = newLogicalState();
    // What the person meant this to run under, as the toggle stood when they sent
    // it; a request that waits in the queue keeps it.
    entry.privacyIntent = privacy?.intended;
    entry.attachmentRevision = Number.isFinite(attachmentRevision) ? attachmentRevision : 0;
    entry.hadActiveAttachments = activeAttachments.length > 0;
    if (entry.request.attachmentIds === undefined) {
      entry.frozenAttachments = activeAttachments.map(summary => ({ ...summary }));
    } else {
      const selected = new Map(normalizeSummaries(entry.request.attachmentSummaries).map(summary => [summary.id, summary]));
      const active = new Map(activeAttachments.map(summary => [summary.id, summary]));
      entry.frozenAttachments = entry.request.attachmentIds.map(id => {
        const summary = selected.get(id) || active.get(id) || { id, name: id, mime_type: '', size: 0 };
        return { ...summary };
      });
    }
    // The reply field's answer to a pending question is deliberate: a plain
    // answer there goes through the question endpoint even while the draft
    // still holds inherited or newly picked files for the next change. A
    // change request carrying its own marks, connection, files or selection
    // is held, and a plain follow-up that would inherit active files waits.
    const explicitChange = Boolean(entry.draft.connectionId || entry.draft.marks?.length
      || entry.request.files?.length || entry.request.attachmentIds !== undefined);
    const changesAttachments = explicitChange || entry.hadActiveAttachments;
    const answerDelivery = options.answer === true && !explicitChange;
    // Watching somebody else's run, the one thing this page may still send is
    // an answer to the agent's own question (Exh-xj41 lead decision 2): the
    // question route is its own and cannot collide with the run. A reload of
    // this page's own conversation with no turn running is not watching: it
    // takes the conversation back here, because a trimmed replay may never
    // deliver the settle that would have done it (Exh-f6ok).
    if (observing && !reclaimReloaded()) {
      if (pendingQuestions.size && (answerDelivery || !changesAttachments)) {
        return answerQuestion(entry);
      }
      return { kind: 'rejected', message: OBSERVING_READ_ONLY };
    }
    // A question is answered, not queued behind. Asking for a change while the
    // agent waits for an answer would answer the question with the request and
    // lose any marks or linked app attached to the draft.
    if (pendingQuestions.size) {
      if (!answerDelivery && changesAttachments) {
        return { kind: 'held', message: ASKING_HELD };
      }
      return answerQuestion(entry);
    }
    if (admitted) {
      if (slot) return { kind: 'rejected', message: msg("modify.session.oneChangeIsAlreadyWaitingRemove") };
      const pending = ensureSubmission(entry);
      if (pending && typeof pending.then === 'function') await pending;
      fillSlot(entry, { held: false });
      return { kind: 'queued' };
    }
    if (slot) return { kind: 'rejected', message: msg("modify.session.changeAlreadyQueued") };
    // A fresh send that could not be admitted leaves its draft in the composer:
    // putting a second copy in the queue row would fork the same request in two
    // places, and the composer's copy is the one the person can edit.
    const pendingSubmission = ensureSubmission(entry);
    if (pendingSubmission && typeof pendingSubmission.then === 'function') await pendingSubmission;
    const result = await admit(entry);
    publishRun();
    return result;
  }

  async function stop() {
    const run = admitted;
    // Stop is the run owner's control; an observer stops nothing, and a
    // retry being reconciled never has a proven turn to abort.
    if (observing || !run || run.finished || run.stopRequested ||
        run.reconciling || run.replayPending || run.stopBlocked) return;
    run.stopRequested = true;
    // A fresh send after Stop is a new intentional submission, never a replay
    // of the stopped one.
    if (run.logical && uncertainSubmission?.logical === run.logical) uncertainSubmission = null;
    if (slot && !slot.held) fillSlot(slot, { held: true, reason: msg("modify.session.youStoppedThisChange") });
    stageLabel = msg("modify.session.stopping");
    publishRun();
    // Still starting, there is nothing to abort: the send sees the Stop
    // before its request leaves.
    if (!sessionId) return;
    const attachmentAbort = Boolean(run.attachmentAware && run.submissionId);
    const abortPath = attachmentAbort
      ? sessionPath() + '/abort?' + new URLSearchParams({ stream_id: run.streamId || streamId || '' })
      : sessionPath() + '/abort';
    const abortOptions = attachmentAbort
      ? { method: 'POST', headers: { 'X-Exhibit-Submission-ID': run.submissionId } }
      : { method: 'POST' };
    try {
      const response = await apiFetch(abortPath, abortOptions);
      // A scoped abort that does not match a live submission cancels nothing;
      // never fall back to a session-wide abort that could hit another turn.
      if (attachmentAbort && response && !response.ok && !disposed && !leaving && admitted === run) {
        transcript.addError(msg("modify.session.couldNotReachTheAgentTo"));
      }
    } catch {
      if (!disposed && !leaving && admitted === run) {
        transcript.addError(msg("modify.session.couldNotReachTheAgentTo"));
      }
    }
  }

  // --- Reading somebody else's conversation (Exh-xj41) ----------------------

  function artifactPath() {
    return '/api/artifacts/' + encodeURIComponent(artifact);
  }

  function readVersionSeq() {
    return apiFetch(artifactPath(), { headers: { Accept: 'application/json' } })
      .then(response => response?.ok ? response.json() : null)
      .then(body => typeof body?.version_seq === 'number' ? body.version_seq : null)
      .catch(() => null);
  }

  // Watch the session the detail page validated for this owner and artifact
  // (Exh-xj41). A ticket is the whole attachment: this path creates no session
  // and deletes none, so introducing this tab to the run cannot change it.
  async function attachExisting(id, { reloaded = false } = {}) {
    const target = String(id || '').trim();
    if (disposed || leaving || suspended) return cancelledSwitch();
    if (!target) return { kind: 'missing' };
    if (switching) return rejectedSwitch(SWITCH_PENDING);
    // A conversation this page is already in needs no attachment.
    if (target === sessionId) return { kind: 'attached' };
    if (sessionId || admitted || slot) {
      return { kind: 'rejected', message: msg("modify.session.thisPageIsAlreadyInA") };
    }
    // A startup this page began for a conversation nobody sent into is not
    // needed once the person is watching somebody else's.
    const readingHistory = root?.dataset?.modifyReadingHistory === 'true';
    const change = beginSwitch(() => readingHistory === (root?.dataset?.modifyReadingHistory === 'true'));
    preparation.discard();
    privacy?.hold();
    const timeout = setTimeout(() => change.controller.abort(), TICKET_REFRESH_TIMEOUT_MS);
    try {
      const response = await apiFetch(sessionPath(target) + '/ticket',
        { method: 'POST', signal: change.controller.signal }).catch(() => null);
      const attached = response?.ok ? await response.json().catch(() => ({})) : null;
      if (!switchIsCurrent(change)) return cancelledSwitch();
      if (attached?.sse_ticket) {
        adoptObserved(target, attached, { reloaded });
        if (reloaded) restoreConnectionDraft(target);
        return { kind: 'attached' };
      }
      // The caller falls back to what was kept of the conversation.
      refreshExternalChange();
      if (!response || response.status === 404) return { kind: 'missing' };
      return rejectedSwitch(msg("modify.session.couldNotOpenThatConversation"));
    } finally {
      clearTimeout(timeout);
      privacy?.release();
      finishSwitch(change);
    }
  }

  function rejectedSwitch(message) {
    return { kind: 'rejected', message };
  }

  function cancelledSwitch() {
    return { ...rejectedSwitch(msg("modify.session.theConversationSwitchWasCancelled")), cancelled: true };
  }

  function beginSwitch(isCurrent) {
    switching = { isCurrent, controller: new AbortController() };
    renderControls();
    return switching;
  }

  function switchIsCurrent(change) {
    return switching === change && !change.cancelled && !disposed && !leaving && !suspended
      && pendingQuestions.size === 0 && change.isCurrent?.() !== false;
  }

  // The page is leaving: the switch must not land, nor hold the page up if it
  // comes back.
  function cancelSwitch() {
    if (!switching) return;
    switching.cancelled = true;
    switching.controller.abort();
  }

  function finishSwitch(change) {
    if (switching !== change) return;
    switching = null;
    if (!disposed && !leaving) renderControls();
  }

  // Continue a kept conversation (Exh-xj41): History has chosen one, maybe with
  // a version to restore first. Switching is serialized against everything this
  // page has in flight, because a new conversation and an old turn cannot share
  // one artifact.
  async function resume(request = {}) {
    const { conversationId, rollbackTo, expectedHead, historyMessages, isCurrent } = request;
    if (disposed || leaving || suspended) return cancelledSwitch();
    if (switching) return rejectedSwitch(SWITCH_PENDING);
    // A waiting change is the more specific obstruction, so it is named first.
    if (slot) return rejectedSwitch(SLOT_BUSY);
    if (admitted) return rejectedSwitch(SWITCH_BUSY);
    if (pendingQuestions.size) return rejectedSwitch(ASKING_BUSY);
    const target = String(conversationId || '').trim();
    if (!target) return rejectedSwitch(msg("modify.session.thatConversationCouldNotBeFound"));
    // Versions start at 1; the History card spells "no rollback" as 0, so only
    // a positive sequence is a version to restore.
    const rollback = Number.isInteger(rollbackTo) && rollbackTo > 0 ? rollbackTo : null;

    const readingHistory = root?.dataset?.modifyReadingHistory === 'true';
    const change = beginSwitch(() => historyMessages?.isConnected !== false && isCurrent?.() !== false
      && (!readingHistory || root?.dataset?.modifyReadingHistory === 'true'));
    try {
      if (!switchIsCurrent(change)) return cancelledSwitch();
      // This page's own conversation: continue it where it is, restoring a
      // version first if History asked for one. A handed-off live session only
      // becomes writable once its stream shows the turn settled; until then the
      // tab that started it still owns the run.
      if (target === sessionId) {
        if (observing && (!observedSettled || (rollback !== null && !reloadedOwn))) return rejectedSwitch(SHARED_BUSY);
        if (rollback !== null) {
          const currentStream = streamId;
          const refused = await restoreFirst(change, rollback, expectedHead, async () =>
            (!currentStream || await idleTicket(target, currentStream))
              && target === sessionId && streamId === currentStream);
          if (refused) return refused;
          if (!switchIsCurrent(change) || target !== sessionId) return cancelledSwitch();
        }
        if (observing) {
          leaveObservation();
          renderControls();
          publishRun();
        }
        rememberSession(sessionId);
        restoreConnectionDraft(target);
        return { kind: 'continued' };
      }

      // The candidate comes first: a missing key or a failed startup must not
      // leave a restored artifact with no conversation to continue it in.
      let response = null;
      try {
        response = await apiFetch('/api/agent/sessions', { method: 'POST',
          body: JSON.stringify({ artifact_id: artifact, resume_session_id: target }) });
      } catch {
        if (!switchIsCurrent(change)) return cancelledSwitch();
        return { kind: 'uncertain', message: CREATE_UNCERTAIN };
      }
      const candidate = await response.json().catch(() => ({}));
      if (!switchIsCurrent(change)) return cancelledSwitch();
      if (!response.ok) return rejectedSwitch(candidate.error || msg("modify.session.couldNotContinueThatConversation"));
      const candidateStream = candidate.stream_id;
      const preparedHere = candidate.id === target && candidateStream
        && preparedCandidates.get(target) === candidateStream
        && candidate.prepared === true && candidate.running === false;
      if (response.status === 200 && !preparedHere) {
        if (rollback !== null) return rejectedSwitch(SHARED_BUSY);
        if (!candidate.sse_ticket) return rejectedSwitch(msg("modify.session.couldNotOpenThatConversation"));
        adoptObserved(candidate.id || target, candidate);
        return { kind: 'observing', message: SHARED_BUSY };
      }
      if (!candidate.id || !candidate.sse_ticket) return rejectedSwitch(msg("modify.session.couldNotContinueThatConversation"));
      if (response.status === 201 && candidate.id === target && candidateStream
        && candidate.prepared === true && candidate.running === false) {
        preparedCandidates.set(target, candidateStream);
      }

      const candidateTicket = () => candidateStream
        ? idleTicket(candidate.id, candidateStream, { prepared: true })
        : candidate.sse_ticket;
      if (rollback !== null) {
        const refused = await restoreFirst(change, rollback, expectedHead, candidateTicket);
        if (refused) return refused;
      }
      if (!switchIsCurrent(change)) return cancelledSwitch();
      const ticket = await candidateTicket();
      if (!switchIsCurrent(change)) return cancelledSwitch();
      if (!ticket) {
        return rejectedSwitch(rollback === null ? SHARED_BUSY
          : msg("modify.session.theVersionWasRestoredButThe"));
      }
      preparedCandidates.delete(target);
      adoptResumed({ ...candidate, sse_ticket: ticket }, historyMessages, target);
      restoreConnectionDraft(target);
      return { kind: 'continued' };
    } finally {
      finishSwitch(change);
    }
  }

  async function idleTicket(id, process, { prepared = false } = {}) {
    const query = new URLSearchParams({ stream_id: process, since: '0' });
    try {
      const response = await apiFetch(sessionPath(id) + '/ticket?' + query, { method: 'POST' });
      const state = response.ok ? await response.json() : null;
      if (state?.stream_id === process && state.running === false && (!prepared || state.prepared === true)) {
        return state.sse_ticket;
      }
    } catch {
      // The lease could have expired or this tab could be offline.
    }
    return null;
  }

  // Restore the version History chose, or say why not. Returns a refusal in the
  // caller's result shape, or null once the artifact is at the chosen version.
  // The candidate session stays alive either way: it is a resumable conversation
  // another tab may already have attached to, so it is never deleted here.
  async function restoreFirst(change, seq, expectedHead, isIdle) {
    if (Number.isFinite(expectedHead)) {
      const head = await readVersionSeq();
      if (!switchIsCurrent(change)) return cancelledSwitch();
      if (head === null) return rejectedSwitch(msg("modify.session.checkLatestFailed"));
      if (head !== expectedHead) return { kind: 'stale', message: STALE_CHOICE };
    }
    const idle = await isIdle();
    if (!switchIsCurrent(change)) return cancelledSwitch();
    if (!idle) return rejectedSwitch(SHARED_BUSY);
    let response = null;
    try {
      response = await apiFetch(artifactPath() + '/versions/' + seq + '/restore', { method: 'POST' });
    } catch {
      // The answer was lost, so the head may or may not have moved. The frame is
      // caught up from the head the server actually has — the outcome service
      // re-reads the version before it touches the artifact (Exh-xj41) — and the
      // restore itself is never repeated here.
      refreshExternalChange();
      return switchIsCurrent(change) ? { kind: 'uncertain', message: RESTORE_UNCERTAIN } : cancelledSwitch();
    }
    if (response.ok) {
      refreshExternalChange();
      return null;
    }
    if (response.status === 409) {
      // The only benign conflict: the artifact is already where it was going,
      // which makes the choice a no-op rather than a failure.
      const conflict = await response.json().catch(() => ({}));
      if (conflict.code === 'already_current') {
        refreshExternalChange();
        return null;
      }
    }
    if (!switchIsCurrent(change)) return cancelledSwitch();
    return rejectedSwitch(msg("modify.session.restoreFailed", { version: seq }));
  }

  // --- Wiring ---------------------------------------------------------------

  function listen(target, type, handler) {
    if (!target?.addEventListener) return;
    target.addEventListener(type, handler);
    listeners.push(() => target.removeEventListener(type, handler));
  }

  // Keep the listener on the stable slot. Only a new agent suggestion should
  // scroll into view, never each refresh of the surrounding conversation.
  let revealRequest = null;
  function revealConnection() {
    if (!revealRequest) return;
    const row = Array.from(ui.connections.querySelectorAll('[data-connection-request]'))
      .find(item => item.dataset.connectionRequest === revealRequest);
    revealRequest = null;
    if (!row) return;
    onConnectionReady?.();
    row.scrollIntoView({ block: 'nearest' });
  }

  // If the live process expired during sign-in, History can still resume
  // the saved transcript. Both paths restore text only after attachment.
  function restoreConnectionDraft(id) {
    const saved = returningConnectionChat(artifact, id);
    if (!saved) return;
    // Continuing a transcript may give it a new session ID. Keep the earlier
    // reply available in that session even if the review marker later expires.
    earlierReply = { sessionId, handoff: saved.handoff, text: saved.draft };
    tryEarlierReply();
  }

  function tryEarlierReply() {
    if (!earlierReply || earlierReply.sessionId !== sessionId) return;
    const { text, handoff } = earlierReply;
    if (text && !onRestoreDraft?.({ text, marks: [] })) {
      ui.returnMessage.textContent = msg('modify.session.earlierReplySaved');
      ui.returnDraft.hidden = false;
      return;
    }
    earlierReply = null;
    ui.returnDraft.hidden = true;
    finishConnectionReview(artifact, handoff);
  }

  function confirmReview() {
    const losses = [];
    if (hasConnection?.()) losses.push(msg('modify.session.lossAttachment'));
    if (slot) losses.push(msg('modify.session.lossQueued'));
    if (find('modify-notes')?.hidden === false) losses.push(msg('modify.session.lossMarks'));
    if (hasDraftAttachments?.()) losses.push(msg('modify.session.lossFiles'));
    if (earlierReply) losses.push(msg('modify.session.lossEarlierReply'));
    if (!losses.length) return true;
    return window.confirm(msg('modify.session.confirmReview', { losses: formatList(losses) }));
  }

  function reviewConnection(event) {
    const review = event.target.closest('a');
    if (!review) return;
    const row = review.closest('[data-connection-request]');
    if (!row || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    // Only plain text can survive leaving this live preview. Never discard
    // a queued change, a mark, or a draft we couldn't save without asking.
    const draft = find('modify-request')?.value || '';
    if (!confirmReview()) {
      event.preventDefault();
      return;
    }
    const ownSession = remembered === sessionId ? sessionId : null;
    departingReview = rememberConnectionChat(artifact, row.dataset.provider, ownSession, draft);
    if (departingReview) {
      const destination = new URL(review.href);
      destination.searchParams.set('handoff', departingReview);
      review.href = destination.href;
    } else if (draft && !window.confirm(msg('modify.session.confirmUnsent'))) {
      event.preventDefault();
    }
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
          frameGeneration: null, frameVersionSeq: null }, { answer: true });
        if (disposed || leaving) return;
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
      if (event.key !== 'Enter' || event.shiftKey || event.isComposing || event.keyCode === 229) return;
      event.preventDefault?.();
      return send();
    });
    const button = form.querySelector('button[type="submit"], [data-modify-reply-send]');
    listen(button, 'click', event => { event.preventDefault?.(); return send(); });
  }

  function wireQueue() {
    listen(ui.queueRemove, 'click', () => {
      if (!slot || observing || admittingEntry) return;
      const removed = slot;
      releaseSlot();
      releaseSlotMarks(removed.draft);
      publishRun();
    });
    listen(ui.queueRestore, 'click', () => {
      if (!slot || observing || admittingEntry) return;
      const entry = slot;
      const restored = typeof onRestoreDraft === 'function' ? onRestoreDraft(draftForReview(entry)) : undefined;
      if (restored === false) {
        if (ui.queueStatus) ui.queueStatus.textContent = msg("modify.session.finishOrClearTheDraftIn");
        return;
      }
      releaseSlot();
      publishRun();
    });
    listen(ui.queueSend, 'click', async () => {
      if (!slot || slot.attachmentReview || admitted || observing || admissionRefusal() || admittingEntry) return;
      // Sending it again is sending it now, under the toggle as it stands.
      slot.privacyIntent = privacy?.intended;
      await admitSlot(slot);
    });
  }

  function onPageHide(event) {
    cancelSwitch();
    if (event?.persisted) {
      // The same document can come back from the back-forward cache with its
      // transcript and open turn (Exh-yxlw): keep the session and the cursor,
      // so the replay continues those rows.
      suspended = true;
      closeEvents();
      return;
    }
    leaving = true;
    cancelPromptRequests();
    closeEvents();
    clearQuestions();
    if (slot) releaseAttachmentFiles(slot.draft?.files);
    preparation.discard();
    // An unclaimed startup is closed, and so is a session nothing was sent
    // into. One the address names is left to the server's turn, idle and
    // capacity limits, because a pagehide is also a reload and the reload
    // attaches to it again (Exh-f6ok). A session this page only watched is
    // somebody else's to close.
    const kept = !event?.disposing && remembered && remembered === sessionId;
    if (!observing && !kept) closeSession(sessionId);
  }

  function onPageShow(event) {
    leaving = false;
    suspended = false;
    if (!event?.persisted) return;
    // Browser Back restores this document and its live draft together.
    // Retire only the copy left by this particular review.
    finishConnectionReview(artifact, departingReview);
    departingReview = null;
    notifyPage('exhibit:connections-changed');
    if (!sessionId) return;
    retryMs = EVENTS_RETRY_MS;
    reconnectEvents({ quiet: true });
  }

  // The person asking for the kept conversation: stop watching and name the
  // session once, so the shell can open its transcript.
  function onViewSavedConversation(event) {
    event?.preventDefault?.();
    if (switching) return;
    const ended = sessionId || watchedEnded;
    if (!ended) return;
    endObservation('');
    watchedEnded = ended;
    if (ui.savedConversation) ui.savedConversation.hidden = true;
    reportObservationEnded(ended, true);
  }

  listen(ui.returnRestore, 'click', tryEarlierReply);
  listen(ui.connections, 'click', reviewConnection);
  listen(ui.connections, 'connections:dismissed', () => {
    if (!leaving && document.activeElement === document.body) ui.reply?.querySelector('textarea')?.focus();
  });
  listen(ui.connections, 'htmx:after:swap', revealConnection);
  listen(ui.stop, 'click', event => { event.preventDefault?.(); return stop(); });
  listen(ui.savedConversation, 'click', onViewSavedConversation);
  listen(document, 'exhibit:interaction-resolved', onQuestionResolved);
  listen(document.body, 'exhibit:library-look-changed', rememberThemeSaved);
  listen(window, 'pagehide', onPageHide);
  listen(window, 'pageshow', onPageShow);
  wireReply();
  wireQueue();
  renderControls();
  renderSlot();

  function dispose() {
    if (disposed) return;
    onPageHide({ disposing: true });
    disposed = true;
    clearRunCoverageTimer(admitted);
    for (const remove of listeners) remove();
    listeners.length = 0;
    for (const { controller, timeout } of privacyRequests) {
      clearTimeout(timeout);
      controller.abort();
    }
    privacyRequests.clear();
    if (slot) releaseAttachmentFiles(slot.draft?.files);
    attachmentViews.dispose();
    transcript.dispose();
  }

  function markSlotAttachmentRemoved(attachmentId) {
    if (!slot) return false;
    let changed = false;
    const mark = summary => {
      if (!summary || summary.id !== attachmentId || summary.unavailable) return summary;
      changed = true;
      return { ...summary, unavailable: true };
    };
    const markList = list => Array.isArray(list) ? list.map(mark) : list;
    if (Array.isArray(slot.frozenAttachments)) slot.frozenAttachments = markList(slot.frozenAttachments);
    if (slot.draft && Array.isArray(slot.draft.attachmentSummaries)) {
      slot.draft = { ...slot.draft, attachmentSummaries: markList(slot.draft.attachmentSummaries) };
    }
    if (slot.request && Array.isArray(slot.request.attachmentSummaries)) {
      slot.request = { ...slot.request, attachmentSummaries: markList(slot.request.attachmentSummaries) };
    }
    return changed;
  }

  function holdSlotForAttachmentRemoval() {
    if (!slot) return;
    if (!slot.held || !slot.attachmentReview || slot.reason !== ATTACHMENTS_CHANGED) {
      fillSlot(slot, { held: true, reason: ATTACHMENTS_CHANGED, review: true });
    }
  }

  function applyAttachmentTombstone(attachmentId, state = null, { fromStream = false } = {}) {
    const id = String(attachmentId || '');
    if (!id) return;
    attachmentViews.markUnavailable(find('messages'), id);
    const hasState = Array.isArray(state?.attachments)
      || Number.isFinite(Number(state?.attachment_revision));
    if (hasState) reportAttachments(state);
    let activeChanged = false;
    activeAttachments = activeAttachments.map(summary => {
      if (summary.id !== id || summary.unavailable) return summary;
      activeChanged = true;
      return { ...summary, unavailable: true };
    });
    const slotChanged = markSlotAttachmentRemoved(id);
    if (activeChanged || slotChanged) {
      holdSlotForAttachmentRemoval();
      publishAttachments();
    }
    if (fromStream && typeof document !== 'undefined' && typeof CustomEvent === 'function') {
      document.dispatchEvent(new CustomEvent('exhibit:attachment-removed', {
        detail: { artifactId: artifact, sessionId, attachmentId: id, fromStream: true, state: attachmentsState() }
      }));
    }
  }

  function wireAttachments() {
    const list = find('messages');
    listen(list, 'click', event => attachmentViews.handleClick(event, {
      sessionId,
      root: list,
      onUse: summary => {
        if (typeof onReuseAttachments === 'function') onReuseAttachments([summary]);
      },
      onError: message => transcript.addError(message)
    }));
    listen(document, 'exhibit:attachment-removed', event => {
      const detail = event?.detail || {};
      if (detail.artifactId !== artifact) return;
      if (detail.sessionId && detail.sessionId !== conversationId && detail.sessionId !== sessionId) return;
      applyAttachmentTombstone(detail.attachmentId, detail.state || null);
    });
  }

  wireAttachments();
  publishRun();
  return {
    prepare, submit, attachExisting, resume, setPrivate, dispose,
    attachmentsState, currentConversationId: () => conversationId
  };
}
