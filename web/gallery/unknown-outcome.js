// The one three-way decision for a write whose answer never arrived.
//
//   base      — the last state the server confirmed before the write
//   submitted — what the lost request carried
//   server    — what a later read finds
//
//   server == submitted  the write landed: submitted becomes the base
//   server == base       it did not land: base stands, mine stays unsaved
//   anything else        a real conflict: someone else moved it
//
// `createWriteRecovery` is the one owner of an unsettled write: it
// remembers base and submitted, bounds and coalesces the deciding
// read, validates the answer, decides once, adopts the server's
// representation, and keeps conflicts until a later read decides
// them. "Unsettled" is a lost answer, a 5xx, a 409, or a success
// whose required body cannot be read. No lost write is resent: the
// next ordinary save sends what is on screen now.
export function reconcileUnknown({ base, submitted, server }, equals = Object.is) {
  if (equals(server, submitted)) return 'landed';
  if (equals(server, base)) return 'not-landed';
  return 'conflict';
}

export function differsFromAny(value, known, equals = Object.is) {
  return known.some(candidate => !equals(value, candidate));
}

export function isUnsettledStatus(status) {
  return status === 409 || (typeof status === 'number' && status >= 500);
}

// read(signal, keys) returns the raw server answer; decode(raw, keys)
// validates it into { values }, one per recorded key (missing or
// throwing is a failed read — records are kept). adopt(key, value,
// { outcome, base, submitted, raw }) runs once per settled key before
// records clear; conflicts adopt nothing. equals(key, a, b) compares.
export function createWriteRecovery({ read, decode, adopt = () => {}, equals = (key, a, b) => Object.is(a, b), timeoutMs = 10000 }) {
  const records = new Map(); // key -> { base, submitted }
  let inFlight = null;
  const copy = value => Array.isArray(value) ? [...value] : value;

  async function boundedRead(keys) {
    const controller = new AbortController();
    let timer = null;
    const aborted = new Promise((_, reject) => {
      controller.signal.addEventListener('abort', () => {
        const error = new Error('recovery read timed out');
        error.name = 'AbortError';
        reject(error);
      }, { once: true });
    });
    try {
      timer = setTimeout(() => controller.abort(), timeoutMs);
      return await Promise.race([Promise.resolve().then(() => read(controller.signal, keys)), aborted]);
    } finally {
      if (timer) clearTimeout(timer);
    }
  }

  function prepare(forDiscard, force) {
    if (inFlight) return inFlight;
    if (!records.size && !force) {
      return Promise.resolve({ ok: true, settled: 0, outcomes: new Map(), landed: new Map(), data: null });
    }
    const snapshot = new Map([...records].map(([key, rec]) => [key, { base: rec.base, submitted: rec.submitted }]));
    const keys = [...snapshot.keys()];
    const failed = (reason, data = null, outcomes = new Map()) =>
      ({ ok: false, reason, signedOut: reason === 'signed-out', conflictKey: null, data, outcomes, landed: new Map() });
    const run = (async () => {
      let raw;
      try {
        raw = await boundedRead(keys);
      } catch (error) {
        return failed(error?.status === 401 ? 'signed-out' : 'read-failed');
      }
      let decoded;
      try {
        decoded = decode(raw, keys);
      } catch {
        return failed('read-failed');
      }
      if (!decoded?.values || typeof decoded.values !== 'object' ||
          keys.some(key => !Object.prototype.hasOwnProperty.call(decoded.values, key))) {
        return failed('read-failed');
      }
      const outcomes = new Map();
      const landed = new Map();
      for (const key of keys) {
        const rec = snapshot.get(key);
        const server = decoded.values[key];
        const outcome = reconcileUnknown(
          { base: rec.base, submitted: rec.submitted, server },
          (a, b) => equals(key, a, b));
        outcomes.set(key, outcome);
        if (outcome === 'conflict' && !forDiscard) {
          return { ok: false, reason: 'conflict', signedOut: false, conflictKey: key, data: raw, outcomes, landed: new Map() };
        }
        if (outcome === 'landed') landed.set(key, server);
      }
      if (!forDiscard) {
        for (const key of keys) {
          adopt(key, decoded.values[key], {
            outcome: outcomes.get(key),
            base: snapshot.get(key).base,
            submitted: snapshot.get(key).submitted,
            raw,
          });
        }
      }
      for (const key of keys) records.delete(key);
      return { ok: true, settled: keys.length, outcomes, landed, data: raw };
    })();
    // Callers racing this prepare share this promise, so the read runs
    // once and every waiter sees the same settled result.
    inFlight = run;
    const clear = () => { if (inFlight === run) inFlight = null; };
    run.then(clear, clear);
    return run;
  }

  return {
    record(key, base, submitted) {
      records.set(key, { base: copy(base), submitted: copy(submitted) });
    },
    reset() { records.clear(); },
    has(key) { return records.has(key); },
    hasOutstanding() { return records.size > 0; },
    keys() { return [...records.keys()]; },
    // Unsaved while the value differs from base OR submitted: putting
    // the old text back is not Saved while the server may hold the
    // submitted value.
    isDirty(key, value) {
      const rec = records.get(key);
      if (!rec) return false;
      return !equals(key, value, rec.base) || !equals(key, value, rec.submitted);
    },
    prepareSave({ force = false } = {}) { return prepare(false, force); },
    prepareDiscard() { return prepare(true, false); },
  };
}
