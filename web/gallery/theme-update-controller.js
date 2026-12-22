import { Controller } from '../stimulus/stimulus.js';
import { apiFetch, apiEventSource, artifactJobURLs } from './api-module.js';
import { hasEditorChanges } from './editor-session.js';
import { msg } from './messages.js';

export default class extends Controller {
  static targets = ['button', 'hint', 'status', 'picker'];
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
      this.statusTarget.textContent = msg('themeUpdate.unsavedEdits');
      return;
    }
    this.waitingForSave = false;
    this.running = true;
    this.buttonTarget.disabled = true;
    this.buttonTarget.setAttribute('aria-busy', 'true');
    this.statusTarget.textContent = '';
    this.idleHint = this.hintTarget.textContent;
    this.hintTarget.textContent = msg('themeUpdate.running');
    try {
      const response = await apiFetch(this.urlValue + '/themes/update', { method: 'POST' });
      const result = await response.json().catch(() => ({}));
      if (!response.ok) {
        if (response.status === 409) this.refreshControls();
        throw new Error(result.error || response.statusText);
      }
      if (!this.element.isConnected) return;
      const job = artifactJobURLs(result);
      this.events = apiEventSource(job.events, result.sse_ticket);
      this.events.onmessage = ({ data }) => {
        const event = JSON.parse(data);
        if (event.type === 'agent_settled' || event.type === 'exhibit_session_closed') {
          this.complete(job);
        } else if (event.type === 'exhibit_guard_blocked') {
          this.finish(event.message || msg('themeUpdate.blocked'));
          apiFetch(job.close, { method: 'DELETE' }).catch(() => {});
        }
      };
      this.events.onerror = () => this.stopWatching(msg('themeUpdate.lostContact'));
      this.timer = setTimeout(() => this.stopWatching(msg('themeUpdate.timedOut')), 180000);
    } catch (error) {
      this.finish(error instanceof TypeError ? msg('editorSession.unreachable') : error.message);
    }
  }

  complete(job) {
    this.events.close();
    clearTimeout(this.timer);
    apiFetch(job.close, { method: 'DELETE' }).catch(() => {});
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
    if (this.awaitingResult) this.finish(msg('themeUpdate.refreshFailed'));
  }

  afterRefresh() {
    if (!this.awaitingResult) return;
    // The saved document, rather than the agent's reply, determines success.
    if (!this.hasPickerTarget) {
      this.finish(msg('themeUpdate.noSupport'));
    } else if (hasEditorChanges()) {
      this.finish(msg('themeUpdate.addedWithEdits'));
      document.body.dispatchEvent(new CustomEvent('exhibit:artifact-saved'));
    } else {
      this.finish(msg('themeUpdate.added'));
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
