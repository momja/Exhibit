/* Hosted Actions access choices: ticking one is not applying it. The
 * pending state must show, and must survive the panel being refreshed
 * from the server (a header Save does exactly that) until the choices
 * are actually submitted or ticked back to the confirmed state. */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const script = fileURLToPath(new URL('../../internal/api/assets/gallery/action-settings-controller.js', import.meta.url));

async function setup() {
  const page = loadPageScript([], { CustomEvent });
  const { default: Controller } = await page.loadModule(script);
  const controller = Object.create(Controller.prototype);

  const modify = { checked: false };
  const grants = [{ value: 'g1', checked: true }, { value: 'g2', checked: false }];
  const summary = { dataset: { artifact: 'a1', source: 'rev1', approval: 'gen1' }, isConnected: true };
  const status = { textContent: '' };
  const pending = { hidden: true };
  const element = {
    _listeners: {},
    addEventListener(type, fn) { (this._listeners[type] ||= []).push(fn); },
    querySelector(sel) { return sel === 'input[name=modify]' ? modify : null; },
    querySelectorAll(sel) { return sel.includes(':checked') ? grants.filter(g => g.checked) : grants; },
    closest() { return null; },
  };
  // The grant checkboxes the controller re-checks after a refresh.
  element.grantBoxes = grants;
  Object.defineProperty(controller, 'element', { value: element });
  Object.assign(controller, {
    summaryTarget: summary, statusTarget: status, pendingTarget: pending,
    hasStatusTarget: true, hasPendingTarget: true,
  });
  controller.connect();
  controller.summaryTargetConnected(summary);
  return { controller, modify, grants, summary, status, pending, element };
}

const tick = async (element) => {
  for (const fn of element._listeners.change || []) await fn();
};

test('ticked but unapplied choices show as pending, and clearing them hides it', async () => {
  const { controller, grants, pending, element } = await setup();
  assert.equal(pending.hidden, true);
  grants[0].checked = false;
  await tick(element);
  assert.equal(pending.hidden, false, 'an unapplied tick reads as Not applied yet');
  assert.deepEqual([...controller.pendingChoices.grants], []);
  grants[0].checked = true;
  await tick(element);
  assert.equal(pending.hidden, true);
  assert.equal(controller.pendingChoices, null);
});

test('pending choices survive a refresh that re-renders the confirmed state', async () => {
  const { controller, grants, modify, pending, summary } = await setup();
  // Tick Modify on and g2 on; leave them unapplied.
  modify.checked = true;
  grants[1].checked = true;
  controller.syncPending();
  assert.equal(pending.hidden, false);
  // The header Save refreshes this panel from the server: fresh controls
  // arrive in the confirmed state, and the summary reconnects.
  modify.checked = false;
  grants[0].checked = true;
  grants[1].checked = false;
  controller.summaryTargetConnected(summary);
  assert.equal(modify.checked, true, 'the ticked Modify choice is reapplied, not cleared');
  assert.deepEqual(grants.map(g => g.checked), [true, true], 'both ticked grants stand (g1 was already confirmed on)');
  assert.equal(pending.hidden, false, 'still pending after the refresh');
  // Ticking back to the confirmed state clears the pending claim.
  modify.checked = false;
  grants[0].checked = true;
  grants[1].checked = false;
  controller.syncPending();
  assert.equal(pending.hidden, true);
});
