import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const script = fileURLToPath(new URL('../../internal/api/assets/gallery/agent-interactions.js', import.meta.url));

// Exercise the shared interaction queue with a server-rendered permission
// card. A stream event requests a refresh, but cannot assert a decision.
async function fixture() {
  let current, next, finishPost;
  const saved = [];
  const page = loadPageScript([], {
    AbortController,
    apiFetch: () => new Promise(resolve => { finishPost = () => resolve({ ok: true }); }),
    htmx: { async ajax() { current = next; } },
  });
  const { document, byId } = page;
  document.getElementById = id => id === 'agent-interaction-request' ? current : byId(id);
  document.addEventListener('jigsmith:permission-saved', event => saved.push({ ...event.detail }));
  const { respondToInteraction, refreshInteraction } = await page.loadModule(script);
  await document.dispatchEvent({ type: 'jigsmith:agent-session-changed', detail: { sessionId: 'session' } });

  function card(state, revision, committed = false) {
    const el = document.createElement('section');
    el.dataset = {
      sessionId: 'session', interactionKind: 'permission', interactionState: state,
      revision: String(revision), pending: String(state === 'pending'),
    };
    el.contains = () => false;
    el.scrollIntoView = () => {};
    el.querySelector = selector => {
      if (selector === '.interaction-status') return byId('status');
      if (committed && selector === '[data-permission][data-decision-committed]') return { dataset: { permission: 'site' } };
      return null;
    };
    return el;
  }
  current = card('pending', 1);
  next = card('completed', 2, true);
  return {
    saved,
    allow: () => respondToInteraction('session', 'request', { action: 'allow' }),
    acknowledge: () => finishPost(),
    stream: () => refreshInteraction('session', 'request', Number(next.dataset.revision)),
    refresh: () => refreshInteraction('session', 'request'),
    forget: () => { current = null; },
    result: (...args) => { next = card(...args); },
  };
}

for (const first of ['stream', 'reply']) {
  test(`a saved permission updates the preview once when the ${first} arrives first`, async () => {
    const p = await fixture();
    const sent = p.allow();
    if (first === 'stream') await p.stream();
    p.acknowledge();
    assert.equal(await sent, true);
    await p.stream();
    await p.refresh();
    assert.deepEqual(p.saved, [{ permission: 'site', approved: true }]);
  });
}

test('mounting a past decision or continuing a handoff never signals a new grant', async () => {
  const history = await fixture();
  history.forget();
  await history.stream();
  await history.refresh();
  assert.deepEqual(history.saved, []);
  const handoff = await fixture();
  handoff.result('completed', 2);
  await handoff.stream();
  assert.deepEqual(handoff.saved, []);
});

test('a withdrawn decision refreshes access without offering a site reload', async () => {
  const p = await fixture();
  p.result('pending', 2);
  await p.stream();
  assert.deepEqual(p.saved, []);
  p.result('cancelled', 3, true);
  await p.stream();
  assert.deepEqual(p.saved, [{ permission: 'site', approved: false }]);
});

test('Stop preserves a saved site only when the server confirms the commit', async () => {
  const p = await fixture();
  p.result('expired', 2);
  await p.stream();
  assert.deepEqual(p.saved, []);
  p.result('expired', 3, true);
  await p.stream();
  assert.deepEqual(p.saved, [{ permission: 'site', approved: true }]);
});

// The first reply can be lost after the server committed the link, so the
// reload follows the card, not the response.
test('a linked connection is announced once, however the card arrives', async () => {
  let current, next, linked = 0;
  const page = loadPageScript([], { AbortController, apiFetch: async () => ({ ok: true }), htmx: { async ajax() { current = next; } } });
  const { document, byId } = page;
  document.getElementById = id => id === 'agent-interaction-request' ? current : byId(id);
  document.addEventListener('jigsmith:connection-linked', () => linked++);
  const { refreshInteraction } = await page.loadModule(script);
  await document.dispatchEvent({ type: 'jigsmith:agent-session-changed', detail: { sessionId: 'session' } });
  const card = connected => ({
    dataset: { sessionId: 'session', interactionKind: 'api-connector', revision: '1' },
    contains: () => false, scrollIntoView: () => {},
    querySelector: selector => connected && selector === '[data-connected]' ? {} : null,
  });

  next = card(true);
  await refreshInteraction('session', 'request');
  assert.equal(linked, 0, 'mounting a past approval is not a new link');
  current = card(false);
  await refreshInteraction('session', 'request');
  await refreshInteraction('session', 'request');
  assert.equal(linked, 1);
});
