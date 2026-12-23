import { Controller } from '../stimulus/stimulus.js';
import { respondToInteraction } from './agent-interactions.js';

// Navigation never replies on the owner's behalf. The existing settings
// surfaces own any changes the person chooses to make there.
export default class extends Controller {
  share(event) {
    event.currentTarget.dispatchEvent(new CustomEvent('exhibit:review-sharing', { bubbles: true }));
  }

  async reply(event) {
    const { sessionId, interactionId } = this.element.closest('[data-interaction-id]').dataset;
    const { review, permission } = this.element.dataset;
    const action = event.currentTarget.value;
    const channel = document.getElementById('live-artifact-frame')?.dataset.artifactChannel;
    const sent = await respondToInteraction(sessionId, interactionId, { action, review, channel });
    if (sent && (action === 'allow' || action === 'reconcile')) {
      // Continuing after a delivery failure may instead confirm withdrawal.
      const card = document.getElementById('agent-interaction-' + interactionId);
      const approved = card?.dataset.interactionState === 'completed';
      document.dispatchEvent(new CustomEvent('exhibit:permission-saved', { detail: { permission, approved } }));
    }
  }
}
