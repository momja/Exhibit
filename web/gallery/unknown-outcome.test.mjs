import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createWriteRecovery, isUnsettledStatus, reconcileUnknown } from './unknown-outcome.js';

test('a read matching the submitted value means the lost write landed', () => {
  assert.equal(reconcileUnknown({ base: 'off', submitted: 'on', server: 'on' }), 'landed');
});

test('a read matching the base means the lost write never landed', () => {
  assert.equal(reconcileUnknown({ base: 'off', submitted: 'on', server: 'off' }), 'not-landed');
});

test('a read matching neither is a real conflict', () => {
  assert.equal(reconcileUnknown({ base: 'off', submitted: 'on', server: 'other' }), 'conflict');
});

test('the caller equality decides, so objects reconcile by value', () => {
  const same = (a, b) => a.modify === b.modify && a.grants.join() === b.grants.join();
  const base = { modify: false, grants: [] };
  const submitted = { modify: true, grants: [] };
  assert.equal(reconcileUnknown({ base, submitted, server: { modify: true, grants: [] } }, same), 'landed');
});

test('unsettled statuses are 409 and 5xx only', () => {
  assert.equal(isUnsettledStatus(409), true);
  assert.equal(isUnsettledStatus(500), true);
  assert.equal(isUnsettledStatus(503), true);
  assert.equal(isUnsettledStatus(400), false);
  assert.equal(isUnsettledStatus(401), false);
  assert.equal(isUnsettledStatus(200), false);
  assert.equal(isUnsettledStatus(undefined), false);
});

// A recovery whose read returns `server` for the one key 'body' and whose
// adopt hook records what it was told, in order.
function harness(server, { decode, timeoutMs } = {}) {
  const adopted = [];
  let reads = 0;
  const writes = createWriteRecovery({
    read: async () => { reads++; return server; },
    decode: decode || (raw => ({ values: { body: raw } })),
    adopt: (key, value, ctx) => adopted.push({ key, value, outcome: ctx.outcome }),
    ...(timeoutMs ? { timeoutMs } : {}),
  });
  return { writes, adopted, reads: () => reads };
}

test('a recorded write is dirty until a read decides it, even reverted to base', () => {
  const { writes } = harness('B');
  assert.equal(writes.isDirty('body', 'A'), false, 'no record, nothing owed');
  writes.record('body', 'A', 'B');
  assert.equal(writes.hasOutstanding(), true);
  assert.equal(writes.isDirty('body', 'A'), true, 'back at base still differs from submitted');
  assert.equal(writes.isDirty('body', 'B'), true, 'at submitted still differs from base');
  assert.equal(writes.isDirty('body', 'C'), true);
  writes.record('body', 'B', 'B');
  assert.equal(writes.isDirty('body', 'B'), false, 'base and submitted agree: nothing owed');
});

test('read adopts a landed write with the server representation and clears it', async () => {
  const adopted = [];
  const w = createWriteRecovery({
    read: async () => 'B',
    decode: raw => ({ values: { body: raw } }),
    adopt: (key, value, ctx) => adopted.push({ key, value, outcome: ctx.outcome }),
    equals: (key, a, b) => String(a).trim() === String(b).trim(),
  });
  w.record('body', 'A', ' B ');
  const result = await w.read();
  assert.equal(result.ok, true);
  assert.equal(result.outcomes.get('body'), 'landed');
  assert.deepEqual(adopted, [{ key: 'body', value: 'B', outcome: 'landed' }]);
  assert.equal(w.hasOutstanding(), false);
  assert.equal(w.isDirty('body', ' B '), false);
});

test('read clears a not-landed write and reports the base standing', async () => {
  const { writes, adopted } = harness('A');
  writes.record('body', 'A', 'B');
  const result = await writes.read();
  assert.equal(result.ok, true);
  assert.equal(result.outcomes.get('body'), 'not-landed');
  assert.deepEqual(adopted, [{ key: 'body', value: 'A', outcome: 'not-landed' }]);
  assert.equal(writes.hasOutstanding(), false);
});

test('a conflict keeps the record and adopts nothing, so the next save refuses again', async () => {
  let server = 'C';
  const adopted = [];
  const writes = createWriteRecovery({
    read: async () => server,
    decode: raw => ({ values: { body: raw } }),
    adopt: (...args) => adopted.push(args),
  });
  writes.record('body', 'A', 'B');
  const first = await writes.read();
  assert.equal(first.ok, false);
  assert.equal(first.reason, 'conflict');
  assert.equal(first.conflictKey, 'body');
  assert.equal(first.raw, 'C', 'the deciding read is handed back for comparison');
  assert.deepEqual(adopted, [], 'a conflict installs nothing');
  assert.equal(writes.hasOutstanding(), true, 'the record survives for the next save');
  const second = await writes.read();
  assert.equal(second.reason, 'conflict', 'checked again, refused again');
  server = 'B';
  const third = await writes.read();
  assert.equal(third.ok, true, 'once the server holds the submitted value it lands');
});

test('a failed or unreadable read keeps the record and writes nothing', async () => {
  for (const decode of [() => null, () => { throw new Error('bad'); }, () => ({ values: {} })]) {
    const writes = createWriteRecovery({
      read: async () => ({}),
      decode,
      adopt: () => { throw new Error('must not adopt'); },
    });
    writes.record('body', 'A', 'B');
    const result = await writes.read();
    assert.equal(result.ok, false);
    assert.equal(result.reason, 'read-failed');
    assert.equal(writes.hasOutstanding(), true);
  }
  const writes = createWriteRecovery({
    read: async () => { throw new TypeError('Failed to fetch'); },
    decode: raw => ({ values: { body: raw } }),
  });
  writes.record('body', 'A', 'B');
  assert.equal((await writes.read()).reason, 'read-failed');
  assert.equal(writes.hasOutstanding(), true);
});

test('a 401 from the deciding read is reported as signed out, record kept', async () => {
  const writes = createWriteRecovery({
    read: async () => { const e = new Error('Unauthorized'); e.status = 401; throw e; },
    decode: raw => ({ values: { body: raw } }),
  });
  writes.record('body', 'A', 'B');
  const result = await writes.read();
  assert.equal(result.ok, false);
  assert.equal(result.reason, 'signed-out');
  assert.equal(writes.hasOutstanding(), true);
});

test('the deciding read is bounded: expiry aborts it and keeps the record', async () => {
  let aborted = false;
  const writes = createWriteRecovery({
    timeoutMs: 20,
    read: (signal) => new Promise((_, reject) => {
      signal.addEventListener('abort', () => { aborted = true; reject(new Error('aborted')); });
    }),
    decode: raw => ({ values: { body: raw } }),
  });
  writes.record('body', 'A', 'B');
  const result = await writes.read();
  assert.equal(result.ok, false);
  assert.equal(result.reason, 'read-failed');
  assert.equal(aborted, true, 'the abort really reached the fetch');
  assert.equal(writes.hasOutstanding(), true, 'a timed-out read decides nothing');
});

test('a read that ignores the abort still cannot hold the save past the bound', async () => {
  const writes = createWriteRecovery({
    timeoutMs: 20,
    read: () => new Promise(() => {}),
    decode: raw => ({ values: { body: raw } }),
  });
  writes.record('body', 'A', 'B');
  const result = await writes.read();
  assert.equal(result.reason, 'read-failed');
  assert.equal(writes.hasOutstanding(), true);
});

test('concurrent prepares share one read', async () => {
  let reads = 0;
  let release;
  const writes = createWriteRecovery({
    read: () => { reads++; return new Promise(resolve => { release = () => resolve('B'); }); },
    decode: raw => ({ values: { body: raw } }),
  });
  writes.record('body', 'A', 'B');
  const first = writes.read();
  const second = writes.read();
  await new Promise(resolve => setImmediate(resolve));
  release();
  const [a, b] = await Promise.all([first, second]);
  assert.equal(reads, 1);
  assert.equal(a, b, 'both waiters see the same decision');
  assert.equal(a.ok, true);
});

test('read with nothing outstanding still reads once and decides nothing', async () => {
  const { writes, reads } = harness('A');
  const result = await writes.read();
  assert.equal(result.ok, true);
  assert.deepEqual(result.keys, []);
  assert.equal(result.outcomes.size, 0);
  assert.equal(reads(), 1);
});

test('a conflict read hands back the server answer and keeps the record for reset', async () => {
  const adopted = [];
  const writes = createWriteRecovery({
    read: async () => 'C',
    decode: raw => ({ values: { body: raw } }),
    adopt: (...args) => adopted.push(args),
  });
  writes.record('body', 'A', 'B');
  const result = await writes.read();
  assert.equal(result.ok, false);
  assert.equal(result.reason, 'conflict');
  assert.equal(result.raw, 'C', 'discard rebuilds from this answer');
  assert.deepEqual(adopted, [], 'a conflict adopts nothing');
  assert.equal(writes.hasOutstanding(), true);
  writes.reset();
  assert.equal(writes.hasOutstanding(), false, 'discard decides nothing: the caller resets');
});

test('a failed read keeps the records', async () => {
  const writes = createWriteRecovery({
    read: async () => { throw new TypeError('Failed to fetch'); },
    decode: raw => ({ values: { body: raw } }),
  });
  writes.record('body', 'A', 'B');
  const result = await writes.read();
  assert.equal(result.ok, false);
  assert.equal(result.raw, null);
  assert.equal(writes.hasOutstanding(), true, 'the draft is still owed a decision');
});

test('records made while a read is in flight survive it', async () => {
  let release;
  const writes = createWriteRecovery({
    read: () => new Promise(resolve => { release = () => resolve('B'); }),
    decode: raw => ({ values: { body: raw } }),
  });
  writes.record('body', 'A', 'B');
  const pending = writes.read();
  await new Promise(resolve => setImmediate(resolve));
  writes.record('other', 'x', 'y');
  writes.record('body', 'B', 'C');
  release();
  const result = await pending;
  assert.equal(result.ok, true);
  assert.equal(writes.isDirty('other', 'x'), true, 'a key recorded during the read is not decided by it');
  assert.equal(writes.isDirty('body', 'B'), true, 'a re-recorded key keeps its new record');
});

test('recording a fresh write after a settlement replaces base and submitted', async () => {
  const { writes } = harness('A');
  writes.record('body', 'A', 'B');
  await writes.read();
  writes.record('body', 'A', 'C');
  assert.equal(writes.hasOutstanding(), true);
  assert.equal(writes.isDirty('body', 'A'), true);
  writes.record('body', 'A', 'B');
  writes.reset();
  assert.equal(writes.hasOutstanding(), false);
});
