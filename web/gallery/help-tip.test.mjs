import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { loadPageScript, nativeDialog } from './testdom.mjs';

const script = fileURLToPath(new URL('./help-tip.js', import.meta.url));

async function fixture(localStorage) {
  const page = loadPageScript([], { CustomEvent, localStorage });
  const dialog = nativeDialog(page, page.byId('pen-help'));
  const opened = [];
  dialog.addEventListener('help-tip:opened', event => opened.push(event.bubbles));
  return { dialog, opened, trigger: page.byId('pen'), ...await page.loadModule(script) };
}

function memory() {
  const kept = new Map();
  return { getItem: key => kept.get(key) ?? null, setItem: (key, value) => kept.set(key, value) };
}

test('a tip shows itself once in a browser, and always when asked for', async () => {
  const storage = memory();
  const first = await fixture(storage);
  assert.equal(first.showHelpTipOnce(first.dialog, first.trigger), true);
  assert.deepEqual(first.opened, [true], 'a feature above the dialog hears it open');
  first.dialog.close();

  const later = await fixture(storage);
  assert.equal(later.showHelpTipOnce(later.dialog, later.trigger), false);
  assert.equal(later.dialog.open, false);
  assert.equal(later.showHelpTip(later.dialog, later.trigger), true);
});

test('a tip somebody already opened from its icon does not show itself later', async () => {
  const p = await fixture(memory());
  p.showHelpTip(p.dialog, p.trigger);
  p.dialog.close();
  assert.equal(p.showHelpTipOnce(p.dialog, p.trigger), false);
});

test('each tip is remembered on its own, and only once it really opened', async () => {
  const p = await fixture(memory());
  p.dialog.isConnected = false;
  assert.equal(p.showHelpTipOnce(p.dialog, p.trigger), false);
  p.dialog.isConnected = true;
  assert.equal(p.showHelpTipOnce(p.dialog, p.trigger), true);
  p.dialog.close();
  p.dialog.id = 'another-help';
  assert.equal(p.showHelpTipOnce(p.dialog, p.trigger), true);
});

test('a browser that refuses storage, or a page without the tip, breaks nothing', async () => {
  const refuse = () => { throw new Error('storage refused'); };
  const p = await fixture({ getItem: refuse, setItem: refuse });
  assert.equal(p.showHelpTipOnce(p.dialog, p.trigger), true);
  assert.equal(p.showHelpTipOnce(null, p.trigger), false);
});
