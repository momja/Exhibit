import { Controller } from '../stimulus/stimulus.js';
import { apiFetch, apiEventSource } from './api-module.js';
import { hasEditorChanges } from './editor-session.js';

export default class extends Controller {
  static targets = ['button', 'hint', 'status', 'result'];
  static values = { url: String };

  buttonTargetConnected(button) {
    if (this.running) {
      button.disabled = true;
      button.setAttribute('aria-busy', 'true');
    }
  }

  disconnect() {
    this.events?.close();
    clearTimeout(this.timer);
  }

  editorChanged() {
    if (this.waitingForSave && !hasEditorChanges()) {
      this.waitingForSave = false;
      this.statusTarget.textContent = '';
    }
  }

  async start() {
    if (this.running || this.buttonTarget.disabled) return;
    if (hasEditorChanges()) {
      this.waitingForSave = true;
      this.statusTarget.textContent = 'Save or discard your edits before running the agent.';
      return;
    }
    this.waitingForSave = false;
    this.running = true;
    this.buttonTarget.disabled = true;
    this.buttonTarget.setAttribute('aria-busy', 'true');
    this.statusTarget.textContent = '';
    this.idleHint = this.hintTarget.textContent;
    this.hintTarget.textContent = 'Agent running…';
    try {
      const response = await apiFetch(this.urlValue + '/themes/update', { method: 'POST' });
      const result = await response.json().catch(() => ({}));
      if (!response.ok) {
        if (response.status === 409) this.refreshControls();
        throw new Error(result.error || response.statusText);
      }
      if (!this.element.isConnected) return;
      if (!result.session_id) throw new Error('The agent could not start. Try again.');
      const session = '/api/agent/sessions/' + encodeURIComponent(result.session_id);
      this.events = apiEventSource(session + '/events', result.sse_ticket);
      this.events.onmessage = ({ data }) => {
        const event = JSON.parse(data);
        if (event.type === 'agent_settled' || event.type === 'exhibit_session_closed') {
          this.complete(session);
        } else if (event.type === 'exhibit_guard_blocked') {
          this.finish(event.message || 'The agent could not complete the update.');
          apiFetch(session, { method: 'DELETE' }).catch(() => {});
        }
      };
      this.events.onerror = () => this.stopWatching('Lost contact with the agent. Reload to check the artifact before trying again.');
      this.timer = setTimeout(() => this.stopWatching('The agent is taking longer than expected. Reload to check its progress.'), 180000);
    } catch (error) {
      this.finish(error.message);
    }
  }

  complete(session) {
    this.events.close();
    clearTimeout(this.timer);
    apiFetch(session, { method: 'DELETE' }).catch(() => {});
    this.awaitingResult = true;
    this.refreshControls();
  }

  checkRefresh(event) {
    if (event.detail.ctx.response.status >= 400) {
      event.preventDefault();
      this.refreshFailed();
    }
  }

  refreshFailed() {
    if (this.awaitingResult) this.finish('Reload to check whether the artifact was updated.');
  }

  resultTargetConnected(result) {
    if (!this.awaitingResult) return;
    // The saved document, rather than the agent's reply, determines success.
    if (result.dataset.supported !== 'true') {
      this.finish('The agent finished without adding theme support.');
    } else if (hasEditorChanges()) {
      this.finish('Theme support added. Your unsaved edits are still here. Compare them with the updated version before saving.');
      document.body.dispatchEvent(new CustomEvent('exhibit:artifact-saved'));
    } else {
      this.finish('Theme support added.');
      // Reload the source editor, revisions and permissions together.
      const url = new URL(location.href);
      url.hash = 'presentation-panel';
      history.replaceState(history.state, '', url);
      location.reload();
    }
  }

  refreshControls() {
    document.body.dispatchEvent(new CustomEvent('exhibit:source-changed'));
  }

  stopWatching(message) {
    this.events?.close();
    clearTimeout(this.timer);
    if (!this.element.isConnected) return;
    if (this.hasButtonTarget) this.buttonTarget.removeAttribute('aria-busy');
    if (this.hasHintTarget) this.hintTarget.textContent = this.idleHint;
    this.statusTarget.textContent = message;
  }

  finish(message) {
    this.stopWatching(message);
    this.awaitingResult = false;
    this.running = false;
    if (!this.element.isConnected) return;
    if (this.hasButtonTarget) this.buttonTarget.disabled = false;
  }
}
