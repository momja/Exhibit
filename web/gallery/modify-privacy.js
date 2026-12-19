/* Private mode in Modify (Exh-uf6a).
 *
 * The pill's Private toggle keeps the artifact's saved data from the agent for
 * this conversation. It starts at the artifact's own default, which the server
 * renders as #modify-mode[data-modify-private], and lasts for the page: the
 * default is changed in Edit, not here.
 *
 * This module only owns what the person sees. The session sends the value with
 * every prompt, and onChange applies a change to a conversation that is already
 * running, so the server, not this page, is what keeps the data away.
 */
export function connectModifyPrivacy({ root, onChange }) {
  const find = id => root?.querySelector?.('#' + id) || document.getElementById?.(id) || null;
  const button = find('modify-private-toggle');
  const note = find('modify-private-note');
  let enabled = root?.dataset?.modifyPrivate === 'true';

  function render() {
    button?.setAttribute?.('aria-pressed', String(enabled));
    if (note) note.hidden = !enabled;
  }

  function toggle() {
    enabled = !enabled;
    render();
    onChange?.(enabled);
  }

  button?.addEventListener?.('click', toggle);
  render();
  return {
    get enabled() { return enabled; },
    dispose() { button?.removeEventListener?.('click', toggle); }
  };
}
