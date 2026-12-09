/* Durable pending-operation queue for the hosted artifact page.
 *
 * The artifact frame renders a committed change immediately and tells the host
 * about it afterwards. Between those two moments the change exists only in the
 * frame's memory, and a page reload, a crash or a closed tab would lose it —
 * which is the same thing as the artifact silently discarding what the person
 * just did. So the host writes the operation down before it sends anything, and
 * keeps it until the server acknowledges it (portable-artifact-actions §3).
 *
 * What lives here is only the *record*. Sending, retrying and the frame
 * conversation belong to portable-host.js; keeping the two apart is what lets
 * the queue be tested by restarting it, with no network in sight.
 *
 * One owner across tabs. Several tabs of one artifact share this storage, and
 * two of them flushing the same operation would send it twice. Web Locks
 * (`navigator.locks`) is the platform's answer and is used when present; the
 * fallback is best-effort, which is the honest description of localStorage
 * without a lock. The server's operation receipts are the backstop either way:
 * an operation id that arrives twice commits once.
 */

const PREFIX = 'exhibit:portable-pending:';

export function queueKey(artifactId, viewer) {
  return PREFIX + artifactId + ':' + (viewer || 'anonymous');
}

// memoryFallback keeps the queue working when storage refuses. A browser with
// storage disabled, or full, must not turn "log a run" into an unhandled
// exception: the change is still applied in the frame, and the host still tries
// to send it. It is only the reload guarantee that is lost, so the loss is
// reported as `durable: false` rather than swallowed.
const memoryFallback = new Map();

function read(storage, key) {
  // Storage first, the in-memory fallback second. The fallback is only ever
  // written when storage refused a write, so a surviving storage value is the
  // authoritative one and this order is what keeps the two from disagreeing.
  let raw = null;
  try {
    raw = storage ? storage.getItem(key) : null;
  } catch {
    raw = null;
  }
  if (!raw) raw = memoryFallback.get(key) ?? null;
  if (!raw) return [];
  try {
    const parsed = JSON.parse(raw);
    return Array.isArray(parsed) ? parsed.filter(validRecord) : [];
  } catch {
    // Corrupt storage is not an operation. Refusing to load it would make the
    // page unusable for a reason the person cannot act on; dropping it loses
    // only work that is already unreadable.
    return [];
  }
}

// A record without an operation id cannot be committed and cannot be
// deduplicated, so it is not pending work — it is debris.
function validRecord(record) {
  return !!record && typeof record === 'object' && typeof record.operationId === 'string' && record.operationId !== '';
}

function write(storage, key, records) {
  const raw = JSON.stringify(records);
  try {
    if (!storage) throw new Error('no storage');
    storage.setItem(key, raw);
    memoryFallback.delete(key);
    return true;
  } catch {
    memoryFallback.set(key, raw);
    return false;
  }
}

export function createStateQueue({ artifactId, viewer, storage } = {}) {
  const key = queueKey(artifactId, viewer);
  const store = storage === undefined ? safeStorage() : storage;

  function entries() {
    return read(store, key);
  }

  return {
    key,

    entries,

    size() {
      return entries().length;
    },

    // enqueue records one operation and returns whether the record is durable.
    // An operation id already present is replaced in place: a re-sent commit
    // after a conflict is the same piece of work under a new base revision, not
    // a second one.
    enqueue(operation) {
      const records = entries();
      const at = records.findIndex((record) => record.operationId === operation.operationId);
      if (at >= 0) records[at] = operation;
      else records.push(operation);
      return { durable: write(store, key, records), pending: records.length };
    },

    // remove drops one acknowledged operation. Removing an operation that is
    // no longer there succeeds: "it must not be pending" is already true.
    remove(operationId) {
      const records = entries().filter((record) => record.operationId !== operationId);
      write(store, key, records);
      return records.length;
    },

    clear() {
      write(store, key, []);
    },

    // withLock serialises a flush across every tab of this artifact. The
    // callback runs only when nobody else holds the lock, so a second tab's
    // flush is skipped rather than queued behind a send it would duplicate.
    // Without Web Locks it runs immediately, which is the pre-existing
    // behaviour of a same-profile page and not a regression.
    withLock(run) {
      const locks = typeof navigator !== 'undefined' ? navigator.locks : null;
      if (!locks || typeof locks.request !== 'function') {
        return Promise.resolve(run());
      }
      return locks.request(key, { ifAvailable: true }, async (lock) => {
        if (!lock) return;
        return run();
      });
    }
  };
}

// safeStorage returns localStorage or undefined. Accessing it throws rather than
// returning null in a browser that blocks storage for the page (a third-party
// frame, a locked-down profile), so the read itself is what is guarded.
function safeStorage() {
  try {
    return typeof localStorage !== 'undefined' ? localStorage : undefined;
  } catch {
    return undefined;
  }
}
