// Sections own their working copies and persistence. Navigation asks this one
// interface whether leaving is safe, without knowing how each section saves.
import { msg } from './messages.js';

const sections = new Map();
let saving = null;
let saveIssue = '';
let saveLocks = 0;

export function editorSaveStatus() {
  return { saving: !!saving, issue: saveIssue, locked: saveLocks > 0 };
}

// An operation that replaces a working copy wholesale (glance generation,
// Home Screen generation) owns the header Save button for its whole run:
// typing during the run must not re-enable Save, and finishing must hand
// the button's state back to the dirty check instead of forcing it on.
// The unsaved-changes controller reads the lock on every refresh.
export function lockEditorSave() {
  saveLocks++;
  editorChanged();
  let released = false;
  return () => {
    if (released) return;
    released = true;
    saveLocks = Math.max(0, saveLocks - 1);
    editorChanged();
  };
}

export function clearSaveIssue() {
  saveIssue = '';
}

export function editorChanged() {
  // Approval or discard can resolve an issue outside the Save button. Do not
  // carry that old message into the next, unrelated working copy.
  if (!hasEditorChanges()) saveIssue = '';
  document.body.dispatchEvent(new CustomEvent('exhibit:editor-changed'));
}

export function registerEditorSection(name, section) {
  sections.set(name, section);
  return () => {
    if (sections.get(name) === section) sections.delete(name);
  };
}

// `except` names the one registered section to ignore: a section asking
// whether anything else is unsaved (Actions, before it applies its own
// choices) must not count itself.
export function hasEditorChanges(except = null) {
  return !!saving || [...sections.entries()].some(([name, section]) => name !== except && section.isDirty());
}

// The settings index marks the row of every section with unsaved edits, so
// it asks which areas are dirty rather than only whether any is. A section
// may report finer areas with dirtyAreas() (the artifact registration does:
// title, source, permissions, appearance and glance are separate rows);
// sections without one report their registration name ('state',
// 'home-screen').
export function dirtyEditorAreas() {
  const areas = [];
  for (const [name, section] of sections) {
    if (!section.isDirty()) continue;
    if (section.dirtyAreas) areas.push(...section.dirtyAreas());
    else areas.push(name);
  }
  return areas;
}

export function waitForEditorSave() {
  return saving;
}

export function discardEditorChanges() {
  saveIssue = '';
  for (const section of sections.values()) section.discard();
  editorChanged();
}

// A section with its own apply button (Access choices, applied by
// "Approve actions") is asked last, never where registration order
// happens to put it: its save() refuses by design (it opens its section
// and points at its button), so asked first it would stop the header
// Save from saving anything else — and its own button then refuses
// because the others are unsaved. A deadlock by import order.
// Header Save therefore saves every section it can, in registration
// order within each group, and only then stops at the own-button ones.
export function saveEditorChanges() {
  if (saving) return saving;
  saveIssue = '';
  saving = Promise.resolve().then(async () => {
    const ordered = [...sections.values()].sort((a, b) => (a.saveLast ? 1 : 0) - (b.saveLast ? 1 : 0));
    let failure = null;
    for (const section of ordered) {
      if (!section.isDirty()) continue;
      try {
        if (await section.save() !== true && !failure) failure = section;
      } catch (error) {
        if (!failure) {
          failure = section;
          saveIssue = msg('editorSession.saveFailed', { error: error.message });
          document.getElementById('status').textContent = saveIssue;
        }
      }
    }
    if (failure) {
      if (!saveIssue) saveIssue = failure.saveMessage?.() || msg('editorSession.unsavedAttention');
      return false;
    }
    return ![...sections.values()].some(section => section.isDirty());
  }).finally(() => {
    saving = null;
    editorChanged();
  });
  editorChanged();
  return saving;
}
