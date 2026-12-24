// Coordination only: which sections have work, what is running, and
// the one header report (plus one notice) with its Show landing.
// save() returns true or one captured outcome; idle() settles first.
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

// A notice belongs to its operation: the next edit, or navigation
// to a different effective section (detail.changed), withdraws it —
// once it has been seen. During a save, or behind an issue, it waits.
export function bindNoticeWithdrawal() {
  const withdrawNotice = () => {
    const notice = noticeReport();
    const seen = !saving && notice === reports[reports.length - 1];
    if (freezeLocks === 0 && notice && seen && withdrawReport(notice)) {
      document.body.dispatchEvent(new CustomEvent('exhibit:editor-changed'));
    }
  };
  const onSectionShown = event => {
    if (event.detail?.changed === false) return;
    withdrawNotice();
  };
  document.body.addEventListener('input', withdrawNotice, true);
  document.body.addEventListener('exhibit:section-shown', onSectionShown);
  return () => {
    document.body.removeEventListener('input', withdrawNotice, true);
    document.body.removeEventListener('exhibit:section-shown', onSectionShown);
  };
}

// A page-level result no section can show beside its controls:
// the header carries it, focus lands where the user actually is.
export function announceEditorNotice(message, focusTarget, starter) {
  const report = { kind: 'notice', message, focusTarget: focusTarget || null };
  addReport(report);
  document.body.dispatchEvent(new CustomEvent('exhibit:editor-changed'));
  if (report.focusTarget && typeof queueMicrotask === 'function') {
    // A microtask, not a frame: it runs after the swap/navigation
    // cascade settles and cannot be starved by a backgrounded page.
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

// The one operation lock, in two strengths: a plain lock holds
// only Save; a freeze also inerts <main> (its message rides the
// header notice, since inert silences <main>'s live regions).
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

// Naming a section withdraws its issue outright: its cause is
// resolved, so the header must stop demanding that fix.
export function clearSaveIssue(name) {
  const issue = issueReport();
  if (!issue) return;
  if (name ? issue.name === name : issue.pending) {
    withdrawReport(issue);
    document.body?.dispatchEvent(new CustomEvent('exhibit:editor-changed'));
  }
}

// Behind Show until its owner withdraws it by name: a failure
// no dirty section owns (a failed Actions refresh while hidden).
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

// Land on the kept report's target: after a header Save, or by
// the leave dialog once it has closed (never behind the modal).
export function focusEditorIssue() {
  const issue = issueReport();
  if (issue) focusIssue(issue);
}

export function showEditorIssue() {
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
  // The press that started this save, captured at the press: every
  // completion may only take focus/section from it. Callers pass
  // their button: on Safari a tapped button never takes focus.
  const starter = pressedButton ?? document.activeElement;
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
        // Failures outrank pendings; a pending review outranks pending
        // access choices. Keep attempting later sections either way.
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
      // If focus moved off the starter, the report waits behind Show
      // instead of opening the failing section over the typist.
      const moved = !mayRecoverFocus(starter);
      addReport({ ...report, kind: 'issue', message: compose(report, savedLabels, savedAreas), deferredSection: moved });
      if (!moved) {
        const sectionId = sectionOf(report.area, report.name);
        if (sectionId) document.body.dispatchEvent(new CustomEvent('exhibit:show-section', { detail: { id: sectionId } }));
        else if (report.area === 'title') document.body.dispatchEvent(new CustomEvent('exhibit:show-section', { detail: { id: null } }));
        // Focus deferred to the finally: measuring now would use the
        // header height before the report shows at its final height.
        deferredFocus = true;
      }
    }
    return !report && ![...sections.values()].some(section => section.isDirty());
  }).finally(() => {
    saving = null;
    editorChanged();
    // With the leave dialog open, focus lands behind it; the dialog
    // closes first, then asks for this same focus.
    if (deferredFocus && !document.querySelector('dialog[open]')) focusIssue(issueReport());
    else if (!document.querySelector('dialog[open]') && document.activeElement === document.body) {
      // No report: land on the starter, else the showing heading or
      // the title field. recoverFocus still refuses a working typist.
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
  // A standalone reason is already the whole sentence: no wrapper.
  // Only an opt-in reason is preceded by what did save.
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
