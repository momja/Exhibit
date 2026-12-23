import { Controller } from '../stimulus/stimulus.js';
import { respondToInteraction } from './agent-interactions.js';

// Navigation never replies on the owner's behalf. The existing settings
// surfaces own any changes the person chooses to make there.
export default class extends Controller {
  share(event) {
    event.currentTarget.dispatchEvent(new CustomEvent('exhibit:review-sharing', { bubbles: true }));
  }

  reply(event) {
    const { sessionId, interactionId } = this.element.closest('[data-interaction-id]').dataset;
    const { review } = this.element.dataset;
    const action = event.currentTarget.value;
    const channel = document.getElementById('live-artifact-frame')?.dataset.artifactChannel;
    return respondToInteraction(sessionId, interactionId, { action, review, channel });
  }
}
