/* The shared Save transaction: sections run in order (own-button sections
 * last), the first genuine failure stops the run with nothing written
 * after it, and the failing section's own outcome — captured when it
 * failed — is the one report the header keeps until that section is
 * saved, corrected or discarded. */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

async function setup() {
  const page = loadPageScript([], { CustomEvent });
  const session = await page.loadModule(new URL('../../internal/api/assets/gallery/editor-session.js', import.meta.url).pathname);
  const shown = [];
  session.bindNoticeWithdrawal();
  page.document.body.addEventListener('jigsmith:show-section', event => shown.push(event.detail?.id));
  return { page, session, shown };
}

function section(session, name, { label, save, ...rest } = {}) {
  const state = { dirty: true };
  session.registerEditorSection(name, {
    label, isDirty: () => state.dirty, save, discard: () => { state.dirty = false; }, ...rest,
  });
  return state;
}

test('Save stops at the first genuine failure and writes nothing after it', async () => {
  const { session } = await setup();
  const calls = [];
  // Registered in the opposite order on purpose: the sequence is the
  // session's, not the scripts' load order.
  section(session, 'state-panel', {
    label: 'Saved data',
    save: () => { calls.push('state-panel'); return true; },
  });
  section(session, 'artifact', {
    label: 'Artifact source',
    save: () => { calls.push('artifact'); return { message: 'Source changed elsewhere.', focus: () => null }; },
  });
  assert.equal(await session.saveEditorChanges(), false);
  assert.deepEqual(calls, ['artifact'], 'the staged saved-data deletion behind the failed source write is never sent');
  const { issue } = session.editorSaveStatus();
  assert.match(issue, /Couldn't save Artifact source: Source changed elsewhere\./);
});

test('a successful earlier section is named in the failure report', async () => {
  const { session, page } = await setup();
  const artifactState = section(session, 'artifact', {
    label: 'Title',
    save: () => { artifactState.dirty = false; return true; },
  });
  section(session, 'state-panel', {
    label: 'Saved data',
    save: () => ({ message: "Couldn't save the key. Try again.", focus: () => page.byId('state-panel-title') }),
  });
  assert.equal(await session.saveEditorChanges(), false);
  assert.match(session.editorSaveStatus().issue, /^Saved: Title\. Couldn't save Saved data: /);
  assert.equal(page.byId('state-panel-title').focused, true, 'focus lands where the failing section said');
});

test('the kept issue clears when its section no longer has changes', async () => {
  const { session } = await setup();
  const failing = { dirty: true };
  session.registerEditorSection('state-panel', {
    label: 'Saved data', isDirty: () => failing.dirty,
    save: () => ({ message: 'nope', focus: () => null }), discard: () => { failing.dirty = false; },
  });
  assert.equal(await session.saveEditorChanges(), false);
  assert.notEqual(session.editorSaveStatus().issue, '');
  failing.dirty = false; // the owner corrected the draft back to the saved value
  session.editorChanged();
  assert.equal(session.editorSaveStatus().issue, '', 'a corrected section drops its kept failure');
});

test('the save lock is enforced inside the shared Save, so neither entry point bypasses it', async () => {
  const { session } = await setup();
  const calls = [];
  const st = section(session, 'state-panel', { label: 'Saved data', save: () => { calls.push('state-panel'); st.dirty = false; return true; } });
  const unlock = session.lockEditorSave();
  assert.equal(await session.saveEditorChanges(), false, 'a locked Save refuses instead of running sections under a generation');
  assert.deepEqual(calls, []);
  unlock();
  assert.equal(await session.saveEditorChanges(), true);
  assert.deepEqual(calls, ['state-panel']);
});

test('own-button sections are asked last, and a pending network review is reported before them', async () => {
  const { session } = await setup();
  const calls = [];
  section(session, 'actions-panel', {
    label: 'Actions',
    save: () => { calls.push('actions'); return { pending: true, message: 'Apply access changes in Actions.', focus: () => null }; },
  });
  section(session, 'artifact', {
    label: 'Artifact source',
    save: () => { calls.push('artifact'); return { pending: true, message: 'Review network access before leaving.', focus: () => null }; },
  });
  assert.equal(await session.saveEditorChanges(), false);
  assert.deepEqual(calls, ['artifact', 'actions'], 'everything else is attempted before the own-button section');
  assert.match(session.editorSaveStatus().issue, /Review network access before leaving\./, 'the pending review outranks the pending access choices');
});

test('Save runs home-screen, artifact, state, then own-button sections last', async () => {
  const { session } = await setup();
  const calls = [];
  // Registered in the reverse of the required order on purpose: the
  // session owns the sequence, as the old page's script order did
  // (controllers first, then edit.js, then state.js). Saving the
  // artifact before the Home Screen widget would bump the source
  // revision the widget save expects and conflict with our own save.
  for (const [name, extra] of [['state-panel', {}], ['artifact', {}], ['home-screen', {}], ['actions-panel', {}]]) {
    const st = section(session, name, {
      label: name, ...extra,
      save: () => { calls.push(name); st.dirty = false; return true; },
    });
    st.dirty = true;
  }
  assert.equal(await session.saveEditorChanges(), true);
  assert.deepEqual(calls, ['home-screen', 'artifact', 'state-panel', 'actions-panel']);
});

test('Save waits for a section operation already in flight instead of reporting it failed', async () => {
  const { session } = await setup();
  let idleDone = false;
  const calls = [];
  const st = section(session, 'state-panel', {
    label: 'Saved data',
    idle: async () => { await new Promise(resolve => setTimeout(resolve, 20)); idleDone = true; },
    save: () => { calls.push(idleDone); st.dirty = false; return true; },
  });
  assert.equal(await session.saveEditorChanges(), true, 'the in-flight operation finishing is not a save failure');
  assert.deepEqual(calls, [true], 'the section save runs only after the in-flight operation settled');
});

test('a page-level notice shows beside the save report and clears on the next Save', async () => {
  const { session } = await setup();
  assert.equal(typeof session.announceEditorNotice, 'function');
  session.announceEditorNotice('Your unapplied access choices were removed because the actions changed.');
  assert.equal(session.editorSaveStatus().notice, 'Your unapplied access choices were removed because the actions changed.');
  const st = section(session, 'state-panel', { label: 'Saved data', save: () => true });
  st.dirty = false;
  await session.saveEditorChanges();
  assert.equal(session.editorSaveStatus().notice, '', 'a fresh Save clears the old notice');
});

test('a plain lock holds only Save; a freeze lock also leads the header with its running message', async () => {
  const { session } = await setup();
  const plain = session.lockEditorSave();
  assert.equal(session.editorSaveStatus().locked, true, 'Save is held');
  assert.equal(session.editorSaveStatus().shown, '', 'a generation lock says nothing page-wide');
  plain();
  assert.equal(session.editorSaveStatus().locked, false);
  session.announceEditorNotice('Earlier notice');
  const freeze = session.lockEditorSave({ freeze: 'Restoring version 3\u2026' });
  assert.equal(session.editorSaveStatus().locked, true);
  assert.equal(session.editorSaveStatus().shown, 'Restoring version 3\u2026', 'the running message shows outside the frozen page');
  assert.equal(await session.saveEditorChanges(), false, 'a frozen page cannot be saved underneath');
  freeze();
  assert.equal(session.editorSaveStatus().shown, 'Earlier notice', 'releasing the freeze returns to what it covered');
  assert.equal(session.editorSaveStatus().locked, false);
});

test('pending access choices are reported only once everything else saved', async () => {
  const { session } = await setup();
  const title = { dirty: true };
  session.registerEditorSection('artifact', {
    label: 'Title', isDirty: () => title.dirty,
    save: () => { title.dirty = false; return true; }, discard: () => {},
  });
  section(session, 'actions-panel', {
    label: 'Actions',
    save: () => ({ pending: true, message: 'Apply access changes in Actions.', focus: () => null }),
  });
  assert.equal(await session.saveEditorChanges(), false);
  assert.match(session.editorSaveStatus().issue, /^Title saved\. Apply access changes in Actions\.$/);
});

test('while frozen, the freeze message outranks an older issue and the issue returns after', async () => {
  const { session } = await setup();
  section(session, 'state-panel', {
    label: 'Saved data',
    save: () => ({ message: 'key "note" was refused. Try again.', focus: () => null }),
  });
  assert.equal(await session.saveEditorChanges(), false);
  assert.match(session.editorSaveStatus().shown, /key "note" was refused/);
  const unlock = session.lockEditorSave({ freeze: 'Restoring version 3\u2026' });
  assert.equal(session.editorSaveStatus().shown, 'Restoring version 3\u2026', 'the running freeze speaks while it runs');
  unlock();
  assert.match(session.editorSaveStatus().shown, /key "note" was refused/, 'the older issue returns afterwards');
});

test('a standalone failure reason is reported whole, with no section wrapper', async () => {
  const { session } = await setup();
  section(session, 'artifact', {
    label: 'Permissions',
    save: () => ({ message: "Couldn't reset the block on https://x.example. Try again.", standalone: true, focus: () => null }),
  });
  assert.equal(await session.saveEditorChanges(), false);
  assert.equal(session.editorSaveStatus().issue, "Couldn't reset the block on https://x.example. Try again.");
});

test('the most recent of issue and notice is shown; withdrawing it returns the older', async () => {
  const { session, page } = await setup();
  section(session, 'state-panel', {
    label: 'Saved data',
    save: () => ({ message: 'key "note" was refused. Try again.', focus: () => null }),
  });
  assert.equal(await session.saveEditorChanges(), false);
  assert.match(session.editorSaveStatus().shown, /key "note" was refused/);
  const dismiss = session.announceEditorNotice('Restore failed.');
  assert.equal(session.editorSaveStatus().shown, 'Restore failed.', 'a newer notice outranks the older issue');
  dismiss();
  assert.match(session.editorSaveStatus().shown, /key "note" was refused/, 'the older issue returns when the notice is withdrawn');
  void page;
});

test('a notice is withdrawn by the next edit anywhere or navigation', async () => {
  const { session, page } = await setup();
  session.announceEditorNotice('Choices were dropped.');
  assert.equal(session.editorSaveStatus().shown, 'Choices were dropped.');
  page.document.body.dispatchEvent({ type: 'input' });
  assert.equal(session.editorSaveStatus().shown, '', 'typing anywhere withdraws the notice');
  session.announceEditorNotice('Choices were dropped.');
  page.document.body.dispatchEvent({ type: 'jigsmith:section-shown', detail: { id: 'state-panel', changed: false } });
  assert.equal(session.editorSaveStatus().shown, 'Choices were dropped.', 'a re-show of the same section withdraws nothing');
  page.document.body.dispatchEvent({ type: 'jigsmith:section-shown', detail: { id: 'source-panel', changed: true } });
  assert.equal(session.editorSaveStatus().shown, '', 'navigation to a different section withdraws the notice');
});

test('a named clear withdraws only that section\'s issue', async () => {
  const { session } = await setup();
  section(session, 'home-screen', {
    label: 'Home Screen',
    save: () => ({ message: 'Fix the error in Edit JSON, then save.', focus: () => null }),
  });
  assert.equal(await session.saveEditorChanges(), false);
  assert.notEqual(session.editorSaveStatus().issue, '');
  session.clearSaveIssue('state-panel');
  assert.notEqual(session.editorSaveStatus().issue, '', 'another section\'s clear leaves the issue');
  session.clearSaveIssue('home-screen');
  assert.equal(session.editorSaveStatus().issue, '', 'its own clear (a passed check, a kept draft) withdraws it');
});

test('a failure completing while the owner works elsewhere keeps focus and section, behind Show', async () => {
  const { session, page, shown } = await setup();
  const starter = page.byId('save-button');
  starter.focus();
  section(session, 'home-screen', {
    label: 'Home Screen',
    save: () => {
      page.byId('title').focus();
      return { message: 'Refused.', focus: () => page.byId('home-definition') };
    },
  });
  assert.equal(await session.saveEditorChanges(), false);
  assert.deepEqual(shown, [], 'the failing section was not opened over the typing');
  assert.equal(page.byId('title').focused, true, 'focus stayed where the owner moved it');
  assert.equal(session.editorSaveStatus().showIssue, true, 'the header report waits behind Show');
  session.showEditorIssue();
  assert.deepEqual(shown, ['home-screen'], 'Show opens the section as its own press');
  assert.equal(page.byId('home-definition').focused, true, 'and lands on the failing control');
  assert.equal(session.editorSaveStatus().showIssue, false);
});

test('Show belongs to the displayed report: a newer notice hides it until dismissed', async () => {
  const { session, page, shown } = await setup();
  const starter = page.byId('save-button');
  starter.focus();
  section(session, 'home-screen', {
    label: 'Home Screen',
    save: () => {
      page.byId('title').focus();
      return { message: 'Refused.', focus: () => page.byId('home-definition') };
    },
  });
  assert.equal(await session.saveEditorChanges(), false);
  assert.equal(session.editorSaveStatus().showIssue, true, 'the deferred issue waits behind Show');
  const dismiss = session.announceEditorNotice('A later notice.');
  assert.equal(session.editorSaveStatus().shown, 'A later notice.');
  assert.equal(session.editorSaveStatus().showIssue, false, 'Show no longer belongs to the hidden issue');
  session.showEditorIssue();
  assert.deepEqual(shown, [], 'Show does not reveal the older failure under the notice');
  dismiss();
  assert.equal(session.editorSaveStatus().showIssue, true, 'dismissing the notice returns Show to the issue');
  session.showEditorIssue();
  assert.deepEqual(shown, ['home-screen']);
});

test('a sticky issue lasts until its owner withdraws it, not until the next Save', async () => {
  const { session } = await setup();
  const dismiss = session.announceEditorIssue({
    name: 'actions-refresh', message: 'Could not refresh Actions.', area: 'actions-panel', focus: () => null,
  });
  const st = section(session, 'state-panel', { label: 'Saved data', save: () => true });
  st.dirty = false;
  assert.equal(await session.saveEditorChanges(), true);
  assert.equal(session.editorSaveStatus().issue, 'Could not refresh Actions.', 'a later Save does not spend a sticky issue');
  dismiss();
  assert.equal(session.editorSaveStatus().issue, '', 'its owner withdraws it when the re-read lands');
});
