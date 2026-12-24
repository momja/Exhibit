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
  const session = await page.loadModule(new URL('../../internal/api/assets/gallery/editor-session.js', import.meta.url).pathname);
  const { default: Controller } = await page.loadModule(script);
  const controller = Object.create(Controller.prototype);
  const targets = {};
  for (const name of [
    'form', 'source', 'status', 'size', 'preview', 'save', 'remove', 'tile', 'dialog', 'deleteIssue',
    'choices', 'editorBody', 'definitionDetails', 'loadIssue', 'loadMessage', 'starterRow', 'starter',
    'generate', 'generateLabel', 'cancel', 'accessPanel', 'access', 'checkIssue', 'backToChoices',
    'generation', 'generationStatus', 'definitionIssue', 'previewBlock', 'saveRow', 'discardDraft', 'saveStatus',
    'conflict', 'difference', 'remote', 'compatibility', 'confirm', 'versions',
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
    hasDefinitionIssueTarget: true, hasGenerationStatusTarget: true,
    hasPreviewBlockTarget: true, hasSaveRowTarget: true, hasDiscardDraftTarget: true,
    hasSaveStatusTarget: true,
    generateValue: false, busy: false,
    base: { body: '', source_revision: 'r1', home_widget_revision: 'w1', head_seq: 3, compatible: true },
    starters: [{ kind: 'water', title: 'Water', body: '{"title":"Water"}' }],
    idValue: 'tool',
  });
  controller.update();
  return { controller, targets, page, session };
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
  assert.equal(targets.previewBlockTarget.hidden, true, 'no preview on the layout step yet');
  assert.equal(targets.saveRowTarget.hidden, true, 'no Save on the layout step yet');
  controller.backToChoices();
  assert.equal(targets.choicesTarget.hidden, false, 'back returns to the choices');
  assert.equal(targets.editorBodyTarget.hidden, true, 'the editor path closes again');
});

test('using a layout shows the collapsed Edit JSON disclosure with the inserted definition', async () => {
  const { controller, targets } = await setup();
  controller.validate = () => {};
  controller.chooseLayout();
  targets.starterTarget.value = 'water';
  controller.insert();
  assert.equal(targets.sourceTarget.value, '{"title":"Water"}');
  assert.equal(targets.starterRowTarget.hidden, true, 'the picker steps aside');
  assert.equal(targets.definitionDetailsTarget.hidden, false, 'the definition disclosure is offered');
  assert.equal(targets.definitionDetailsTarget.open, false, 'and stays collapsed');
  assert.equal(targets.saveRowTarget.hidden, false, 'Save shows as before');
});

test('the check-the-widget reminder is said once: in Home status while Home is open, in the header while it is hidden', async () => {
  const { controller, targets, page, session } = await setup();
  controller.lifetime = new AbortController();
  controller.element.isConnected = true;
  controller.settleOutstanding = async () => ({ status: 'none', data: null, adopted: false });
  const current = { body: '{"title":"Saved"}', source_revision: 'r2', home_widget_revision: 'w1', compatible: false };
  controller.request = async () => current;
  controller.base = { body: '{"title":"Saved"}', source_revision: 'r1', home_widget_revision: 'w1', compatible: true };
  targets.sourceTarget.value = '{"title":"Saved"}';
  page.document.body.dataset.currentSettingsSection = 'home-screen';
  await controller.readbackAfterSourceSave();
  assert.equal(targets.statusTarget.textContent, 'Source saved. Check that the Home Screen widget still works.');
  assert.equal(session.editorSaveStatus().notice, '', 'no header duplicate while Home shows it');
  targets.statusTarget.textContent = '';
  controller.base = { body: '{"title":"Saved"}', source_revision: 'r1', home_widget_revision: 'w1', compatible: true };
  page.document.body.dataset.currentSettingsSection = 'source-panel';
  await controller.readbackAfterSourceSave();
  assert.equal(targets.statusTarget.textContent, '', 'the hidden status line stays out of it');
  assert.equal(session.editorSaveStatus().notice, 'Source saved. Check that the Home Screen widget still works.');
});

test('changing the text after a validation refusal clears its header failure; an unresolved write failure stays', async () => {
  const { controller, targets, page, session } = await setup();
  controller.clearPreview = () => {};
  targets.sourceTarget.value = '{"title":';
  controller.saveFailureFor(Object.assign(new Error('bad json'), { status: 422 }));
  session.announceEditorIssue({ name: 'home-screen', message: 'Fix the error in Edit JSON, then save.', area: 'home-screen' });
  assert.notEqual(session.editorSaveStatus().issue, '');
  targets.sourceTarget.value = '{"title":"Fixed"}';
  controller.edit();
  assert.equal(session.editorSaveStatus().issue, '', 'the corrected text spends the validation failure');
  // An unresolved (5xx) write failure is not spent by typing.
  targets.sourceTarget.value = '{"title":"Again"}';
  controller.saveFailureFor(Object.assign(new Error('down'), { status: 503, serverReason: 'down' }));
  session.announceEditorIssue({ name: 'home-screen', message: 'down', area: 'home-screen' });
  targets.sourceTarget.value = '{"title":"More"}';
  controller.edit();
  assert.equal(session.editorSaveStatus().issue, 'down', 'the write failure still awaits its deciding read');
});

test('a validation refusal of text already corrected shows no parser detail against the new text', async () => {
  const { controller, targets } = await setup();
  controller.lifetime = new AbortController();
  controller.clearPreview = () => {};
  targets.sourceTarget.value = '{"title":';
  controller.request = async () => {
    targets.sourceTarget.value = '{"title":"Fixed"}';
    throw Object.assign(new Error('bad json'), { status: 422 });
  };
  targets.definitionIssueTarget.hidden = true;
  const outcome = await controller.save({ shared: true });
  assert.equal(outcome.message, 'Draft changed. Check the preview before saving.');
  assert.equal(targets.definitionIssueTarget.hidden, true);
  assert.equal(controller.failedValidationBody, '{"title":');
});

test('a write failure after a validation refusal of the same text is not cleared by typing', async () => {
  const { controller, targets, session } = await setup();
  controller.clearPreview = () => {};
  targets.sourceTarget.value = '{"title":"Water"}';
  controller.saveFailureFor(Object.assign(new Error('refused'), { status: 422 }));
  controller.saveFailureFor(Object.assign(new Error('down'), { status: 503 }));
  session.announceEditorIssue({ name: 'home-screen', message: 'down', area: 'home-screen' });
  targets.sourceTarget.value = '{"title":"More"}';
  controller.edit();
  assert.equal(session.editorSaveStatus().issue, 'down');
});

test('clearing an inserted layout to rewrite it keeps the JSON editor', async () => {
  const { controller, targets } = await setup();
  controller.validate = () => {};
  controller.clearPreview = () => {};
  controller.chooseLayout();
  targets.starterTarget.value = 'water';
  controller.insert();
  targets.sourceTarget.value = '';
  controller.edit();
  assert.equal(targets.definitionDetailsTarget.hidden, false);
  assert.equal(targets.starterRowTarget.hidden, true, 'the picker does not come back by itself');
  controller.chooseLayout();
  assert.equal(targets.starterRowTarget.hidden, false);
});

test('a conflict found before the local save sends anything lands focus on the choice', async () => {
  const { controller, targets } = await setup();
  controller.lifetime = new AbortController();
  controller.clearPreview = () => {};
  controller.base = { ...controller.base, body: '{"title":"Water"}' };
  targets.sourceTarget.value = '{"title":"Juice"}';
  const newer = { ...controller.base, body: '{"title":"Coffee"}', home_widget_revision: 'w9' };
  controller.settleOutstanding = async () => ({ status: 'conflict', data: newer });
  controller.compareNewer = () => {};
  const keep = fakeTarget();
  controller.element.querySelector = selector => selector.includes('#keep') ? keep : null;
  await controller.save({});
  assert.equal(keep.focused, true);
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

test('Back to choices keeps the draft, clears stale errors, and offers Discard draft', async () => {
  const { controller, targets } = await setup();
  controller.writeJson();
  targets.sourceTarget.value = '{"title":"Draft"}';
  targets.statusTarget.textContent = 'stale status';
  targets.checkIssueTarget.textContent = 'stale error';
  targets.checkIssueTarget.hidden = false;
  controller.backToChoices();
  assert.equal(targets.sourceTarget.value, '{"title":"Draft"}', 'the draft survives going back');
  assert.equal(targets.statusTarget.textContent, '', 'stale status clears');
  assert.equal(targets.checkIssueTarget.textContent, '', 'stale check error clears');
  assert.equal(targets.checkIssueTarget.hidden, true);
  assert.equal(targets.choicesTarget.hidden, false, 'choices show again');
  assert.equal(targets.discardDraftTarget.hidden, false, 'discarding the kept draft is its own control');
});

test('adopt preserves layout mode and compatibility consent on unchanged revisions', async () => {
  const { controller, targets } = await setup();
  controller.clearPreview = () => {};
  controller.mode = 'layout';
  targets.confirmTarget.checked = true;
  controller.adopt({ ...controller.base }, true);
  assert.equal(controller.mode, 'layout', 'layout choice survives a revisit with unchanged revisions');
  assert.equal(targets.confirmTarget.checked, true, 'consent survives too');
  controller.adopt({ ...controller.base, home_widget_revision: 'w2' }, true);
  assert.equal(targets.confirmTarget.checked, false, 'a changed revision resets consent');
  assert.equal(controller.mode, 'choices', 'and returns to choices with no widget');
});

test('a stale validation response is dropped; a fresh one reports once by Check', async () => {
  const { controller, targets } = await setup();
  controller.base = { ...controller.base, body: '{"title":"Saved"}' };
  controller.lifetime = new AbortController();
  targets.sourceTarget.value = '{"title":"Draft"}';
  controller.request = async () => {
    targets.sourceTarget.value = '{"title":"Newer draft"}';
    throw new Error('duplicate key "schema"');
  };
  await controller.validate();
  assert.equal(targets.checkIssueTarget.hidden, true, 'no error against text that already changed');
  assert.equal(targets.definitionIssueTarget.hidden, true);

  targets.sourceTarget.value = '{"title":"Draft"}';
  controller.request = async () => { const e = new Error('duplicate key "schema"'); e.status = 422; throw e; };
  await controller.validate();
  assert.equal(targets.checkIssueTarget.textContent, 'Fix the error in Edit JSON, then save.');
  assert.equal(targets.checkIssueTarget.hidden, false);
  assert.equal(targets.definitionIssueTarget.textContent, 'duplicate key "schema"', 'parser detail sits beside the editor');
  assert.equal(targets.statusTarget.textContent, '', 'the error is printed once, not also in the status line');
  assert.equal(targets.sourceTarget.focused, true, 'focus lands on Edit JSON, revealing its specific error');
});

test('a failed Check distinguishes a service failure from a JSON validation response', async () => {
  const { controller, targets } = await setup();
  controller.base = { ...controller.base, body: '{"title":"Saved"}' };
  controller.lifetime = new AbortController();
  targets.sourceTarget.value = '{"title":"Draft"}';
  controller.request = async () => { const e = new Error('Service Unavailable'); e.status = 503; throw e; };
  await controller.validate();
  assert.equal(targets.checkIssueTarget.textContent, "Couldn't check the preview. Your draft is safe. Try again.");
  assert.equal(targets.checkIssueTarget.hidden, false);
  assert.equal(targets.definitionIssueTarget.hidden, true, 'no parser detail for a service failure');
  assert.equal(targets.statusTarget.textContent, '', 'the checking status does not linger over the failure');
});

test('a confirm-only save clears the confirmation instead of staying unsaved forever', async () => {
  const { controller, targets } = await setup();
  controller.base = { body: '{"title":"Saved"}', source_revision: 'r1', home_widget_revision: 'w1', head_seq: 3, compatible: false };
  controller.needsCheck = true;
  controller.lifetime = new AbortController();
  controller.clearPreview = () => {};
  controller.validate = () => {};
  targets.sourceTarget.value = controller.base.body;
  targets.confirmTarget.checked = true;
  assert.equal(controller.dirty(), true, 'only the unticked confirmation is outstanding');
  controller.request = async () => ({ ...controller.base, compatible: true });
  assert.equal(await controller.save(), true);
  assert.equal(targets.confirmTarget.checked, false, 'a successful PUT consumes the confirmation');
  assert.equal(controller.needsCheck, false);
  assert.equal(controller.dirty(), false);
});

test('a failed local save reports the unreachable sentence beside Save, never as preview status', async () => {
  const { controller, targets } = await setup();
  controller.base = { body: '{"title":"Saved"}', source_revision: 'r1', home_widget_revision: 'w1', head_seq: 3, compatible: true };
  controller.lifetime = new AbortController();
  controller.clearPreview = () => {};
  targets.sourceTarget.value = '{"title":"Draft"}';
  targets.statusTarget.textContent = 'Preview ready.';
  controller.request = async () => { const e = new Error('Service Unavailable'); e.status = 503; throw e; };
  const outcome = await controller.save({});
  assert.notEqual(outcome, true);
  assert.equal(outcome.message, "Couldn't reach Jigsmith to save the Home Screen widget. Try again.", 'the plain reason is returned to the caller, never the raw status');
  assert.equal(targets.saveStatusTarget.textContent, "Couldn't reach Jigsmith to save the Home Screen widget. Try again.");
  assert.equal(targets.saveStatusTarget.hidden, false);
  assert.equal(targets.statusTarget.textContent, '', 'a failed save clears "Preview ready."');
  assert.equal(controller.suppressNextOpen, true, 'opening the section to show this error must not refresh it away');
});

test('a failed local save returns focus to Save once it is enabled again', async () => {
  const { controller, targets } = await setup();
  controller.base = { body: '{"title":"Saved"}', source_revision: 'r1', home_widget_revision: 'w1', head_seq: 3, compatible: true };
  controller.lifetime = new AbortController();
  controller.needsCheck = false;
  controller.clearPreview = () => {};
  targets.sourceTarget.value = '{"title":"Draft"}';
  controller.request = async () => { const e = new Error('Service Unavailable'); e.status = 503; throw e; };
  await controller.save({});
  assert.equal(targets.saveTarget.disabled, false, 'Save is enabled again by the time focus lands');
  assert.equal(targets.saveTarget.focused, true, 'focus returns to Save instead of dropping to <body>');
  assert.equal(controller.focusAfterRun, null, 'the deferred focus is spent');
});

test('a refused local save (confirmation missing) defers focus to the checkbox the same way', async () => {
  const { controller, targets } = await setup();
  controller.base = { body: '{"title":"Saved"}', source_revision: 'r1', home_widget_revision: 'w1', head_seq: 3, compatible: false };
  controller.needsCheck = true;
  controller.lifetime = new AbortController();
  controller.clearPreview = () => {};
  targets.sourceTarget.value = '{"title":"Draft"}';
  targets.confirmTarget.checked = false;
  const outcome = await controller.save({});
  assert.equal(outcome.message, 'Confirm that the widget still works, then save.');
  assert.equal(targets.confirmTarget.focused, true, 'focus lands on the confirmation, deferred past the busy run');
});

test('a failed shared (header) save leaves the local line empty and returns only the sentence', async () => {
  const { controller, targets } = await setup();
  controller.base = { body: '{"title":"Saved"}', source_revision: 'r1', home_widget_revision: 'w1', head_seq: 3, compatible: true };
  controller.lifetime = new AbortController();
  controller.clearPreview = () => {};
  targets.sourceTarget.value = '{"title":"Draft"}';
  targets.statusTarget.textContent = 'Preview ready.';
  targets.saveStatusTarget.textContent = 'Saving…';
  controller.request = async () => { const e = new Error('Service Unavailable'); e.status = 503; throw e; };
  const outcome = await controller.save({ shared: true });
  assert.equal(outcome.message, "Couldn't reach Jigsmith to save the Home Screen widget. Try again.");
  assert.equal(targets.saveStatusTarget.textContent, '', 'the header carries the one report; the local line stays empty');
  assert.equal(targets.statusTarget.textContent, '', '"Preview ready." does not survive a failed save');
});

test('a validation save failure points at Edit JSON with the parser detail beside it', async () => {
  const { controller, targets } = await setup();
  controller.base = { body: '{"title":"Saved"}', source_revision: 'r1', home_widget_revision: 'w1', head_seq: 3, compatible: true };
  controller.lifetime = new AbortController();
  controller.clearPreview = () => {};
  targets.sourceTarget.value = '{"title":}';
  controller.request = async () => { const e = new Error('bad json at line 1'); e.status = 422; throw e; };
  const outcome = await controller.save();
  assert.equal(outcome.message, 'Fix the error in Edit JSON, then save.');
  assert.equal(targets.definitionIssueTarget.textContent, 'bad json at line 1');
  assert.equal(targets.definitionIssueTarget.hidden, false);
  const focus = outcome.focus();
  assert.equal(focus.el, targets.sourceTarget, 'focus lands on the definition itself');
  assert.equal(focus.also, targets.definitionIssueTarget, 'revealed together with its reason');
});

test('a new check or a changed mode clears an old generation failure', async () => {
  const { controller, targets } = await setup();
  controller.base = { ...controller.base, body: '{"title":"Saved"}' };
  controller.lifetime = new AbortController();
  targets.sourceTarget.value = '{"title":"Draft"}';
  targets.generationStatusTarget.textContent = 'Agent unavailable';
  controller.request = async () => { throw new Error('unused'); };
  controller.preview = async () => {};
  await controller.validate();
  assert.equal(targets.generationStatusTarget.textContent, '', 'starting a check clears the stale generation failure');
  targets.generationStatusTarget.textContent = 'Agent unavailable';
  controller.chooseLayout();
  assert.equal(targets.generationStatusTarget.textContent, '', 'changing mode clears it too');
});

test('focus deferred to the end of an operation lands after controls settle', async () => {
  const { controller, targets } = await setup();
  controller.lifetime = new AbortController();
  targets.sourceTarget.value = '{"title":"Draft"}';
  controller.update();
  assert.ok(!targets.saveTarget.disabled, 'the deferred target is enabled when the run settles');
  controller.focusAfterRun = targets.saveTarget;
  await controller.run(async () => {});
  assert.equal(targets.saveTarget.focused, true);
});

test('the generation group stays beside its trigger in layout mode while a run is active', async () => {
  const { controller, targets } = await setup();
  const layoutButton = fakeTarget(), jsonButton = fakeTarget();
  controller.element.querySelectorAll = sel => sel.includes('chooseLayout') ? [layoutButton, jsonButton] : [];
  controller.mode = 'layout';
  controller.generation = {};
  controller.update();
  assert.equal(targets.generationTarget.hidden, false, 'the group never hides mid-run');
  assert.equal(layoutButton.disabled, true, 'Start from a layout is disabled while generating');
  assert.equal(jsonButton.disabled, true, 'Write JSON is disabled while generating');
});

test('a read-back that moved the widget compares instead of rebasing the draft', async () => {
  const { controller, targets } = await setup();
  controller.base = { body: '{"title":"Water"}', source_revision: 'r1', home_widget_revision: 'w3', head_seq: 3, compatible: true };
  controller.lifetime = new AbortController();
  controller.element.isConnected = true;
  controller.clearPreview = () => {};
  targets.sourceTarget.value = '{"title":"Juice"}';
  controller.request = async () => ({ body: '{"title":"Coffee"}', source_revision: 'r2', home_widget_revision: 'w4', head_seq: 4, compatible: true });
  await controller.readbackAfterSourceSave();
  assert.equal(targets.sourceTarget.value, '{"title":"Juice"}', 'the draft is kept word for word');
  assert.ok(controller.newer, 'the other writer widget is offered for comparison');
  assert.equal(controller.newer.body, '{"title":"Coffee"}');
  assert.equal(controller.base.home_widget_revision, 'w3', 'the read-back does not adopt the moved revision under the draft');
});

test('a source-only read-back keeps the draft and asks for the tick', async () => {
  const { controller, targets } = await setup();
  controller.base = { body: '{"title":"Water"}', source_revision: 'r1', home_widget_revision: 'w3', head_seq: 3, compatible: true };
  controller.lifetime = new AbortController();
  controller.element.isConnected = true;
  controller.clearPreview = () => {};
  targets.sourceTarget.value = '{"title":"Juice"}';
  controller.request = async () => ({ body: '{"title":"Water"}', source_revision: 'r2', home_widget_revision: 'w3', head_seq: 4, compatible: false });
  await controller.readbackAfterSourceSave();
  assert.ok(!controller.newer, 'no comparison for a source-only change');
  assert.equal(controller.base.source_revision, 'r2');
  assert.equal(targets.sourceTarget.value, '{"title":"Juice"}', 'the draft survives');
  assert.equal(controller.needsCheck, true, 'the compatibility tick is asked for');
});

test('a lost save answer that landed is adopted on the next read, not shown as newer', async () => {
  const { controller, targets } = await setup();
  controller.base = { body: '{"title":"Water"}', source_revision: 'r1', home_widget_revision: 'w1', head_seq: 3, compatible: true };
  controller.lifetime = new AbortController();
  controller.clearPreview = () => {};
  controller.preview = async () => {};
  targets.sourceTarget.value = '{"title":"Juice"}';
  const lost = new Error("Couldn't reach Jigsmith. Try again.");
  lost.network = true;
  controller.request = async () => { throw lost; };
  const outcome = await controller.save({});
  assert.notEqual(outcome, true, 'the lost answer is a failure');
  // The next read finds the submitted Juice widget on the server.
  controller.request = async () => ({ body: '{"title":"Juice"}', source_revision: 'r1', home_widget_revision: 'w2', head_seq: 4, compatible: true });
  await controller.load(controller.lifetime.signal);
  assert.ok(!controller.newer, 'the owner\'s own saved text is not "newer"');
  assert.equal(controller.base.home_widget_revision, 'w2', 'submitted became the base');
  assert.equal(controller.dirty(), false, 'nothing left unsaved once the read confirms it');
});

test('a 401 on a Home Screen save is reported as signed out', async () => {
  const { controller, targets } = await setup();
  controller.base = { body: '{"title":"Saved"}', source_revision: 'r1', home_widget_revision: 'w1', head_seq: 3, compatible: true };
  controller.lifetime = new AbortController();
  controller.clearPreview = () => {};
  targets.sourceTarget.value = '{"title":"Draft"}';
  controller.request = async () => { const e = new Error('Unauthorized'); e.status = 401; throw e; };
  const outcome = await controller.save({});
  assert.equal(outcome.message, "You're signed out. Sign in in another tab, then save.");
  assert.equal(outcome.standalone, true);
});

test('adopt never overwrites the unavailable-agent explanation; it only swaps allowance notes when generation runs', async () => {
  const { controller, targets } = await setup();
  const note = { textContent: 'The agent is unavailable. Write the JSON yourself.', hidden: false };
  controller.generationNoteTarget = note;
  controller.hasGenerationNoteTarget = true;
  controller.generateValue = false;
  controller.adopt({ body: '', compatible: true, source_revision: 'r1', home_widget_revision: 'w1', head_seq: 3 });
  assert.equal(note.textContent, 'The agent is unavailable. Write the JSON yourself.', 'empty widget: the server explanation stands');
  controller.adopt({ body: '{"title":"T"}', compatible: true, source_revision: 'r1', home_widget_revision: 'w2', head_seq: 4 });
  assert.equal(note.textContent, 'The agent is unavailable. Write the JSON yourself.', 'existing widget: still the server explanation');
  controller.generateValue = true;
  controller.adopt({ body: '{"title":"T"}', compatible: true, source_revision: 'r1', home_widget_revision: 'w2', head_seq: 4 });
  assert.equal(note.textContent, 'The agent changes only the saved widget and may use your allowance.', 'with an agent, the saved-widget allowance note swaps in');
  controller.adopt({ body: '', compatible: true, source_revision: 'r1', home_widget_revision: 'w3', head_seq: 5 });
  assert.equal(note.textContent, 'Creates the saved widget and may use your agent allowance.', 'and the empty-widget note swaps back');
});

test('a Home conflict after reverting to the old text stays outstanding until the owner chooses', async () => {
  const { controller, targets } = await setup();
  controller.base = { body: '{"title":"Water"}', source_revision: 'r1', home_widget_revision: 'w1', head_seq: 3, compatible: true };
  controller.lifetime = new AbortController();
  controller.clearPreview = () => {};
  controller.preview = async () => {};
  targets.sourceTarget.value = '{"title":"Juice"}';
  const lost = new Error("Couldn't reach Jigsmith. Try again.");
  lost.network = true;
  controller.request = async () => { throw lost; };
  assert.notEqual(await controller.save({}), true, 'the lost answer is a failure');
  // The owner puts the old text back, then another writer saves Coffee.
  targets.sourceTarget.value = '{"title":"Water"}';
  controller.request = async () => ({ body: '{"title":"Coffee"}', source_revision: 'r2', home_widget_revision: 'w2', head_seq: 4, compatible: true });
  await controller.load(controller.lifetime.signal);
  assert.ok(controller.newer, 'the comparison is shown');
  assert.equal(controller.dirty(), true, 'an open comparison is outstanding work, never clean');
  const outcome = await controller.save({ shared: true });
  assert.equal(outcome.message, 'Compare widget versions before saving.');
  assert.equal(controller.dirty(), true, 'still outstanding until the owner chooses in the comparison');
});

test('opening the comparison clears the stale local unreachable line', async () => {
  const { controller, targets } = await setup();
  controller.base = { body: '{"title":"Water"}', source_revision: 'r1', home_widget_revision: 'w1', head_seq: 3, compatible: true };
  controller.clearPreview = () => {};
  controller.setSaveStatus("Couldn't reach Jigsmith to save the Home Screen widget. Try again.");
  assert.equal(targets.saveStatusTarget.hidden, false);
  controller.compareNewer({ body: '{"title":"Coffee"}', source_revision: 'r1', home_widget_revision: 'w2', head_seq: 4, compatible: true });
  assert.ok(controller.newer, 'the comparison is open');
  assert.equal(targets.saveStatusTarget.textContent, '', 'the unreachable line does not sit over the comparison');
  assert.equal(targets.saveStatusTarget.hidden, true);
});

test('keeping a draft after a genuine third widget value clears the record and PUTs against the new revisions', async () => {
  const { controller, targets } = await setup();
  const A = '{"title":"Water"}';
  const B = '{"title":"Juice"}';
  const C = { body: '{"title":"Coffee"}', source_revision: 'r1', home_widget_revision: 'w2', head_seq: 4, compatible: true };
  controller.base = { body: A, source_revision: 'r1', home_widget_revision: 'w1', head_seq: 3, compatible: true };
  controller.lifetime = new AbortController();
  controller.clearPreview = () => {};
  controller.validate = () => {};
  targets.sourceTarget.value = B;
  // The failed save of B against A is remembered, and C has landed since.
  controller.recoveryWrites.record('body', A, B);
  controller.compareNewer(C);
  assert.ok(controller.newer, 'the comparison is open');
  controller.keep();
  assert.equal(controller.recoveryWrites.hasOutstanding(), false, 'keeping the draft resolves the remembered write');
  assert.equal(controller.base.home_widget_revision, 'w2', 'the compared definition is the new base');
  assert.equal(targets.sourceTarget.value, B, 'the draft is kept word for word');
  let putBody = null;
  controller.request = async (url, opts = {}) => {
    if (opts.method === 'PUT') {
      putBody = JSON.parse(opts.body);
      return { body: B, source_revision: 'r1', home_widget_revision: 'w3', head_seq: 5, compatible: true };
    }
    return C;
  };
  assert.equal(await controller.save({}), true);
  assert.ok(putBody, 'the next save PUTs instead of comparing again');
  assert.equal(putBody.body, B);
  assert.equal(putBody.expected_home_widget_revision, 'w2');
  assert.equal(putBody.expected_source_revision, 'r1');
  assert.equal(controller.dirty(), false);
});

test('a Home success without a widget definition is unsettled, then decided by the next read', async () => {
  const { controller, targets } = await setup();
  controller.base = { body: '{"title":"Water"}', source_revision: 'r1', home_widget_revision: 'w1', head_seq: 3, compatible: true };
  controller.lifetime = new AbortController();
  controller.clearPreview = () => {};
  controller.preview = async () => {};
  targets.sourceTarget.value = '{"title":"Juice"}';
  controller.request = async () => ({}); // a successful status naming no definition
  const first = await controller.save({});
  assert.notEqual(first, true, 'an empty success confirms nothing');
  assert.equal(first.message, "Couldn't reach Jigsmith to save the Home Screen widget. Try again.");
  assert.equal(controller.base.home_widget_revision, 'w1', 'the base was not replaced by an empty answer');
  assert.equal(controller.dirty(), true);
  // The next read finds the submitted widget on the server: landed.
  controller.request = async () => ({ body: '{"title":"Juice"}', source_revision: 'r1', home_widget_revision: 'w2', head_seq: 4, compatible: true });
  assert.equal(await controller.save({}), true);
  assert.equal(controller.base.home_widget_revision, 'w2', 'submitted became the base');
  assert.equal(controller.dirty(), false);
});
