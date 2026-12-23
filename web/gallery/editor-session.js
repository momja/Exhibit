// Sections own their working copies; this session only coordinates:
// which sections have work, what operation is running, what the
// header shows, and where Show reveals it. save() returns true, or
// one outcome { message, focus?, area?, pending?, standalone?,
// savedPrefix?, kind? } captured when it fails — never read back
// from a shared element afterwards. pending reports outstanding work
// (a review, unapplied choices) without stopping later sections; a
// pending review outranks pending choices. idle(), when offered,
// settles in-flight work before the section is asked to save.
//
// At most two reports are kept, oldest first: one issue (a section's
// failure, withdrawn when its section is clean or named to
// clearSaveIssue) and one notice (page-level, withdrawn on the next
// edit or navigation). announce* returns a dismiss handle for its
// own report. The header shows the newest (a freeze outranks both),
// and Show belongs only to the displayed report.
import { focusAndReveal, mayRecoverFocus, recoverFocus } from './focus-reveal.js';
import { formatList, msg } from './messages.js';

const sections = new Map();
let saving = null;
let reports = []; // { kind: 'issue' | 'notice', message, ... }, oldest first
let saveLocks = 0;
let freezeLocks = 0;
let freezeMessage = null;
let freezeDismiss = null;

const issueReport = () => reports.find(report => report.kind === 'issue');
const noticeReport = () => reports.find(report => report.kind === 'notice');

function addReport(report) {
  reports = reports.filter(candidate => candidate.kind !== report.kind);
  reports.push(report);
}

const dismissFor = report => () => {
  if (withdrawReport(report)) document.body.dispatchEvent(new CustomEvent('exhibit:editor-changed'));
};

function withdrawReport(report) {
  const index = reports.indexOf(report);
  if (index < 0) return false;
  reports.splice(index, 1);
  return true;
}

export function editorSaveStatus() {
  const issue = issueReport();
  const shown = reports[reports.length - 1];
  const frozen = freezeLocks > 0 && !!freezeMessage;
  return {
    saving: !!saving,
    issue: issue?.message || '',
    notice: noticeReport()?.message || '',
    shown: frozen ? freezeMessage : shown?.message || '',
    locked: saveLocks > 0,
    frozen: freezeLocks > 0,
    pending: !!issue?.pending,
    showIssue: !frozen && shown === issue && !!issue?.deferredSection,
  };
}

// A notice belongs to the operation that produced it: the next edit
// anywhere or the next navigation withdraws it. The freeze's running
// message is not a notice for this purpose (the freeze owns it).
if (typeof document !== 'undefined' && document.body?.addEventListener) {
  const withdrawNotice = () => {
    const notice = noticeReport();
    if (freezeLocks === 0 && notice && withdrawReport(notice)) {
      document.body.dispatchEvent(new CustomEvent('exhibit:editor-changed'));
    }
  };
  document.body.addEventListener('input', withdrawNotice, true);
  // Only showing a different section withdraws: a re-show of the
  // section already showing (index first, then the section) is the
  // navigation falling back around a swap, not the owner leaving.
  let lastShownSection = document.body.dataset?.currentSettingsSection || null;
  document.body.addEventListener('exhibit:section-shown', event => {
    const id = event.detail?.id || null;
    const changed = !id || id !== lastShownSection;
    lastShownSection = id;
    if (changed) withdrawNotice();
  });
}

// A page-level result no single section can show beside its controls
// (the Actions section itself vanished under the notice): the header's
// live message carries it, and focus lands where the user actually is.
export function announceEditorNotice(message, focusTarget, starter) {
  const report = { kind: 'notice', message, focusTarget: focusTarget || null };
  addReport(report);
  document.body.dispatchEvent(new CustomEvent('exhibit:editor-changed'));
  if (report.focusTarget && typeof queueMicrotask === 'function') {
    // A microtask, not a frame: it runs once the current swap/navigation
    // cascade has settled (so a target function sees the final section),
    // and it cannot be starved the way a backgrounded page's animation
    // frame can — a notice whose focus waits for a frame that never
    // comes strands the keyboard on <body>.
    queueMicrotask(() => {
      if (!reports.includes(report)) return;
      const el = typeof report.focusTarget === 'function' ? report.focusTarget() : report.focusTarget;
      // A notice arrives after a swap or a timer: it may only take focus
      // back for the control that started its operation, never from a
      // person working elsewhere by the time it lands.
      if (el) recoverFocus(el, null, starter ?? el);
    });
  }
  return dismissFor(report);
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
      freezeDismiss = announceEditorNotice(freeze);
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
        freezeDismiss?.();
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
  const issue = issueReport();
  if (!issue) return;
  if (name ? issue.name === name : issue.pending) {
    withdrawReport(issue);
    document.body?.dispatchEvent(new CustomEvent('exhibit:editor-changed'));
  }
}

// A failure no section is dirty for (a failed Actions refresh while
// Actions is hidden): the header carries it behind Show until its
// owner withdraws it by name (clearSaveIssue) when the re-read lands.
// `sticky` keeps a clean section from auto-withdrawing it.
export function announceEditorIssue({ name, message, area, focus }) {
  const report = { kind: 'issue', name, pending: false, message, focus: focus || null, area,
    sectionId: sectionOf(area, name), deferredSection: true, sticky: true };
  addReport(report);
  document.body.dispatchEvent(new CustomEvent('exhibit:editor-changed'));
  return dismissFor(report);
}

export function editorChanged() {
  const issue = issueReport();
  if (issue && !issue.sticky && !sections.get(issue.name)?.isDirty()) withdrawReport(issue);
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

// Wait (bounded) for a section's in-flight operation: a saved-data
// write that conflicts while an Actions refresh is pending waits for
// it, so protection is part of the answer instead of a second message.
export function waitForSectionIdle(name, timeoutMs = 10000) {
  let wait;
  try { wait = sections.get(name)?.idle?.(); } catch { return Promise.resolve(false); }
  if (!wait) return Promise.resolve(false);
  return Promise.race([
    Promise.resolve(wait).then(() => true),
    new Promise(resolve => setTimeout(() => resolve(false), timeoutMs)),
  ]);
}

export function discardEditorChanges() {
  reports.length = 0;
  for (const section of sections.values()) section.discard();
  editorChanged();
}

function areasOf(name, section) {
  if (!section.isDirty()) return [];
  if (section.dirtyAreas) return section.dirtyAreas();
  return [name];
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

function focusIssue(report) {
  // The report may have been withdrawn while the save settled (its
  // section went clean): nothing left to focus, and no exception.
  if (!report) return;
  const target = typeof report.focus === 'function' ? report.focus() : null;
  const el = target && typeof target === 'object' && 'el' in target ? target.el : target;
  if (el && focusAndReveal(el, target?.also)) return;
  const heading = report.sectionId
    ? document.getElementById(report.sectionId)?.querySelector('h2') : null;
  if (heading) focusAndReveal(heading);
}

// Land focus on the kept report's target. Called by the session after a
// header Save, and by the leave dialog after it closes on a failed Save
// and leave — there, focusing early would land behind the modal, and
// closing must not hand focus back to the link that opened it.
export function focusEditorIssue() {
  const issue = issueReport();
  if (issue) focusIssue(issue);
}

// The header message's Show button: the report was kept while its owner
// was working elsewhere, so opening its section and focusing its target
// happens only now, as this direct press's own response.
export function showEditorIssue() {
  // Show belongs to the displayed report: a newer notice above the
  // issue leaves it hidden, with nothing to show.
  const issue = reports[reports.length - 1];
  if (!issue || issue.kind !== 'issue') return;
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
  // A fresh Save spends the old notice and a non-sticky issue; a
  // sticky issue (a failed Actions refresh) lasts until its owner
  // withdraws it, not until the next Save.
  for (const report of [...reports]) {
    if (report.kind === 'notice' || !report.sticky) withdrawReport(report);
  }
  saving = Promise.resolve().then(async () => {
    // One explicit order — Home before the artifact it validates
    // against, saved data after, own-button Actions last — so
    // stop-at-first-failure means the same on every load.
    const SAVE_ORDER = ['home-screen', 'artifact', 'state-panel', 'actions-panel'];
    const rank = name => { const index = SAVE_ORDER.indexOf(name); return index >= 0 ? index : SAVE_ORDER.length; };
    const ordered = [...sections.entries()].sort((a, b) => rank(a[0]) - rank(b[0]));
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
    // In-flight work a save started (a Home read-back) settles
    // before the header speaks, so the outcome is one report.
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
      addReport({ ...report, kind: 'issue', message: compose(report, savedLabels, savedAreas), deferredSection: moved });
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
    if (deferredFocus && !document.querySelector('dialog[open]')) focusIssue(issueReport());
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
    kind: outcome.kind || (name === 'actions-panel' ? 'actions' : null),
    message: outcome.message || msg('editorSession.unsavedAttention'),
    focus: outcome.focus || null,
    standalone: !!outcome.standalone,
    savedPrefix: !!outcome.savedPrefix,
    area,
    sectionId: sectionOf(area, name),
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
