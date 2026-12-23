import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';

// The module is imported from a data: URL, so every relative import it makes
// must be rewritten to an absolute one. Both point at the real files: the
// status copy these tests assert on is the shipped English catalog, not a stub.
const absolute = (name) => JSON.stringify(new URL(name, import.meta.url).href);
const source = (await readFile(new URL('./clerk-client.js', import.meta.url), 'utf8'))
  .replace("'./clerk-appearance.js'", absolute('./clerk-appearance.js'))
  .replace("'./messages.js'", absolute('./messages.js'));

for (const stage of ['script download', 'SDK initialization']) {
  test(`Clerk reports a timeout during ${stage}`, async t => {
    t.mock.timers.enable({ apis: ['setTimeout'] });
    const scripts = [];
    const oldDocument = globalThis.document;
    const oldWindow = globalThis.window;
    globalThis.document = {
      querySelector: selector => ({ content: selector.includes('publishable') ? 'pk_test_example' : 'https://example.clerk.accounts.dev' }),
      createElement: () => ({ dataset: {} }),
      head: { append: script => scripts.push(script) },
    };
    globalThis.window = { Clerk: { load: () => new Promise(() => {}) } };
    t.after(() => { globalThis.document = oldDocument; globalThis.window = oldWindow; });
    const { clerkClient } = await import(`data:text/javascript,${encodeURIComponent(source)}#${encodeURIComponent(stage)}`);
    const pending = clerkClient();
    const rejected = assert.rejects(pending, /account service did not respond/);
    if (stage === 'SDK initialization') {
      scripts.forEach(script => script.onload());
      await Promise.resolve(); await Promise.resolve();
    }
    t.mock.timers.tick(15000);
    await rejected;
  });
}

// Exh-g0fx: ordinary pages start Clerk after load, when the main thread is idle,
// and a load event held up by a slow frame cannot postpone it past the cap.
function fakePage(t, readyState, expiresIn = '60000') {
  const scripts = [], listeners = {}, docListeners = {}, idle = [];
  const old = { document: globalThis.document, window: globalThis.window };
  globalThis.document = {
    readyState,
    visibilityState: 'visible',
    querySelector: selector => {
      if (selector.includes('expires-in')) return expiresIn === null ? null : { content: expiresIn };
      return { content: selector.includes('publishable') ? 'pk_test_example' : 'https://example.clerk.accounts.dev' };
    },
    createElement: () => ({ dataset: {} }),
    head: { append: script => scripts.push(script) },
    addEventListener: (name, fn) => { docListeners[name] = fn; },
    removeEventListener: () => {},
  };
  globalThis.window = {
    Clerk: { load: () => new Promise(() => {}) },
    performance: { now: () => 0 },
    addEventListener: (name, fn) => { listeners[name] = fn; },
    removeEventListener: () => {},
    requestIdleCallback: fn => idle.push(fn),
  };
  t.after(() => { globalThis.document = old.document; globalThis.window = old.window; });
  return { scripts, listeners, docListeners, idle };
}

const flush = async () => { for (let i = 0; i < 5; i++) await Promise.resolve(); };

test('ordinary pages load Clerk only after the load event and an idle period', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const page = fakePage(t, 'interactive');
  const { clerkClientAfterLoad } = await import(`data:text/javascript,${encodeURIComponent(source)}#after-load`);
  clerkClientAfterLoad().catch(() => {});
  await flush();
  assert.equal(page.scripts.length, 0, 'nothing loads while the page is still loading');
  page.listeners.load();
  await flush();
  assert.equal(page.scripts.length, 0, 'nothing loads until the main thread is idle');
  page.idle.forEach(fn => fn());
  await flush();
  assert.equal(page.scripts.length, 2);
});

test('a page whose load event never arrives still starts Clerk at the cap', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const page = fakePage(t, 'interactive');
  const { clerkClientAfterLoad } = await import(`data:text/javascript,${encodeURIComponent(source)}#cap`);
  clerkClientAfterLoad().catch(() => {});
  t.mock.timers.tick(4999);
  await flush();
  assert.equal(page.scripts.length, 0);
  t.mock.timers.tick(1);
  await flush();
  assert.equal(page.scripts.length, 2, 'the cap starts Clerk itself, not another idle wait');
  assert.equal(page.idle.length, 0);
});

// Review of Exh-g0fx: a page admitted on a nearly spent token must not wait
// past the point where Clerk can still renew it. The figure is the server's,
// so the device's clock cannot stretch it.
for (const [name, expiresIn] of [
  ['a nearly expired session', '14000'],
  ['no session figure', null],
  ['an unreadable session figure', 'soon'],
]) {
  test(`${name} starts Clerk at once`, async t => {
    t.mock.timers.enable({ apis: ['setTimeout'] });
    const page = fakePage(t, 'interactive', expiresIn);
    const { clerkClientAfterLoad } = await import(`data:text/javascript,${encodeURIComponent(source)}#${encodeURIComponent(name)}`);
    clerkClientAfterLoad().catch(() => {});
    await flush();
    assert.equal(page.scripts.length, 2);
  });
}

test('the wait ends early enough to renew a session expiring soon', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const page = fakePage(t, 'interactive', '17000');
  const { clerkClientAfterLoad } = await import(`data:text/javascript,${encodeURIComponent(source)}#soon`);
  clerkClientAfterLoad().catch(() => {});
  t.mock.timers.tick(1999);
  await flush();
  assert.equal(page.scripts.length, 0);
  t.mock.timers.tick(1);
  await flush();
  assert.equal(page.scripts.length, 2);
});

// Review of Exh-g0fx: a page put away mid-wait has its timers paused while
// its token keeps ageing, so returning to it starts Clerk at once.
for (const [name, comeBack] of [
  ['becoming visible again', page => page.docListeners.visibilitychange()],
  ['a back/forward cache restore', page => page.listeners.pageshow({ persisted: true })],
]) {
  test(`${name} ends the wait`, async t => {
    t.mock.timers.enable({ apis: ['setTimeout'] });
    const page = fakePage(t, 'interactive');
    const { clerkClientAfterLoad } = await import(`data:text/javascript,${encodeURIComponent(source)}#${encodeURIComponent(name)}`);
    clerkClientAfterLoad().catch(() => {});
    await flush();
    assert.equal(page.scripts.length, 0);
    comeBack(page);
    await flush();
    assert.equal(page.scripts.length, 2);
  });
}

test('an already loaded page starts Clerk at the next idle period', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const page = fakePage(t, 'complete');
  const { clerkClientAfterLoad } = await import(`data:text/javascript,${encodeURIComponent(source)}#complete`);
  clerkClientAfterLoad().catch(() => {});
  await flush();
  assert.equal(page.idle.length, 1);
  page.idle[0]();
  await flush();
  assert.equal(page.scripts.length, 2);
});

// Exh-3qkq: api.js starts Clerk to renew a session that lapsed while the phone
// had the app put away, possibly before the network is back. A failed start
// must not be the answer for the rest of the page's life.
test('a start that failed starts again, fetching only what failed', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const page = fakePage(t, 'complete');
  let loads = 0;
  globalThis.window.Clerk = { load: async () => { loads++; } };
  globalThis.window.dispatchEvent = () => {};
  const { clerkClient } = await import(`data:text/javascript,${encodeURIComponent(source)}#retry`);

  const first = globalThis.window.JigsmithClerk.start();
  assert.equal(first, clerkClient(), 'api.js reaches the same start');
  const failed = assert.rejects(first, /Account service unavailable/);
  page.scripts[0].onload();
  page.scripts[1].onerror();
  await failed;

  const second = clerkClient();
  assert.notEqual(second, first);
  await flush();
  assert.equal(page.scripts.length, 3, 'the script that loaded is not run again');
  page.scripts[2].onload();
  assert.equal(await second, globalThis.window.Clerk);
  assert.equal(loads, 1);
});

test('a page of an instance without Clerk has nothing to start', async t => {
  const page = fakePage(t, 'complete');
  globalThis.document.querySelector = () => null;
  await import(`data:text/javascript,${encodeURIComponent(source)}#no-clerk`);
  assert.equal(await globalThis.window.JigsmithClerk.start(), null);
  assert.equal(page.scripts.length, 0);
});

// Exh-3qkq: a load that never settles cannot be restarted without running
// Clerk twice, so after a few waits starting says it stalled, at once, until
// the load finishes after all.
test('a start that keeps running out of time reports Clerk stalled until it loads', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const page = fakePage(t, 'complete');
  let loads = 0, loaded = 0, finish;
  globalThis.window.Clerk = { load: () => { loads++; return new Promise(resolve => { finish = resolve; }); } };
  globalThis.window.dispatchEvent = event => { if (event.type === 'jigsmith:clerk-loaded') loaded++; };
  const { clerkClient } = await import(`data:text/javascript,${encodeURIComponent(source)}#stalled`);

  for (let wait = 1; wait <= 4; wait++) {
    const start = assert.rejects(clerkClient(), /account service did not respond/);
    if (wait === 1) {
      await flush();
      page.scripts.forEach(script => script.onload());
    }
    await flush();
    t.mock.timers.tick(15000);
    await start;
  }
  await assert.rejects(clerkClient(), error => error.stalled === true && /Reload/.test(error.message));
  assert.equal(page.scripts.length, 2, 'the downloads were never started twice');
  assert.equal(loads, 1, 'nor was the SDK');

  finish();
  await flush();
  assert.equal(await clerkClient(), globalThis.window.Clerk, 'a load that finished late is used');
  assert.equal(loaded, 1);
});
