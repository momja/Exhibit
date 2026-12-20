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
      const state = getState(options.headers);
      return state instanceof Response ? state : Response.json(state);
    }
    return send(url, options);
  };
  return {
    frame,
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

test('an in-place edit refreshes AI availability and cannot inherit a pending approval', async () => {
  const lookups = [], approvals = [], sent = [];
  const p = page(async (_, options) => {
    sent.push(options.headers.get('X-Exhibit-Source-Revision'));
    return Response.json({ value: 'done' });
  }, headers => {
    const source = headers.get('X-Exhibit-Source-Revision');
    lookups.push(source);
    return Response.json({ ...availableState, approved: false, consented: false }, {
      headers: { 'X-Exhibit-Prompt-Revision': 'prompt-' + source },
    });
  });
  const allow = new EventTarget();
  const dialog = Object.assign(new EventTarget(), {
    isConnected: true, dataset: {},
    querySelectorAll: () => [],
    querySelector: selector => selector === '[autofocus]' ? null : {},
    showModal() { this.open = true; },
    close() { this.open = false; },
  });
  document.getElementById = id => ({ 'ai-modal': dialog, 'ai-allow': allow })[id];
  window.apiFetch = async (_, { headers, body }) => {
    approvals.push([JSON.parse(body).expected_source_revision, headers['X-Exhibit-Prompt-Revision']]);
    return { ok: true };
  };
  const stop = connectInferenceHost({ artifactId: () => 'a1', title: () => 'Tool' });
  try {
    p.frame.dataset.sourceRevision = 'A';
    await p.call(null, 'available');
    p.frame.dataset.sourceRevision = 'B';
    const first = p.call({ prompt: 'Summarize' });
    const concurrent = p.call({ prompt: 'Suggest a title' });
    await new Promise(setImmediate);
    assert.equal(dialog.open, true);
    // Replacement keeps the viewer channel, including during an open prompt.
    p.frame.dataset.sourceRevision = 'C';
    const replacement = p.call({ prompt: 'New request' });
    await new Promise(setImmediate);
    allow.dispatchEvent(new Event('click'));
    assert.deepEqual(await first, [{ ok: true, value: 'done' }]);
    assert.deepEqual(await concurrent, [{ ok: true, value: 'done' }]);
    assert.deepEqual(approvals, [['B', 'prompt-B']]);
    assert.deepEqual(lookups, ['A', 'B', 'C']);
    assert.equal((await replacement)[0].error.code, 'not_approved');
    assert.deepEqual(sent, ['B', 'B']);
  } finally {
    stop();
  }
});
