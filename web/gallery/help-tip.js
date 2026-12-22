import { modalFor } from './modal.js';

/* Showing a help tip (Exh-esty): the dialog the helpTip partial renders.
 *
 * `showHelpTip` answers a person who asked. `showHelpTipOnce` is for a feature
 * to call when its control is first used; it stays quiet once this browser has
 * shown the tip, whichever way it was opened. Both report whether it opened.
 *
 * An opened tip dispatches a bubbling `help-tip:opened`, for whatever must not
 * carry on behind it.
 */
const STORAGE_PREFIX = 'exhibit.help-tip.';

export function showHelpTip(dialog, trigger) {
  if (!dialog || !modalFor(dialog).show(trigger)) return false;
  rememberShown(dialog.id);
  dialog.dispatchEvent(new CustomEvent('help-tip:opened', { bubbles: true }));
  return true;
}

export function showHelpTipOnce(dialog, trigger) {
  return !!dialog && !wasShown(dialog.id) && showHelpTip(dialog, trigger);
}

// Storage can be unavailable. Explaining again is then the safe side.
function wasShown(id) {
  try { return window.localStorage?.getItem(STORAGE_PREFIX + id) === 'shown'; } catch { return false; }
}

function rememberShown(id) {
  try { window.localStorage?.setItem(STORAGE_PREFIX + id, 'shown'); } catch { /* As above. */ }
}
