/* Hosted Actions access choices: ticking one is not applying it. The
 * pending state must show, and must survive the panel being refreshed
 * from the server (a header Save does exactly that) until the choices
 * are actually submitted or ticked back to the confirmed state. */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const script = fileURLToPath(new URL('../../internal/api/assets/gallery/action-settings-controller.js', import.meta.url));

async function setup(apiFetch) {
  const page = loadPageScript([], { CustomEvent, apiFetch });
  const session = await page.loadModule(new URL('../../internal/api/assets/gallery/editor-session.js', import.meta.url).pathname);
  const { default: Controller } = await page.loadModule(script);
  const controller = Object.create(Controller.prototype);

  const modify = { checked: false };
  const grants = [{ value: 'g1', checked: true }, { value: 'g2', checked: false }];
  const summary = { dataset: { artifact: 'a1', source: 'rev1', approval: 'gen1' }, isConnected: true };
  const status = { textContent: '' };
  const dropped = { textContent: '', hidden: true };
  const retry = { hidden: true };
  const pending = { hidden: true };
  const access = { disabled: false };
  const element = {
    _listeners: {},
    addEventListener(type, fn) { (this._listeners[type] ||= []).push(fn); },
    querySelector(sel) {
      if (sel === 'input[name=modify]') return modify;
      const match = sel.match(/value="([^"]+)"/);
      return match ? grants.find(g => g.value === match[1]) || null : null;
    },
    querySelectorAll(sel) { return sel.includes(':checked') ? grants.filter(g => g.checked) : grants; },
    closest() { return null; },
  };
  // The grant checkboxes the controller re-checks after a refresh.
  element.grantBoxes = grants;
  Object.defineProperty(controller, 'element', { value: element });
  Object.assign(controller, {
    summaryTarget: summary, statusTarget: status, pendingTarget: pending, accessTarget: access, droppedTarget: dropped, retryTarget: retry,
    hasSummaryTarget: true, hasStatusTarget: true, hasPendingTarget: true, hasAccessTarget: true, hasDroppedTarget: true, hasRetryTarget: true,
  });
  controller.connect();
  // Most scenarios happen with Actions open; hidden-section ones say so.
  page.document.body.dataset.currentSettingsSection = 'actions-panel';
  controller.summaryTargetConnected(summary);
  return { controller, modify, grants, summary, status, pending, dropped, retry, element, access, page, session };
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
  assert.deepEqual([...controller.pending.keys()], ['grant:g1']);
  assert.equal(controller.pending.get('grant:g1'), false);
  grants[0].checked = true;
  await tick(element);
  assert.equal(pending.hidden, true);
  assert.equal(controller.pending.size, 0);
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

test('unapplied choices count as unsaved for leaving, but not for applying them', async () => {
  const { controller, grants, session } = await setup();
  assert.equal(session.hasEditorChanges(), false);
  grants[1].checked = true;
  controller.syncPending();
  assert.equal(session.hasEditorChanges(), true, 'the leave check sees unapplied choices');
  assert.equal(session.hasEditorChanges('actions-panel'), false, 'applying them is not blocked by themselves');
  controller.discardChoices();
  assert.equal(session.hasEditorChanges(), false);
  assert.deepEqual(grants.map(g => g.checked), [true, false], 'discard reverts to the confirmed choices');
});

test('a choice changed while the submission is in flight is not cleared', async () => {
  let disabledDuringSubmit = null;
  let env;
  const apiFetch = async () => {
    disabledDuringSubmit = env.access.disabled;
    env.grants[1].checked = true; // ticked again while the PUT is away
    return { ok: true, json: async () => ({}) };
  };
  env = await setup(apiFetch);
  const { controller, grants, pending } = env;
  controller.summaryTargetConnected(env.summary);
  await controller.update(false);
  assert.equal(disabledDuringSubmit, true, 'the access fieldset locks during submission');
  assert.equal(env.access.disabled, false, 'and unlocks after');
  assert.equal(pending.hidden, false, 'the in-flight tick stays pending, not silently cleared');
  assert.deepEqual([...controller.pending.keys()], ['grant:g2']);
  assert.equal(controller.pending.get('grant:g2'), true);
});

test('own-button sections are asked last, whatever the registration order', async () => {
  const { session } = await setup();
  const calls = [];
  // The controller's own registration is replaced here by a plain section
  // that refuses like Approve does; the state-like section must still run.
  session.registerEditorSection('actions-panel', {
    isDirty: () => true, label: 'Actions',
    save: () => { calls.push('actions'); return { pending: true, message: 'Apply access changes in Actions.', focus: () => null }; },
  });
  session.registerEditorSection('state-panel', {
    isDirty: () => true,
    save: () => { calls.push('state-panel'); return true; },
  });
  assert.equal(await session.saveEditorChanges(), false);
  assert.deepEqual(calls, ['state-panel', 'actions'], 'others save first, then it stops at Actions');
});

test('choices for grants that no longer exist are dropped once, not left pending forever', async () => {
  const { controller, grants, pending, status, dropped, retry, summary } = await setup();
  grants[1].checked = true;
  controller.syncPending();
  assert.equal(pending.hidden, false);
  // A refresh arrives where g2 is no longer offered: keep only g1, confirmed.
  grants.splice(1, 1);
  grants[0].checked = true;
  controller.summaryTargetConnected(summary);
  assert.equal(controller.pending.size, 0, 'the vanished grant takes its pending choice with it');
  assert.equal(pending.hidden, true);
  assert.equal(dropped.textContent, 'An agent is no longer available. Its access choice was removed.', 'the drop is said once, beside the heading');
  assert.equal(dropped.hidden, false);
  assert.equal(status.textContent, '', 'not repeated at the foot of the panel');
});

test('applying choices clears the kept header report for good: a later tick does not revive it', async () => {
  const apiFetch = async () => ({ ok: true, json: async () => ({}) });
  const { controller, grants, session } = await setup(apiFetch);
  // A header Save with the tick unapplied keeps a pending report.
  grants[1].checked = true;
  controller.syncPending();
  assert.equal(await session.saveEditorChanges(), false);
  assert.notEqual(session.editorSaveStatus().issue, '');
  // Applying the choices through the section's own button resolves it
  // through the same editorChanged path every other section uses.
  await controller.update(false);
  assert.equal(session.editorSaveStatus().issue, '', 'the report clears when the pending choices are applied');
  // A fresh tick is new unsaved work, not a resurrection of the old report.
  grants[0].checked = false;
  controller.syncPending();
  assert.equal(session.editorSaveStatus().issue, '', 'the old report does not come back with a new tick');
  assert.equal(session.hasEditorChanges(), true);
});

test('with no Actions section left to show it in, the dropped notice is the page-level message', async () => {
  const { controller, session } = await setup();
  controller.hasStatusTarget = false;
  controller.hasDroppedTarget = false;
  controller.announceDropped();
  assert.equal(session.editorSaveStatus().notice,
    'Your unapplied access choices were removed because the actions changed.',
    'the notice rides the shared live message, not a hidden node in the vanished section');
});

test('a grant dropped while Actions is hidden is announced in the header, then beside the heading when Actions opens', async () => {
  const { controller, grants, dropped, summary, session, page } = await setup();
  page.document.body.dataset.currentSettingsSection = 'source-panel';
  grants[1].checked = true;
  controller.syncPending();
  grants.splice(1, 1);
  grants[0].checked = true;
  controller.summaryTargetConnected(summary);
  assert.equal(dropped.textContent, '', 'nothing is said in the hidden section');
  assert.equal(dropped.hidden, true);
  assert.equal(session.editorSaveStatus().notice, 'An agent is no longer available. Its access choice was removed.',
    'the header carries the drop while Actions is hidden');
  page.document.body.dataset.currentSettingsSection = 'actions-panel';
  controller.onSectionShown({ detail: { id: 'actions-panel', changed: true } });
  assert.equal(dropped.textContent, 'An agent is no longer available. Its access choice was removed.',
    'opening Actions shows the notice beside the heading instead of clearing it unseen');
  assert.equal(dropped.hidden, false);
  assert.equal(session.editorSaveStatus().notice, '', 'the header copy steps aside once beside the heading');
});

test('choices dropped for changed code while at the phone index are announced in the header, then beside the heading', async () => {
  const { controller, modify, dropped, summary, session, page } = await setup();
  page.document.body.dataset.currentSettingsSection = '';
  modify.checked = true;
  controller.syncPending();
  summary.dataset.source = 'rev2';
  modify.checked = false;
  controller.summaryTargetConnected(summary);
  assert.equal(dropped.hidden, true, 'the index shows no section notice');
  assert.equal(session.editorSaveStatus().notice, 'Your unapplied access choices were removed because the artifact\'s code changed.');
  page.document.body.dataset.currentSettingsSection = 'actions-panel';
  controller.onSectionShown({ detail: { id: 'actions-panel', changed: true } });
  assert.match(dropped.textContent, /because the artifact's code changed/, 'opening Actions reveals the same notice');
  assert.equal(session.editorSaveStatus().notice, '');
});

test('a grant dropped while Actions is showing is said beside the heading only', async () => {
  const { controller, grants, dropped, summary, session } = await setup();
  grants[1].checked = true;
  controller.syncPending();
  grants.splice(1, 1);
  grants[0].checked = true;
  controller.summaryTargetConnected(summary);
  assert.equal(dropped.hidden, false);
  assert.equal(dropped.textContent, 'An agent is no longer available. Its access choice was removed.');
  assert.equal(session.editorSaveStatus().notice, '', 'no header copy duplicates the visible notice');
});

test('a failed refresh of a section with no Retry control never offers one', async () => {
  const { controller, status } = await setup();
  controller.hasRetryTarget = false;
  controller.setStatus('Actions approved.', 'confirmation');
  controller.onRefreshFailed('approved');
  assert.equal(status.textContent, 'Actions approved.', 'the outcome is said without inventing a Retry');
  controller.onRefreshFailed(null);
  assert.equal(status.textContent, "Couldn't refresh Actions. Your choices are safe.");
});

test('a lost submission answer with no Retry control does not offer one', async () => {
  const apiFetch = async () => { throw new TypeError('Failed to fetch'); };
  const env = await setup(apiFetch);
  const { controller, modify, status } = env;
  controller.hasRetryTarget = false;
  modify.checked = true;
  controller.syncPending();
  await controller.update(false);
  assert.equal(status.textContent, "Couldn't confirm your access changes.");
});

test('an approval confirmation is not restored under a paused summary by another refresh', async () => {
  const apiFetch = async () => ({ ok: true, json: async () => ({}) });
  const env = await setup(apiFetch);
  const { controller, modify, summary, status } = env;
  modify.checked = true;
  controller.syncPending();
  await controller.update(false);
  controller.failRefresh(controller.refresh);
  assert.equal(status.textContent, 'Actions approved. Select Retry to update this section.');
  // A refresh that is not this submission's retry lands showing Paused
  // (paused elsewhere meanwhile): the approval words must not sit under it.
  controller.refreshContext = null;
  summary.dataset.actionStatus = 'paused';
  controller.summaryTargetConnected(summary);
  assert.equal(controller.status, null, 'the spent confirmation is not restored');
  status.textContent = '';
  // The submission's own retry landing on an approved summary does restore it.
  const env2 = await setup(apiFetch);
  modify.checked = true;
  env2.controller.syncPending();
  await env2.controller.update(false);
  env2.controller.failRefresh(env2.controller.refresh);
  env2.controller.retryRefresh();
  env2.summary.dataset.actionStatus = 'approved';
  env2.controller.summaryTargetConnected(env2.summary);
  assert.equal(env2.status.textContent, 'Actions approved.');
});

test('a new pending tick clears the previous approval confirmation', async () => {
  const { controller, grants, status } = await setup();
  controller.setStatus('Actions approved.', 'confirmation');
  grants[1].checked = true;
  controller.syncPending();
  assert.equal(status.textContent, '', 'the stale confirmation does not sit over unapplied choices');
});

test('a failed Actions refresh keeps the pending choices, releases the lock and offers Retry', async () => {
  const { controller, grants, status, retry, element } = await setup();
  grants[1].checked = true;
  controller.syncPending();
  let released = false;
  controller.pendingUnlock = () => { released = true; };
  controller.refreshContext = 'approved';
  const afterRequest = element._listeners['htmx:after:request'][0];
  const finallyRequest = element._listeners['htmx:finally:request'][0];
  const prevented = { value: false };
  afterRequest({ detail: { ctx: { response: { status: 503 }, hx: {} } }, preventDefault() { prevented.value = true; } });
  assert.equal(prevented.value, true, 'the 503 fragment never swaps in as if it were policy');
  finallyRequest({ detail: { ctx: { status: 'issuing', response: { status: 503 } } } });
  assert.equal(released, true, 'the freeze is released on failure');
  assert.equal(controller.pending.get('grant:g2'), true, 'the pending choice is still here');
  assert.equal(grants[1].checked, true, 'the ticked control is untouched by the failed refresh');
  assert.equal(status.textContent, "Actions approved. Select Retry to update this section.");
  assert.equal(retry.hidden, false, 'Retry is offered');
  // An aborted refresh (transport error) takes the same path.
  controller.refreshContext = null;
  status.textContent = '';
  element._listeners['htmx:error'][0]({});
  finallyRequest({ detail: { ctx: { status: 'error: TypeError' } } });
  assert.equal(status.textContent, "Couldn't refresh Actions. Your choices are safe. Select Retry.");
  assert.equal(controller.pending.get('grant:g2'), true);
});

test('after an accepted approval a lost revocation survives the failed refresh and Retry', async () => {
  const bodies = [];
  let env;
  const apiFetch = async (url, opts) => {
    bodies.push(JSON.parse(opts.body));
    return { ok: true, json: async () => ({}) };
  };
  env = await setup(apiFetch);
  const { controller, modify, grants, summary, status, pending, retry } = env;
  // Tick Modify and approve: the PUT lands, the refresh after it fails.
  modify.checked = true;
  controller.syncPending();
  await controller.update(false);
  assert.equal(controller.serverChoices.get('modify'), true, 'the submitted choices are confirmed at once');
  controller.failRefresh(controller.refresh);
  assert.equal(retry.hidden, false, 'Retry is offered');
  assert.equal(status.textContent, 'Actions approved. Select Retry to update this section.');
  // Untick while the refresh is still outstanding: unsaved work now.
  modify.checked = false;
  controller.syncPending();
  assert.equal(pending.hidden, false, 'the untick is pending, not silently nothing');
  assert.equal(controller.pending.get('modify'), false);
  assert.equal(env.session.hasEditorChanges(), true, 'the header sees unsaved work');
  // Retry re-reads: fresh controls arrive ticked (the server state), and
  // the pending untick is re-applied over them.
  controller.retryRefresh();
  modify.checked = true;
  grants[0].checked = true;
  controller.summaryTargetConnected(summary);
  assert.equal(modify.checked, false, 'the untick survives Retry');
  assert.equal(pending.hidden, false, 'and is still pending after it');
  // Applying now submits Modify off, exactly once.
  bodies.length = 0;
  await controller.update(false);
  assert.equal(bodies.length, 1);
  assert.equal(bodies[0].modify, false, 'the server receives Modify off');
});

test('a lost approval response offers the re-read Retry, never a re-PUT', async () => {
  let calls = 0;
  const apiFetch = async () => { calls++; throw new TypeError('Failed to fetch'); };
  const env = await setup(apiFetch);
  const { controller, modify, retry } = env;
  modify.checked = true;
  controller.syncPending();
  await controller.update(false);
  assert.equal(calls, 1);
  assert.equal(retry.hidden, false, 'Retry is offered for the lost response');
  assert.match(env.status.textContent, /Couldn't confirm your access changes\. Select Retry to check what was saved\./);
});

test('after a lost approval response an untick stays unsaved until the re-read says where the server is', async () => {
  const apiFetch = async () => { throw new TypeError('Failed to fetch'); };
  const env = await setup(apiFetch);
  const { controller, modify, pending, summary, session } = env;
  modify.checked = true;
  controller.syncPending();
  await controller.update(false);
  // The answer never arrived. Untick Modify: the pre-submission snapshot
  // says "nothing to apply", but the server may hold Modify on.
  modify.checked = false;
  controller.syncPending();
  assert.equal(pending.hidden, false, 'the untick is unsaved work while the outcome is unknown');
  assert.equal(session.hasEditorChanges(), true, 'the header must not say Saved');
  // Retry lands: the server holds Modify on (the PUT had committed).
  // The untick is reapplied over it and still pending.
  modify.checked = true;
  controller.summaryTargetConnected(summary);
  assert.equal(modify.checked, false, 'the untick survives the re-read');
  assert.equal(pending.hidden, false, 'and is still pending against the landed state');
  assert.equal(session.hasEditorChanges(), true);
});

test('after a lost approval response that never landed, re-reading restores the base and clears the untick', async () => {
  const apiFetch = async () => { throw new TypeError('Failed to fetch'); };
  const env = await setup(apiFetch);
  const { controller, modify, pending, summary } = env;
  modify.checked = true;
  controller.syncPending();
  await controller.update(false);
  modify.checked = false;
  controller.syncPending();
  assert.equal(pending.hidden, false);
  // Retry lands: the server never took the PUT, Modify is off there too,
  // so the untick matches the confirmed state and nothing is pending.
  modify.checked = false;
  controller.summaryTargetConnected(summary);
  assert.equal(modify.checked, false);
  assert.equal(pending.hidden, true, 'no phantom pending choice remains');
});

test('a 503 approval answer is unresolved like a lost one, never a clean refusal', async () => {
  const apiFetch = async () => ({ ok: false, status: 503, json: async () => ({ error: 'Service Unavailable' }) });
  const { controller, modify, pending, retry, status, session } = await setup(apiFetch);
  modify.checked = true;
  controller.syncPending();
  await controller.update(false);
  assert.match(status.textContent, /confirm your access changes/, 'the 503 is reported as unconfirmed');
  assert.equal(retry.hidden, false, 'Retry offers a re-read');
  assert.equal(controller.isDirty(), true, 'the submission is unresolved');
  // Unticking afterwards stays pending: against the pre-submission
  // base it would read clean while the server may hold Modify on.
  modify.checked = false;
  controller.syncPending();
  assert.equal(pending.hidden, false);
  assert.equal(session.hasEditorChanges(), true, 'the header must not say Saved');
});

test('an approval waits for an outstanding refresh instead of racing it', async () => {
  let calls = 0;
  const apiFetch = async () => { calls++; return { ok: true, json: async () => ({}) }; };
  const { controller, modify } = await setup(apiFetch);
  modify.checked = true;
  controller.syncPending();
  controller.startRefresh();
  const submitting = controller.update(false);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(calls, 0, 'no PUT while the refresh is in flight');
  controller.finishRefresh(controller.refresh);
  await submitting;
  assert.equal(calls, 1, 'the PUT follows the settled refresh');
});

for (const [changed, value] of [['source', 'rev2'], ['approval', 'gen2']]) {
  test(`an approval is not sent when the awaited refresh brings another ${changed}; a pause still is`, async () => {
    const bodies = [];
    const apiFetch = async (url, options) => { bodies.push(JSON.parse(options.body)); return { ok: true, json: async () => ({}) }; };
    const { controller, summary, status } = await setup(apiFetch);
    const pressDuringRefresh = async suspend => {
      controller.startRefresh();
      const submitting = controller.update(suspend);
      summary.dataset[changed] = value + suspend;
      controller.summaryTargetConnected(summary);
      await submitting;
    };
    await pressDuringRefresh(false);
    assert.equal(bodies.length, 0, 'nobody reviewed what the refresh brought');
    assert.match(status.textContent, /changed/);
    await pressDuringRefresh(true);
    assert.equal(bodies.length, 1, 'pausing only narrows access');
    assert.equal(bodies[0].suspend, true);
  });
}

for (const startedIn of ['', 'actions-panel']) {
test(`a drop during a Save from ${startedIn || 'the index'} that opens the network review is still explained afterwards`, async () => {
  const { controller, modify, dropped, summary, session, page } = await setup();
  const body = page.document.body;
  const release = session.bindNoticeWithdrawal();
  body.dataset.currentSettingsSection = startedIn;
  modify.checked = true;
  controller.syncPending();
  const show = id => {
    body.dataset.currentSettingsSection = id;
    body.dispatchEvent({ type: 'jigsmith:section-shown', detail: { id, changed: true } });
  };
  body.addEventListener('jigsmith:show-section', event => show(event.detail.id));
  page.byId('source-panel');
  let reviewing = true;
  session.registerEditorSection('artifact', {
    isDirty: () => reviewing, dirtyAreas: () => ['source-panel'],
    save: async () => {
      summary.dataset.source = 'rev2';
      modify.checked = false;
      controller.summaryTargetConnected(summary);
      // A second refresh of the same save must not spend it either.
      controller.summaryTargetConnected(summary);
      return { pending: true, kind: 'review', message: 'Review', area: 'source-panel' };
    },
  });
  await session.saveEditorChanges();
  assert.match(session.editorSaveStatus().shown, /Review network access/, 'the review leads');
  reviewing = false;
  session.clearSaveIssue();
  if (!startedIn) assert.match(session.editorSaveStatus().shown, /code changed/, 'it shows once the review is decided');
  show('actions-panel');
  assert.equal(dropped.hidden, false);
  assert.match(dropped.textContent, /code changed/);
  release();
});
}

test('an unrelated failed refresh does not bring back an old confirmation', async () => {
  const { controller, modify, summary, status } = await setup(async () => ({ ok: true, json: async () => ({}) }));
  modify.checked = true;
  controller.syncPending();
  summary.dataset.actionStatus = 'approved';
  await controller.update(false);
  controller.summaryTargetConnected(summary);
  assert.equal(status.textContent, 'Access saved.');
  controller.failRefresh(controller.startRefresh(null));
  controller.retryRefresh();
  controller.summaryTargetConnected(summary);
  assert.notEqual(status.textContent, 'Access saved.');
  assert.equal(controller.status, null);
});

test('one submission at a time: a second press during the refresh wait does not PUT again', async () => {
  let calls = 0;
  const apiFetch = async () => { calls++; return { ok: true, json: async () => ({}) }; };
  const { controller, modify } = await setup(apiFetch);
  modify.checked = true;
  controller.syncPending();
  controller.startRefresh();
  const first = controller.update(false);
  const second = controller.update(true);
  await new Promise(resolve => setImmediate(resolve));
  controller.finishRefresh(controller.refresh);
  await Promise.all([first, second]);
  assert.equal(calls, 1, 'exactly one PUT');
});

test('a failed refresh with no Actions section reports nothing at all', async () => {
  const { controller, session } = await setup();
  controller.hasSummaryTarget = false;
  controller.hasRetryTarget = false;
  controller.hasStatusTarget = false;
  controller.onRefreshFailed(null);
  assert.equal(controller.refreshIssue, null, 'no report is kept for a section that is not there');
  assert.equal(session.editorSaveStatus().issue, '', 'no header issue promises a Retry that does not exist');
});

test('a successful empty refresh clears an earlier refresh report', async () => {
  const { controller, session, element } = await setup();
  controller.onRefreshFailed(null);
  assert.match(session.editorSaveStatus().issue, /Couldn't refresh Actions/);
  controller.hasSummaryTarget = false;
  element._listeners['htmx:after:swap'][0]({});
  assert.equal(controller.refreshIssue, null);
  assert.equal(session.editorSaveStatus().issue, '', 'the empty successful refresh spends the report');
});

test('a refresh bringing changed code drops ticked choices but keeps removals', async () => {
  const { controller, modify, grants, pending, dropped, status, summary } = await setup();
  // Pending: Modify ticked on, g2 ticked on, g1 ticked off (a removal).
  modify.checked = true;
  grants[1].checked = true;
  grants[0].checked = false;
  controller.syncPending();
  assert.equal(JSON.stringify([...controller.pending.entries()].sort()), JSON.stringify([['grant:g1', false], ['grant:g2', true], ['modify', true]]));
  controller.setStatus('Agent access changed elsewhere. Review the latest choices before saving.', 'stale');
  // The refresh brings the same confirmed choices but a new source revision.
  summary.dataset.source = 'rev2';
  modify.checked = false;
  grants[0].checked = true;
  grants[1].checked = false;
  controller.summaryTargetConnected(summary);
  assert.equal(modify.checked, false, 'the ticked Modify choice is dropped, not reapplied over new code');
  assert.equal(grants[1].checked, false, 'the ticked grant is dropped');
  assert.equal(grants[0].checked, false, 'the pending removal is kept and reapplied');
  assert.equal(JSON.stringify([...controller.pending.entries()]), JSON.stringify([['grant:g1', false]]));
  assert.equal(pending.hidden, false, 'the kept removal is still pending');
  assert.match(dropped.textContent, /because the artifact's code changed/, 'the drop is said as a code change');
  assert.equal(dropped.hidden, false);
  assert.equal(status.textContent, '', 'the access-changed-elsewhere stale line is spent');
});

test('a refresh landing the wanted choices makes the shared Save clean, not pending', async () => {
  const { controller, modify, summary, session } = await setup();
  modify.checked = true;
  controller.syncPending();
  controller.startRefresh();
  let settledSave = false;
  const saving = session.saveEditorChanges().then(value => { settledSave = true; return value; });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(settledSave, false, 'the shared Save waits on the section idle');
  // The refresh lands holding the wanted choice already: the tick
  // settles against it instead of reporting pending access.
  controller.summaryTargetConnected(summary);
  assert.equal(await saving, true);
  assert.equal(session.editorSaveStatus().issue, '', 'no pending-access reminder for a clean section');
});

test('an approval confirmation is shown again when its own delayed refresh lands', async () => {
  const apiFetch = async () => ({ ok: true, json: async () => ({}) });
  const env = await setup(apiFetch);
  env.modify.checked = true;
  env.controller.syncPending();
  await env.controller.update(false);
  // The delayed refresh lands on a fresh status element: its record
  // carries the submission context, so the confirmation is re-shown.
  env.status.textContent = '';
  env.summary.dataset.actionStatus = 'approved';
  env.controller.summaryTargetConnected(env.summary);
  assert.equal(env.status.textContent, 'Actions approved.');
});

test('the applying status uses a single ellipsis character', async () => {
  let applying = null;
  const apiFetch = async () => { applying = env.status.textContent; return { ok: true, json: async () => ({}) }; };
  const env = await setup(apiFetch);
  env.modify.checked = true;
  env.controller.syncPending();
  await env.controller.update(false);
  assert.equal(applying, 'Applying access changes…');
});
