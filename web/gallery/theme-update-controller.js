import { Controller } from '../stimulus/stimulus.js';
import { apiFetch, apiEventSource, artifactJobURLs } from './api-module.js';
import { hasEditorChanges } from './editor-session.js';
import { msg } from './messages.js';

const SLOW_AFTER = 180000;

export default class extends Controller {
  static targets = ['action', 'button', 'hint', 'progress', 'working', 'slow', 'leave', 'status', 'picker'];
  static values = { url: String };

  // The controls are redrawn whenever the source changes. Carry this page's
  // run onto the new markup, or pick up one the server says is running.
  actionTargetConnected(action) {
    if (this.running) {
      this.showProgress();
    } else if (action.dataset.sessionId) {
      this.follow(action.dataset);
    }
  }

  connect() {
    // Put back in the page mid-run: the stream was closed, so ask the server.
    if (this.running) this.awaitResult();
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
    this.reconnecting = false;
    this.begin();
    try {
      const response = await apiFetch(this.urlValue + '/themes/update', { method: 'POST' });
      const result = await response.json().catch(() => ({}));
      if (!response.ok) {
        if (response.status === 409) this.refreshControls();
        throw new Error(result.error || response.statusText);
      }
      this.watch(artifactJobURLs(result), result.sse_ticket);
    } catch (error) {
      this.finish(error.message);
    }
  }

  // Follow a job this page did not start. Its stream replays what was missed.
  async follow({ sessionId, streamId, elapsed }) {
    this.begin({ accepted: true, elapsed: Number(elapsed) });
    try {
      const job = artifactJobURLs({ session_id: sessionId, stream_id: streamId });
      const response = await apiFetch(job.ticket, { method: 'POST' });
      if (response.status === 404) {
        // It ended after the page was drawn. The saved document has the result.
        this.awaitResult();
        return;
      }
      if (!response.ok) throw new Error(response.statusText);
      const { sse_ticket: ticket } = await response.json();
      this.watch(job, ticket);
    } catch {
      this.stopWatching(msg('themeUpdate.lostContact'));
    }
  }

  begin({ accepted = false, elapsed = 0 } = {}) {
    this.running = true;
    this.accepted = accepted;
    this.slow = elapsed >= SLOW_AFTER;
    clearTimeout(this.timer);
    if (!this.slow) {
      this.timer = setTimeout(() => {
        this.slow = true;
        if (this.hasActionTarget) this.showProgress();
      }, SLOW_AFTER - elapsed);
    }
    this.statusTarget.textContent = '';
    this.showProgress();
  }

  showProgress() {
    this.buttonTarget.disabled = true;
    this.hintTarget.hidden = true;
    this.progressTarget.hidden = false;
    this.workingTarget.hidden = this.slow;
    this.slowTarget.hidden = !this.slow;
    // Leaving before the server accepts the job can still cancel it.
    this.leaveTarget.hidden = !this.accepted;
  }

  watch(job, ticket) {
    if (!this.element.isConnected) return;
    this.accepted = true;
    if (this.hasActionTarget) this.showProgress();
    this.events = apiEventSource(job.events, ticket);
    this.events.onmessage = ({ data }) => {
      this.reconnecting = false;
      const event = JSON.parse(data);
      if (event.type === 'agent_settled' || event.type === 'exhibit_session_closed') {
        this.complete(job);
      } else if (event.type === 'exhibit_guard_blocked') {
        this.finish(event.message || msg('themeUpdate.blocked'));
        apiFetch(job.close, { method: 'DELETE' }).catch(() => {});
      }
    };
    this.events.onerror = () => this.reconnect();
  }

  // Another tab may have finished and closed the job, or the connection may
  // have dropped. The server knows which. Ask once until events flow again.
  reconnect() {
    this.events.close();
    if (this.reconnecting) {
      this.stopWatching(msg('themeUpdate.lostContact'));
      return;
    }
    this.reconnecting = true;
    this.awaitResult();
  }

  complete(job) {
    this.events.close();
    clearTimeout(this.timer);
    apiFetch(job.close, { method: 'DELETE' }).catch(() => {});
    this.awaitResult();
  }

  awaitResult() {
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
    if (this.hasActionTarget && this.actionTarget.dataset.sessionId) {
      this.awaitingResult = false;
      this.follow(this.actionTarget.dataset);
      return;
    }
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
    this.running = false;
    this.events?.close();
    clearTimeout(this.timer);
    if (!this.element.isConnected) return;
    if (this.hasActionTarget) {
      this.progressTarget.hidden = true;
      this.hintTarget.hidden = false;
    }
    this.statusTarget.textContent = message;
  }

  finish(message) {
    this.stopWatching(message);
    this.awaitingResult = false;
    if (!this.element.isConnected) return;
    if (this.hasButtonTarget) this.buttonTarget.disabled = false;
  }
}
