import { modalFor } from './modal.js';
import { apiFetch, apiStateFetch, apiStateStream } from './api-module.js';
import { watchStateChanges } from './state-feed.js';
import { networkPrompt } from './network-prompt.js';
import { refreshPreview } from './preview-refresh.js';
import { connectInferenceHost } from './inference-host.js';
import { formatList, msg, msgFragment } from './messages.js';
/* Artifact detail (viewer) page script. Served from the app origin at
 * /assets/gallery/detail.js. The page's inline bootstrap <script> defines the
 * per-request globals this file reads (and reassigns) before it loads:
 *   TOKEN / READ_ONLY  - this visitor's API credential, decided server-side
 *                        per request (av-5imk); spent via api.js's apiFetch
 *   STATE_WRITABLE     - whether this visitor may write the artifact's saved
 *                        data. Not READ_ONLY inverted: a granted recipient is
 *                        both read-only and state-writable (av-v991)
 *   SHARED_STATE       - the artifact's share_state_mode is 'shared', so every
 *                        viewer is on the owner's rows and somebody else may be
 *                        writing them while this page is open
 *   ID                 - the artifact id
 *   SOURCE_URL         - source URL for URL-ingested artifacts ('' otherwise;
 *                        the Update-from-source button only renders when set)
 *   OPEN_URL           - the app-origin route that mints a fresh render token
 *                        and redirects to it: the "Open in new tab" destination,
 *                        where capture devices and location actually work
 *                        (av-mv3k, av-f446)
 *   downloadsApproved  - persisted first-use download approval (mutable)
 *   clipboardApproved  - persisted first-use clipboard approval (mutable)
 *   linksApproved      - persisted first-use external-link approval (mutable)
 *   cameraApproved     - persisted first-use camera approval (mutable)
 *   microphoneApproved - persisted first-use microphone approval (mutable)
 *   geolocationApproved - persisted first-use location approval (mutable)
 */

// Historical version frames share some bridge attributes with the live frame.
function liveArtifactFrame() {
  return document.getElementById('live-artifact-frame');
}

// A frame navigation invalidates requests even though WindowProxy identity is
// retained by the browser. Replies must belong to the document that asked.
let previewGeneration = 0;
const pendingActionDiscoveries = new Set();
function invalidatePreview() {
  previewGeneration++;
  // Discovery is read-only. Once a POST starts only the server can tell
  // the form whether the action committed.
  for (const cancel of pendingActionDiscoveries) cancel();
  pendingActionDiscoveries.clear();
  stateRead?.abort();
  pendingStateResyncRequest = 0;
}
document.addEventListener('jigsmith:preview-replacing', invalidatePreview);
liveArtifactFrame()?.addEventListener('load', () => {
  invalidatePreview();
  document.dispatchEvent(new CustomEvent('jigsmith:preview-reloaded'));
  // A write can commit after the document was rendered and before its shim was
  // listening, and a change notice for it would have gone unanswered. One
  // resync once the shim is listening closes that window.
  resyncState();
  stateDocumentMayHaveChanged();
});
function currentPreviewRequest(request) {
  return request?.frame === liveArtifactFrame() && request.generation === previewGeneration;
}

// Retire permission prompts before a host-initiated replacement can stall.
// A navigation inside the frame itself gives us only the load event.
function onPreviewReset(reset) {
  document.addEventListener('jigsmith:preview-replacing', reset);
  document.addEventListener('jigsmith:preview-reloaded', reset);
}

// Whether this visitor may grant this artifact anything (av-awr4).
//
// Five first-use prompts on this page write per-artifact authority — downloads,
// clipboard, external links, the camera/microphone gate and the location gate,
// all through PATCH /api/artifacts/:id — and a sixth, the network prompt,
// through POST …/origins. Every one of them is the owner's decision to make, enforced by
// owner-scoped queries that have always refused anybody else. So a recipient
// who was offered them would click Allow and watch nothing happen, and would
// reasonably conclude the tool is broken rather than that it is not theirs.
//
// The answer is not to prompt: the artifact's request is settled the way a
// denial has always settled it, so the artifact sees the failure it already
// knows how to handle and nothing hangs. What the visitor is told about is the
// one case where silence would leave a tool visibly doing nothing with no
// reason anywhere — a blocked origin, which explainBlockedOrigin below turns
// into a sentence.
//
// READ_ONLY is the server's word for it, narrowed per artifact by
// pageCredentials.forArtifactOwnedBy. Reading it here rather than a flag of
// this script's own is what keeps "what the page offers" and "what the page may
// send" one decision: api.js refuses the same writes locally off the same
// value, so a prompt that slipped through this gate would still send nothing.
function mayApprove() {
  return !(typeof READ_ONLY === 'boolean' && READ_ONLY);
}

// State bridge: the artifact runs in a sandboxed (opaque-origin) iframe and
// cannot call the API itself. Its storage shim posts state writes here; we
// forward them same-origin with the auth token. Validate the message shape and
// that it truly came from our artifact frame (e.origin is 'null' when sandboxed,
// so identity is established by the source window, not the origin string).
//
// These go through apiStateFetch rather than apiFetch, and that is the one
// difference av-v991 makes here. A recipient's page is READ_ONLY — the artifact
// is not theirs to change — but the data it saves while they use it is theirs,
// so the state write is the single exception carved out of that flag, gated on
// STATE_WRITABLE and refused again by the server. Before it, a granted tool
// booted with the state it had and lost everything typed into it afterwards.
//
// Preserve write order. Each original value assumes that the preceding
// local write succeeded. A conflict stops the chain and leaves the actual
// frame, including any unsubmitted input, alone until the user reloads.
//
// Only the server's refusal (a 4xx: the data changed elsewhere, a new version,
// changed access, a session that has ended) is a conflict. A dropped
// connection, a server error or an attempt with no answer in time says nothing
// about the data, and a phone loses requests routinely as the app is put away
// and reopened (Exh-3qkq). That write is sent again with the writes behind it
// waiting. Each attempt carries the same name for the edit, so the server can
// tell a repeat of an edit it already saved from a new one, and goes as the
// user who made the edit or not at all. The server keeps those names for a
// week, so a write still unsaved after a day is held instead of sent again:
// past that, a device whose clock was set back could no longer tell whether
// it saved. Only a write that names what it replaces is sent again; repeating
// one that does not could undo a later change.
//
// A write is the person's edit, not the document's, so it goes out in order
// however the frame changes meanwhile, and the server refuses one that a new
// version or a changed policy has made stale. The shim names its document on
// every write, and a refusal drops the rest of that document's writes, which
// assumed it saved. It holds the frame while that document is on screen,
// which only the host can say: the frame's load event comes after the writes
// a document makes while it starts, and the document is the artifact's own
// code. So as each document starts, after each load, and once at startup, the
// host asks the frame for its document's name, and only that answer, or
// replacing the frame, changes the document on screen. A refusal that needs the person signed in again
// (a 401) is lifted by reloading the page, not the frame. So is the hold for
// a write that names no document: the server was rolled back under an open
// page, and its older shim cannot take part in any of this.
const STATE_WRITE_ATTEMPT_MS = 15000;
const STATE_WRITE_RETRY_MS = 1000;
const STATE_WRITE_RETRY_MAX_MS = 15000;
const STATE_WRITE_RETRY_FOR_MS = 24 * 60 * 60 * 1000;
// A write that has waited this long, queued or sent, says so, so closing the
// page is not a silent loss.
const STATE_WRITE_NOTICE_MS = 3000;
// How long the frame has to say which document it shows after a refusal the
// host cannot place, before the edits are held as if they were on screen.
const STATE_DOCUMENT_ANSWER_MS = 15000;
let pendingStateWrites = 0;
let overdueStateWrites = 0;
let stateWriteGeneration = 0;
let stateWriteTail = null;
let stateWriteBlocked = false;
let liveStateDocument = null;
let pendingStateDocumentCheck = 0;
let nextStateDocumentCheck = 0;
// A refusal for a document the host has not confirmed is on screen, or not
// since the frame last loaded. The frame may have navigated itself since the
// last check answered, so the document may be the one held, until the next
// answer says. The frame has STATE_DOCUMENT_ANSWER_MS from the first such
// refusal to answer. A load while edits are held is the same: the document
// held may be gone.
let stateRefusalUnplaced = false;
let stateRefusalTimedOut = false;
let stateRefusalTimer = null;
// Each refused document, and whether only reloading the page lifts its hold.
const refusedStateDocuments = new Map();

const stateBanner = document.getElementById('state-changed-banner');
const stateMessage = stateBanner?.querySelector('.banner-body span');
const stateChangedText = stateMessage?.textContent;
let stateReload = document.getElementById('state-changed-reload');
const stateReloadText = document.getElementById('state-changed-reload-label')?.textContent;
// What a click on the banner's button does: null while a refusal, or a load
// under a hold, awaits the frame's answer, { page: true } to reload the page, or { doc } to replace the
// frame while it shows that document, held or not; `held` counts the refused
// documents. Kept while that stays the same, and
// replaced, with the button itself, when it changes.
let stateReloadOffer = { doc: null, held: 0 };
// When it was made, on the clock events are stamped with.
let stateReloadOfferedAt = 0;
// The Space press under way: the offer it began under, and when.
let stateReloadSpacePress = null;
let stateReloadAfterSaves = null;

function stateDocumentName(value) {
  return typeof value === 'string' && value.length > 0 && value.length <= 64 ? value : null;
}

function holdLocalEdits(doc, signedOut = false) {
  if (!refusedStateDocuments.has(doc)) refusedStateDocuments.set(doc, signedOut);
  if (doc === liveStateDocument && !pendingStateDocumentCheck) return showHeldEdits();
  if (!stateRefusalTimedOut) return awaitStateDocument();
  // The frame had its time to answer, so the page reload stays offered.
  checkStateDocument();
  offerStateReload();
}

// Asks the frame which document it shows, offering no reload until it says.
// A frame that never answers (one that navigated to a page without the shim)
// may still show refused edits. Only the person can decide to reload past
// them, and only the whole page can be reloaded then.
function awaitStateDocument() {
  checkStateDocument();
  if (!stateRefusalUnplaced || stateRefusalTimedOut) {
    stateRefusalUnplaced = true;
    stateRefusalTimedOut = false;
    stateRefusalTimer = setTimeout(() => {
      stateRefusalTimedOut = true;
      showHeldEdits();
    }, STATE_DOCUMENT_ANSWER_MS);
  }
  offerStateReload();
}

function placeStateRefusals() {
  stateRefusalUnplaced = false;
  stateRefusalTimedOut = false;
  clearTimeout(stateRefusalTimer);
  offerStateReload();
}

// A session that ended, or Clerk that stalled, refuses the frame's reload too,
// and a frame that cannot say which document it shows cannot be told what to
// keep; only reloading the page helps.
function heldEditsNeedPageReload() {
  return stateRefusalUnplaced || Boolean(refusedStateDocuments.get(liveStateDocument));
}

// The banner's button says which reload its click will do, and is
// aria-disabled while the host awaits the frame's answer.
function offerStateReload() {
  const held = refusedStateDocuments.size;
  let offer = null;
  if (!stateRefusalUnplaced || stateRefusalTimedOut) {
    offer = stateWriteBlocked && heldEditsNeedPageReload() ? { page: true, held }
      : { doc: liveStateDocument, held };
  }
  const same = offer && stateReloadOffer ? offer.page === stateReloadOffer.page &&
    offer.doc === stateReloadOffer.doc && offer.held === stateReloadOffer.held : offer === stateReloadOffer;
  if (same) return;
  stateReloadOffer = offer;
  stateReloadOfferedAt = performance.now();
  replaceStateReload();
}

function showHeldEdits() {
  stateWriteBlocked = true;
  stateResyncQueued = false;
  offerStateReload();
  if (stateBanner) stateBanner.hidden = false;
  if (stateMessage) stateMessage.textContent = msg('detail.state.heldEdits');
}

function releaseLocalEdits() {
  if (!stateWriteBlocked) return false;
  stateWriteBlocked = false;
  if (stateBanner) stateBanner.hidden = true;
  if (stateMessage) stateMessage.textContent = stateChangedText;
  offerStateReload();
  return true;
}

function checkStateDocument() {
  pendingStateDocumentCheck = ++nextStateDocumentCheck;
  liveArtifactFrame()?.contentWindow?.postMessage(
    { __avStateDocumentCheck: true, artifactId: ID, check: pendingStateDocumentCheck }, '*');
}

// The frame's shim says when a document starts, which a slow image can put
// long before its load event. Under a hold, the document held may be gone, so
// no reload is offered until the frame says which it shows.
function stateDocumentMayHaveChanged() {
  if (stateWriteBlocked) awaitStateDocument();
  else checkStateDocument();
}

window.addEventListener('message', e => {
  if (e.data?.__avStateDocumentStarted !== true || e.data.artifactId !== ID) return;
  const frame = liveArtifactFrame();
  if (frame && e.source === frame.contentWindow) stateDocumentMayHaveChanged();
});

function showStateDocument(doc) {
  liveStateDocument = doc;
  placeStateRefusals();
  if (refusedStateDocuments.has(doc)) showHeldEdits();
  // The load's own resync waited for the hold that a new document lifts.
  else if (releaseLocalEdits()) resyncState();
}

window.addEventListener('message', e => {
  const d = e.data;
  if (d?.__avStateDocument !== true || d.artifactId !== ID) return;
  const frame = liveArtifactFrame();
  const doc = stateDocumentName(d.document);
  if (!frame || e.source !== frame.contentWindow || !doc ||
      !pendingStateDocumentCheck || d.check !== pendingStateDocumentCheck) return;
  pendingStateDocumentCheck = 0;
  showStateDocument(doc);
});

document.addEventListener('jigsmith:preview-replacing', () => {
  liveStateDocument = null;
  pendingStateDocumentCheck = 0;
  placeStateRefusals();
  releaseLocalEdits();
});
// The frame may have loaded before this script ran.
checkStateDocument();

// One attempt at a write: 'saved', 'refused' by the server ('signedOut' when
// the refusal is the session's), or 'failed' on the way there or back, which
// leaves the outcome unknown. 408 and 429 ask for the same request later.
function writeStateOnce(path, opts, version) {
  const attempt = new AbortController();
  let deadline;
  const unanswered = new Promise(resolve => {
    deadline = setTimeout(() => { attempt.abort(); resolve('failed'); }, STATE_WRITE_ATTEMPT_MS);
  });
  const answered = Promise.resolve(window.JigsmithState.write(apiStateFetch, path, { ...opts, signal: attempt.signal }, version))
    .then(response => {
      if (response?.ok) return 'saved';
      const status = response?.status;
      if (status === 401) return 'signedOut';
      return status && status < 500 && status !== 408 && status !== 429 ? 'refused' : 'failed';
    }, () => 'failed');
  return Promise.race([answered, unanswered]).finally(() => clearTimeout(deadline));
}

function retryDelay(attempt) {
  const ms = Math.min(STATE_WRITE_RETRY_MS * 2 ** (attempt - 1), STATE_WRITE_RETRY_MAX_MS);
  return new Promise(resolve => setTimeout(resolve, ms));
}

// Time since this was called, by whichever clock says more: the wall clock
// counts time asleep, and the monotonic one cannot be set back.
function stopwatch() {
  const wall = Date.now();
  const monotonic = performance.now();
  return () => Math.max(Date.now() - wall, performance.now() - monotonic);
}

function stateWriteName() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2, '0')).join('');
}

function showOverdueStateWrites() {
  const status = document.getElementById('state-save-status');
  if (status) status.textContent = overdueStateWrites ? msg('detail.state.stillSaving') : '';
}

function sendStateWrite(path, opts, message, doc) {
  if (refusedStateDocuments.has(doc)) return;
  pendingStateWrites++;
  stateWriteGeneration++;
  let overdue = false;
  const notice = setTimeout(() => {
    overdue = true;
    overdueStateWrites++;
    showOverdueStateWrites();
  }, STATE_WRITE_NOTICE_MS);
  const send = async () => {
    try {
      if (refusedStateDocuments.has(doc)) return;
      if (message.version && !message.expected) return holdLocalEdits(doc);
      const repeatable = Boolean(message.expected);
      if (repeatable) {
        const payload = opts.body ? JSON.parse(opts.body) : {};
        opts.body = JSON.stringify({ ...payload, expected: message.expected, write: stateWriteName() });
        opts.headers = { 'X-Jigsmith-State-Match': '1' };
      }
      const waited = stopwatch();
      for (let attempt = 1; ; attempt++) {
        const outcome = await writeStateOnce(path, opts, message.version);
        if (outcome === 'saved') return;
        if (outcome !== 'failed' || !repeatable) return holdLocalEdits(doc, outcome === 'signedOut');
        await retryDelay(attempt);
        if (waited() >= STATE_WRITE_RETRY_FOR_MS) return holdLocalEdits(doc);
      }
    } catch {
      holdLocalEdits(doc);
    } finally {
      clearTimeout(notice);
      if (overdue) overdueStateWrites--;
      showOverdueStateWrites();
      pendingStateWrites--;
      if (!pendingStateWrites) {
        stateWriteTail = null;
        if (stateReloadAfterSaves && stateReloadAfterSaves === stateReloadOffer) window.location.reload();
        else if (stateResyncQueued) resyncState();
        if (connectionReloadWaiting) {
          connectionReloadWaiting = false;
          reloadForLinkedConnection();
        }
      }
    }
  };
  stateWriteTail = stateWriteTail ? stateWriteTail.then(send) : send();
}

window.addEventListener('message', function(e) {
  const d = e.data;
  if (!d || d.__avState !== true || d.artifactId !== ID) return;
  const frame = liveArtifactFrame();
  if (!frame || e.source !== frame.contentWindow) return;
  const doc = stateDocumentName(d.document);
  if (!doc) {
    refusedStateDocuments.set(null, true);
    return showStateDocument(null);
  }
  // URL construction lives in state-api.js, the one definition the page's
  // scripts share — the ".." path-traversal bug (av-hh1o) had to be fixed in
  // three copies of it.
  if (d.op === 'clear') {
    sendStateWrite(window.JigsmithState.deleteURL(ID), { method: 'DELETE' }, d, doc);
  } else if (d.op === 'delete') {
    sendStateWrite(window.JigsmithState.deleteURL(ID, d.key), { method: 'DELETE' }, d, doc);
  } else if (d.op === 'set' || d.op === undefined) {
    // Only a recognized write reaches the API. An unknown op used to fall
    // through to this branch, so a future typo would silently become a write.
    sendStateWrite(window.JigsmithState.url(ID), {
      method: 'PUT',
      body: JSON.stringify({ key: d.key, value: d.value })
    }, d, doc);
  }
});

// State resync (av-v991): the other direction of the same channel.
//
// The frame's cache was inlined when the render document was served, so it is a
// snapshot. On a SHARED_STATE artifact somebody else is writing the same rows;
// on any artifact the same person may be writing them from another device. The
// host refetches on the app origin with its own credential and posts the map
// into the frame, which applies it in place and fires real 'storage' events.
// There is no channel on the render origin — no SSE, no connect-src source, no
// write credential in that document — because there does not need to be one.
//
// Changes to the same saved value are compared on the server. Jigsmith never
// guesses how to merge independent edits to a tool's JSON.
const STATE_RESYNC_INTERVAL_MS = 5000;
let stateResyncTimer = null;
let nextStateResyncRequest = 0;
let pendingStateResyncRequest = 0;
// All triggers share one GET. The first notice in a burst sets a fixed
// deadline so a steady stream of edits can't postpone refresh indefinitely.
// Any number of refreshes held up by a read or write need just one catch-up.
const STATE_BATCH_MS = 150;
const STATE_READ_TIMEOUT_MS = 15000;
let stateBatchTimer = null;
let stateRead = null;
let stateResyncQueued = false;
// A failed read is retried on its own: with the stream connected, nothing else
// would ask again until the next change, and the frame would sit stale.
const STATE_RESYNC_FAILURE_RETRY_MS = 5000;
let stateResyncRetryTimer = null;

function batchStateChanges() {
  if (stateBatchTimer !== null || stateResyncQueued) return;
  stateBatchTimer = setTimeout(function () {
    stateBatchTimer = null;
    resyncState();
  }, STATE_BATCH_MS);
}

function retryStateResyncLater() {
  if (stateResyncRetryTimer !== null) return;
  stateResyncRetryTimer = setTimeout(function () {
    stateResyncRetryTimer = null;
    resyncState();
  }, STATE_RESYNC_FAILURE_RETRY_MS);
}

// The iframe can name an action and supply its inputs. Only this host picks
// the artifact, viewer, policy, operation ID and version used for the write.
window.addEventListener('message', async function (event) {
  const d = event.data;
  if (d?.__avAction !== true || event.ports.length !== 1) return;
  const port = event.ports[0];
  let timer, cancelDiscovery;
  let retired = false;
  try {
    const frame = liveArtifactFrame();
    const channel = frame?.dataset.artifactChannel;
    if (!channel || channel !== d.channel || event.source !== frame.contentWindow ||
        d.artifactId !== ID || !stateSyncEnabled() || !Number.isSafeInteger(d.version)) return;
    // The page and frame load separately. The signed page policy also
    // binds the original state principal on both server requests.
    if (d.shared !== SHARED_STATE || !Number.isSafeInteger(d.deadline)) {
      port.postMessage({ committed: false, code: 'version_changed', error: msg('detail.actions.reloadFirst') });
      return;
    }
    const remaining = d.deadline - Date.now();
    if (remaining <= 0) return;
    const controller = new AbortController();
    const signal = controller.signal;
    port.onmessage = event => { if (event.data?.cancel) controller.abort(); };
    timer = setTimeout(() => controller.abort(), Math.min(remaining, 35000));
    const request = { frame, generation: previewGeneration };
    const path = '/api/artifacts/' + encodeURIComponent(ID) + '/actions';
    // A preview refresh rotates the page policy. Keep this request bound
    // to the same document for both discovery and submission.
    const headers = { 'X-Jigsmith-State-Channel': channel, 'X-Jigsmith-Version': String(d.version),
      'X-Jigsmith-Relay-Policy': document.body.dataset.relayHostPolicyValue };
    cancelDiscovery = () => {
      retired = true;
      controller.abort();
      port.postMessage({ committed: false, code: 'version_changed', error: msg('detail.actions.previewChanged') });
    };
    pendingActionDiscoveries.add(cancelDiscovery);
    const list = await apiFetch(path, { headers, signal });
    const info = await list.json();
    pendingActionDiscoveries.delete(cancelDiscovery);
    if (retired) return;
    if (!currentPreviewRequest(request)) return cancelDiscovery();
    if (!list.ok) return port.postMessage(info);
    if (info.status !== 'ready') {
      port.postMessage({ committed: false, code: info.status, error: info.status === 'approval_required'
        ? msg('detail.actions.approvalRequired')
        : msg('detail.actions.unavailable') });
      return;
    }
    const body = JSON.stringify({
      name: d.name, arguments: d.arguments, version: info.version,
      revision: info.revision, operation_id: info.operation_id
    });
    // Background tabs can delay both timer and port callbacks. Check the
    // original deadline immediately before starting a write.
    if (signal.aborted || Date.now() >= d.deadline) return;
    const saved = await apiStateFetch(path, { method: 'POST', headers, body, signal });
    const result = await saved.json();
    if (saved.ok || result.code === 'state_conflict') resyncState();
    port.postMessage(result);
  } catch {
    if (!retired) port.postMessage({ error: msg('detail.actions.unconfirmed') });
  } finally {
    pendingActionDiscoveries.delete(cancelDiscovery);
    clearTimeout(timer);
    port.close();
  }
});

function stateSyncEnabled() {
  // A visitor with no principal has no rows to keep in step, and their frame
  // was rendered with none inlined — polling would be a 401 every few seconds.
  return typeof STATE_WRITABLE === 'boolean' && STATE_WRITABLE;
}

function resyncState() {
  if (stateWriteBlocked || !stateSyncEnabled() || document.visibilityState === 'hidden') return;
  stateResyncQueued = pendingStateWrites > 0 || stateRead !== null;
  if (stateResyncQueued) return;
  const frame = liveArtifactFrame();
  if (!frame?.dataset.artifactChannel) return;
  // A WindowProxy survives navigation. Only send the request number over
  // the window and wait for the authorized document to transfer a reply port.
  // Repeat an unanswered request with the same number. A busy frame can then
  // answer the first one even as notices continue. Navigation resets it.
  pendingStateResyncRequest ||= ++nextStateResyncRequest;
  frame.contentWindow?.postMessage({ __avStateSyncRequest: true, artifactId: ID, request: pendingStateResyncRequest }, '*');
}

async function readState(port, channel, doc) {
  // A read started for any reason covers all earlier notices and retries.
  clearTimeout(stateBatchTimer);
  stateBatchTimer = null;
  clearTimeout(stateResyncRetryTimer);
  stateResyncRetryTimer = null;
  const controller = new AbortController();
  stateRead = controller;
  const timeout = setTimeout(() => controller.abort(), STATE_READ_TIMEOUT_MS);
  const writeGeneration = stateWriteGeneration;
  const headers = { 'X-Jigsmith-State-Channel': channel };
  try {
    const resp = await apiFetch(window.JigsmithState.url(ID), { headers, signal: controller.signal });
    // A refusal (signed out, access revoked) will not change by asking again.
    if (resp && !resp.ok && resp.status < 500) return;
    if (!resp?.ok) throw new Error('state read failed');
    const state = await resp.json();
    controller.signal.throwIfAborted();
    if (stateWriteBlocked || refusedStateDocuments.has(doc)) return;
    if (writeGeneration !== stateWriteGeneration) {
      // Even a write that already settled may be newer than this snapshot.
      stateResyncQueued = true;
    } else if (state && typeof state === 'object') {
      port.postMessage(state);
    }
  } catch {
    if (!stateResyncQueued) retryStateResyncLater();
  } finally {
    clearTimeout(timeout);
    stateRead = null;
    if (stateResyncQueued) resyncState();
  }
}

window.addEventListener('message', async function (e) {
  const d = e.data;
  if (d?.__avStateSyncPort !== true || e.ports.length !== 1) return;
  const port = e.ports[0];
  try {
    const frame = liveArtifactFrame();
    const channel = frame?.dataset.artifactChannel;
    if (!channel || d.channel !== channel || e.source !== frame.contentWindow || d.artifactId !== ID ||
        !pendingStateResyncRequest || d.request !== pendingStateResyncRequest || !stateSyncEnabled()) return;
    pendingStateResyncRequest = 0;
    // A refused document holds edits the server does not have, and the host
    // may not yet know it is the one on screen (Exh-3qkq).
    const doc = stateDocumentName(d.document);
    if (stateWriteBlocked || !doc || refusedStateDocuments.has(doc)) return;
    // Only reserve the read once the authorized document answers. A frame
    // still loading may never return a port for an earlier request.
    if (pendingStateWrites > 0) stateResyncQueued = true;
    else if (document.visibilityState !== 'hidden') await readState(port, channel, doc);
  } finally {
    port.close();
  }
});

// Three triggers, and they answer different questions.
//
// The change stream (Exh-1axc) is the main one and applies to every artifact:
// the server says the moment a write commits to the rows this viewer reads —
// the Modify agent's set_state, another tab or device, another person on a
// shared board — and the resync carries it into the frame. An artifact that
// redraws on the `storage` event therefore updates live, and one that does
// not gets the reload offer right away instead of on the next poll.
//
// visibilitychange still resyncs for every artifact: the stream is closed
// while the tab is hidden, and coming back is exactly when somebody cares.
//
// The interval is the fallback for a SHARED_STATE artifact while the stream
// is down — an old proxy that buffers it, a network blip — because only there
// is somebody else writing your rows while you watch.
document.addEventListener('visibilitychange', function () {
  if (document.visibilityState === 'visible') resyncState();
});

const openStateStream = apiStateStream();
const stateFeed = stateSyncEnabled() && openStateStream
  ? watchStateChanges({ url: window.JigsmithState.url(ID) + '/events', request: openStateStream, onChange: batchStateChanges,
      onSetup: () => document.dispatchEvent(new CustomEvent('jigsmith:setup-changed')) })
  : null;

function startStateResync() {
  if (!stateSyncEnabled() || !SHARED_STATE || stateResyncTimer) return;
  stateResyncTimer = setInterval(function () {
    // A hidden tab is nobody watching; the visibilitychange handler catches it
    // up the moment it is looked at again. A live stream already said
    // everything this poll could learn.
    if (document.visibilityState !== 'hidden' && !stateFeed?.connected()) resyncState();
  }, STATE_RESYNC_INTERVAL_MS);
}
startStateResync();

// The frame's answer to a resync, and the reason the reload control exists.
//
// The shim can guarantee getItem returns fresh data. It cannot re-render an
// artifact that read storage once at startup and never listened again, and most
// artifacts are written that way. So when a resync changed something and
// nothing in the frame was listening, the visitor is offered a reload — in the
// page's own chrome, never in the artifact's DOM, which the artifact could
// forge into a convincing button of its own.
//
// Never a silent reload. The render document is no-store, so a reload is a full
// re-fetch; sessionStorage is in-memory by design and would die with the frame;
// and so would everything the artifact holds in a variable rather than in
// storage, including a half-typed input.
window.addEventListener('message', function (e) {
  const d = e.data;
  if (!d || d.__avStateSynced !== true || d.artifactId !== ID) return;
  const frame = liveArtifactFrame();
  if (!frame || e.source !== frame.contentWindow) return;
  // The shim saw a local edit while the reply was crossing the message port.
  if (d.superseded === true) {
    resyncState();
    return;
  }
  // An artifact that listens updated itself, so saying "this tool's data
  // changed, reload it" would be noise reporting work already done.
  if (stateBanner && d.changed > 0 && !d.live) stateBanner.hidden = false;
});

// Only the state banner can authorize discarding a failed edit, and only by
// the offer that was pressed: a refusal or another document on screen makes a
// new one. Check again just before replacing the frame in case either came
// while the preview was fetched. A refusal not yet placed may be the frame's
// own, so ask the frame again and decide once the preview has been fetched.
function refreshArtifact(offer, allowed = null, previewOptions = null) {
  const generation = previewGeneration;
  const canReplace = () => generation === previewGeneration && !pendingStateWrites && !stateRefusalUnplaced &&
    (offer ? offer === stateReloadOffer && !pendingStateDocumentCheck : !stateWriteBlocked) &&
    (!allowed || allowed());
  if (stateRefusalUnplaced) checkStateDocument();
  else if (!canReplace()) return Promise.resolve('failed');
  return refreshPreview(liveArtifactFrame(), ID, canReplace, previewOptions || {}, applyBrowserApprovals);
}

// The state banner, network approvals and URL imports use the same refresh
// as a saved Modify turn. Only the latter already has its own action notice.
async function reloadArtifact(offer) {
  const status = document.getElementById('al-status');
  status.textContent = msg('detail.reload.reloading');
  const answer = await refreshArtifact(offer);
  if (answer === 'requested') {
    if (stateBanner && !stateWriteBlocked) stateBanner.hidden = true;
    status.textContent = '';
  } else if (answer === 'new-tab-required') {
    status.textContent = msg('detail.reload.permissionsChanged') + ' ';
    const link = document.createElement('a');
    link.href = '/artifacts/' + encodeURIComponent(ID);
    link.target = '_blank';
    link.rel = 'noopener noreferrer';
    link.textContent = msg('detail.reload.openNewTab');
    status.appendChild(link);
  } else {
    offerReload(status, msg('detail.reload.failed'));
  }
}

function offerReload(status, message) {
  status.textContent = message + ' ';
  const reload = document.createElement('button');
  reload.type = 'button';
  reload.textContent = msg('detail.reload.button');
  reload.addEventListener('click', () => reloadArtifact());
  status.appendChild(reload);
}

// The button acts on the offer it shows, and a new offer comes with a new
// button. A press acts only on the button it began on, and only if it began
// after that button's offer:
// - The browser sends a mouse press begun on the old button, or on its icon or
//   label, to the old one. The new button is a deep copy, sharing none of them.
// - A touch's click goes to whatever is under the finger when it lifts, but
//   the touch itself stays with the button it began on. That button cancels
//   the click if it has been replaced, or if that touch, or another finger
//   still on it, began before its offer.
//   A click the browser creates only after the offer changed, once the touch
//   had ended, still reaches the new button (Exh-adsx).
// - A press the browser delivers late still carries the time it was made, and
//   a mouse's click is dated from its press, not its release.
// Focus follows to the new button, its name and state already set. Its keys
// are handled here rather than by the browser, which would click on a Space
// released after focus left and came back: Enter acts at once, Space on its
// release under the offer it was pressed under, and a held key's repeats do
// nothing. A click (as from assistive technology) waits while a Space press
// under another offer is held.
function replaceStateReload() {
  const old = stateReload;
  if (!old) return;
  const focused = document.activeElement === old;
  // Retired before it leaves the page. Chromium blurs it as it goes, and that
  // blur must not end a Space press begun on it.
  stateReload = old.cloneNode(true);
  wireStateReload(stateReload);
  old.replaceWith(stateReload);
  stateReload.setAttribute('aria-disabled', String(!stateReloadOffer));
  document.getElementById('state-changed-reload-label').textContent =
    stateReloadOffer?.page ? msg('detail.state.reloadPage') : stateReloadText;
  if (focused) stateReload.focus();
  // A Space press goes with focus, which cannot follow into a hidden banner.
  if (document.activeElement !== stateReload) stateReloadSpacePress = null;
}

function pressStateReload(offer, at) {
  if (!offer || offer !== stateReloadOffer || at < stateReloadOfferedAt) return;
  if (!offer.page) return reloadArtifact(offer);
  // Reloading the page discards every edit in it, so it waits for the saves
  // under way, and is dropped if one of them is refused.
  if (pendingStateWrites) stateReloadAfterSaves = offer;
  else window.location.reload();
}

function wireStateReload(button) {
  // When each finger now on this button touched it, and when the first of its
  // mouse or pen presses awaiting their click began. Each input keeps its own,
  // so a later finger or pointer cannot make an earlier press new.
  const touchesBegunAt = new Map();
  let mouseBegunAt = null;
  const lift = e => {
    for (const touch of e.changedTouches) touchesBegunAt.delete(touch.identifier);
  };
  button.addEventListener('touchstart', e => {
    for (const touch of e.changedTouches) touchesBegunAt.set(touch.identifier, e.timeStamp);
  }, { passive: true });
  button.addEventListener('touchend', e => {
    const begunAt = Math.min(...touchesBegunAt.values());
    if (button !== stateReload || begunAt < stateReloadOfferedAt) e.preventDefault();
    lift(e);
  });
  button.addEventListener('touchcancel', lift);
  button.addEventListener('mousedown', e => {
    if (e.button === 0) mouseBegunAt = Math.min(mouseBegunAt ?? Infinity, e.timeStamp);
  });
  button.addEventListener('keydown', e => {
    if (e.key !== 'Enter' && e.key !== ' ') return;
    e.preventDefault();
    if (e.repeat || button !== stateReload) return;
    if (e.key === 'Enter') return pressStateReload(stateReloadOffer, e.timeStamp);
    stateReloadSpacePress = { offer: stateReloadOffer, at: e.timeStamp };
  });
  button.addEventListener('keyup', e => {
    if (e.key !== ' ') return;
    e.preventDefault();
    const press = stateReloadSpacePress;
    stateReloadSpacePress = null;
    if (press && button === stateReload) return pressStateReload(press.offer, press.at);
  });
  button.addEventListener('blur', () => {
    if (button === stateReload) stateReloadSpacePress = null;
  });
  button.addEventListener('click', e => {
    // A click from a press (detail counts them) dates from that press, and
    // ends it; one without, as from assistive technology, from itself.
    let at = e.timeStamp;
    if (e.detail) {
      at = mouseBegunAt ?? at;
      mouseBegunAt = null;
    }
    if (button !== stateReload) return;
    if (stateReloadSpacePress && stateReloadSpacePress.offer !== stateReloadOffer) return;
    return pressStateReload(stateReloadOffer, at);
  });
}
if (stateReload) wireStateReload(stateReload);

// A state-only change resyncs without losing unsaved input in the artifact.
document.addEventListener('jigsmith:modify-preview-request', function (event) {
  const detail = event.detail;
  if (!detail || (detail.artifactId && detail.artifactId !== ID)) return;
  const allowed = typeof detail.canReplace === 'function' ? detail.canReplace : null;
  if (detail.kind === 'source') detail.response = refreshArtifact(false, allowed);
  else if (detail.kind === 'theme') {
    const frame = liveArtifactFrame();
    const confirmed = frame?.dataset?.renderedTheme;
    detail.response = refreshArtifact(false, allowed, {
      existingTheme: confirmed === undefined
        ? document.documentElement.dataset.galleryTheme
        : (confirmed || null)
    });
  }
  else if (detail.kind === 'state') {
    resyncState();
    detail.response = Promise.resolve('requested');
  }
});

// Unsupported-capability warning (av-yvtb): some browser capabilities can't work
// inside the render frame's opaque-origin sandbox and fail silently rather than
// throwing — e.g. a module worker (Worker({type:'module'}), as ffmpeg.wasm 0.12
// uses) hangs forever on "Loading…" here while running fine opened top-level,
// which has a real origin. The shim posts a generic __avCapabilityWarning naming
// the capability; we reveal a non-blocking banner whose headline is a generic,
// reusable line and whose collapsed <details> describes the specific failure for
// support. The channel is capability-agnostic on purpose: new detections need
// only a CAPABILITY_COPY entry, not a new message type. Debounced in the shim to
// the first occurrence, and we only reveal the banner once.
//
// CAPABILITY_COPY maps a capability slug (set by the shim) to its support text:
// the sentence shown in <details> and a function naming the optional resource
// string the shim attaches (e.g. a worker's script URL). Unknown slugs fall back to a
// generic description so an added detection is never left with empty details.
const CAPABILITY_COPY = {
  camera: {
    detail: msg('detail.capability.cameraDetail'),
    resource: resource => msgFragment('detail.capability.deviceResource', { resource })
  },
  microphone: {
    detail: msg('detail.capability.microphoneDetail'),
    resource: resource => msgFragment('detail.capability.deviceResource', { resource })
  },
  'camera-microphone': {
    detail: msg('detail.capability.cameraMicrophoneDetail'),
    resource: resource => msgFragment('detail.capability.deviceResource', { resource })
  },
  geolocation: {
    detail: msg('detail.capability.geolocationDetail'),
    resource: resource => msgFragment('detail.capability.requestResource', { resource })
  },
  'redirected-origin': {
    headline: msg('detail.capability.redirectedHeadline'),
    hideDirectOpen: true,
    detail: msg('detail.capability.redirectedDetail'),
    recipientDetail: msg('detail.capability.redirectedRecipientDetail'),
    resource: resource => msgFragment('detail.capability.blockedRequestResource', { resource })
  },
  'module-worker': {
    detail: msg('detail.capability.moduleWorkerDetail'),
    resource: resource => msgFragment('detail.capability.workerScriptResource', { resource })
  }
};
const CAPABILITY_COPY_FALLBACK = {
  detail: msg('detail.capability.fallbackDetail'),
  resource: resource => msgFragment('detail.capability.otherResource', { resource })
};
window.addEventListener('message', function(e) {
  const d = e.data;
  if (!d || d.__avCapabilityWarning !== true || d.artifactId !== ID) return;
  const frame = liveArtifactFrame();
  if (!frame || e.source !== frame.contentWindow) return;
  const banner = document.getElementById('capability-warning-banner');
  if (!banner) return;
  // Fill the collapsed details from the capability's copy. textContent, never
  // innerHTML: d.resource is artifact-controlled and must not be interpreted as
  // markup on the app origin.
  const detail = document.getElementById('capability-warning-detail');
  if (detail && !detail.textContent) {
    const copy = CAPABILITY_COPY[d.capability] || CAPABILITY_COPY_FALLBACK;
    const connectedPreview = typeof CONNECTION_PROTECTED === 'boolean' && CONNECTION_PROTECTED;
    const explanation = READ_ONLY && copy.recipientDetail ? copy.recipientDetail : copy.detail;
    detail.textContent = connectedPreview && d.capability !== 'redirected-origin'
      ? msg('detail.capability.connectedUnavailable')
      : explanation;
    // Most capabilities share the banner's headline ("open it directly to run
    // it"), which is true of every failure the sandbox causes. A capability
    // that opening directly does NOT fix supplies its own rather than leaving
    // the shared line to say something false.
    const headline = document.getElementById('capability-warning-headline');
    if (headline && copy.headline) headline.textContent = copy.headline;
    const directOpen = document.getElementById('direct-open-banner');
    if (directOpen) directOpen.hidden = copy.hideDirectOpen === true;
    if (d.resource) {
      const label = document.createElement('div');
      label.className = 'banner-detail-url';
      const code = document.createElement('code');
      code.textContent = d.resource;
      label.append(copy.resource(code));
      detail.appendChild(label);
    }
  }
  banner.hidden = false;
});

// The preamble buffers what it cannot deliver yet — the module-worker
// diagnostic (av-yvtb) and CSP-violation reports (av-kmwj) both fire at frame
// load, before this page has attached its listeners — and flushes when the host
// announces itself. announceTo owns both halves of that handshake.
networkPrompt.announceTo(liveArtifactFrame());

// Download bridge: the sandboxed frame cannot download anything itself (the
// sandbox omits allow-downloads). The shim posts intercepted download
// attempts here — filename + transferred bytes, validated the same way as
// state messages. On the artifact's first attempt we prompt; the user's
// approval is persisted server-side (downloads_approved, via PATCH — the
// single write path) so it survives reloads and devices, and is revocable
// from its security settings. Denial just drops the bytes; the artifact keeps running.
let pendingDownload = null;
const downloadDialog = document.getElementById('dl-modal');
const downloadModal = modalFor(downloadDialog);
for (const event of ['modal:closed', 'modal:disconnected']) downloadDialog.addEventListener(event, () => { pendingDownload = null; });
onPreviewReset(closeDownloadModal);

window.addEventListener('message', function(e) {
  const d = e.data;
  if (!d || d.__avDownload !== true || d.artifactId !== ID) return;
  const frame = liveArtifactFrame();
  if (!frame || e.source !== frame.contentWindow) return;
  if (!(d.bytes instanceof ArrayBuffer)) return;
  const dl = {
    filename: String(d.filename || 'download'),
    mime: String(d.mime || 'application/octet-stream'),
    bytes: d.bytes, frame, generation: previewGeneration
  };
  if (downloadsApproved) { triggerDownload(dl); return; }
  // Unapproved and not ours to approve: drop the bytes, exactly as a denial
  // does. The artifact keeps running and never learns the difference — which
  // is also all it learned before any of this existed, when the sandbox simply
  // swallowed the download.
  if (!mayApprove()) { pendingDownload = null; return; }
  pendingDownload = dl;
  document.getElementById('dl-filename').textContent = dl.filename;
  if (!downloadDialog.isConnected) { pendingDownload = null; return; }
  document.getElementById('dl-allow').disabled = false;
  downloadDialog.querySelector('[data-permission-status]').textContent = '';
  downloadModal.show(frame);
});

// Reconstructs the transferred bytes as a Blob and downloads it via an
// app-origin anchor. The revoke is deferred so the browser has started the
// download before the object URL disappears.
function triggerDownload(dl) {
  const url = URL.createObjectURL(new Blob([dl.bytes], {type: dl.mime}));
  const a = document.createElement('a');
  a.href = url;
  a.download = dl.filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(function() { URL.revokeObjectURL(url); }, 10000);
}

// Site policy is part of the rendered document. Give the owner time to
// finish editing before replacing it. Relay and AI check consent live.
const siteReload = document.getElementById('site-reload-banner');
if (siteReload) {
  document.getElementById('site-reload').addEventListener('click', () => reloadArtifact());
  document.getElementById('site-reload-dismiss').addEventListener('click', () => { siteReload.hidden = true; });
  document.addEventListener('jigsmith:preview-replacing', () => { siteReload.hidden = true; });
}

// The running document is never handed newly linked access: it needs a fresh
// page, which reattaches to the conversation. Reloading discards whatever only
// this page holds, so it waits for saves under way, and leaves the choice to
// the person while anything is unsaved or unsent.
let connectionReloadWaiting = false;

function reloadForLinkedConnection() {
  if (!document.getElementById('live-artifact-frame')) return;
  if (pendingStateWrites) {
    connectionReloadWaiting = true;
    return;
  }
  const leave = new CustomEvent('jigsmith:before-page-reload', { cancelable: true });
  document.dispatchEvent(leave);
  if (!stateWriteBlocked && !leave.defaultPrevented) return window.location.reload();
  const status = document.getElementById('al-status');
  status.textContent = msg('detail.reload.connected') + ' ';
  const reload = document.createElement('button');
  reload.type = 'button';
  reload.textContent = msg('detail.state.reloadPage');
  reload.addEventListener('click', () => window.location.reload());
  status.appendChild(reload);
}

document.addEventListener('jigsmith:connection-linked', reloadForLinkedConnection);

// A Modify decision can arrive after another tab changed access. Read the
// owner's current flags before the next bridge call. A chat event or a frame
// message alone can never enable a browser operation.
document.addEventListener('jigsmith:permission-saved', event => {
  const permission = event.detail.permission;
  document.body.dispatchEvent(new CustomEvent('jigsmith:capabilities-changed'));
  if (permission === 'ai' || permission === 'relay') return;
  if (permission === 'site') {
    if (siteReload && event.detail.approved) siteReload.hidden = false;
    return;
  }
  return refreshBrowserApprovals();
});

// Successive decisions can share a document. Only the latest read may
// replace the host's flags, even if an older response finishes last.
let pendingApprovalRead = null;
async function refreshBrowserApprovals() {
  const request = { frame: liveArtifactFrame(), generation: previewGeneration };
  pendingApprovalRead = request;
  const response = await apiFetch('/api/artifacts/' + encodeURIComponent(ID), { cache: 'no-store' }).catch(() => null);
  const current = response?.ok && await response.json().catch(() => null);
  if (pendingApprovalRead !== request) return;
  pendingApprovalRead = null;
  if (!current || !request.frame?.isConnected || !currentPreviewRequest(request)) return;
  if (request.frame.dataset.sourceRevision !== current.source_revision) return;
  applyBrowserApprovals(current);
}

function applyBrowserApprovals(current) {
  downloadsApproved = current.downloads_approved === true;
  clipboardApproved = current.clipboard_approved === true;
  linksApproved = current.links_approved === true;
  cameraApproved = current.camera_approved === true;
  microphoneApproved = current.microphone_approved === true;
  geolocationApproved = current.geolocation_approved === true;
}

// Shared capability-bridge approval: persists a first-use grant server-side
// via PATCH (the single write path). Downloads and clipboard both ride this.
// The viewer never surfaces a revoke control (that's now Edit-page-only,
// av-hwx2) — this only grants on the artifact's first attempt.
async function setCapabilityApproved(field, approved, failureMessage, stillPending = () => true) {
  const st = document.getElementById('al-status');
  const promptID = { downloads_approved: 'dl-modal', clipboard_approved: 'clip-modal', links_approved: 'link-modal', camera_approved: 'media-modal', microphone_approved: 'media-modal', geolocation_approved: 'geo-modal' }[field];
  const promptStatus = document.getElementById(promptID)?.querySelector('[data-permission-status]');
  if (promptStatus) promptStatus.textContent = '';
  const r = await apiFetch('/api/artifacts/' + ID, {
    method: 'PATCH',
    body: JSON.stringify({[field]: approved})
  }).catch(function() { return null; });
  if (!stillPending()) return false;
  if (!r || !r.ok) {
    const message = failureMessage;
    st.textContent = message;
    if (promptStatus) promptStatus.textContent = message;
    return false;
  }
  // A Modify read already in flight cannot confirm this first-use grant.
  if (pendingApprovalRead && currentPreviewRequest(pendingApprovalRead)) refreshBrowserApprovals();
  return true;
}

async function setDownloadsApproved(approved, request) {
  if (!(await setCapabilityApproved('downloads_approved', approved, msg('detail.permission.downloadFailed'), () => pendingDownload === request && currentPreviewRequest(request)))) return false;
  downloadsApproved = approved;
  return true;
}

function closeDownloadModal() {
  pendingDownload = null;
  downloadModal.close();
}

document.getElementById('dl-allow').addEventListener('click', async function() {
  const dl = pendingDownload;
  if (!dl || dl.saving) return;
  dl.saving = true;
  document.getElementById('dl-allow').disabled = true;
  const saved = await setDownloadsApproved(true, dl);
  dl.saving = false;
  if (pendingDownload !== dl || !currentPreviewRequest(dl)) return;
  document.getElementById('dl-allow').disabled = false;
  if (!saved) return;
  closeDownloadModal();
  triggerDownload(dl);
});

// Clipboard bridge: the sandboxed frame's navigator.clipboard is denied by
// permissions policy, so the shim proxies readText/writeText here. Same
// first-use approval model as downloads (clipboard_approved, via PATCH). On
// approval the host performs the op on the app origin — which has clipboard
// access and, from the Allow click, transient user activation — and posts the
// result back into the frame, correlated by id. Denial rejects the shim's
// promise so the artifact sees a normal DOMException.
let pendingClip = null;
const clipDialog = document.getElementById('clip-modal');
const clipModal = modalFor(clipDialog);
function denyPendingClip() {
  const req = pendingClip;
  pendingClip = null;
  if (req) replyClip(req, false, undefined, msg("detail.clipboard.denied"));
}
for (const event of ['modal:closed', 'modal:disconnected']) clipDialog.addEventListener(event, denyPendingClip);
onPreviewReset(() => {
  pendingClip = null;
  clipModal.close();
});

window.addEventListener('message', function(e) {
  const d = e.data;
  if (!d || d.__avClipboard !== true || d.artifactId !== ID) return;
  const frame = liveArtifactFrame();
  if (!frame || e.source !== frame.contentWindow) return;
  const op = d.op === 'read' ? 'read' : 'write';
  const req = { id: String(d.id), op: op, text: op === 'write' ? String(d.text == null ? '' : d.text) : null, frame, generation: previewGeneration };
  if (clipboardApproved) { performClipboard(req); return; }
  // Not ours to approve. Reject rather than drop: a clipboard call is a
  // promise the artifact is awaiting, so silence here is a hang, where a
  // rejection is the DOMException a blocked clipboard has always thrown.
  if (!mayApprove() || !clipDialog.isConnected) { replyClip(req, false, undefined, msg("detail.clipboard.denied")); return; }
  if (pendingClip?.id === req.id && currentPreviewRequest(pendingClip)) return;
  denyPendingClip();
  if (clipDialog.open) clipModal.close();
  pendingClip = req;
  // The page renders each wording whole; the request picks which one shows.
  for (const sentence of clipDialog.querySelectorAll('[data-clipboard-op]')) sentence.hidden = sentence.dataset.clipboardOp !== op;
  document.getElementById('clip-allow').disabled = false;
  clipDialog.querySelector('[data-permission-status]').textContent = '';
  clipModal.show(frame);
});

// Posts a clipboard result back into the sandbox frame. targetOrigin is '*'
// because the frame's origin is opaque; the payload is only what the artifact
// itself asked to read or write.
function replyClip(req, ok, text, error) {
  if (!currentPreviewRequest(req)) return;
  const frame = req.frame;
  frame.contentWindow.postMessage(
    { __avClipboardResult: true, id: req.id, ok: ok, text: text, error: error }, '*'
  );
}

// Start the browser operation in the Allow click itself. Awaiting the grant
// first would lose the gesture in browsers that require synchronous access.
async function clipboardResult(req) {
  try {
    if (req.op === 'read') return { ok: true, text: await navigator.clipboard.readText() };
    await navigator.clipboard.writeText(req.text);
    return { ok: true };
  } catch (err) {
    return { ok: false, error: err?.message || msg('detail.clipboard.failed') };
  }
}
async function performClipboard(req) {
  const result = await clipboardResult(req);
  replyClip(req, result.ok, result.text, result.error);
}
async function setClipboardApproved(approved, request) {
  if (!(await setCapabilityApproved('clipboard_approved', approved, msg('detail.permission.clipboardFailed'), () => pendingClip === request && currentPreviewRequest(request)))) return false;
  clipboardApproved = approved;
  return true;
}

document.getElementById('clip-allow').addEventListener('click', async function() {
  const req = pendingClip;
  if (!req || req.saving) return;
  req.saving = true;
  document.getElementById('clip-allow').disabled = true;
  const operation = clipboardResult(req);
  // Keep this exact request exclusive until both persistence and the browser
  // operation settle. Dismissal stays live and invalidates its eventual reply.
  const [saved, result] = await Promise.all([setClipboardApproved(true, req), operation]);
  req.saving = false;
  if (pendingClip !== req || !currentPreviewRequest(req)) return;
  document.getElementById('clip-allow').disabled = false;
  if (!saved) return;
  pendingClip = null;
  clipModal.close();
  replyClip(req, result.ok, result.text, result.error);
});

// Link navigation bridge (av-r0dk): the sandboxed frame cannot open external
// links itself — a target=_blank anchor is dropped without allow-popups, and a
// plain anchor would replace the iframe with an external page that usually
// refuses framing. The shim posts external link activations here; when approved
// we open the URL in a new tab from the app origin (the click's transient
// activation covers the postMessage roundtrip). Unapproved, we show the
// first-request confirmation (av-e3sj), naming the destination host, and open
// nothing until the user allows.
let pendingLink = null;
let linkRequestSequence = 0;
const linkDialog = document.getElementById('link-modal');
const linkModal = modalFor(linkDialog);
for (const event of ['modal:closed', 'modal:disconnected']) linkDialog.addEventListener(event, () => {
  pendingLink?.tab?.close();
  pendingLink = null;
});
onPreviewReset(() => {
  linkRequestSequence++;
  linkModal.pending = false;
  closeLinkModal();
});

async function checkedLinkDestination(destination) {
  // The server grants this narrow exemption to uncredentialed views with no
  // connection data policies. A signed-in read-only recipient still checks
  // their own policy through the authenticated viewer endpoint.
  if (typeof PUBLIC_NAVIGATION === 'boolean' && PUBLIC_NAVIGATION) return destination;
  try {
    const response = await window.apiNavigationCheck(ID, destination, document.body.dataset.relayHostPolicyValue);
    const result = await response.json();
    if (!response.ok || typeof result.url !== 'string') throw new Error(result.error || msg('detail.linkNotPermitted'));
    return result.url;
  } catch (error) {
    document.getElementById('al-status').textContent = error.message || msg('detail.linkCheckFailed');
    return null;
  }
}

window.addEventListener('message', async function(e) {
  const d = e.data;
  if (!d || d.__avNavigate !== true || d.artifactId !== ID) return;
  const frame = liveArtifactFrame();
  if (!frame || e.source !== frame.contentWindow) return;
  // Drop competing reports when received, before an asynchronous policy check
  // can outlive the current approval and replace its prompt or error.
  if (linkModal.pending) return;
  let url;
  try {
    url = new URL(String(d.url));
  } catch (err) {
    return;
  }
  if (url.protocol !== 'http:' && url.protocol !== 'https:') return;
  if (!linksApproved && !mayApprove()) return;
  const sequence = ++linkRequestSequence;
  const destination = await checkedLinkDestination(url.href);
  if (!destination || sequence !== linkRequestSequence) return;
  if (linksApproved) {
    window.open(destination, '_blank', 'noopener,noreferrer');
    return;
  }
  // Not ours to approve: the destination is dropped, which is what a denial
  // does and what the sandbox did before the bridge existed.
  if (!mayApprove() || !linkDialog.isConnected || linkModal.pending) return;
  closeLinkModal();
  pendingLink = { url: destination, host: url.hostname, frame, generation: previewGeneration };
  document.getElementById('link-host').textContent = url.hostname;
  linkDialog.querySelector('[data-permission-status]').textContent = '';
  linkModal.show(frame);
});

// Persists the first-use grant, then lets the caller open the pending URL. The
// viewer is read-only (av-hwx2) — like downloads/clipboard, it only grants on
// the artifact's first attempt; the revoke control lives on the Edit page.
async function setLinksApproved(approved, request) {
  if (!(await setCapabilityApproved('links_approved', approved, msg('detail.permission.linkFailed'), () => pendingLink === request && currentPreviewRequest(request)))) return false;
  linksApproved = approved;
  return true;
}

// Denial just drops the destination and the artifact keeps running — nothing is
// persisted, mirroring downloads (denial drops, approval persists).
function closeLinkModal() {
  linkModal.close();
}

document.getElementById('link-allow').addEventListener('click', async function() {
  const link = pendingLink;
  if (!link) return;
  const opened = await linkModal.run(async () => {
    // run starts synchronously: claim and isolate the placeholder in the click.
    let tab;
    try { tab = window.open('', '_blank'); if (tab) tab.opener = null; }
    catch { tab?.close(); tab = null; }
    if (!tab) {
      linkDialog.querySelector('[data-permission-status]').textContent = msg('detail.popupBlocked');
      return false;
    }
    link.tab = tab;
    const ok = await setLinksApproved(true, link);
    if (pendingLink !== link || !currentPreviewRequest(link)) { tab.close(); return false; }
    if (!ok || tab.closed) { tab.close(); link.tab = null; return false; }
    const destination = await checkedLinkDestination(link.url);
    if (!destination || pendingLink !== link || !currentPreviewRequest(link) || tab.closed) {
      tab.close(); link.tab = null; return false;
    }
    // Keep the blank tab's navigation from disclosing the Jigsmith page URL.
    const policy = tab.document.createElement('meta');
    policy.name = 'referrer';
    policy.content = 'no-referrer';
    tab.document.head.appendChild(policy);
    tab.location = destination;
    link.tab = null;
    return true;
  });
  if (opened) closeLinkModal();
});

// Camera / microphone gate (av-mv3k): the only capability here that is decided
// but not delivered, because neither half of the usual trick is available.
// getUserMedia from the frame's opaque origin throws SecurityError before any
// permission is consulted (an allow="camera" delegation does not change that —
// it is refused even with Chrome's auto-accept flag set), and a camera
// MediaStreamTrack is not a transferable object in any shipping engine, so the
// download bridge's "acquire here, transfer the payload in" has nothing to
// transfer.
//
// So this owns the decision and hands the user the place the decision can be
// spent: the top-level render, a real origin where the artifact reaches the
// device itself under the very same approval (it builds that document's
// Permissions-Policy header). Unapproved, we prompt and — on Allow — persist
// and open it. Already approved, there is nothing to prompt for, so the frame
// raises the standard capability banner instead. Either way the artifact's
// getUserMedia rejects promptly rather than hanging on a stream that is never
// coming.
let pendingMedia = null;
const mediaDialog = document.getElementById('media-modal');
const mediaModal = modalFor(mediaDialog);
function denyPendingMedia() {
  const req = pendingMedia;
  pendingMedia = null;
  if (req) replyMedia(req, false, msg("detail.media.denied"), 'NotAllowedError');
}
for (const event of ['modal:closed', 'modal:disconnected']) mediaDialog.addEventListener(event, denyPendingMedia);
onPreviewReset(() => {
  pendingMedia = null;
  mediaModal.close();
});

// Prose for the devices a request named, for the prompt. The prompt's sentence
// comes from the server template; this names the devices in the same words its
// own default does.
// mediaDevices names the devices a request wants as the page's
// data-media-devices values, so the dialog shows the one whole sentence for it.
function mediaDevices(req) {
  if (req.video && req.audio) return 'camera microphone';
  return req.video ? 'camera' : 'microphone';
}

window.addEventListener('message', function(e) {
  const d = e.data;
  if (!d || d.__avMedia !== true || d.artifactId !== ID) return;
  const frame = liveArtifactFrame();
  if (!frame || e.source !== frame.contentWindow) return;
  const req = { id: String(d.id), audio: !!d.audio, video: !!d.video, frame, generation: previewGeneration };
  if (!req.audio && !req.video) return;
  if (typeof CONNECTION_PROTECTED === 'boolean' && CONNECTION_PROTECTED) {
    replyMedia(req, false, msg('detail.media.connected'), 'NotAllowedError');
    return;
  }
  // Approved means approved for every device this request named: a camera-only
  // grant must still prompt when the artifact later asks for the microphone.
  const needsPrompt = (req.video && !cameraApproved) || (req.audio && !microphoneApproved);
  if (!needsPrompt) {
    // Nothing to decide — the grant is already there, it just cannot be spent
    // in this frame. Ask the frame to raise the banner, which offers the
    // top-level render, and settle the call.
    replyMedia(req, true, msg('detail.media.openDirectly'),
      'NotSupportedError');
    return;
  }
  // Not ours to approve. Settle it as a denial — the same DOMException the
  // Block button produces — so getUserMedia rejects promptly instead of
  // hanging on a stream that is not coming.
  //
  // Nothing about the owner's approval would have handed over the visitor's
  // hardware anyway: it lifts Jigsmith's own block, and the browser then asks
  // its own permission on the machine the camera is attached to. That second
  // gate is why an approved artifact is not a device grant, and why nothing
  // here needs to say more than "no".
  if (!mayApprove() || !mediaDialog.isConnected) {
    replyMedia(req, false, msg("detail.media.denied"), 'NotAllowedError');
    return;
  }
  // A second request arriving while the prompt is open displaces the first, so
  // settle the one being displaced rather than leaving its getUserMedia promise
  // pending forever — an artifact that never settles looks like a hang, which is
  // the failure mode this gate exists to remove.
  if (pendingMedia) replyMedia(pendingMedia, false, msg("detail.media.denied"), 'NotAllowedError');
  pendingMedia = req;
  const devices = mediaDevices(req);
  for (const sentence of mediaDialog.querySelectorAll('[data-media-devices]')) sentence.hidden = sentence.dataset.mediaDevices !== devices;
  document.getElementById('media-icon').className = req.video ? 'ph ph-camera' : 'ph ph-microphone';
  mediaDialog.querySelector('[data-permission-status]').textContent = '';
  mediaModal.show(frame);
});

// Settles one pending getUserMedia inside the frame. targetOrigin is '*'
// because the frame's origin is opaque. banner asks the frame to raise the
// unsupported-capability banner (the frame owns that channel, so there is one
// path to it rather than two); every reply is a rejection, since there is no
// stream to return.
function replyMedia(req, banner, error, name) {
  if (!currentPreviewRequest(req)) return;
  const frame = req.frame;
  frame.contentWindow.postMessage(
    { __avMediaResult: true, id: req.id, ok: false, banner: banner, error: error, name: name }, '*'
  );
}

// Persists only the devices this request named (see the prompt gate above), so
// a dictation tool approved for a microphone never comes away with a camera.
async function setMediaApproved(req) {
  if (req.video && !cameraApproved) {
    if (!(await setCapabilityApproved('camera_approved', true, msg('detail.permission.cameraFailed'), () => pendingMedia === req && currentPreviewRequest(req)))) return false;
    cameraApproved = true;
  }
  if (req.audio && !microphoneApproved) {
    if (!(await setCapabilityApproved('microphone_approved', true, msg('detail.permission.microphoneFailed'), () => pendingMedia === req && currentPreviewRequest(req)))) return false;
    microphoneApproved = true;
  }
  return true;
}

document.getElementById('media-allow').addEventListener('click', async function() {
  const req = pendingMedia;
  if (!req || req.confirming) return;
  req.confirming = true;
  const opened = await approveAndOpenDirectly(() => setMediaApproved(req), () => pendingMedia === req && currentPreviewRequest(req), document.getElementById('media-allow'));
  req.confirming = false;
  if (!opened || pendingMedia !== req || !currentPreviewRequest(req)) return;
  pendingMedia = null;
  mediaModal.close();
  replyMedia(req, false,
    msg('detail.media.openedDirectly'),
    'NotSupportedError');
});

// Both capability gates request the same app-origin confirmation as the
// toolbar and banner. The module owns the user gesture, placeholder tab and
// browser preference; this legacy script retains the capability transaction.
function approveAndOpenDirectly(approve, stillPending, trigger) {
  return new Promise(function (resolve) {
    document.dispatchEvent(new CustomEvent('jigsmith:open-directly', {
      detail: { approve, stillPending, trigger, resolve }
    }));
  });
}

// Geolocation gate (av-f446): the camera gate's shape, for location, with one
// difference in the reason. A browser could deliver a position into this
// frame, and Chromium does given allow="geolocation", but it would spend this
// page's own location grant. The browser's prompt would name the library, not
// the tool, and the library would hold the visitor's location on the
// artifact's behalf. The frame therefore carries no delegation, and the
// approval is spent on the top-level render, whose Permissions-Policy header
// is built from it.
//
// Every path settles the frame's request, so the artifact's error callback
// runs instead of an app waiting forever on a position that is not coming.
// pendingGeolocation holds the request as an object rather than its id: a
// reloaded frame numbers its requests from 1 again, and an id compared by value
// could mistake a new request for the one the user approved.
let pendingGeolocation = null;
const geoDialog = document.getElementById('geo-modal');
const geoModal = modalFor(geoDialog);
function denyPendingGeolocation() {
  const req = pendingGeolocation;
  pendingGeolocation = null;
  if (req) replyGeolocation(req, false, msg("detail.location.denied"));
}
for (const event of ['modal:closed', 'modal:disconnected']) geoDialog.addEventListener(event, denyPendingGeolocation);
onPreviewReset(() => {
  pendingGeolocation = null;
  geoModal.close();
});

window.addEventListener('message', function(e) {
  const d = e.data;
  if (!d || d.__avGeolocation !== true || d.artifactId !== ID) return;
  const frame = liveArtifactFrame();
  if (!frame || e.source !== frame.contentWindow) return;
  const req = { id: d.id, frame, generation: previewGeneration };
  if (typeof CONNECTION_PROTECTED === 'boolean' && CONNECTION_PROTECTED) {
    replyGeolocation(req, false, msg('detail.geolocation.connected'));
    return;
  }
  if (geolocationApproved) {
    // Nothing to decide. The approval exists; it just isn't spent in this
    // frame. Ask the frame to raise the banner, which offers the top-level
    // render.
    replyGeolocation(req, true, msg('detail.geolocation.openDirectly'));
    return;
  }
  // Not ours to approve: settle it as the denial Block would produce. The
  // owner's approval would not have handed over the visitor's location anyway;
  // the browser asks its own question on the visitor's machine.
  if (!mayApprove() || !geoDialog.isConnected) {
    replyGeolocation(req, false, msg("detail.location.denied"));
    return;
  }
  // A second request while the prompt is open displaces the first. Artifacts
  // commonly call getCurrentPosition and watchPosition back to back, and one
  // prompt for both is right, but the displaced one still gets its error
  // callback.
  if (pendingGeolocation) replyGeolocation(pendingGeolocation, false, msg("detail.location.denied"));
  pendingGeolocation = req;
  geoDialog.querySelector('[data-permission-status]').textContent = '';
  geoModal.show(frame);
});

// Settles one pending geolocation request inside the frame, which then runs
// the artifact's error callback. targetOrigin is '*' because the frame's
// origin is opaque. banner asks the frame to raise the capability banner, as
// replyMedia's does; there is never a position to send.
function replyGeolocation(req, banner, error) {
  if (!currentPreviewRequest(req)) return;
  const frame = req.frame;
  frame.contentWindow.postMessage({ __avGeolocationResult: true, id: req.id, banner: banner, error: error }, '*');
}

async function setGeolocationApproved(req) {
  if (!(await setCapabilityApproved('geolocation_approved', true, msg('detail.permission.locationFailed'), () => pendingGeolocation === req && currentPreviewRequest(req)))) return false;
  geolocationApproved = true;
  return true;
}

document.getElementById('geo-allow').addEventListener('click', async function() {
  const req = pendingGeolocation;
  if (!req || req.confirming) return;
  req.confirming = true;
  const opened = await approveAndOpenDirectly(() => setGeolocationApproved(req), () => pendingGeolocation === req && currentPreviewRequest(req), document.getElementById('geo-allow'));
  req.confirming = false;
  if (!opened || pendingGeolocation !== req || !currentPreviewRequest(req)) return;
  pendingGeolocation = null;
  geoModal.close();
  replyGeolocation(req, false, msg('detail.geolocation.openedDirectly'));
});

// What a blocked origin becomes when the visitor cannot approve it (av-awr4).
//
// This is the whole of the recipient's half of the network model, and it is a
// statement rather than a control: a shared artifact is frozen at whatever its
// owner allowed, and widening that from here would be one person editing
// another person's CSP. Correct — and it fails invisibly unless somebody says
// so, which is what the ticket is actually about. Without this the tool draws
// an empty chart and no surface anywhere mentions the request that died.
//
// It accumulates rather than reporting the first and stopping: an artifact
// reaching four unapproved origins has four things wrong with it, and naming
// one would leave the visitor fixing a list they cannot see the end of. The
// preamble already reports each origin at most once per load, so the set here
// is the set of distinct blocked origins and the guard is belt to that.
const blockedOrigins = [];

function explainBlockedOrigin(origin) {
  const banner = document.getElementById('origin-blocked-banner');
  // Rendered only for a read-only visitor, and this only runs for one — but
  // the two facts are decided in different files, so the null check is what
  // keeps a future divergence a no-op instead of an exception at page load.
  if (!banner || !origin || blockedOrigins.indexOf(origin) !== -1) return;
  blockedOrigins.push(origin);

  // textContent throughout: an origin arrives from the artifact's own blocked
  // request and must never be interpreted as markup on the app origin.
  const headline = document.getElementById('origin-blocked-headline');
  if (headline) {
    headline.textContent = blockedOrigins.length === 1
      ? msg('detail.blockedOrigin.single', { origin })
      : msg('detail.blockedOrigin.several', { count: blockedOrigins.length });
  }
  const list = document.getElementById('origin-blocked-list');
  if (list) {
    const row = document.createElement('div');
    row.className = 'banner-detail-url';
    const code = document.createElement('code');
    code.textContent = origin;
    row.appendChild(code);
    list.appendChild(row);
  }
  banner.hidden = false;
}

// Network permission prompt (av-kmwj): the dialog and its whole behaviour
// live in network-prompt.js (av-6xvs). This page — the only one that embeds a
// render document now that the agent workspace is gone (Exh-xj41) — supplies
// the page-specific pieces it takes as options.
networkPrompt.install({
  frame: liveArtifactFrame,
  artifactId: function () { return ID; },
  readOnly: function () { return !mayApprove(); },
  explain: explainBlockedOrigin,
  report: function (text) {
    const st = document.getElementById('al-status');
    if (st) st.textContent = text;
  },
  reload: reloadArtifact
});

// "Update from source" — only reachable from the controls' ⋮ menu, which the
// server renders only for URL-ingested artifacts (SOURCE_URL is '' otherwise).
// A successful save can wait for an explicit reload. Keep its precondition
// separate from the revision that identifies the code still running.
let pendingRefetch;
document.addEventListener('jigsmith:preview-replacing', () => { pendingRefetch = null; });
async function refetchSource() {
  const warning = msg('detail.refetch.warning', { sourceUrl: SOURCE_URL });
  if (!confirm(warning)) return;
  const st = document.getElementById('al-status');
  st.textContent = msg('detail.refetch.fetching');
  const generation = previewGeneration;
  try {
    const r = await apiFetch('/api/artifacts/' + ID + '/refetch', {
      method: 'POST',
      body: JSON.stringify({expected_source_revision: pendingRefetch?.revision || liveArtifactFrame().dataset.sourceRevision})
    });
    if (!r.ok) {
      const txt = await r.text().catch(() => '');
      st.textContent = msg('detail.refetch.failed', { error: txt.trim() || r.statusText });
      return;
    }
    const data = await r.json().catch(() => ({}));
    if (generation !== previewGeneration) return;
    if (data.updated === false) {
      if (pendingRefetch) offerReload(st, pendingRefetch.note || msg('detail.refetch.upToDate'));
      else st.textContent = msg('detail.refetch.upToDate');
      return;
    }
    const note = refetchNote(data);
    pendingRefetch = { revision: data.artifact.source_revision, note };
    if (note) offerReload(st, note);
    else await reloadArtifact();
  } catch (e) {
    st.textContent = msg('detail.refetch.failed', { error: e.message });
  }
}

// refetchNote names what a refetch left for the user to act on: new origins
// nobody has allowed or refused yet (the response reports them and never
// approves them, av-b17a), and assets that could not be saved into the file.
// Empty when there is nothing to say. Each combination is its own whole
// message, so no sentence is assembled from pieces.
function refetchNote(data) {
  const unapproved = data.footprint_changed ? (data.undecided_origins || []) : [];
  const failures = (data.snapshot && data.snapshot.failures) || [];
  const origins = formatList(unapproved);
  const count = failures.length;
  if (unapproved.length > 0) {
    // The server reports undecided sites even when the owner allows any site.
    if (data.artifact.network_unrestricted) {
      return count ? msg('detail.refetch.unrestrictedOriginsAssets', { origins, count })
        : msg('detail.refetch.unrestrictedOrigins', { origins });
    }
    return count ? msg('detail.refetch.updatedOriginsAssets', { origins, count })
      : msg('detail.refetch.updatedOrigins', { origins });
  }
  if (count > 0) return msg('detail.refetch.updatedAssets', { count });
  return '';
}

// Existing server-rendered toolbar action.
window.refetchSource = refetchSource;

// window.jigsmith.ai calls from the frame (Exh-zue3): consent prompts, the
// authenticated request and the chrome notices live in inference-host.js.
connectInferenceHost({ artifactId: () => ID, title: () => null });
