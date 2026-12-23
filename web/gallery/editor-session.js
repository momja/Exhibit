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
// this run did save. There is at most one issue and one notice, and the
// header shows whichever arrived most recently (a freeze message outranks
// both): a restore failure after an older save issue is the one shown,
// and the older issue returns when the notice is withdrawn. An issue is
// withdrawn when its section stops being dirty or its cause is resolved
// (clearSaveIssue with the section's name); a notice is withdrawn on the
// next edit anywhere or navigation. Sections keep their own local lines
// beside their controls, and nothing mirrors the header's message into
// the footer.
import { focusAndReveal, mayRecoverFocus, recoverFocus } from './focus-reveal.js';
import { formatList, msg } from './messages.js';

const sections = new Map();
let saving = null;
let issue = null; // { name, message, pending, focus, seq }
let notice = null; // { message, focusTarget, seq } page-level live message, no section owns it
let messageSeq = 0;
let saveLocks = 0;
let freezeLocks = 0;
let freezeMessage = null;

// Registration names that are not themselves index fragments.
const AREA_ALIASES = { state: 'state-panel' };

export function editorSaveStatus() {
  // One priority, decided here: while the page is frozen the freeze's
  // running message speaks (it is progress, not a warning), over any
  // older kept report. Otherwise the most recent of the kept issue and
  // the page-level notice speaks; the older one returns when the shown
  // one is withdrawn.
  const latest = issue && notice ? (issue.seq > notice.seq ? issue : notice) : issue || notice;
  const shown = freezeLocks > 0 && freezeMessage ? freezeMessage : latest?.message || '';
  return { saving: !!saving, issue: issue?.message || '', notice: notice?.message || '', shown, locked: saveLocks > 0, frozen: freezeLocks > 0, pending: !!issue?.pending, showIssue: !!issue?.deferredSection };
}

// A notice belongs to the operation that produced it: the next edit
// anywhere or the next navigation withdraws it. The freeze's running
// message is not a notice for this purpose (the freeze owns it).
if (typeof document !== 'undefined' && document.body?.addEventListener) {
  const withdrawNotice = () => { if (freezeLocks === 0) clearEditorNotice(); };
  document.body.addEventListener('input', withdrawNotice, true);
  // A re-show of the section already showing (the navigation falling
  // back around a swap cascade that just announced a notice) is not
  // the owner navigating away: only a different section withdraws.
  let lastShownSection = document.body.dataset?.currentSettingsSection || null;
  document.body.addEventListener('exhibit:settings-index-shown', () => { lastShownSection = null; });
  document.body.addEventListener('exhibit:section-shown', event => {
    const id = event.detail?.id || null;
    const changed = !id || id !== lastShownSection;
    lastShownSection = id;
    if (changed) withdrawNotice();
  });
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
export function announceEditorNotice(message, focusTarget, starter) {
  notice = { message, focusTarget: focusTarget || null, seq: ++messageSeq };
  document.body.dispatchEvent(new CustomEvent('exhibit:editor-changed'));
  if (notice.focusTarget && typeof queueMicrotask === 'function') {
    // A microtask, not a frame: it runs once the current swap/navigation
    // cascade has settled (so a target function sees the final section),
    // and it cannot be starved the way a backgrounded page's animation
    // frame can — a notice whose focus waits for a frame that never
    // comes strands the keyboard on <body>.
    queueMicrotask(() => {
      if (!notice || notice.message !== message) return;
      const el = typeof notice.focusTarget === 'function' ? notice.focusTarget() : notice.focusTarget;
      // A notice arrives after a swap or a timer: it may only take focus
      // back for the control that started its operation, never from a
      // person working elsewhere by the time it lands.
      if (el) recoverFocus(el, null, starter ?? el);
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
// genuine failure: only its own section going clean does that. Naming a
// section withdraws its issue outright: its cause is resolved (a Home
// Screen check passed, a conflict was kept or taken from the server), so
// the header must stop demanding the fix it describes.
export function clearSaveIssue(name) {
  if (!issue) return;
  if (name ? issue.name === name : issue.pending) {
    issue = null;
    document.body?.dispatchEvent(new CustomEvent('exhibit:editor-changed'));
  }
}

// A failure no section is dirty for (a failed Actions refresh while
// Actions is hidden): the header carries it behind Show until its
// owner withdraws it by name (clearSaveIssue) when the re-read lands.
// `sticky` keeps a clean section from auto-withdrawing it.
export function announceEditorIssue({ name, message, area, focus }) {
  issue = { name, pending: false, message, focus: focus || null, area,
    sectionId: sectionOf(area, name), seq: ++messageSeq, deferredSection: true, sticky: true };
  document.body.dispatchEvent(new CustomEvent('exhibit:editor-changed'));
}

export function editorChanged() {
  if (issue && !issue.sticky && !sections.get(issue.name)?.isDirty()) issue = null;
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

// A policy refresh in flight, named by the Actions panel: a saved-data
// write that conflicts while one is pending waits (bounded) for it
// before reporting, so protection is part of the answer instead of a
// contradictory second message. The refresh's own 10s timeout bounds
// the wait from the other side.
let policyRefresh = null;

export function beginPolicyRefresh() {
  if (!policyRefresh) {
    let resolve;
    const promise = new Promise(r => { resolve = r; });
    policyRefresh = { promise, resolve };
  }
  return policyRefresh.promise;
}

export function endPolicyRefresh() {
  policyRefresh?.resolve();
  policyRefresh = null;
}

export function waitForPolicyRefresh(timeoutMs = 10000) {
  if (!policyRefresh) return Promise.resolve(false);
  return Promise.race([
    policyRefresh.promise.then(() => true),
    new Promise(resolve => setTimeout(() => resolve(false), timeoutMs)),
  ]);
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
  // The issue this landing was deferred for may have been withdrawn
  // while the save settled (its section went clean): there is
  // nothing left to focus, and no exception for the caller.
  if (!failed) return;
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

// The header message's Show button: the report was kept while its owner
// was working elsewhere, so opening its section and focusing its target
// happens only now, as this direct press's own response.
export function showEditorIssue() {
  if (!issue) return;
  const sectionId = issue.sectionId;
  issue.deferredSection = false;
  if (sectionId) document.body.dispatchEvent(new CustomEvent('exhibit:show-section', { detail: { id: sectionId } }));
  else if (issue.area === 'title') document.body.dispatchEvent(new CustomEvent('exhibit:show-section', { detail: { id: null } }));
  focusIssue(issue);
  editorChanged();
}

let deferredFocus = false;

export function saveEditorChanges(pressedButton) {
  if (saving) return saving;
  deferredFocus = false;
  // The control that started this save, captured at the press: every
  // completion below (section switches, focus landings, a Home Screen
  // read-back) may only take focus or section from it — never from a
  // person who has since moved to another editable control. Callers
  // that have the press event pass its button: on Safari a tapped
  // button never takes focus, so activeElement would still name the
  // field being typed in (focus-reveal also refuses to treat a focused
  // text field as recoverable, starter or not).
  const starter = pressedButton ?? (typeof document !== 'undefined' ? document.activeElement : null);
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
    const savedAreas = [];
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
        outcome = await section.save({ shared: true, starter });
      } catch (error) {
        outcome = { message: error instanceof TypeError ? msg('editorSession.unreachable') : error?.message || msg('editorSession.unsavedAttention') };
      }
      const after = areasOf(name, section);
      for (const area of before) {
        if (!after.includes(area)) {
          const label = labelOf(area, section);
          if (!savedLabels.includes(label)) savedLabels.push(label);
          if (!savedAreas.includes(area)) savedAreas.push(area);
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
    // A section that saved may have started a read-back as part of this
    // same save (Home Screen re-reads its widget after the source it
    // validated against changed): the save does not report until that
    // settles, so its outcome is one report, not a Saved followed by a
    // second message. The read-back belongs to the artifact save that
    // caused it even when Home Screen itself was clean or never
    // opened, so every section's in-flight work settles here — before
    // the header speaks and before Save and leave departs.
    for (const section of sections.values()) {
      try { await section.idle?.(); } catch { /* the read-back reports beside its section */ }
    }
    const report = failure || pending;
    if (report) {
      // Completion never takes focus or section from someone working
      // elsewhere: if focus has moved off the starter to another control,
      // the report waits in the header behind its Show button instead of
      // opening the failing section under the person typing.
      const moved = !mayRecoverFocus(starter);
      issue = { ...report, message: compose(report, savedLabels, savedAreas), seq: ++messageSeq, deferredSection: moved };
      if (!moved) {
        const sectionId = sectionOf(report.area, report.name);
        if (sectionId) document.body.dispatchEvent(new CustomEvent('exhibit:show-section', { detail: { id: sectionId } }));
        else if (report.area === 'title') document.body.dispatchEvent(new CustomEvent('exhibit:show-section', { detail: { id: null } }));
        // Focus is deferred to the finally below: while this save is
        // still running the header message is hidden, so measuring
        // where focus lands now would use the wrong header height and
        // the showing message would then shift the target under it.
        deferredFocus = true;
      }
    }
    return !report && ![...sections.values()].some(section => section.isDirty());
  }).finally(() => {
    saving = null;
    editorChanged();
    // The header now shows the report at its final height. With the
    // leave dialog open the focus call would land behind it instead;
    // the dialog closes first and then asks for this same focus.
    if (deferredFocus && !document.querySelector('dialog[open]')) focusIssue(issue);
    else if (!document.querySelector('dialog[open]') && document.activeElement === document.body) {
      // No report took focus and the starter is gone/<body> holds it
      // (disabled or replaced as the save settled, with edits maybe
      // left behind): land on the starter if it can still take
      // focus, else the showing section's heading or the title
      // field. recoverFocus still refuses to move a person working
      // elsewhere — but nobody is, or focus would not be on <body>.
      const shown = document.body?.dataset?.currentSettingsSection;
      const heading = shown ? document.getElementById(shown)?.querySelector('h2') : null;
      recoverFocus(starter, heading || document.getElementById('title'), starter);
    }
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
    savedPrefix: !!outcome.savedPrefix,
    area,
    sectionId: sectionOf(area, name) || (AREA_ALIASES[name] && document.getElementById(AREA_ALIASES[name]) ? AREA_ALIASES[name] : null),
  };
}

function compose(report, savedLabels, savedAreas = []) {
  const saved = savedLabels.length ? formatList(savedLabels) : '';
  // A section whose plain reason is already the whole sentence (a
  // failed block reset names its origin) stands alone: no
  // "Couldn't save <section>:" wrapper around it. Only a reason that
  // opts in (`savedPrefix`, the key-named saved-data failures) is
  // preceded by what did save.
  if (report.standalone) {
    return saved && report.savedPrefix ? msg('editorSession.savedThenReason', { saved, reason: report.message }) : report.message;
  }
  if (report.pending && report.kind === 'actions') {
    if (savedAreas.length === 1 && savedAreas[0] === 'state-panel') {
      return msg('editorSession.dataSavedThenApplyActions');
    }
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
