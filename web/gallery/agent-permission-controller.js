import { Controller } from '../stimulus/stimulus.js';
import { showHelpTip } from './help-tip.js';
import { respondToInteraction } from './agent-interactions.js';

// Navigation never replies on the owner's behalf. The existing settings
// surfaces own any changes the person chooses to make there.
export default class extends Controller {
  static targets = ['help'];

  explain({ currentTarget: trigger }) {
    const root = this.element.closest('#modify-mode');
    if (!root || document.getElementById('modify-permission-help')) return;

    // The stream may replace the card while someone is reading. Mount just
    // the requested tip outside the transcript and keep its original facts.
    const { id } = this.element.closest('[data-interaction-id]');
    const content = this.helpTarget.content.cloneNode(true);
    const dialog = content.querySelector('dialog');
    const flow = content.querySelector('.permission-flow');
    if (flow) dialog.querySelector('.help-tip-points').before(flow);
    root.append(dialog);
    dialog.addEventListener('modal:closed', () => {
      dialog.remove();
      if (trigger.isConnected) return; // The modal already restored focus.
      const replacement = document.getElementById(id);
      (replacement?.querySelector('.help-tip-btn') || replacement)?.focus();
    }, { once: true });
    if (!showHelpTip(dialog, trigger)) dialog.remove();
  }

  share(event) {
    event.currentTarget.dispatchEvent(new CustomEvent('jigsmith:review-sharing', { bubbles: true }));
  }

  reply(event) {
    const { sessionId, interactionId } = this.element.closest('[data-interaction-id]').dataset;
    const { review } = this.element.dataset;
    const action = event.currentTarget.value;
    const channel = document.getElementById('live-artifact-frame')?.dataset.artifactChannel;
    return respondToInteraction(sessionId, interactionId, { action, review, channel });
  }
}
