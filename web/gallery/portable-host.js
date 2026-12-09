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
    fetchImpl = (path, init) => window.apiFetch(path, init),
    queue = createStateQueue({ artifactId, viewer }),
    onChange = () => {},
    retryBaseMs = RETRY_BASE_MS,
    retryMaxMs = RETRY_MAX_MS
  } = options || {};

  // Whether the frame speaks the portable protocol. Until a hello arrives this
  // page behaves exactly as it did before the format existed.
  let speaking = false;
  let stateKey = '';
  // The revision the frame has been given. A snapshot equal to it is not sent
  // again: applying it would be a no-op, and posting it would be noise.
  let appliedRevision = null;
  let flushing = false;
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

  function post(type, fields) {
    const element = frame();
    if (!element || !element.contentWindow) return;
    element.contentWindow.postMessage(
      Object.assign({ [MESSAGE_KEY]: true, artifactId, type }, fields), '*');
  }

  function report(extra) {
    extra = extra || {};
    if ('error' in extra) failure = extra.error || null;
    onChange({
      speaking,
      pending: queue.size(),
      conflict,
      revision: appliedRevision,
      durable: extra.durable,
      error: failure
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

  async function refresh({ force = false } = {}) {
    if (!speaking || stopped) return null;
    let response;
    try {
      response = await fetchImpl(SNAPSHOT_PATH(artifactId), { headers: { 'Cache-Control': 'no-store' } });
    } catch {
      report({ error: 'offline' });
      return null;
    }
    if (!response || !response.ok) {
      // A revoked grant or a deleted artifact: say so, and leave the frame on
      // the last snapshot it rendered rather than blanking it.
      report({ error: response ? 'unavailable' : 'offline' });
      return null;
    }
    const body = await response.json().catch(() => null);
    if (!body || typeof body.revision !== 'string') return null;
    retryMs = retryBaseMs;
    if (!force && body.revision === appliedRevision) {
      // The notification we just received is the snapshot already rendered. The
      // frame ignores a revision it has seen, and so does this.
      flush();
      return body;
    }
    appliedRevision = body.revision;
    post('snapshot', {
      revision: body.revision,
      state: parseDocument(body.state && body.state[stateKey]),
      stateKey
    });
    report({ pending: queue.size() });
    flush();
    return body;
  }

  function scheduleFlush() {
    if (stopped || retryTimer !== null) return;
    retryTimer = setTimeout(() => {
      retryTimer = null;
      flush();
    }, retryMs);
  }

  // flush sends the durable queue in order, one operation at a time. Every
  // outcome either removes the record (committed, or permanently refused) or
  // keeps it (offline, conflict), so nothing the person did is dropped without
  // being reported.
  async function flush() {
    if (stopped || flushing || conflict || !speaking || !stateKey) return;
    const pending = queue.entries();
    if (pending.length === 0) {
      report({ pending: 0 });
      return;
    }
    flushing = true;
    let durable = true;
    try {
      await queue.withLock(async () => {
        while (!stopped && !conflict) {
          const records = queue.entries();
          const operation = records[0];
          if (!operation) break;
          const outcome = await send(operation);
          if (outcome === 'retry') break;
          if (outcome === 'committed') {
            queue.remove(operation.operationId);
            retryMs = retryBaseMs;
            continue;
          }
          // A conflict leaves the operation queued and stops the queue: the
          // operations behind it were computed from a revision that is no
          // longer current either, so sending them would only multiply the
          // same conflict.
          if (outcome === 'conflict') break;
          queue.remove(operation.operationId);
        }
      });
      durable = queue.entries().every((record) => record.durable !== false);
    } finally {
      flushing = false;
    }
    report({ pending: queue.size(), durable });
    if (!conflict && queue.size() > 0) {
      retryMs = Math.min(retryMs * 2, retryMaxMs);
      scheduleFlush();
    }
  }

  // send commits one operation. It returns one of four words, because each of
  // them changes what the host does next:
  //   committed  the server has it; drop the record and move the revision
  //   conflict   refetch, tell the frame, keep the record
  //   refused    can never succeed; drop it and say why
  //   retry      worth trying again (offline, a 5xx)
  async function send(operation) {
    let response;
    try {
      response = await fetchImpl(COMMIT_PATH(artifactId), {
        method: 'POST',
        body: JSON.stringify({
          expected_revision: operation.baseRevision,
          operation_id: operation.operationId,
          // The receipt binds an operation id to the implementation that
          // produced it. The frame supplies the hash when it knows one; the
          // action id and version are the strongest stable identity available
          // otherwise.
          action_hash: operation.actionHash || (operation.action + '@v' + operation.actionVersion),
          set: { [stateKey]: JSON.stringify(operation.document) },
          delete: []
        })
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
      });
      return 'committed';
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
        // Only an action that declares `retry: replay` may be re-run without
        // asking, and only at the version that produced it (format §6.4). The
        // frame owns that policy; the host states the fact and lets it decide.
        retryable: operation.retry === 'replay'
      });
      report({ pending: queue.size() });
      return 'conflict';
    }
    if (response.status >= 500) {
      report({ error: 'unavailable', pending: queue.size() });
      return 'retry';
    }
    // 400 invalid commit, 409 operation_reused, 409 artifact_not_portable, 403,
    // 404: none of these become true by trying again.
    report({ error: code || 'refused', pending: queue.size() });
    return 'refused';
  }

  // enqueue is the commit path's front door: write the operation down first,
  // then send it. The frame has already rendered it, so the record is the only
  // thing standing between the change and a page reload.
  function enqueue(message) {
    if (typeof message.operationId !== 'string' || message.operationId === '') return;
    // A re-sent commit is the frame rebasing the operation this host reported as
    // conflicted: it re-ran the handler against the snapshot and is offering
    // the result at the new revision. Holding the queue for a conflict no longer
    // describes this record, so it may go (format §5.2).
    if (conflict && conflict.operationId === message.operationId) {
      conflict = null;
    }
    // A commit for the operation a conflict is holding is the frame's answer to
    // that conflict: it re-ran a `retry: replay` action against the snapshot the
    // host just sent and is offering it at the new revision. The conflict has
    // been answered, so it stops holding the queue.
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
      baseRevision: typeof message.baseRevision === 'string' ? message.baseRevision : '',
      document: message.state && typeof message.state === 'object' ? message.state : {},
      actionHash: typeof message.actionHash === 'string' ? message.actionHash : '',
      // The action's retry policy is the frame's knowledge, not the host's: it
      // is declared next to the handler. The frame passes it alongside the
      // commit so a conflict can say whether the operation may be re-run
      // without asking (format §2.2). Absent means "not retryable".
      retry: message.retry === 'replay' ? 'replay' : 'none',
      queuedAt: Date.now()
    };
    const { durable } = queue.enqueue(record);
    report({ pending: queue.size(), durable });
    flush();
  }

  function onHello(message) {
    if (typeof message.stateKey !== 'string' || message.stateKey === '') return;
    speaking = true;
    stateKey = message.stateKey;
    // A hello can arrive after an edit replaced the document, and then it is a
    // *different* document holding a different `stateKey`. The newest hello
    // always wins the key, and the snapshot is re-read and re-sent even if the
    // revision has not moved: the frame that just loaded has rendered nothing
    // yet. Applying a snapshot twice is a no-op for the frame.
    refresh({ force: true });
  }

  function handleMessage(event) {
    if (stopped) return;
    const element = frame();
    // The frame is sandboxed, so its origin is the opaque "null" and proves
    // nothing; identity is the window that posted, exactly as the legacy shim
    // bridge establishes it.
    if (!element || !element.contentWindow || event.source !== element.contentWindow) return;
    const message = event.data;
    if (!message || message[MESSAGE_KEY] !== true || message.artifactId !== artifactId) return;
    switch (message.type) {
      case 'hello':
        onHello(message);
        return;
      case 'commit':
        enqueue(message);
        return;
      case 'ack':
        // The frame applied our committed snapshot. The record is already gone;
        // this only confirms it.
        return;
      case 'error':
        report({ error: message.code || 'handler_error' });
        return;
      default:
        return;
    }
  }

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
    // retry is the person's "try again" on a conflict or a stuck queue.
    retry() {
      conflict = null;
      retryMs = retryBaseMs;
      refresh({ force: true });
    },
    flush,
    stop() {
      stopped = true;
      if (retryTimer !== null) clearTimeout(retryTimer);
      retryTimer = null;
      window.removeEventListener('message', handleMessage);
    }
  };
}
