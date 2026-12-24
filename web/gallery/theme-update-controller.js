import { Controller } from '../stimulus/stimulus.js';
import { apiFetch, apiEventSource, artifactJobURLs } from './api-module.js';
import { hasEditorChanges } from './editor-session.js';
import { recoverFocus } from './focus-reveal.js';
import { msg } from './messages.js';
import { updateSettingsRow } from './settings-navigation-controller.js';

const SLOW_AFTER = 180000;
const MAX_RETRIES = 3;
const STABLE_AFTER = 60000;

export default class extends Controller {
  static targets = ['action', 'button', 'hint', 'progress', 'working', 'slow', 'leave', 'status', 'picker'];
  static values = { url: String };

  initialize() {
    // Names the run being followed, so late answers about another are dropped.
    this.run = 0;
    this.retries = 0;
  }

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
    if (this.interrupted) this.awaitResult();
    this.interrupted = false;
  }

  disconnect() {
    this.interrupted = this.running;
    this.release();
  }

  release() {
    this.run++;
    this.events?.close();
    clearTimeout(this.timer);
    clearTimeout(this.retryTimer);
  }

  editorChanged() {
    if (this.waitingForSave && !hasEditorChanges()) {
      this.waitingForSave = false;
      this.statusTarget.textContent = '';
    }
  }

  async start() {
    if (this.running || this.buttonTarget.disabled) return;
    const starter = this.buttonTarget;
    if (hasEditorChanges()) {
      this.waitingForSave = true;
      this.statusTarget.textContent = msg('themeUpdate.unsavedEdits');
      return;
    }
    this.waitingForSave = false;
    const run = this.begin();
    // The button disables itself for the run: focus goes to the
    // running status it leaves behind, never to <body>.
    if (this.hasProgressTarget) recoverFocus(this.progressTarget, null, starter);
    try {
      const response = await apiFetch(this.urlValue + '/themes/update', { method: 'POST' });
      const result = await response.json().catch(() => ({}));
      if (run !== this.run) return;
      // Another tab's job, or this one's if only the answer was lost, may be
      // running. Report the error once the server says none is.
      if (!response.ok) this.awaitResult(result.error || msg('agentJob.startFailed'));
      else this.watch(artifactJobURLs(result), result.sse_ticket);
    } catch {
      if (run === this.run) this.awaitResult(msg('agentJob.startFailed'));
    }
  }

  // Follow a job this page did not start. Its stream replays what was missed.
  async follow({ sessionId, streamId, elapsed }) {
    const run = this.begin({ accepted: true, elapsed: Number(elapsed) });
    try {
      const job = artifactJobURLs({ session_id: sessionId, stream_id: streamId });
      const response = await apiFetch(job.ticket, { method: 'POST' });
      if (run !== this.run) return;
      if (response.status === 404) {
        // It ended after the page was drawn. The saved document has the result.
        this.retry();
        return;
      }
      if (!response.ok) throw new Error(response.statusText);
      const { sse_ticket: ticket } = await response.json();
      if (run === this.run) this.watch(job, ticket);
    } catch {
      if (run === this.run) this.retry();
    }
  }

  begin({ accepted = false, elapsed = 0 } = {}) {
    this.release();
    this.running = true;
    this.accepted = accepted;
    this.failure = msg('themeUpdate.noSupport');
    this.slow = elapsed >= SLOW_AFTER;
    if (!this.slow) {
      this.timer = setTimeout(() => {
        this.slow = true;
        if (this.hasActionTarget) this.showProgress();
      }, SLOW_AFTER - elapsed);
    }
    this.statusTarget.textContent = '';
    this.showProgress();
    return this.run;
  }

  showProgress() {
    // The index row names the running job from the moment it starts,
    // on reconnect and on return alike.
    updateSettingsRow('presentation-panel', { value: msg('settingsNav.addingThemes') });
    this.buttonTarget.disabled = true;
    this.hintTarget.hidden = true;
    this.progressTarget.hidden = false;
    this.workingTarget.hidden = this.slow;
    this.slowTarget.hidden = !this.slow;
    // Leaving before the server accepts the job can still cancel it.
    this.leaveTarget.hidden = !this.accepted;
  }

  watch(job, ticket) {
    this.accepted = true;
    if (this.hasActionTarget) this.showProgress();
    let opened = Infinity;
    this.events = apiEventSource(job.events, ticket);
    this.events.onopen = () => { opened = Date.now(); };
    this.events.onmessage = ({ data }) => {
      const event = JSON.parse(data);
      if (event.type === 'agent_settled' || event.type === 'jigsmith_session_closed') {
        this.complete(job);
      } else if (event.type === 'jigsmith_guard_blocked') {
        this.complete(job, event.message || msg('themeUpdate.blocked'));
      }
    };
    this.events.onerror = () => {
      this.events.close();
      if (Date.now() - opened >= STABLE_AFTER) this.retries = 0;
      this.retry();
    };
  }

  // Another tab may have finished and closed the job, or the connection may
  // have dropped. The server knows which. Give up when it keeps failing, but
  // leave the button disabled: the agent may still be working.
  retry() {
    this.awaitingResult = false;
    if (this.retries === MAX_RETRIES) {
      this.stopWatching(msg('themeUpdate.lostContact'));
      return;
    }
    this.retryTimer = setTimeout(() => this.awaitResult(), 500 * 2 ** this.retries);
    this.retries++;
  }

  complete(job, failure) {
    this.events.close();
    clearTimeout(this.timer);
    apiFetch(job.close, { method: 'DELETE' }).catch(() => {});
    this.awaitResult(failure);
  }

  // Ask the server for the job's state. failure is what to report if there is
  // neither a running job nor theme support.
  awaitResult(failure = this.failure) {
    this.failure = failure;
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
    if (this.awaitingResult) this.retry();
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
      this.finish(this.failure);
    } else if (hasEditorChanges()) {
      this.finish(msg('themeUpdate.addedWithEdits'));
      document.body.dispatchEvent(new CustomEvent('jigsmith:artifact-saved'));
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
    document.body.dispatchEvent(new CustomEvent('jigsmith:source-changed'));
  }

  stopWatching(message) {
    this.release();
    this.running = false;
    this.awaitingResult = false;
    this.retries = 0;
    if (this.hasActionTarget) {
      this.progressTarget.hidden = true;
      this.hintTarget.hidden = false;
    }
    this.statusTarget.textContent = message;
  }

  finish(message) {
    this.stopWatching(message);
    if (this.hasActionTarget) this.buttonTarget.disabled = !('available' in this.actionTarget.dataset);
  }
}
