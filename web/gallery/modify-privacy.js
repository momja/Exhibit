/* Private mode in Modify (Exh-uf6a).
 *
 * The pill's Private toggle keeps the artifact's saved data from the agent for
 * this conversation. The server holds the conversation to it — the
 * conversation's own choice, or the artifact's default when it has made none —
 * and this module only shows what the server reports, so the lock never claims
 * a protection the server has not confirmed.
 *
 * Before a conversation reports anything, the lock shows the artifact's
 * default, which the server rendered as #modify-mode[data-modify-private].
 * A press asks `onChange(enabled)` to make the change and keeps the lock busy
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
 */
export function connectModifyPrivacy({ root, onChange }) {
  const find = id => root?.querySelector?.('#' + id) || document.getElementById?.(id) || null;
  const button = find('modify-private-toggle');
  const note = find('modify-private-note');
  const artifactDefault = root?.dataset?.modifyPrivate === 'true';
  let enabled = artifactDefault;
  let revision = -1;
  let busy = false;
  let target;
  let press = 0;
  let disposed = false;

  // A change still on its way when the page is torn down must not draw over
  // the controls that replaced these.
  function render() {
    if (disposed) return;
    button?.setAttribute?.('aria-pressed', String(enabled));
    button?.setAttribute?.('aria-busy', String(busy));
    if (note) note.hidden = !enabled;
  }

  async function toggle() {
    if (busy) return;
    const mine = ++press;
    busy = true;
    target = !enabled;
    render();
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
    render();
  }

  function adopt(value, at) {
    press++;
    busy = false;
    target = undefined;
    enabled = artifactDefault;
    revision = -1;
    show(value, at);
    render();
  }

  button?.addEventListener?.('click', toggle);
  render();
  return {
    get enabled() { return enabled; },
    get busy() { return busy; },
    get intended() { return busy ? target : enabled; },
    show,
    adopt,
    dispose() {
      disposed = true;
      button?.removeEventListener?.('click', toggle);
    }
  };
}
