/* The host half of window.jigsmith.ai always answers (Exh-v81w).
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
  let frame = { dataset: { artifactChannel: 'chan' }, contentWindow: { postMessage() {} }, hasAttribute: () => true };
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
      const state = await getState(options.headers);
      return state instanceof Response ? state : Response.json(state);
    }
    return send(url, options);
  };
  return {
    get frame() { return frame; },
    reopenPreview() {
      frame.isConnected = false;
      frame = { ...frame, isConnected: true, contentWindow: { postMessage() {} } };
    },
    // Posts one call and resolves with every reply it got, once its port closed.
    call(payload, op = 'complete', artifactId = 'a1', channel = 'chan') {
      return new Promise(resolve => {
        const replies = [];
        const port = { postMessage: r => replies.push(r), close: () => resolve(replies) };
        listeners.message({
          data: { __avInference: true, artifactId, channel, op, payload },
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

function approvalDialog(review) {
  const allow = new EventTarget();
  const dialog = Object.assign(new EventTarget(), {
    isConnected: true, dataset: {},
    querySelectorAll: () => [],
    querySelector: selector => selector === '[autofocus]' ? null : {},
    showModal() { this.open = true; },
    close() { this.open = false; },
  });
  document.getElementById = id => ({ 'ai-modal': dialog, 'ai-allow': allow, 'access-review': review })[id];
  return { dialog, allow };
}

test('reviewing other access keeps previously approved AI available to the running artifact', async () => {
  const sent = [];
  const p = page(async (_, { method }) => {
    sent.push(method);
    return Response.json({ value: 'summary' });
  });
  p.frame.id = 'live-artifact-frame';
  const rows = [{ dataset: { kind: 'connection', status: 'pending' } }];
  const { dialog } = approvalDialog({ open: true, querySelectorAll: () => rows });
  const stop = connectInferenceHost({ artifactId: () => 'a1' });
  try {
    // An earlier approval can predate the agent's declaration.
    for (const declared of [false, true]) {
      if (declared) rows.push({ dataset: { kind: 'ai', status: 'approved' } });
      assert.deepEqual(await p.call(null, 'available'), [{ ok: true, value: { complete: true, decide: false, images: true } }]);
      assert.deepEqual(await p.call({ prompt: 'Summarize' }), [{ ok: true, value: 'summary' }]);
    }
    assert.deepEqual(sent, ['POST', 'POST']);
    assert.ok(!dialog.open);
  } finally {
    stop();
  }
});

test('a setup-only edit invalidates the AI availability check on a running page', async () => {
  let requested = false;
  const p = page(null, () => ({ ...availableState, approved: false, consented: false, review_required: requested }));
  const events = new EventTarget();
  document.addEventListener = events.addEventListener.bind(events);
  document.removeEventListener = events.removeEventListener.bind(events);
  const stop = connectInferenceHost({ artifactId: () => 'a1' });
  try {
    assert.equal((await p.call(null, 'available'))[0].value.complete, true);
    requested = true;
    events.dispatchEvent(new Event('jigsmith:setup-changed'));
    assert.equal((await p.call(null, 'available'))[0].value.complete, false);
  } finally {
    stop();
  }
});

test('a first-use AI prompt cannot overlap a review opened during the consent lookup', async () => {
  const sent = [];
  const p = page(async (_, { method }) => sent.push(method),
    () => ({ ...availableState, approved: false, consented: false }));
  p.frame.id = 'live-artifact-frame';
  const review = { open: false, querySelectorAll: () => [] };
  const { dialog } = approvalDialog(review);
  const stop = connectInferenceHost({ artifactId: () => 'a1' });
  try {
    const first = p.call({ prompt: 'Summarize' });
    review.open = true;
    await new Promise(setImmediate);
    assert.ok(!dialog.open);
    assert.equal((await first)[0].error.code, 'not_approved');
    assert.equal((await p.call({ prompt: 'Retry' }))[0].error.code, 'not_approved');
    review.open = false;
    const retry = p.call({ prompt: 'Try again' });
    await new Promise(setImmediate);
    assert.equal(dialog.open, true);
    dialog.dispatchEvent(new Event('modal:closed'));
    assert.equal((await retry)[0].error.code, 'not_approved');
    assert.deepEqual(sent, []);
  } finally {
    stop();
  }
});

test('an in-place edit refreshes AI availability and cannot inherit a pending approval', async () => {
  const lookups = [], approvals = [], sent = [];
  const p = page(async (_, options) => {
    sent.push(options.headers.get('X-Jigsmith-Source-Revision'));
    return Response.json({ value: 'done' });
  }, headers => {
    const source = headers.get('X-Jigsmith-Source-Revision');
    lookups.push(source);
    return Response.json({ ...availableState, approved: false, consented: false }, {
      headers: { 'X-Jigsmith-Prompt-Revision': 'prompt-' + source },
    });
  });
  const { dialog, allow } = approvalDialog();
  window.apiFetch = async (_, { headers, body }) => {
    approvals.push([JSON.parse(body).expected_source_revision, headers['X-Jigsmith-Prompt-Revision']]);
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

test('a delayed AI lookup belongs to the document that asked for it', async () => {
  for (const change of ['window', 'source']) {
    const read = Promise.withResolvers();
    const state = { ...availableState, approved: false, consented: false };
    let lookups = 0;
    const p = page(null, () => ++lookups === 1 ? read.promise : state);
    p.frame.dataset.sourceRevision = 'A';
    const { dialog } = approvalDialog();
    const stop = connectInferenceHost({ artifactId: () => 'a1' });
    try {
      const previous = p.call({ prompt: 'Old request' });
      await new Promise(setImmediate);
      // Modify reuses the iframe element. Even a reload of the same
      // source can give that element a different browsing context.
      if (change === 'window') p.frame.contentWindow = { postMessage() {} };
      else p.frame.dataset.sourceRevision = 'B';
      read.resolve(state);
      await new Promise(setImmediate);
      assert.ok(!dialog.open, change);
      assert.equal((await previous)[0].error.code, 'not_approved');
      const current = p.call({ prompt: 'New request' });
      await new Promise(setImmediate);
      assert.equal(lookups, 2);
      assert.equal(dialog.open, true);
      dialog.dispatchEvent(new Event('modal:closed'));
      assert.equal((await current)[0].error.code, 'not_approved');
    } finally {
      stop();
    }
  }
});

test('a historical preview leaves declared AI to the current owner review', async () => {
  const lookups = [], notes = [];
  const p = page(null, headers => {
    lookups.push(headers.get('X-Jigsmith-Inference-Channel'));
    return { ...availableState, approved: false, consented: false, review_required: true };
  });
  const { dialog } = approvalDialog();
  // Modify and Edit share this version fragment. Only Modify has the live
  // artifact and its review elsewhere on the page.
  const bar = { querySelector: () => notes[0], append: note => notes.push(note) };
  p.frame.closest = selector => selector === '.version-viewer' ? { querySelector: () => bar } : null;
  document.createElement = () => ({ dataset: {} });
  const stop = connectInferenceHost({ artifactId: () => 'a1' });
  try {
    assert.deepEqual(await p.call(null, 'available', 'other'), []);
    assert.deepEqual(await p.call(null, 'available', 'a1', 'other-channel'), []);
    assert.deepEqual(lookups, []);
    assert.deepEqual(await p.call(null, 'available'), [{ ok: true, value: { complete: false, decide: false, images: false } }]);
    assert.equal((await p.call({ prompt: 'Summarize' }))[0].error.code, 'not_approved');
    assert.deepEqual(lookups, ['chan']);
    assert.equal(Boolean(dialog.open), false);
    assert.equal(notes.length, 1);
    assert.match(notes[0].textContent, /More actions.*Review access/);
  } finally {
    stop();
  }
});

test('a reopened preview with the same channel checks the current AI decision', async () => {
  let reads = 0;
  const p = page(null, () => ({
    ...availableState, approved: false, consented: false, review_required: ++reads > 1,
  }));
  const { dialog } = approvalDialog();
  const stop = connectInferenceHost({ artifactId: () => 'a1' });
  try {
    assert.equal((await p.call(null, 'available'))[0].value.complete, true);
    p.reopenPreview();
    assert.equal((await p.call(null, 'available'))[0].value.complete, false);
    assert.equal((await p.call({ prompt: 'Summarize' }))[0].error.code, 'not_approved');
    assert.equal(reads, 2, 'one lookup per preview document');
    assert.ok(!dialog.open);
  } finally {
    stop();
  }
});

test('approved preview requests still run after the viewer consents to AI usage', async () => {
  for (const owner of [true, false]) {
    const sent = [];
    const p = page(async (_, { method }) => {
      sent.push(method);
      return Response.json({ value: 'done' });
    }, () => ({ ...availableState, owner, consented: owner }));
    const { dialog, allow } = approvalDialog();
    const stop = connectInferenceHost({ artifactId: () => 'a1' });
    try {
      const answer = p.call({ prompt: 'Summarize' });
      if (!owner) {
        await new Promise(setImmediate);
        assert.equal(dialog.dataset.aiMode, 'recipient');
        assert.deepEqual(sent, []);
        allow.dispatchEvent(new Event('click'));
      }
      assert.deepEqual(await answer, [{ ok: true, value: 'done' }]);
      assert.deepEqual(sent, owner ? ['POST'] : ['PUT', 'POST']);
    } finally {
      stop();
    }
  }
});

// A tab left open across a rollback gets only the old header (Exh-i55c).
for (const header of ['X-Jigsmith-Prompt-Revision', 'X-Exhibit-Prompt-Revision']) {
  test(`allowing AI sends back the revision read from ${header}`, async () => {
    let sent;
    const p = page(async () => Response.json({ value: 'summary' }),
      () => Response.json({ ...availableState, approved: false, consented: false }, { headers: { [header]: '7' } }));
    const { dialog, allow } = approvalDialog(null);
    // The host opens the dialog through the shared modal; press Allow there.
    const show = dialog.showModal;
    dialog.showModal = function () { show.call(this); queueMicrotask(() => allow.dispatchEvent(new Event('click'))); };
    globalThis.window.apiFetch = async (_, options) => { sent = options.headers; return Response.json({}); };
    globalThis.CustomEvent ??= class extends Event {};
    const stop = connectInferenceHost({ artifactId: () => 'a1' });
    try {
      assert.deepEqual(await p.call({ prompt: 'Summarize' }), [{ ok: true, value: 'summary' }]);
      assert.equal(sent['X-Jigsmith-Prompt-Revision'], '7');
    } finally {
      stop();
    }
  });
}
