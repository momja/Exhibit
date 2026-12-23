import { modalFor } from './modal.js';

// Compare privacy changes and preview errors on the same monotonic clock.
import { diagnosticsTime } from './modify-diagnostics.js';

/* Private mode in Modify (Exh-uf6a).
 *
 * The pill's Private toggle keeps the artifact's saved data from the agent for
 * this conversation. The server holds the conversation to it — the
 * conversation's own choice, or the artifact's default when it has made none —
 * and this module only shows what the server reports, so the toggle never claims
 * a protection the server has not confirmed.
 *
 * Before a conversation reports anything, the toggle shows the artifact's
 * default, which the server rendered as #modify-mode[data-modify-private].
 * A press asks `onChange(enabled)` to make the change and keeps the toggle busy
 * until it answers; whatever it confirms arrives through `show`.
 *
 * Reports come from the change's answer, from the stream every watching page
 * hears, and from a conversation's start or ticket. Each carries the choice's
 * revision, and a report older than the one shown is ignored, so replies and
 * events arriving in either order, from this tab or another, settle on the
 * latest. `adopt` starts over for another conversation, or none, and forgets
 * a press made for the last one.
 *
 * `intended` is what the person means a message sent now to run under: the
 * setting a press is changing to, or else the one shown, or private in doubt.
 * A message carries it, and the server refuses one sent under anything else.
 *
 * While private, the root carries data-private and the stylesheet and the edge
 * light give the whole of Modify its private look. The first time a person
 * turns it on in this browser, a dialog explains what it does and does not
 * keep from the agent; the conversation's note opens it again. `onExplain` runs
 * before it opens, for whatever must not carry on behind it.
 *
 * What is not known is never shown as private. While the page asks a live
 * conversation what it is held to, `hold` makes the toggle neutral and
 * unpressable; its report, or `release`, ends that. When a change's outcome
 * cannot be learned, `doubt` makes it neutral, and a press then asks for
 * private, the setting that is safe to ask for twice. A report cannot end the
 * doubt, since it may have left before the change landed: `show` notes only its
 * revision and returns false. Only `settle` ends it, with an answer asked for
 * afterwards that is no older than anything reported meanwhile.
 */
const EXPLAINED_KEY = 'exhibit.modify.private-explained';

export function connectModifyPrivacy({ root, onChange, onExplain }) {
  const find = id => root?.querySelector?.('#' + id) || document.getElementById?.(id) || null;
  const button = find('modify-private-toggle');
  const note = find('modify-private-note');
  const about = find('modify-private-about');
  const dialog = find('modify-private-dialog');
  const artifactDefault = root?.dataset?.modifyPrivate === 'true';
  let previewPeriod = root?.dataset?.previewPeriod;
  let preparationId;
  let enabled = artifactDefault;
  // Include startup errors on the first ordinary visit. After a private,
  // uncertain or different conversation, only later failures can be shared.
  let diagnosticsStart = artifactDefault || !previewPeriod ? null : 0;
  let revision = -1;
  let busy = false;
  let held = false;
  let doubted = false;
  let target;
  let press = 0;
  let disposed = false;

  // A change still on its way when the page is torn down must not draw over
  // the controls that replaced these.
  function render() {
    if (disposed) return;
    const known = !held && !doubted;
    if (!known || busy || enabled) diagnosticsStart = null;
    else diagnosticsStart ??= diagnosticsTime();
    const shown = known && enabled;
    button?.setAttribute?.('aria-pressed', known ? String(enabled) : 'mixed');
    button?.setAttribute?.('aria-busy', String(busy || held));
    if (note) note.hidden = !shown;
    if (root?.dataset) root.dataset.private = String(shown);
  }

  function explain(trigger) {
    if (!dialog) return false;
    onExplain?.();
    return modalFor(dialog).show(trigger);
  }

  function explainOnce() {
    try {
      if (window.localStorage?.getItem(EXPLAINED_KEY) === 'shown') return;
    } catch {
      // Storage can be unavailable; explaining again is the safe side.
    }
    if (!explain(button)) return;
    try { window.localStorage?.setItem(EXPLAINED_KEY, 'shown'); } catch { /* As above. */ }
  }

  const explainAgain = () => explain(about);

  // Private can end while its explanation is open, taking the note that opened
  // it: focus then goes to where the person types next rather than nowhere,
  // which is the open question's card while that replaces the reply field.
  function keepFocus() {
    if (!note?.hidden || root?.dataset?.surface !== 'conversation') return;
    const next = root.dataset.answerIn === 'card'
      ? root.querySelector('[data-interaction-id][data-pending="true"]')
      : find('modify-reply-text');
    next?.focus?.();
  }

  async function toggle() {
    if (busy || held) return;
    const mine = ++press;
    busy = true;
    target = doubted || !enabled;
    render();
    if (target) explainOnce();
    try {
      await onChange?.(target);
    } finally {
      if (press === mine) {
        busy = false;
        target = undefined;
        render();
      }
    }
  }

  function show(value, at, prepared) {
    // An unused preparation can expire. Revisions belong to one process,
    // whereas the proof of uninterrupted sharing belongs to the preview.
    if (prepared && prepared.id !== preparationId) {
      preparationId = prepared.id;
      revision = -1;
      if (!prepared.period || prepared.period !== previewPeriod) diagnosticsStart = null;
      previewPeriod = prepared.period;
    }
    if (revision < 0 && !prepared) diagnosticsStart = null;
    if (doubted) {
      if (Number.isInteger(at)) revision = Math.max(revision, at);
      return false;
    }
    settle(value, at);
    return true;
  }

  function settle(value, at) {
    if (disposed || typeof value !== 'boolean' || !Number.isInteger(at) || at < revision) return;
    // Overlapping changes in another tab can both report the final default.
    // Even consecutive shared revisions may span a private interval.
    if (at > revision && at > 0) diagnosticsStart = null;
    enabled = value;
    revision = at;
    held = false;
    doubted = false;
    render();
  }

  function adopt(value, at) {
    press++;
    preparationId = undefined;
    busy = false;
    target = undefined;
    held = false;
    doubted = false;
    enabled = artifactDefault;
    diagnosticsStart = null;
    revision = -1;
    show(value, at);
    render();
  }

  button?.addEventListener?.('click', toggle);
  about?.addEventListener?.('click', explainAgain);
  dialog?.addEventListener?.('modal:closed', keepFocus);
  render();
  return {
    get enabled() { return enabled; },
    get busy() { return busy; },
    get doubted() { return doubted; },
    get intended() { return busy ? target : doubted || enabled; },
    diagnosticsSince(at) { return !disposed && revision >= 0 && at === revision ? diagnosticsStart : null; },
    show,
    settle,
    adopt,
    hold() { held = true; render(); },
    release() { held = false; render(); },
    doubt() { doubted = true; render(); },
    dispose() {
      disposed = true;
      button?.removeEventListener?.('click', toggle);
      about?.removeEventListener?.('click', explainAgain);
      dialog?.removeEventListener?.('modal:closed', keepFocus);
    }
  };
}
