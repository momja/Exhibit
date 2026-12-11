/* The hosted half of the portable artifact bridge (mct-ioe4).
 *
 * A portable artifact's document runs in the sandboxed frame and may not reach
 * the API. Everything that needs a credential happens here, on the app origin:
 * reading the snapshot at its revision, committing an action's result with that
 * revision as the precondition, and telling every other open view that the
 * revision moved. The frame decides what to render; the host decides what is
 * true.
 *
 * The message vocabulary is docs/designs/portable-format.md §5, and the
 * distinction that matters throughout is between *the frame's pending work* and
 * *the host's durable record of it*. The frame renders a change the moment the
 * handler returns; the host writes the operation down before sending it, so a
 * reload cannot lose what the person just did. The server's operation receipts
 * make the re-send a no-op when the first attempt actually landed.
 *
 * A legacy artifact never sends `hello`, and then none of this runs: the host
 * stays silent and the frame keeps reading and writing through the legacy shim.
 * Local mode is the format's own fallback and it is reached by not answering.
 *
 * Nothing here evaluates artifact code. The frame's messages are data — an
 * operation id, arguments, and a JSON document — and the manifest, the handlers
 * and the renderers stay where they run.
 *
 * ---- Frame identity (format §5.6) ----
 *
 * `hello` arrives from the WindowProxy, and a WindowProxy survives navigation:
 * the window that answers is not necessarily the document that asked, and an
 * arbitrary page can occupy the frame and post the same shape. So no state is
 * ever addressed to the window. The host answers `hello` with a fresh
 * MessageChannel and keeps one end; the document proves which document it is by
 * sending `ready` over that port with the per-viewer channel the render inlined
 * into its bootstrap (the same artifact channel the legacy resync guards reads
 * with). Only then does the host read saved data or post anything into the
 * frame, and every host→frame message travels the verified port tagged with the
 * epoch (handshake generation) it belongs to.
 *
 * The port is invalidated, and its outstanding asynchronous answers discarded,
 * when the frame navigates or reloads, when a read or commit says this page's
 * grant or policy is no longer current, and when the page tears the bridge down.
 * A document that never proves the channel therefore receives nothing at all —
 * not a snapshot, not a committed state, not a conflict report.
 */
import { createStateQueue } from './state-queue.js';

export const MESSAGE_KEY = '__exhibitPortable';

const SNAPSHOT_PATH = (artifactId) => '/api/artifacts/' + encodeURIComponent(artifactId) + '/portable-state';
const COMMIT_PATH = (artifactId) => '/api/artifacts/' + encodeURIComponent(artifactId) + '/portable-state/commit';
const RETRY_BASE_MS = 1000;
const RETRY_MAX_MS = 30000;

export function connectPortableHost(options) {
  const {
    artifactId,
    viewer = '',
    frame = () => null,
    // The snapshot read is a frame bridge, so it presents this page's channel
    // and its navigation-policy token exactly as the legacy resync does. The
    // server refuses a stale page on either (internal/api/state.go).
    policy = '',
    // Commits are the artifact's saved data, not a change to the artifact, so
    // they travel the state entry point. A granted recipient's page is
    // READ_ONLY and STATE_WRITABLE at once; apiFetch would refuse the commit
    // locally, leaving the frame's render in memory and the board unchanged.
    fetchImpl = (path, init) => window.apiStateFetch(path, init),
    queue = createStateQueue({ artifactId, viewer }),
    onChange = () => {},
    retryBaseMs = RETRY_BASE_MS,
    retryMaxMs = RETRY_MAX_MS
  } = options || {};

  // Whether the frame speaks the portable protocol. Until a hello arrives, and
  // again after the frame navigates, this page behaves exactly as it did before
  // the format existed.
  let speaking = false;
  let stateKey = '';
  // The revision the frame has been given. A snapshot equal to it is not sent
  // again: applying it would be a no-op, and posting it would be noise.
  let appliedRevision = null;
  // The artifact source the snapshot was read at. The frame pins every commit
  // to the source its own code came from, and this is the source it can compare
  // that against before deciding whether a conflicted operation may be re-run.
  let sourceRevision = '';
  let flushing = false;
  // A command that arrived while one was being sent. It replaces the record in
  // place (a rebase) or queues behind it, and the flush that is running is not
  // allowed to forget it.
  let flushQueued = false;
  let stopped = false;
  let retryTimer = null;
  let retryMs = retryBaseMs;
  // A conflict is the one case the host does not resolve on its own: the frame
  // holds the pending operation and must rebase it, or the person must decide.
  let conflict = null;
  // The last failure worth showing. It survives the routine reports that follow
  // a send, because a banner that appeared and vanished within one turn would
  // report a failure nobody could read.
  let failure = null;

  // The established MessagePort and the epoch it belongs to. epoch names one
  // document in the frame: it advances on every handshake and every
  // invalidation, so an answer that returns after a navigation, a revoke or a
  // policy change is recognisably stale and is dropped instead of delivered.
  let port = null;
  let verified = false;
  let epoch = 0;
  let watchedFrame = null;

  // The channel the render inlined for this page — the same value the legacy
  // resync presents, read from the same place. It is per artifact and viewer,
  // stable across reloads, and unguessable: a document that navigated the frame
  // does not have it.
  function channel() {
    const element = frame();
    const value = element && element.dataset ? element.dataset.artifactChannel : '';
    return typeof value === 'string' ? value : '';
  }

  function closePort() {
    if (!port) return;
    const closing = port;
    port = null;
    verified = false;
    try {
      closing.onmessage = null;
      closing.close();
    } catch {
      // A port whose document is already gone is already closed.
    }
  }

  // invalidate drops the current document's port and moves the epoch. Anything
  // still in flight for the old epoch is discarded when it lands.
  function invalidate() {
    epoch++;
    closePort();
    // The next document has rendered nothing yet, so its snapshot must be sent
    // even if the revision is the one this page last saw.
    appliedRevision = null;
    return epoch;
  }

  // post is the only way state leaves this page for the frame: over the
  // established port, for the epoch it was established in, never a window.
  function post(type, fields, at) {
    if (!verified || !port || at !== epoch) return;
    port.postMessage(Object.assign({
      [MESSAGE_KEY]: true,
      artifactId,
      type
    }, fields, { epoch }));
  }

  function report(extra) {
    extra = extra || {};
    if ('error' in extra) failure = extra.error || null;
    const rejected = queue.entries().filter((record) => record.status === 'rejected');
    const reason = rejected.length ? rejected[0].reason || 'refused' : null;
    onChange({
      speaking,
      pending: queue.size(),
      conflict,
      revision: appliedRevision,
      durable: extra.durable,
      error: failure,
      // Held work the server refused. The page can offer the person the one
      // decision that is theirs — apply it to the artifact as it is now, or let
      // it go — instead of reporting a count of something invisible.
      rejected: rejected.length,
      rejection: reason,
      recoverable: reason !== null && reason !== 'operation_reused' && reason !== 'artifact_not_portable'
    });
  }

  // parseDocument turns one saved value into the state document. The frame
  // renders JSON, and a value that is not JSON is not a document it can render —
  // an empty one is the safe answer, and the next commit replaces it.
  function parseDocument(raw) {
    if (typeof raw !== 'string' || raw === '') return {};
    try {
      const parsed = JSON.parse(raw);
      return parsed && typeof parsed === 'object' ? parsed : {};
    } catch {
      return {};
    }
  }

  // bridgeHeaders present the channel and provenance the state read guard
  // checks. No channel means this page is not this frame's bridge, and then it
  // reads nothing.
  function bridgeHeaders() {
    const value = channel();
    if (!value) return null;
    const headers = {
      'Cache-Control': 'no-store',
      'X-Exhibit-State-Channel': value
    };
    if (typeof policy === 'string' && policy !== '') headers['X-Exhibit-Relay-Policy'] = policy;
    return headers;
  }

  async function refresh({ force = false } = {}) {
    if (!speaking || stopped) return null;
    const at = epoch;
    const headers = bridgeHeaders();
    if (!headers) return null;
    let response;
    try {
      response = await fetchImpl(SNAPSHOT_PATH(artifactId), { headers });
    } catch {
      if (at === epoch) report({ error: 'offline' });
      return null;
    }
    // The frame moved while this read was on the wire: the document that asked
    // is gone, and the answer belongs to nobody.
    if (at !== epoch) return null;
    if (!response || !response.ok) {
      // A revoked grant, a deleted artifact, a stale channel or an out-of-date
      // policy: say so, and stop addressing the document that is in the frame.
      if (response && (response.status === 401 || response.status === 403 || response.status === 404)) {
        invalidate();
      }
      report({ error: response ? 'unavailable' : 'offline' });
      return null;
    }
    const body = await response.json().catch(() => null);
    if (at !== epoch) return null;
    if (!body || typeof body.revision !== 'string') return null;
    retryMs = retryBaseMs;
    if (typeof body.source_revision === 'string') sourceRevision = body.source_revision;
    if (!force && body.revision === appliedRevision) {
      // The notification we just received is the snapshot already rendered. The
      // frame ignores a revision it has seen, and so does this.
      handOverPending();
      return body;
    }
    appliedRevision = body.revision;
    post('snapshot', {
      revision: body.revision,
      sourceRevision,
      state: parseDocument(body.state && body.state[stateKey]),
      stateKey
    }, at);
    report({ pending: queue.size() });
    // The frame is the only party that can run a handler, so the durable queue
    // goes back to the document rather than being committed from here.
    handOverPending();
    return body;
  }

  // handOverPending gives the verified document the records this page holds.
  // Only the frame can rebase or re-run an operation, and only the frame knows
  // the document the record produces, so a record written before a reload is
  // the frame's to commit. Nothing is sent from here: the frame answers with a
  // commit at the revision it has, and that commit is what this page sends.
  function handOverPending() {
    if (!verified || !port) return;
    const records = queue.entries();
    if (records.length === 0) return;
    post('pending', { operations: records.map(transferable) }, epoch);
  }

  // transferable is the record as the frame's runtime reads it: the command's
  // identity and everything needed to rebase it, and nothing about this page.
  function transferable(record) {
    return {
      operationId: record.operationId,
      action: record.action || '',
      actionVersion: Number(record.actionVersion) || 0,
      args: record.args,
      date: record.date,
      today: record.today || '',
      baseRevision: record.baseRevision || '',
      sourceRevision: record.sourceRevision || '',
      document: record.document && typeof record.document === 'object' ? record.document : {},
      retry: record.retry === 'replay' ? 'replay' : 'none',
      actionHash: record.actionHash || '',
      status: record.status === 'rejected' ? 'rejected' : 'queued',
      reason: record.reason || null,
      // The person already chose to apply this work to an artifact newer than
      // the one that produced it. A reload must not turn that decision back
      // into a question.
      recovered: record.recovered === true
    };
  }

  function scheduleFlush() {
    if (stopped || retryTimer !== null) return;
    retryTimer = setTimeout(() => {
      retryTimer = null;
      flush();
    }, retryMs);
  }

  // flush sends the head of the durable queue. One operation per answer is the
  // ordering guarantee (format §5.3): the frame offers its next operation only
  // after this one is answered, which is what lets an acknowledgement move the
  // queue onto the revision it produced.
  //
  // Nothing is dropped here. A commit removes the record; a conflict, a refusal
  // and an offline send all keep it, and the page says why.
  async function flush() {
    if (stopped || !speaking || !stateKey) return;
    if (flushing) {
      flushQueued = true;
      return;
    }
    // A commit is the artifact's data leaving this page, so it travels the
    // verified port and nowhere else. With no port the queue waits for the next
    // handshake to hand it to a document that can run it.
    if (!verified || !port) return;
    if (queue.size() === 0) {
      report({ pending: 0 });
      return;
    }
    flushing = true;
    let outcome = 'idle';
    try {
      await queue.withLock(async () => {
        const operation = queue.entries()[0];
        if (!operation) return;
        // A refused record is the person's decision now: sending it again
        // unchanged would refuse again, and anything behind it was computed on
        // top of a change that is not there.
        if (operation.status === 'rejected') return;
        outcome = await send(operation);
        if (outcome === 'committed') {
          // Remove the record only if it is still the one that was sent: a
          // rebase that replaced it while the answer was on the wire is newer
          // work, and dropping it would lose the person's change.
          const head = queue.entries()[0];
          if (head && head.operationId === operation.operationId &&
              JSON.stringify(head.document) === JSON.stringify(operation.document)) {
            queue.remove(operation.operationId);
          }
          retryMs = retryBaseMs;
        }
      });
    } finally {
      flushing = false;
    }
    const durable = queue.entries().every((record) => record.durable !== false);
    report({ pending: queue.size(), durable });
    if (outcome === 'retry') {
      retryMs = Math.min(retryMs * 2, retryMaxMs);
      scheduleFlush();
    }
    if (flushQueued) {
      flushQueued = false;
      flush();
    }
  }

  // send commits one operation. It returns one of four words, because each of
  // them changes what the host does next:
  //   committed  the server has it; drop the record and move the revision
  //   conflict   refetch, tell the frame, keep the record
  //   held       could not be sent and will not be retried on a timer (a
  //              refusal, a source change, a lost authority); the record stays
  //   retry      worth trying again (offline, a 5xx)
  async function send(operation) {
    // The document this commit was computed for. An answer that returns after
    // the frame moved is applied to the queue, never delivered to the new
    // document as if it had asked.
    const at = epoch;
    let response;
    try {
      response = await fetchImpl(COMMIT_PATH(artifactId), {
        method: 'POST',
        body: JSON.stringify(commitBody(operation))
      });
    } catch {
      // Offline is not a refusal: the record stays and the page says so. This is
      // the one outcome where the person keeps a change Exhibit has never seen.
      report({ error: 'offline', pending: queue.size() });
      return 'retry';
    }
    if (!response) {
      report({ error: 'offline', pending: queue.size() });
      return 'retry';
    }
    if (response.ok) {
      const body = await response.json().catch(() => null);
      if (!body || typeof body.revision !== 'string') return 'retry';
      appliedRevision = body.revision;
      // The queue moved: whatever failed before is no longer the news.
      conflict = null;
      failure = null;
      post('committed', {
        operationId: operation.operationId,
        revision: body.revision,
        state: operation.document
      }, at);
      return 'committed';
    }
    // The page's authority or policy is gone; nothing this bridge could send
    // next would be accepted either. Stop addressing the frame, and keep the
    // records: they are this viewer's work and become sendable again if the
    // grant comes back.
    if (response.status === 401 || response.status === 403 || response.status === 404) {
      invalidate();
      report({ error: 'unavailable', pending: queue.size() });
      return 'held';
    }
    const body = await response.json().catch(() => ({}));
    const code = body && body.code;
    if (response.status === 409 && code === 'state_conflict') {
      conflict = {
        operationId: operation.operationId,
        expected: body.expected || operation.baseRevision,
        current: body.current || ''
      };
      const snapshot = await refresh({ force: true });
      post('conflict', {
        operationId: operation.operationId,
        revision: snapshot ? snapshot.revision : body.current || '',
        state: snapshot ? parseDocument(snapshot.state && snapshot.state[stateKey]) : {},
        sourceRevision,
        // Only an action that declares `retry: replay` may be re-run without
        // asking, and only at the version and source that produced it (format
        // §5.3). The frame owns that policy; the host states the fact and lets
        // it decide.
        retryable: operation.retry === 'replay'
      }, at);
      report({ pending: queue.size() });
      return 'conflict';
    }
    if (response.status === 409 && code === 'source_conflict') {
      // The artifact's code changed after this operation was built. Re-running
      // it here would execute old work under new rules, which is the person's
      // decision, not a retry. The record stays for an explicit recover.
      markRejected(operation.operationId, 'source_conflict');
      failure = 'source_conflict';
      refresh({ force: true });
      report({ error: 'source_conflict', pending: queue.size() });
      return 'held';
    }
    if (response.status >= 500) {
      report({ error: 'unavailable', pending: queue.size() });
      return 'retry';
    }
    // 400 invalid commit, 409 operation_reused, 409 artifact_not_portable: none
    // of these become true by trying again, and none of them is a reason to
    // throw away what the person did. The record is held with its reason and the
    // page offers recover or discard.
    markRejected(operation.operationId, code || 'refused');
    failure = code || 'refused';
    report({ pending: queue.size() });
    return 'held';
  }

  // commitBody is the revisioned commit the store checks: the revision the
  // operation was computed against, the source its code came from when the
  // frame knew one, and the document it produces.
  function commitBody(operation) {
    const body = {
      expected_revision: operation.baseRevision,
      operation_id: operation.operationId,
      // The receipt binds an operation id to the implementation that produced
      // it. The frame supplies the hash when it knows one; the action id and
      // version are the strongest stable identity available otherwise.
      action_hash: operation.actionHash || (operation.action + '@v' + operation.actionVersion),
      set: { [operation.stateKey || stateKey]: JSON.stringify(operation.document) },
      delete: []
    };
    if (operation.sourceRevision) body.expected_source_revision = operation.sourceRevision;
    return body;
  }

  // markRejected keeps a record the server refused and tells the frame, which
  // renders the held work and offers the person the decision. It is deliberately
  // not a removal: a refusal is a fact about this attempt, not permission to
  // discard the change. The message the person reads is the frame's and the
  // page's own, chosen from the code, so there is one wording per surface.
  function markRejected(operationId, reason) {
    if (!mirrorRejected(operationId, reason)) return;
    post('rejected', { operationId, code: reason }, epoch);
  }

  // mirrorRejected records the decision without telling the frame, which is
  // what a decision the frame made needs: it already knows.
  function mirrorRejected(operationId, reason) {
    const records = queue.entries();
    const at = records.findIndex((record) => record.operationId === operationId);
    if (at < 0) return false;
    records[at] = { ...records[at], status: 'rejected', reason };
    queue.enqueue(records[at]);
    return true;
  }

  // enqueue is the commit path's front door: write the operation down first,
  // then send it. The frame has already rendered it, so the record is the only
  // thing standing between the change and a page reload.
  function enqueue(message) {
    if (typeof message.operationId !== 'string' || message.operationId === '') return;
    // The frame rebased the held operation and can now resume its queue.
    if (conflict && conflict.operationId === message.operationId) {
      conflict = null;
      failure = null;
      retryMs = retryBaseMs;
    }
    const record = {
      operationId: message.operationId,
      action: typeof message.action === 'string' ? message.action : '',
      actionVersion: Number(message.actionVersion) || 0,
      args: message.args,
      date: message.date,
      // The admission date travels with the command, so a rebase after a reload
      // is still the day the person submitted it (format §3.1).
      today: typeof message.today === 'string' ? message.today : '',
      baseRevision: typeof message.baseRevision === 'string' ? message.baseRevision : '',
      // The source the frame's code came from, pinned on the commit itself. A
      // source edit after this is refused rather than applied under the new
      // rules (format §5.3).
      sourceRevision: typeof message.sourceRevision === 'string' ? message.sourceRevision : '',
      // The frame names the key its document belongs to; this page's handshake
      // key is the fallback for a record written by an older runtime.
      stateKey: typeof message.stateKey === 'string' && message.stateKey !== '' ? message.stateKey : stateKey,
      document: message.state && typeof message.state === 'object' ? message.state : {},
      actionHash: typeof message.actionHash === 'string' ? message.actionHash : '',
      // The action's retry policy is the frame's knowledge, not the host's: it
      // is declared next to the handler. The frame passes it alongside the
      // commit so a conflict can say whether the operation may be re-run
      // without asking (format §2.2). Absent means "not retryable".
      retry: message.retry === 'replay' ? 'replay' : 'none',
      status: 'queued',
      reason: null,
      queuedAt: Date.now()
    };
    const { durable } = queue.enqueue(record);
    report({ pending: queue.size(), durable });
    flush();
  }

  // recoverRejected is the page's Retry button when records were refused. The
  // records are queued again before the frame is asked, so a frame that never
  // answers leaves the work pending rather than lost, and the next handshake
  // hands it over.
  function recoverRejected() {
    const ids = queue.entries()
      .filter((record) => record.status === 'rejected' && record.reason !== 'operation_reused' && record.reason !== 'artifact_not_portable')
      .map((record) => record.operationId);
    recoverOperations(ids);
  }

  function recoverOperations(operationIds) {
    const held = operationIds.filter(Boolean);
    if (held.length === 0) return;
    const records = queue.entries();
    held.forEach((operationId) => {
      const at = records.findIndex((record) => record.operationId === operationId);
      if (at < 0) return;
      records[at] = { ...records[at], status: 'queued', reason: null, recovered: true };
      queue.enqueue(records[at]);
    });
    conflict = null;
    failure = null;
    retryMs = retryBaseMs;
    // The verified document is the only party that can run the handler and
    // produce the document to commit, so nothing is sent from here: it answers
    // with a commit and that commit is what this page sends. If no document is
    // there, the record waits for the next handshake to hand it over.
    post('recover', { operationIds: held }, epoch);
    report({ pending: queue.size(), durable: true });
  }

  function discardOperations(operationIds) {
    const gone = operationIds.filter(Boolean);
    gone.forEach((operationId) => {
      queue.remove(operationId);
      if (conflict && conflict.operationId === operationId) conflict = null;
      post('discarded', { operationId }, epoch);
    });
    if (gone.length === 0) return;
    failure = null;
    report({ pending: queue.size(), durable: true });
  }

  // hello starts a handshake. The message arrived over the window, so it says
  // only that some document wants to talk; the channel it names must match the
  // one this page rendered before a port is offered. The offer carries no state,
  // so handing a port to the wrong document gives it nothing to read, and the
  // `ready` proof below is what actually opens the bridge.
  function onHello(message) {
    const expected = channel();
    if (!expected || message.channel !== expected) return;
    watchFrame();
    handshake();
  }

  function handshake() {
    const element = frame();
    const expected = channel();
    if (stopped || !element || !element.contentWindow || !expected) return;
    // A hello while a port is established means a new document booted (a
    // reload, a navigation back to the artifact). The old port belongs to the
    // document that is gone.
    invalidate();
    const at = epoch;
    const pair = new MessageChannel();
    port = pair.port1;
    verified = false;
    port.onmessage = (event) => onPortMessage(event, at);
    // The frame's origin is opaque, so the window is addressed as '*'; the
    // channel proof, not the target origin, is what admits the document. No
    // channel value and no state travel in this message.
    try {
      element.contentWindow.postMessage({
        [MESSAGE_KEY]: true,
        artifactId,
        type: 'port',
        epoch: at
      }, '*', [pair.port2]);
    } catch {
      // A frame that went away between hello and the offer needs no port.
      invalidate();
    }
  }

  // onPortMessage is the verified side of the handshake and everything after
  // it. Before `ready`, nothing but a correct proof is accepted, so a document
  // that merely holds the transferred port cannot commit or read anything.
  function onPortMessage(event, at) {
    if (stopped || at !== epoch || !port) return;
    const message = event.data;
    if (!message || message[MESSAGE_KEY] !== true || message.artifactId !== artifactId) return;
    if (!verified) {
      if (!provesIdentity(message, at)) {
        // One wrong proof ends this handshake; the frame's next hello starts a
        // clean one. Leaving the port open would invite a retry against the
        // same unproven document.
        invalidate();
        return;
      }
      verified = true;
      speaking = true;
      stateKey = message.stateKey;
      // The snapshot is fetched only now, after the document proved it holds
      // the channel this page rendered.
      refresh({ force: true });
      return;
    }
    if (message.epoch !== at) return;
    switch (message.type) {
      case 'hello':
        // A re-announcement on the established port (a reconnect), not a new
        // document: keep the port and re-read the snapshot.
        if (typeof message.stateKey === 'string' && message.stateKey !== '') stateKey = message.stateKey;
        refresh({ force: true });
        return;
      case 'commit':
        enqueue(message);
        return;
      case 'ack':
        // The frame applied our committed snapshot. The record is already gone;
        // this only confirms it.
        return;
      case 'held':
        // The frame decided this record cannot be committed — a conflict it may
        // not replay, an action or version that no longer exists. The durable
        // record follows that decision so the page can offer recover or discard;
        // nothing is sent back, because the frame already knows.
        mirrorRejected(message.operationId, message.code || 'held');
        report({ pending: queue.size() });
        return;
      case 'error':
        report({ error: message.code || 'handler_error' });
        return;
      default:
        return;
    }
  }

  // provesIdentity is the handshake's one check: the port answered, but only
  // the document rendered with this page's channel knows the channel value, and
  // only the document that answered this offer knows the epoch.
  function provesIdentity(message, at) {
    const expected = channel();
    return message.type === 'ready' &&
      message.epoch === at &&
      typeof expected === 'string' && expected !== '' &&
      message.channel === expected &&
      typeof message.stateKey === 'string' && message.stateKey !== '';
  }

  // handleMessage is the window listener. Only `hello` is accepted here now;
  // every message that carries a commit, an acknowledgement or a report travels
  // the verified port, so a document that cannot prove the channel cannot even
  // enqueue work.
  function handleMessage(event) {
    if (stopped) return;
    const element = frame();
    // The frame is sandboxed, so its origin is the opaque "null" and proves
    // nothing; identity is the window that posted, exactly as the legacy shim
    // bridge establishes it. That is only the first half — see the port proof.
    if (!element || !element.contentWindow || event.source !== element.contentWindow) return;
    const message = event.data;
    if (!message || message[MESSAGE_KEY] !== true || message.artifactId !== artifactId) return;
    if (message.type !== 'hello') return;
    onHello(message);
  }

  // A load event means the document in the frame changed. Its WindowProxy is
  // the same object, so the port must be dropped rather than kept: a port is
  // bound to a document, and this page no longer knows which document that is.
  // The browser would refuse to deliver through a port whose other end was
  // destroyed, but retiring it here also drops the answers still on the wire
  // and puts the page back on the legacy path until a document speaks up.
  //
  // The load of the document that already handshook fires too, and cannot be
  // told apart from a navigation from here — a child's DOMContentLoaded and a
  // parent's iframe load are separate tasks, in either order. So a frame that
  // was speaking is asked to announce itself again. The same document answers
  // with one hello (it is live, so it does not retry); a document that does not
  // know the protocol, or does not hold the channel, answers nothing and gets
  // nothing.
  function onFrameLoad() {
    if (stopped) return;
    const wasSpeaking = speaking;
    speaking = false;
    stateKey = '';
    invalidate();
    if (wasSpeaking) requestReannounce();
    report();
  }

  // requestReannounce carries no channel and no state: it is a request for the
  // document in the frame to start a handshake, not an admission of one.
  function requestReannounce() {
    const element = frame();
    if (!element || !element.contentWindow) return;
    try {
      element.contentWindow.postMessage({
        [MESSAGE_KEY]: true,
        artifactId,
        type: 'reconnect'
      }, '*');
    } catch {
      // A frame that is going away needs no prompt.
    }
  }

  function watchFrame() {
    const element = frame();
    if (!element || element === watchedFrame || typeof element.addEventListener !== 'function') return;
    if (watchedFrame && typeof watchedFrame.removeEventListener === 'function') {
      watchedFrame.removeEventListener('load', onFrameLoad);
    }
    watchedFrame = element;
    watchedFrame.addEventListener('load', onFrameLoad);
  }

  watchFrame();
  window.addEventListener('message', handleMessage);

  return {
    // speaking is what detail.js checks before it uses the legacy map handshake:
    // a frame that speaks the portable protocol gets snapshots, and running both
    // channels over one document would be two sources of truth for one render.
    speaking: () => speaking,
    revision: () => appliedRevision,
    pending: () => queue.size(),
    // refresh is the page's "something changed" hook: the state subscription
    // calls it, and so does the visibility resync, so a missed notification and
    // a reconnect converge on the same path.
    refresh,
    // invalidate drops the established document and its queued answers without
    // forgetting that the page speaks the protocol. detail.js calls it when the
    // subscription says access changed; the next snapshot read confirms what is
    // still reachable and the frame's next hello starts a new handshake.
    invalidate,
    // retry is the person's "try again" on a conflict or a stuck queue. Held
    // work that the server refused is recovered — applied to the artifact as it
    // is now — rather than only refetched, because a refetch alone would leave
    // the same record in the same place.
    retry() {
      if (queue.entries().some((record) => record.status === 'rejected')) {
        recoverRejected();
        return;
      }
      conflict = null;
      retryMs = retryBaseMs;
      refresh({ force: true });
    },
    // recover is the explicit decision to apply one held operation to the
    // artifact as it is now. It is the only path that may move work to a newer
    // source or action version.
    recover(operationId) {
      recoverOperations([operationId]);
    },
    // discard lets go of held work the person chose not to apply. The frame is
    // told so it can stop rendering a change that will never be saved.
    discard(operationId) {
      discardOperations([operationId]);
    },
    discardRejected() {
      discardOperations(queue.entries().filter((record) => record.status === 'rejected')
        .map((record) => record.operationId));
    },
    flush,
    stop() {
      stopped = true;
      if (retryTimer !== null) clearTimeout(retryTimer);
      retryTimer = null;
      invalidate();
      if (watchedFrame && typeof watchedFrame.removeEventListener === 'function') {
        watchedFrame.removeEventListener('load', onFrameLoad);
      }
      watchedFrame = null;
      window.removeEventListener('message', handleMessage);
    }
  };
}
