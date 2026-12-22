import { Controller } from '../stimulus/stimulus.js';
import { showHelpTip } from './help-tip.js';

// A help tip's link. The tip is looked up on each press, because the link may
// have been swapped in after it.
export default class extends Controller {
  static values = { dialog: String };

  show() { showHelpTip(document.getElementById(this.dialogValue), this.element); }
}
