/* The host half of window.exhibit.ai always answers (Exh-v81w).
 *
 * An artifact's complete() promise settles only when the host posts a reply
 * through the call's port. These drive the built, embedded inference-host.js
 * with just enough of a page to reach the send, and check that a call is
 * answered once whatever goes wrong: a payload too deep to read, and a
 * failure inside the host itself.
 */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import path from 'node:path';
import os from 'node:os';
import { mkdtemp, copyFile, writeFile, rm } from 'node:fs/promises';
import { fileURLToPath, pathToFileURL } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
const built = name => pathToFileURL(path.join(here, '../../internal/api/assets/gallery', name)).href;

// One page: an AI frame with its channel, an owner who has allowed and
// consented, and fetch answering the state read, then send() for the POST.
const availableState = { enabled: true, owner: true, approved: true, consented: true, complete: true, images: true };

function page(send, getState = () => availableState) {
  const listeners = {};
  const frame = { dataset: { artifactChannel: 'chan' }, contentWindow: { postMessage() {} }, hasAttribute: () => true };
  const element = () => ({ hidden: false, textContent: '', dataset: {}, addEventListener() {}, removeEventListener() {}, querySelector: () => null });
  globalThis.document = {
    body: { addEventListener() {}, removeEventListener() {}, dispatchEvent() {} },
    getElementById: element,
    querySelectorAll: () => [frame],
    addEventListener() {},
    removeEventListener() {},
  };
  globalThis.window = {
    addEventListener: (type, fn) => { listeners[type] = fn; },
    removeEventListener() {},
  };
  globalThis.fetch = async (url, options = {}) => {
    if ((options.method ?? 'GET') === 'GET') {
      return { ok: true, json: async () => getState() };
    }
    return send(url, options);
  };
  return {
    // Posts one call and resolves with every reply it got, once its port closed.
    call(payload, op = 'complete') {
      return new Promise(resolve => {
        const replies = [];
        const port = { postMessage: r => replies.push(r), close: () => resolve(replies) };
        listeners.message({
          data: { __avInference: true, artifactId: 'a1', channel: 'chan', op, payload },
          ports: [port],
          source: frame.contentWindow,
        });
      });
    },
  };
}

const { connectInferenceHost } = await import(built('inference-host.js'));

function nested(depth, leaf, wrap) { let v = leaf; for (let k = 0; k < depth; k++) v = wrap(v); return v; }

test('a payload too deep to read is answered, not dropped', async () => {
  let sent = 0;
  const p = page(async () => { sent++; return { ok: true, status: 200, json: async () => ({ value: 'x' }) }; });
  const stop = connectInferenceHost({ artifactId: () => 'a1', title: () => 'Tool' });
  try {
    const replies = await p.call({ prompt: 'Hi', schema: nested(20000, {}, v => ({ type: 'object', properties: { a: v } })) });
    assert.deepEqual(replies, [{ ok: false, error: { code: 'invalid_request', message: 'A schema is limited to 8 KB.' } }]);
    assert.equal(sent, 0, 'nothing is sent');
  } finally {
    stop();
  }
});

test('a failure inside the host still answers the call, once', async () => {
  const p = page(async () => ({ get status() { throw new Error('secret detail'); } }));
  const stop = connectInferenceHost({ artifactId: () => 'a1', title: () => 'Tool' });
  try {
    const replies = await p.call({ prompt: 'Hi' });
    assert.deepEqual(replies, [{ ok: false, error: { code: 'provider_error', message: 'The AI request failed.' } }]);
  } finally {
    stop();
  }
});

test('an artifact can retry after the worker was unavailable', async () => {
  let lookups = 0;
  const p = page(null, () => ++lookups === 1 ? { enabled: true, reason: 'unavailable' } : availableState);
  const stop = connectInferenceHost({ artifactId: () => 'a1', title: () => 'Tool' });
  try {
    assert.deepEqual(await p.call(null, 'available'), [{ ok: true, value: { complete: false, decide: false, images: false } }]);
    assert.deepEqual(await p.call(null, 'available'), [{ ok: true, value: { complete: true, decide: false, images: true } }]);
  } finally {
    stop();
  }
});

function approvedPage(t, send) {
  const previous = { document: globalThis.document, window: globalThis.window, fetch: globalThis.fetch };
  const p = page(send, () => ({ ...availableState, decide: true }));
  const stop = connectInferenceHost({ artifactId: () => 'a1', title: () => 'Tool' });
  t.after(() => { stop(); Object.assign(globalThis, previous); });
  return p;
}

for (const op of ['complete', 'decide']) {
  const request = value => op === 'complete'
    ? { prompt: 'Hi', schema: value }
    : { state: value, questions: {
        same: { type: 'bool', instructions: 'Compare both values.', criteria: { true: 'Equal', false: 'Different' } },
      } };

  test(`${op} refuses oversized shared data before serialization`, { timeout: 2000 }, async t => {
    let serializations = 0;
    let posts = 0;
    const p = approvedPage(t, async () => { posts++; });
    await p.call(null, 'available'); // Let Node initialize Headers before intercepting JSON.
    const stringify = JSON.stringify;
    try {
      // Keep the regression safe even if the budget check is removed.
      JSON.stringify = () => { serializations++; throw new Error('serialization attempted'); };
      const shared = nested(40, { secret: 'private payload' }, v => ({ l: v, r: v }));
      const start = performance.now();
      const replies = await p.call(request(shared), op);
      assert.ok(performance.now() - start < 1000, 'the host must answer promptly');
      assert.equal(serializations, 0, 'no serialization is attempted');
      assert.equal(posts, 0, 'nothing is sent');
      assert.deepEqual(replies, [{ ok: false, error: { code: 'invalid_request', message: 'This AI request could not be read.' } }]);
    } finally {
      JSON.stringify = stringify;
    }
  });

  test(`${op} sends modest shared data`, async t => {
    const requests = [];
    const p = approvedPage(t, async (_, options) => {
      requests.push(JSON.parse(options.body));
      return { ok: true, status: 200, json: async () => ({ value: 'accepted' }) };
    });
    const shared = { type: 'string' };
    const payload = request({ type: 'object', properties: { a: shared, b: shared } });
    assert.deepEqual(await p.call(payload, op), [{ ok: true, value: 'accepted' }]);
    assert.deepEqual(requests, [{ kind: op, payload }]);
  });
}

test('a stale payload helper leaves AI unavailable without network requests', async t => {
  const dir = await mkdtemp(path.join(os.tmpdir(), 'inference-host-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  await writeFile(path.join(dir, 'package.json'), '{"type":"module"}');
  for (const name of ['inference-host.js', 'api-module.js', 'modal.js']) {
    await copyFile(fileURLToPath(built(name)), path.join(dir, name));
  }
  // The previous helper exports the image checks, but no expansion check.
  await writeFile(path.join(dir, 'complete-payload.js'), `
    export const UNREADABLE = 'unreadable', MESSAGES = {};
    export function prepareCompletePayload() {}
  `);

  const { connectInferenceHost: connect } = await import(pathToFileURL(path.join(dir, 'inference-host.js')).href);
  const previous = { document: globalThis.document, window: globalThis.window, fetch: globalThis.fetch };
  let requests = 0;
  const unexpected = () => { requests++; throw new Error('unexpected network request'); };
  const p = page(unexpected, unexpected);
  const stop = connect({ artifactId: () => 'a1', title: () => 'Tool' });
  t.after(() => { stop(); Object.assign(globalThis, previous); });
  assert.deepEqual(await p.call(null, 'available'), [{ ok: true, value: { complete: false, decide: false, images: false } }]);
  for (const op of ['complete', 'decide']) {
    assert.deepEqual(await p.call({}, op), [{ ok: false, error: { code: 'unavailable', message: 'AI is not available here.' } }]);
  }
  assert.equal(requests, 0);
});
