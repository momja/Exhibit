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
  page.document.body.addEventListener('exhibit:show-section', event => shown.push(event.detail?.id));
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
  section(session, 'state', {
    label: 'Saved data',
    save: () => { calls.push('state'); return true; },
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
  section(session, 'state', {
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
  session.registerEditorSection('state', {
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
  const st = section(session, 'state', { label: 'Saved data', save: () => { calls.push('state'); st.dirty = false; return true; } });
  const unlock = session.lockEditorSave();
  assert.equal(await session.saveEditorChanges(), false, 'a locked Save refuses instead of running sections under a generation');
  assert.deepEqual(calls, []);
  unlock();
  assert.equal(await session.saveEditorChanges(), true);
  assert.deepEqual(calls, ['state']);
});

test('own-button sections are asked last, and a pending network review is reported before them', async () => {
  const { session } = await setup();
  const calls = [];
  section(session, 'actions-panel', {
    label: 'Actions', saveLast: true,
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

test('pending access choices are reported only once everything else saved', async () => {
  const { session } = await setup();
  const title = { dirty: true };
  session.registerEditorSection('artifact', {
    label: 'Title', isDirty: () => title.dirty,
    save: () => { title.dirty = false; return true; }, discard: () => {},
  });
  section(session, 'actions-panel', {
    label: 'Actions', saveLast: true,
    save: () => ({ pending: true, message: 'Apply access changes in Actions.', focus: () => null }),
  });
  assert.equal(await session.saveEditorChanges(), false);
  assert.match(session.editorSaveStatus().issue, /^Saved: Title\. Apply access changes in Actions\.$/);
});
