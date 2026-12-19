/* Private mode in Modify (Exh-uf6a).
 *
 * The pill's Private toggle keeps the artifact's saved data from the agent for
 * this conversation. The server decides what the agent is held to: the
 * conversation's own choice, or the artifact's default when it has made none.
 * This module shows that, and holds the person's choice until the server has
 * it.
 *
 * - `enabled` is what the lock shows. It starts at the default the server
 *   rendered as #modify-mode[data-modify-private], and follows what the server
 *   reports for the conversation.
 * - `choice` is the person's press that the server has not confirmed yet, or
 *   undefined. The session sends it, with the next prompt or at once, and an
 *   untouched lock sends nothing, so the conversation keeps following the
 *   artifact's current default rather than a copy this page rendered earlier.
 *
 * The session calls `confirm(value)` with what the server reports after a
 * write, and `adopt(value)` when the page moves to another conversation, which
 * has its own choice: the press made for the last one does not carry over.
 */
export function connectModifyPrivacy({ root, onChange }) {
  const find = id => root?.querySelector?.('#' + id) || document.getElementById?.(id) || null;
  const button = find('modify-private-toggle');
  const note = find('modify-private-note');
  let enabled = root?.dataset?.modifyPrivate === 'true';
  let choice;

  function render() {
    button?.setAttribute?.('aria-pressed', String(enabled));
    if (note) note.hidden = !enabled;
  }

  function toggle() {
    enabled = !enabled;
    choice = enabled;
    render();
    onChange?.(enabled);
  }

  function confirm(value) {
    if (typeof value !== 'boolean') return;
    if (choice === value) choice = undefined;
    if (choice === undefined) enabled = value;
    render();
  }

  function adopt(value) {
    choice = undefined;
    if (typeof value === 'boolean') enabled = value;
    render();
  }

  button?.addEventListener?.('click', toggle);
  render();
  return {
    get enabled() { return enabled; },
    get choice() { return choice; },
    confirm,
    adopt,
    dispose() { button?.removeEventListener?.('click', toggle); }
  };
}
