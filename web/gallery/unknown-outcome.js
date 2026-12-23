// One owner for a write whose answer never arrived (lost, 5xx, 409, or
// a success naming no required representation): it remembers base and
// submitted, decides them against one bounded read, adopts what the
// server confirms, and keeps conflicts for the next read.
export function reconcileUnknown({ base, submitted, server }, equals = Object.is) {
  if (equals(server, submitted)) return 'landed';
  if (equals(server, base)) return 'not-landed';
  return 'conflict';
}

export function isUnsettledStatus(status) {
  return status === 409 || (typeof status === 'number' && status >= 500);
}

// read(signal, keys) returns the raw server answer; decode(raw, keys)
// validates it into { values }, one per recorded key (missing or
// throwing is a failed read — records are kept). adopt(key, value,
// { outcome, base, submitted, raw }) runs once per settled key before
// its record clears; conflicts adopt nothing. equals(key, a, b)
// compares. read() resolves to { ok, reason, conflictKey, keys,
// values: Map, outcomes: Map, raw }: on conflict records are kept and
// raw is handed back; on a failed read raw is null. Records made
// while a read is in flight survive it.
export function createWriteRecovery({ read, decode, adopt = () => {}, equals = (key, a, b) => Object.is(a, b), timeoutMs = 10000 }) {
  const records = new Map(); // key -> { base, submitted }
  let inFlight = null;
  const copy = value => Array.isArray(value) ? [...value] : value;

  async function boundedRead(keys) {
    const controller = new AbortController();
    const aborted = new Promise((_, reject) => {
      controller.signal.addEventListener('abort', () => {
        const error = new Error('recovery read timed out');
        error.name = 'AbortError';
        reject(error);
      }, { once: true });
    });
    const timer = setTimeout(() => controller.abort(), timeoutMs);
    try {
      return await Promise.race([Promise.resolve().then(() => read(controller.signal, keys)), aborted]);
    } finally {
      clearTimeout(timer);
    }
  }

  function readOnce() {
    if (inFlight) return inFlight;
    const snapshot = new Map(records);
    const keys = [...snapshot.keys()];
    const failed = reason => ({ ok: false, reason, conflictKey: null, keys, values: new Map(), outcomes: new Map(), raw: null });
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
      const values = new Map();
      const outcomes = new Map();
      let conflictKey = null;
      for (const key of keys) {
        const rec = snapshot.get(key);
        const server = decoded.values[key];
        values.set(key, server);
        const outcome = reconcileUnknown(
          { base: rec.base, submitted: rec.submitted, server },
          (a, b) => equals(key, a, b));
        outcomes.set(key, outcome);
        if (outcome === 'conflict' && conflictKey === null) conflictKey = key;
      }
      if (conflictKey !== null) return { ok: false, reason: 'conflict', conflictKey, keys, values, outcomes, raw };
      for (const key of keys) {
        const rec = snapshot.get(key);
        adopt(key, values.get(key), { outcome: outcomes.get(key), base: rec.base, submitted: rec.submitted, raw });
      }
      for (const key of keys) {
        if (records.get(key) === snapshot.get(key)) records.delete(key);
      }
      return { ok: true, reason: null, conflictKey: null, keys, values, outcomes, raw };
    })();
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
    hasOutstanding() { return records.size > 0; },
    // Unsaved while the value differs from base OR submitted: putting
    // the old text back is not Saved while the server may hold the
    // submitted value.
    isDirty(key, value) {
      const rec = records.get(key);
      if (!rec) return false;
      return !equals(key, value, rec.base) || !equals(key, value, rec.submitted);
    },
    read: readOnce,
  };
}
