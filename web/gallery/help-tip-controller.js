import { Controller } from '../stimulus/stimulus.js';
import { showHelpTip } from './help-tip.js';

// A help tip's info button. The tip is looked up on each press, because the button
// may have been swapped in after it. The button may also be swapped out while its tip
// is open; focus then returns to the button that replaced it.
export default class extends Controller {
  static values = { dialog: String };

  show() {
    const button = this.element;
    const dialog = document.getElementById(this.dialogValue);
    if (!showHelpTip(dialog, button)) return;
    dialog.addEventListener('modal:closed', () => {
      if (!button.isConnected) document.querySelector(`[data-help-tip-dialog-value="${dialog.id}"]`)?.focus();
    }, { once: true });
  }
}
