import { Controller } from '../stimulus/stimulus.js';
import { showHelpTip } from './help-tip.js';

// A help tip's link. The tip is looked up on each press, because the link may
// have been swapped in after it. The link may also be swapped out while its tip
// is open; focus then returns to the link that replaced it.
export default class extends Controller {
  static values = { dialog: String };

  show() {
    const link = this.element;
    const dialog = document.getElementById(this.dialogValue);
    if (!showHelpTip(dialog, link)) return;
    dialog.addEventListener('modal:closed', () => {
      if (!link.isConnected) document.querySelector(`[data-help-tip-dialog-value="${dialog.id}"]`)?.focus();
    }, { once: true });
  }
}
