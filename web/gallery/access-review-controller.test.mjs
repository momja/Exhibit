import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const script = name => fileURLToPath(new URL('../../internal/api/assets/gallery/' + name + '.js', import.meta.url));

// Account labels can change without the consent revision changing. Control
// response order here. The browser journey covers the actual fragment swap.
async function review(apiFetch) {
  const page = loadPageScript([], { apiFetch, AbortController, AbortSignal });
  page.document.visibilityState = 'visible';
  const { default: Review } = await page.loadModule(script('access-review-controller'));
  const controller = Object.create(Review.prototype);
  const retry = page.document.createElement('a');
  retry.dataset.retryLabel = 'Try again';
  const dialog = page.document.body.appendChild(page.document.createElement('dialog'));
  dialog.open = true;
  dialog.style.removeProperty = () => {};
  dialog.querySelector = () => ({ dataset: { revision: 'same' } });
  Object.defineProperty(controller, 'element', { value: page.document.body });
  Object.assign(controller, {
    path: '/api/artifacts/briefing/setup', events: {}, frame: { dataset: {} },
    dialog, noticeTarget: { hidden: true, querySelector: () => retry }, updateTarget: {}, refreshTarget: {},
    reviewURL: () => '/artifacts/briefing?review_access=setup',
    errorTarget: { hidden: true }, itemsTarget: {}, arrange() {},
    replaceItems(text) { this.renderedAccount = text; return true; },
  });
  return controller;
}

function choices(account) {
  return new Response(account, { headers: { 'Content-Type': 'text/html' } });
}

test('a late foreground response cannot undo a newer account refresh', async () => {
  const first = Promise.withResolvers();
  const replies = [first.promise, choices('Work')];
  const controller = await review(() => replies.shift());
  controller.suspend();
  const slow = controller.check();
  await controller.check();
  assert.equal(controller.renderedAccount, 'Work');
  first.resolve(choices('Personal'));
  await slow;
  assert.equal(controller.renderedAccount, 'Work');
});

test('returning during a save refreshes accounts after the decision settles', async () => {
  const decision = Promise.withResolvers();
  const controller = await review((_, options) => options.method === 'PUT' ? decision.promise : choices('Work'));
  const saving = controller.save('seen', '');
  controller.suspend();
  await controller.check();
  assert.equal(controller.dialog.inert, true);
  decision.resolve(choices('Personal'));
  assert.equal(await saving, true);
  assert.equal(controller.renderedAccount, 'Work');
  assert.equal(controller.dialog.inert, false);
});

test('a new setup takes precedence over a pending decision, even without a tab switch', async () => {
  for (const response of [choices('Old account'), new Response(null, { status: 409 })]) {
    const decision = Promise.withResolvers();
    const controller = await review((_, options) => options.method === 'PUT'
      ? decision.promise : Response.json({ id: 'replacement', revision: 'new' }));
    const saving = controller.save('seen', '');
    await controller.check();
    decision.resolve(response);
    assert.equal(await saving, false);
    assert.equal(controller.noticeTarget.hidden, false);
    assert.equal(controller.errorTarget.hidden, false);
    assert.equal(controller.itemsTarget.inert, true);
    assert.equal(controller.renderedAccount, undefined);
  }
});

test('a viewer refusal still removes the private review when a newer check goes offline', async () => {
  const refused = Promise.withResolvers();
  const offline = Promise.withResolvers();
  const replies = [refused.promise, offline.promise];
  const controller = await review(() => replies.shift());
  controller.suspend();
  const first = controller.check();
  const second = controller.check();
  refused.resolve(new Response(null, { status: 403 }));
  await first;
  assert.equal(controller.dialog.parent, null);
  offline.resolve(new Response(null, { status: 503 }));
  assert.equal(await second, false);
  assert.equal(controller.dialog.inert, true);
});

test('a failed refresh cannot reveal cached account details while a viewer check is pending', async () => {
  const refused = Promise.withResolvers();
  let checks = 0;
  const controller = await review(() => ++checks === 1 ? refused.promise : Promise.reject(new Error('offline')));
  controller.suspend();
  const first = controller.check();
  assert.equal(await controller.check(), false);
  assert.equal(controller.dialog.inert, true);
  assert.equal(controller.noticeTarget.hidden, false);
  assert.equal(controller.noticeTarget.querySelector('a').href, controller.reviewURL());
  assert.equal(checks, 3, 'the active read retries only once');
  refused.resolve(new Response(null, { status: 403 }));
  await first;
  assert.equal(controller.dialog.parent, null);
});

test('a refusal from a previous visit does not remove a newly verified review', async () => {
  const old = Promise.withResolvers();
  const replies = [old.promise, choices('Work')];
  const controller = await review(() => replies.shift());
  const first = controller.check();
  controller.suspend();
  await controller.check();
  old.resolve(new Response(null, { status: 403 }));
  await first;
  assert.equal(controller.dialog.parent, controller.element);
  assert.equal(controller.dialog.inert, false);
  assert.equal(controller.renderedAccount, 'Work');
});

test('removing a private review preserves only its runtime prompt decisions for this frame', async () => {
  const { document, frame, loadModule } = loadPageScript([]);
  const { removeReview, reviewBlocks } = await loadModule(script('reviewed-access'));
  const dialog = document.body.appendChild(document.createElement('dialog'));
  document.getElementById = () => dialog.parent && dialog;
  dialog.querySelectorAll = () => dialog.children;
  for (const [kind, status] of [['relay', 'approved'], ['ai', 'deferred'], ['connection', 'pending']]) {
    const row = dialog.appendChild(document.createElement('section'));
    row.dataset = { kind, status };
    row.textContent = 'Private account details';
  }
  removeReview(frame, dialog);
  assert.equal(dialog.children.length, 0);
  assert.equal(reviewBlocks(frame, 'ai'), true);
  // An approved relay call already passed the server. Only a new consent
  // prompt reaches this check, for example after revocation in another tab.
  assert.equal(reviewBlocks(frame, 'relay'), true);
  assert.equal(reviewBlocks({ id: frame.id }, 'ai'), false);
});

test('a reconnect refreshes a pending lookup once, even if the stream keeps changing', async () => {
  const { document, loadModule } = loadPageScript([]);
  const { currentPermission } = await loadModule(script('reviewed-access'));
  for (const changes of [0, 1, 2]) {
    let reads = 0;
    const result = await currentPermission(async () => {
      if (++reads <= changes) await document.dispatchEvent({ type: 'jigsmith:setup-changed' });
      return reads;
    });
    assert.equal(reads, changes ? 2 : 1);
    assert.equal(result, changes === 2 ? null : reads);
  }
});
