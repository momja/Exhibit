import { modalFor } from './modal.js';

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
 * setting a press is changing to, or else the one shown. A message carries it,
 * and the server refuses one sent under anything else.
 *
 * While private, the root carries data-private and the stylesheet and the edge
 * light give the whole of Modify its private look. The first time a person
 * turns it on in this browser, a dialog explains what it does and does not
 * keep from the agent; the conversation's note opens it again. `onExplain` runs
 * before it opens, for whatever must not carry on behind it.
 *
 * While the page asks a live conversation what it is held to, `hold` keeps the
 * controls neutral and unpressable rather than showing the artifact's default as
 * that conversation's; its report, or `release`, ends that.
 */
const EXPLAINED_KEY = 'exhibit.modify.private-explained';

export function connectModifyPrivacy({ root, onChange, onExplain }) {
  const find = id => root?.querySelector?.('#' + id) || document.getElementById?.(id) || null;
  const button = find('modify-private-toggle');
  const note = find('modify-private-note');
  const about = find('modify-private-about');
  const dialog = find('modify-private-dialog');
  const artifactDefault = root?.dataset?.modifyPrivate === 'true';
  let enabled = artifactDefault;
  let revision = -1;
  let busy = false;
  let held = false;
  let target;
  let press = 0;
  let disposed = false;

  // A change still on its way when the page is torn down must not draw over
  // the controls that replaced these.
  function render() {
    if (disposed) return;
    const shown = enabled && !held;
    button?.setAttribute?.('aria-pressed', String(shown));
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

  async function toggle() {
    if (busy || held) return;
    const mine = ++press;
    busy = true;
    target = !enabled;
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

  function show(value, at) {
    if (disposed || typeof value !== 'boolean' || !Number.isInteger(at) || at < revision) return;
    enabled = value;
    revision = at;
    held = false;
    render();
  }

  function adopt(value, at) {
    press++;
    busy = false;
    target = undefined;
    held = false;
    enabled = artifactDefault;
    revision = -1;
    show(value, at);
    render();
  }

  button?.addEventListener?.('click', toggle);
  about?.addEventListener?.('click', explainAgain);
  render();
  return {
    get enabled() { return enabled; },
    get busy() { return busy; },
    get intended() { return busy ? target : enabled; },
    show,
    adopt,
    hold() { held = true; render(); },
    release() { held = false; render(); },
    dispose() {
      disposed = true;
      button?.removeEventListener?.('click', toggle);
      about?.removeEventListener?.('click', explainAgain);
    }
  };
}
