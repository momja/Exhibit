import { Controller } from '../stimulus/stimulus.js';
import { connectModifyShell } from './modify-shell.js';
import { createModifyServices } from './modify-services.js';

/* Modify mode's Stimulus controller (Exh-64uv). Registered as `modify-shell`
 * and mounted by #modify-mode on the owner's artifact page.
 *
 * Order matters once, and then never again: the shell connects first, so the
 * four feature modules can be handed callbacks that point back at it — D's
 * onRun is the shell's run state, its onQuestionReady is the shell's focus, and
 * B's onChange is its mark forwarder. modify-services.js is the one file that
 * knows that wiring; the shell only knows the interfaces (design §5).
 */
export default class extends Controller {
  connect() {
    this.shell = connectModifyShell({ root: this.element, services: null });
    this.services = createModifyServices({
      root: this.element,
      frame: this.element.querySelector('#modify-stage iframe'),
      artifactId: this.element.dataset.artifactId,
      shell: this.shell
    });
    this.shell.attachServices(this.services);
  }

  disconnect() {
    this.services?.dispose?.();
    this.shell?.dispose();
    this.shell = null;
    this.services = null;
  }
}
