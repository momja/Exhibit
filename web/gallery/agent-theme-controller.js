import { Controller } from '../stimulus/stimulus.js';
import { msg } from './messages.js';
import { respondToInteraction } from './agent-interactions.js';

export default class extends Controller {
  choose(event) {
    event.preventDefault();
    const selected = this.element.querySelector('input[name="theme"]:checked');
    if (!selected) {
      const status = this.element.querySelector('.interaction-status');
      if (status) status.textContent = msg('agentTheme.chooseOne');
      this.element.querySelector('input[name="theme"]')?.focus();
      return;
    }
    return this.send({ action: 'choose', look: selected.value });
  }

  cancel(event) {
    event.preventDefault();
    return this.send({ action: 'cancel' });
  }

  resume(event) {
    event.preventDefault();
    return this.send({ action: 'reconcile' });
  }

  send(body) {
    const card = this.element.closest('[data-interaction-id]');
    return respondToInteraction(card.dataset.sessionId, card.dataset.interactionId, body);
  }
}
