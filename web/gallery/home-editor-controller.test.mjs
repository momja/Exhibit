/* Home Screen editor modes: with no widget saved, "Start from a layout"
 * shows only the picker, its preview and Save (the JSON stays closed),
 * "Write JSON" leads with the editor, and either path can go back to the
 * three choices. Reusing an earlier definition opens Definition. */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const script = fileURLToPath(new URL('../../internal/api/assets/gallery/home-editor-controller.js', import.meta.url));

function fakeTarget() {
  return {
    hidden: false, disabled: false, open: false, checked: false, value: '', textContent: '',
    dataset: {}, focused: false,
    focus() { this.focused = true; },
    setAttribute() {}, replaceChildren() { this.children = []; },
    closest() { return { open: false }; },
  };
}

async function setup() {
  const page = loadPageScript([], { CustomEvent });
  const { default: Controller } = await page.loadModule(script);
  const controller = Object.create(Controller.prototype);
  const targets = {};
  for (const name of [
    'form', 'source', 'status', 'size', 'preview', 'save', 'remove', 'tile', 'dialog', 'deleteIssue',
    'choices', 'editorBody', 'definitionDetails', 'loadIssue', 'loadMessage', 'starterRow', 'starter',
    'generate', 'generateLabel', 'cancel', 'accessPanel', 'access', 'checkIssue', 'backToChoices',
    'generation', 'conflict', 'difference', 'remote', 'compatibility', 'confirm', 'versions',
    'comparison', 'comparisonNote', 'current', 'earlier', 'reuse',
  ]) targets[name + 'Target'] = fakeTarget();
  targets.sourceTarget.value = '';
  targets.confirmTarget.checked = false;
  const element = {
    id: 'home-screen', setAttribute() {},
    querySelectorAll() { return []; },
    querySelector() { return null; },
  };
  Object.defineProperty(controller, 'element', { value: element });
  Object.assign(controller, targets, {
    hasCheckIssueTarget: true, hasGenerationTarget: true, hasBackToChoicesTarget: true,
    generateValue: false, busy: false,
    base: { body: '', source_revision: 'r1', home_widget_revision: 'w1', head_seq: 3, compatible: true },
    starters: [{ kind: 'water', title: 'Water', body: '{"title":"Water"}' }],
    idValue: 'tool',
  });
  controller.update();
  return { controller, targets };
}

test('Start from a layout shows the picker and preview only, JSON closed, with a way back', async () => {
  const { controller, targets } = await setup();
  assert.equal(targets.choicesTarget.hidden, false, 'three choices first');
  controller.chooseLayout();
  assert.equal(controller.effectiveMode, 'layout');
  assert.equal(targets.choicesTarget.hidden, true);
  assert.equal(targets.editorBodyTarget.hidden, false);
  assert.equal(targets.starterRowTarget.hidden, false, 'only the layout picker shows');
  assert.equal(targets.definitionDetailsTarget.hidden, true, 'JSON stays closed on the layout path');
  assert.equal(targets.backToChoicesTarget.hidden, false, 'Back to choices is offered');
  controller.backToChoices();
  assert.equal(targets.choicesTarget.hidden, false, 'back returns to the choices');
  assert.equal(targets.editorBodyTarget.hidden, true, 'the editor path closes again');
});

test('Write JSON leads with the open editor', async () => {
  const { controller, targets } = await setup();
  controller.writeJson();
  assert.equal(controller.effectiveMode, 'json');
  assert.equal(targets.definitionDetailsTarget.open, true);
  assert.equal(targets.definitionDetailsTarget.hidden, false);
  assert.equal(targets.sourceTarget.focused, true);
  assert.equal(targets.backToChoicesTarget.hidden, false);
});

test('reusing an earlier definition opens and focuses Definition', async () => {
  const { controller, targets } = await setup();
  controller.previous = { body: '{"title":"Old"}', compatible: true, source_revision: 'r1' };
  controller.validate = () => {}; // the Check round-trip is covered by the browser specs
  controller.reuse();
  assert.equal(targets.definitionDetailsTarget.open, true);
  assert.equal(targets.sourceTarget.value, '{"title":"Old"}');
  assert.equal(targets.sourceTarget.focused, true);
});
