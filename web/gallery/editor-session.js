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
// section (the artifact section spans several rows). A section may
// also offer `idle()`: a promise for an operation it already has in
// flight (a preview check, a local Save data). Header Save waits for
// it before asking the section to save, so an in-flight operation is
// never misreported as a failed save.
//
// save() is called with { shared: true } by the session; a section's
// own button calls it without that. A failure's plain reason is
// returned either way, but only the section's own button writes it
// beside its controls — under a shared Save the header carries the
// one report and the local line stays empty.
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
let notice = null; // { message, focus } page-level live message, no section owns it
let saveLocks = 0;
let freezeLocks = 0;
let freezeMessage = null;

// Registration names that are not themselves index fragments.
const AREA_ALIASES = { state: 'state-panel' };

export function editorSaveStatus() {
  // One priority, decided here: while the page is frozen the freeze's
  // running message speaks (it is progress, not a warning), over any
  // older kept issue; the issue returns when the freeze releases.
  // Otherwise the kept issue, then a page-level notice.
  const shown = freezeLocks > 0 && freezeMessage ? freezeMessage : issue?.message || notice?.message || '';
  return { saving: !!saving, issue: issue?.message || '', notice: notice?.message || '', shown, locked: saveLocks > 0, frozen: freezeLocks > 0, pending: !!issue?.pending };
}

// Withdraw a page-level notice (optionally only the one carrying this
// exact text, so a newer notice is never cleared by an older one's
// cleanup).
export function clearEditorNotice(message) {
  if (notice && (!message || notice.message === message)) {
    notice = null;
    document.body.dispatchEvent(new CustomEvent('exhibit:editor-changed'));
  }
}

// A page-level result no single section can show beside its controls
// (the Actions section itself vanished under the notice): the header's
// live message carries it, and focus lands where the user actually is.
export function announceEditorNotice(message, focusTarget) {
  notice = { message, focusTarget: focusTarget || null };
  document.body.dispatchEvent(new CustomEvent('exhibit:editor-changed'));
  if (notice.focusTarget && typeof requestAnimationFrame === 'function') {
    requestAnimationFrame(() => {
      const el = typeof notice?.focusTarget === 'function' ? notice.focusTarget() : notice?.focusTarget;
      if (el) focusAndReveal(el);
    });
  }
}

// The one operation lock, in two strengths. Every holder stops Save
// (and saveEditorChanges refuses underneath it, so neither header
// Save nor Save and leave can bypass it), and typing during the run
// must not re-enable Save. A plain lock — a generation, which can run
// for minutes — holds only Save: the owner keeps reading, navigating
// and typing, and newer typing is preserved by the sections'
// own submitted-buffer checks. A freeze lock — a version restore, or
// an approval until its policy refresh lands, both seconds long and
// both replacing what is on the page — additionally freezes editing:
// one attribute, `main.inert`, covers every control including
// partials swapped in during the freeze, with no per-control state
// to restore wrongly afterwards. <main> being inert also silences
// its live regions, so the freeze's running message goes to the
// header's page-level notice instead. Callers recover focus after
// unlocking (a failed restore/approval lands back on its button).
export function lockEditorSave(options) {
  const freeze = typeof options?.freeze === 'string' && options.freeze ? options.freeze : null;
  saveLocks++;
  if (freeze) {
    if (freezeLocks === 0) {
      freezeMessage = freeze;
      const main = document.querySelector?.('main');
      if (main) main.inert = true;
      announceEditorNotice(freeze);
    }
    freezeLocks++;
  }
  editorChanged();
  let released = false;
  return () => {
    if (released) return;
    released = true;
    saveLocks = Math.max(0, saveLocks - 1);
    if (freeze) {
      freezeLocks = Math.max(0, freezeLocks - 1);
      if (freezeLocks === 0) {
        const main = document.querySelector?.('main');
        if (main) main.inert = false;
        if (notice?.message === freezeMessage) notice = null;
        freezeMessage = null;
      }
    }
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
  notice = null;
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

let deferredFocus = false;

export function saveEditorChanges() {
  if (saving) return saving;
  deferredFocus = false;
  // Locked by a running generation: refuse outright rather than saving
  // sections whose working copies the generation is about to replace.
  if (saveLocks > 0) return Promise.resolve(false);
  issue = null;
  notice = null;
  saving = Promise.resolve().then(async () => {
    // Ordinary sections run in the order the old page saved in —
    // Home Screen, then the artifact document, then saved data —
    // stated here rather than inherited from script load order, so
    // stop-at-first-failure means the same thing on every load. The
    // Home Screen widget validates against the source revision it was
    // loaded with, so saving the artifact first would bump that
    // revision and make the page conflict with its own save. Own-button
    // sections (Access choices, applied by their own button) run after
    // all of those: their save() cannot apply anything, so asked first
    // it would stop the header Save from saving everything else — and
    // its own button then refuses because the others are unsaved.
    const ORDER = ['home-screen', 'artifact', 'state'];
    const rank = ([name, section]) => section.saveLast ? 2 : ORDER.indexOf(name) >= 0 ? 0 : 1;
    const ordered = [...sections.entries()].sort((a, b) => rank(a) - rank(b) || ORDER.indexOf(a[0]) - ORDER.indexOf(b[0]));
    const savedLabels = [];
    let failure = null;
    let pending = null;
    for (const [name, section] of ordered) {
      if (!section.isDirty()) continue;
      // A preview check or a local save already in flight for this
      // section finishes first; only then is its save asked, so the
      // in-flight operation is never reported as a failed Save.
      try { await section.idle?.(); } catch { /* the save below reports real failures */ }
      if (!section.isDirty()) continue;
      const before = areasOf(name, section);
      let outcome;
      try {
        outcome = await section.save({ shared: true });
      } catch (error) {
        outcome = { message: error instanceof TypeError ? msg('editorSession.unreachable') : error?.message || msg('editorSession.unsavedAttention') };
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
      else if (report.area === 'title') document.body.dispatchEvent(new CustomEvent('exhibit:show-section', { detail: { id: null } }));
      // Focus is deferred to the finally below: while this save is
      // still running the header message is hidden, so measuring
      // where focus lands now would use the wrong header height and
      // the showing message would then shift the target under it.
      deferredFocus = true;
    }
    return !report && ![...sections.values()].some(section => section.isDirty());
  }).finally(() => {
    saving = null;
    editorChanged();
    // The header now shows the report at its final height. With the
    // leave dialog open the focus call would land behind it instead;
    // the dialog closes first and then asks for this same focus.
    if (deferredFocus && !document.querySelector('dialog[open]')) focusIssue(issue);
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
    standalone: !!outcome.standalone,
    area,
    sectionId: sectionOf(area, name) || (AREA_ALIASES[name] && document.getElementById(AREA_ALIASES[name]) ? AREA_ALIASES[name] : null),
  };
}

function compose(report, savedLabels) {
  // A section whose plain reason is already the whole sentence (a
  // failed block reset names its origin) stands alone: no
  // "Couldn't save <section>:" wrapper around it.
  if (report.standalone) return report.message;
  const saved = savedLabels.length ? formatList(savedLabels) : '';
  if (report.pending && report.kind === 'actions') {
    return saved
      ? msg('editorSession.savedThenApplyActions', { saved })
      : msg('editorSession.applyActions');
  }
  if (report.pending && report.kind === 'review') {
    return msg('editorSession.reviewNetwork');
  }
  const section = labelOf(report.area, sections.get(report.name) || {});
  return saved
    ? msg('editorSession.savedThenFailed', { saved, section, reason: report.message })
    : msg('editorSession.failed', { section, reason: report.message });
}
