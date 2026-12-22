// Sections own their working copies and persistence. Navigation asks
// this one interface whether leaving is safe, without knowing how each
// section saves.
//
// A section's save() returns its own outcome, captured at the moment it
// fails — never a message the session reads back out of a shared element
// afterwards (which by then may hold another section's words):
//
//   true                                   saved
//   { message, focus?, area? }             a genuine failure; Save stops
//   { pending: true, message, focus? }     saved as far as it can go but
//                                          something is still outstanding
//                                          (a network review, unapplied
//                                          access choices): blocks leaving
//                                          like a failure, but everything
//                                          else is still attempted, and a
//                                          pending review is reported
//                                          before pending access choices
//   false                                  legacy spelling of a failure
//                                          with no reason of its own
//
// `focus` is a function returning the element to land on (a heading, or
// the bad control), or { el, also } to reveal a message with it. `area`
// names the index row the failure belongs to when it is not the whole
// section (the artifact section spans several rows).
//
// The session keeps the one outstanding report — { section, message } —
// until that section is saved, corrected back to clean, or discarded,
// and composes the header wording from it plus whatever earlier sections
// this run did save. There is exactly one such report; sections keep
// their own local lines beside their controls, and nothing mirrors the
// header's message into the footer.
import { focusAndReveal } from './focus-reveal.js';
import { formatList, msg } from './messages.js';

const sections = new Map();
let saving = null;
let issue = null; // { name, message, pending, focus }
let saveLocks = 0;

// Registration names that are not themselves index fragments.
const AREA_ALIASES = { state: 'state-panel' };

export function editorSaveStatus() {
  return { saving: !!saving, issue: issue?.message || '', locked: saveLocks > 0, pending: !!issue?.pending };
}

// An operation that replaces a working copy wholesale (glance generation,
// Home Screen generation) owns the header Save button for its whole run:
// typing during the run must not re-enable Save, and finishing must hand
// the button's state back to the dirty check instead of forcing it on.
// The lock is also enforced here, in saveEditorChanges, so neither the
// header Save nor Save and leave can run sections underneath it.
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

// A decision made inside a section (finishing the network review without
// allowing) resolves a pending report without a full save, but never a
// genuine failure: only its own section going clean does that.
export function clearSaveIssue() {
  if (issue?.pending) issue = null;
}

export function editorChanged() {
  if (issue && !sections.get(issue.name)?.isDirty()) issue = null;
  document.body.dispatchEvent(new CustomEvent('exhibit:editor-changed'));
}

export function registerEditorSection(name, section) {
  sections.set(name, section);
  return () => {
    if (sections.get(name) === section) sections.delete(name);
  };
}

export function hasEditorChanges(except = null) {
  return !!saving || [...sections.entries()].some(([name, section]) => name !== except && section.isDirty());
}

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
  issue = null;
  for (const section of sections.values()) section.discard();
  editorChanged();
}

function areasOf(name, section) {
  if (!section.isDirty()) return [];
  if (section.dirtyAreas) return section.dirtyAreas();
  return [AREA_ALIASES[name] || name];
}

function labelOf(area, section) {
  if (area === 'title') {
    return document.querySelector('.settings-title .field-label')?.textContent?.trim() || section.label || area;
  }
  const rowLabel = document.querySelector(`[data-settings-row="${area}"] .settings-nav-label`)?.textContent?.trim();
  return rowLabel || section.label || area;
}

function sectionOf(area, name) {
  if (area === 'title' || !document.getElementById(area)) return null;
  return area;
}

function focusIssue(failed) {
  const target = typeof failed.focus === 'function' ? failed.focus() : null;
  const el = target && typeof target === 'object' && 'el' in target ? target.el : target;
  if (el && focusAndReveal(el, target?.also)) return;
  const heading = failed.sectionId
    ? document.getElementById(failed.sectionId)?.querySelector('h2') : null;
  if (heading) focusAndReveal(heading);
}

// Land focus on the kept report's target. Called by the session after a
// header Save, and by the leave dialog after it closes on a failed Save
// and leave — there, focusing early would land behind the modal, and
// closing must not hand focus back to the link that opened it.
export function focusEditorIssue() {
  if (issue) focusIssue(issue);
}

export function saveEditorChanges() {
  if (saving) return saving;
  // Locked by a running generation: refuse outright rather than saving
  // sections whose working copies the generation is about to replace.
  if (saveLocks > 0) return Promise.resolve(false);
  issue = null;
  saving = Promise.resolve().then(async () => {
    // Ordinary sections run in the page's established order — the
    // artifact document first, then saved data, then the Home Screen
    // widget — stated here rather than inherited from script load
    // order, so stop-at-first-failure means the same thing on every
    // load. Own-button sections (Access choices, applied by their own
    // button) run after all of those: their save() cannot apply
    // anything, so asked first it would stop the header Save from
    // saving everything else — and its own button then refuses because
    // the others are unsaved. A deadlock by import order.
    const ORDER = ['artifact', 'state', 'home-screen'];
    const rank = ([name, section]) => section.saveLast ? 2 : ORDER.indexOf(name) >= 0 ? 0 : 1;
    const ordered = [...sections.entries()].sort((a, b) => rank(a) - rank(b) || ORDER.indexOf(a[0]) - ORDER.indexOf(b[0]));
    const savedLabels = [];
    let failure = null;
    let pending = null;
    for (const [name, section] of ordered) {
      if (!section.isDirty()) continue;
      const before = areasOf(name, section);
      let outcome;
      try {
        outcome = await section.save();
      } catch (error) {
        outcome = { message: error?.message || msg('editorSession.unsavedAttention') };
      }
      const after = areasOf(name, section);
      for (const area of before) {
        if (!after.includes(area)) {
          const label = labelOf(area, section);
          if (!savedLabels.includes(label)) savedLabels.push(label);
        }
      }
      if (outcome === true) continue;
      const failed = normalize(name, section, outcome);
      if (failed.pending) {
        // Genuine failures outrank pendings, and a pending network
        // review outranks pending access choices: keep the first pending
        // in priority order (review-shaped outcomes say so), but keep
        // attempting the remaining sections either way.
        if (!pending || (pending.kind !== 'review' && failed.kind === 'review')) pending = failed;
        continue;
      }
      failure = failed;
      break; // A genuine failure stops the run: nothing is written after it.
    }
    const report = failure || pending;
    if (report) {
      issue = { ...report, message: compose(report, savedLabels) };
      const sectionId = sectionOf(report.area, report.name);
      if (sectionId) document.body.dispatchEvent(new CustomEvent('exhibit:show-section', { detail: { id: sectionId } }));
      // With the leave dialog open the focus call would land behind it;
      // the dialog closes first and then asks for this same focus.
      if (!document.querySelector('dialog[open]')) focusIssue(issue);
    }
    return !report && ![...sections.values()].some(section => section.isDirty());
  }).finally(() => {
    saving = null;
    editorChanged();
  });
  editorChanged();
  return saving;
}

function normalize(name, section, outcome) {
  if (outcome === false || outcome == null) {
    return { name, pending: false, message: msg('editorSession.unsavedAttention'), focus: null, area: areasOf(name, section)[0] };
  }
  const area = outcome.area || areasOf(name, section)[0];
  return {
    name,
    pending: !!outcome.pending,
    kind: outcome.kind || (section.saveLast ? 'actions' : null),
    message: outcome.message || msg('editorSession.unsavedAttention'),
    focus: outcome.focus || null,
    area,
    sectionId: sectionOf(area, name) || (AREA_ALIASES[name] && document.getElementById(AREA_ALIASES[name]) ? AREA_ALIASES[name] : null),
  };
}

function compose(report, savedLabels) {
  const saved = savedLabels.length ? formatList(savedLabels) : '';
  if (report.pending && report.kind === 'actions') {
    return saved
      ? msg('editorSession.savedThenApplyActions', { saved })
      : msg('editorSession.applyActions');
  }
  if (report.pending && report.kind === 'review') {
    return saved
      ? msg('editorSession.savedThenReviewNetwork', { saved })
      : msg('editorSession.reviewNetwork');
  }
  const section = labelOf(report.area, sections.get(report.name) || {});
  return saved
    ? msg('editorSession.savedThenFailed', { saved, section, reason: report.message })
    : msg('editorSession.failed', { section, reason: report.message });
}
