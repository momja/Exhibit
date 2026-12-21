import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const script = fileURLToPath(new URL('../../internal/api/assets/gallery/access-review-controller.js', import.meta.url));

// Account labels can change without the consent revision changing. Control
// response order here. The browser journey covers the actual fragment swap.
async function review(apiFetch) {
  const page = loadPageScript([], { apiFetch, AbortController, AbortSignal });
  page.document.visibilityState = 'visible';
  const { default: Review } = await page.loadModule(script);
  const controller = Object.create(Review.prototype);
  Object.assign(controller, {
    path: '/api/artifacts/briefing/setup', events: {}, frame: { dataset: {} },
    dialog: { open: true, style: { removeProperty() {} }, querySelector: () => ({ dataset: { revision: 'same' } }) },
    errorTarget: {}, arrange() {},
    replaceItems(text) { this.account = text; return true; },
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
  assert.equal(controller.account, 'Work');
  first.resolve(choices('Personal'));
  await slow;
  assert.equal(controller.account, 'Work');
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
  assert.equal(controller.account, 'Work');
  assert.equal(controller.dialog.inert, false);
});
