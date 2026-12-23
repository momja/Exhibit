import { Controller } from '../stimulus/stimulus.js';
import { respondToInteraction, refreshInteraction } from './agent-interactions.js';
import { msg } from './messages.js';

export default class extends Controller {
  static targets = ['key', 'trust'];

  disconnect() { if (this.hasKeyTarget) this.keyTarget.value = ''; }

  async approve(event) {
    event.preventDefault();
    if (!this.hasTrustTarget || !this.element.reportValidity()) return;
    const { origin } = this.trustTarget.dataset;
    // A saved account has no key field.
    const secret = this.hasKeyTarget ? this.keyTarget.value : '';
    this.forget();
    await this.send({ action: 'approve', secret, trusted_origin: origin });
  }

  async resume(event) {
    event.preventDefault();
    // The durable decision is immutable; this only redelivers its safe status.
    await this.send({ action: 'reconcile' });
  }

  async deny() {
    this.forget();
    await this.send({ action: 'deny' });
  }

  forget() {
    if (this.hasKeyTarget) this.keyTarget.value = '';
    if (this.hasTrustTarget) this.trustTarget.checked = false;
  }

  // Linking changes what the artifact may reach, which the running document
  // is never handed: it needs a fresh page. The person just asked for that, and
  // the page reattaches to this conversation.
  loadConnected(cardId) {
    if (!document.getElementById(cardId)?.querySelector('[data-connected]')) return;
    if (document.getElementById('live-artifact-frame')) window.location.reload();
  }

  async send(body) {
    const card = this.element.closest('[data-interaction-id]');
    const sent = await respondToInteraction(card.dataset.sessionId, card.dataset.interactionId, body);
    if (sent) this.loadConnected(card.id);
    if (sent || !this.element.isConnected || card.dataset.pending !== 'true') return;
    const message = card.querySelector('.interaction-status').textContent;
    // A failed reply to Pi may follow a committed decision. Reconcile it now
    // so Continue can deliver the outcome without collecting another key.
    await refreshInteraction(card.dataset.sessionId, card.dataset.interactionId);
    const updated = document.getElementById(card.id);
    if (updated?.dataset.pending === 'true') {
      const retryHint = updated.querySelector('.connector-key') ?
        (body.action === 'approve' ? msg('agentConnector.retryKey') : msg('agentConnector.retryDecline')) :
        msg('agentConnector.retryContinue');
      updated.querySelector('.interaction-status').textContent = message + ' ' + retryHint;
    }
  }
}
