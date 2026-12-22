import { showHelpTipOnce } from './help-tip.js';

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
 * turns it on in this browser, a help tip explains what it does and does not
 * keep from the agent; the conversation's note opens it again.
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

export function connectModifyPrivacy({ root, onChange }) {
  const find = id => root?.querySelector?.('#' + id) || document.getElementById?.(id) || null;
  const button = find('modify-private-toggle');
  const note = find('modify-private-note');
  const help = find('modify-private-help');
  const artifactDefault = root?.dataset?.modifyPrivate === 'true';
  let enabled = artifactDefault;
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
    const shown = known && enabled;
    button?.setAttribute?.('aria-pressed', known ? String(enabled) : 'mixed');
    button?.setAttribute?.('aria-busy', String(busy || held));
    if (note) note.hidden = !shown;
    if (root?.dataset) root.dataset.private = String(shown);
  }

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
    if (target) showHelpTipOnce(help, button);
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

  function show(value, at) {
    if (doubted) {
      if (Number.isInteger(at)) revision = Math.max(revision, at);
      return false;
    }
    settle(value, at);
    return true;
  }

  function settle(value, at) {
    if (disposed || typeof value !== 'boolean' || !Number.isInteger(at) || at < revision) return;
    enabled = value;
    revision = at;
    held = false;
    doubted = false;
    render();
  }

  function adopt(value, at) {
    press++;
    busy = false;
    target = undefined;
    held = false;
    doubted = false;
    enabled = artifactDefault;
    revision = -1;
    show(value, at);
    render();
  }

  button?.addEventListener?.('click', toggle);
  help?.addEventListener?.('modal:closed', keepFocus);
  render();
  return {
    get enabled() { return enabled; },
    get busy() { return busy; },
    get doubted() { return doubted; },
    get intended() { return busy ? target : doubted || enabled; },
    show,
    settle,
    adopt,
    hold() { held = true; render(); },
    release() { held = false; render(); },
    doubt() { doubted = true; render(); },
    dispose() {
      disposed = true;
      button?.removeEventListener?.('click', toggle);
      help?.removeEventListener?.('modal:closed', keepFocus);
    }
  };
}
