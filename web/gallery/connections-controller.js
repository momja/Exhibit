import { Controller } from '../stimulus/stimulus.js';
import { connectionRequests, requestFormFetch } from './connection-requests.js';
import { connectionChatFor } from './connection-return.js';
import { viewerFetch } from './api-module.js';
import { msg } from './messages.js';
import { modalFor } from './modal.js';

export default class extends Controller {
  static values = {
    artifactId: String, returnUrl: String, requestId: String,
    reviewId: String, reviewProvider: String, reviewRevision: String, reviewUrl: String,
  };
  static targets = ['requestList', 'suggestion', 'provider', 'fields', 'createForm', 'createError', 'feedback', 'destination', 'destinationHost', 'group', 'noMatches', 'chat', 'cancel', 'createWarning', 'createWarningText', 'confirmButton'];

  connect() {
    this.lifetime = new AbortController();
    // Repairing a linked account can resolve its suggestion before
    // sign-in returns. Its review still belongs to the artifact owner.
    this.formFetch = this.requestIdValue || this.reviewUrlValue
      ? requestFormFetch(this.element, this.artifactIdValue, this.requestIdValue, this.lifetime)
      : null;
    // The first Modify response may still be in flight when the tab hides.
    if (this.hasRequestListTarget) this.watchRequests();
  }

  disconnect() {
    this.lifetime.abort();
    this.observer?.disconnect();
    this.observer = null;
    this.clearCreateWarning();
  }

  watchRequests() {
    if (this.observer) return this.observer;
    const panel = this.element.querySelector('#connection-workspace, #agent-connection-requests');
    this.observer = connectionRequests(this.artifactIdValue, panel, () => {
      // Retire the swap target itself. A directory response rendered
      // before this refusal could otherwise restore the private rows.
      this.lifetime.abort();
      this.observer?.disconnect();
      panel?.remove();
      this.feedbackTarget.textContent = msg('accessReview.unverified');
      this.dispatch('refused');
    });
    return this.observer;
  }

  suggestionTargetConnected(heading) { this.watchRequests().observe(heading); }
  suggestionTargetDisconnected(heading) { this.observer?.unobserve(heading); }

  // Only carry the current suggestion through setup and approval. Leaving
  // through the normal directory links deliberately ends this handoff.
  get handoff() {
    if (this.reviewIdValue) return undefined;
    return new URL(window.location.href).searchParams.get('handoff') || undefined;
  }

  get review() {
    if (!this.reviewIdValue) return undefined;
    return { id: this.reviewIdValue, provider: this.reviewProviderValue, revision: this.reviewRevisionValue };
  }

  get signInContext() {
    return {
      artifact_id: this.artifactIdValue, review: this.review,
      request_id: this.requestIdValue || undefined,
    };
  }

  accountURL(id) {
    const destination = new URL(this.returnUrlValue, window.location.href);
    destination.searchParams.set('connection', id);
    if (this.handoff) destination.searchParams.set('handoff', this.handoff);
    return destination;
  }

  providerTargetConnected() { this.providerChanged(); }

  chatTargetConnected(link) {
    if (!this.returnToChat(link)) return;
    link.querySelector('i').classList.replace('ph-sparkle', 'ph-chat-circle');
    link.querySelector('span').textContent = msg('connections.continueConversation');
  }

  cancelTargetConnected(link) {
    if (this.returnToChat(link)) link.textContent = msg('connections.backToChat');
  }

  returnToChat(link) {
    const provider = link.dataset.provider.replace(/^vendor:/, '');
    const handoff = this.handoff;
    const session = connectionChatFor(this.artifactIdValue, provider, handoff);
    if (!session) return false;
    link.href = '/artifacts/' + encodeURIComponent(this.artifactIdValue) + '?' + new URLSearchParams({ saved_session: session, handoff });
    return true;
  }

  filter(event) {
    const query = event.currentTarget.value.trim().toLowerCase();
    for (const group of this.groupTargets) {
      const rows = [...group.querySelectorAll('[data-search]')];
      for (const row of rows) row.hidden = !row.dataset.search.toLowerCase().includes(query);
      group.hidden = rows.every(row => row.hidden);
    }
    this.noMatchesTarget.hidden = this.groupTargets.some(group => !group.hidden);
  }

  providerChanged() {
    const provider = this.providerTarget.value.split(':')[0];
    for (const section of this.fieldsTargets) {
      const active = section.dataset.recipes.split(' ').includes(provider);
      section.hidden = !active;
      for (const input of section.querySelectorAll('input,select,textarea,button')) input.disabled = !active;
    }
    this.basicURLChanged();
  }

  basicURLChanged() {
    if (this.providerTarget.value !== 'basic') { this.destinationChanged(); return; }
    const fields = this.createFormTarget.elements;
    const usingURL = fields.access_url.value !== '';
    for (const name of ['origin', 'username', 'password']) fields[name].disabled = usingURL;
    this.destinationChanged();
  }

  // Name the destination in the form itself, before the credential is pasted.
  // The credential is only ever sent to one host, and a person deciding whether
  // to trust this setup should see which host that is without submitting.
  // Read the recipe that is active now: a Basic access_url keeps its value when
  // the person switches to another recipe, but that field is disabled and is
  // not part of what the next submit sends.
  destinationChanged() {
    if (!this.hasDestinationTarget) return;
    const fields = this.createFormTarget.elements;
    const recipe = this.providerTarget.value.split(':')[0];
    let raw = '';
    if (recipe === 'basic') raw = fields.access_url?.value || fields.origin?.value || '';
    else if (recipe === 'api-key' || recipe === 'bearer') raw = fields.origin?.value || '';
    const host = hostOf(raw);
    this.destinationTarget.hidden = host === '';
    this.destinationHostTarget.textContent = host;
  }

  // A warning is about the values that were submitted. Once any field changes,
  // those values are no longer on screen, so the old confirmation cannot stand:
  // hide it and make the person submit the form again.
  formEdited() {
    this.formRevision = (this.formRevision || 0) + 1;
    this.clearCreateWarning();
  }

  async request(path, options = {}) {
    const { signal } = this.lifetime;
    const send = this.formFetch || this.observer?.fetch || viewerFetch;
    const response = await send(path, { ...options, signal });
    const data = response.status === 204 ? null : await response.json().catch(() => null);
    // Disconnect can also happen after fetch resolves, during JSON parsing.
    signal.throwIfAborted();
    if (!response.ok) {
      const error = new Error(data?.error || msg('connections.saveFailed'));
      // Answerable refusals carry a code and the details the copy needs; the
      // callers that care read them, everything else sees the message alone.
      if (data && typeof data === 'object') Object.assign(error, { code: data.code, details: data });
      throw error;
    }
    return data;
  }

  changed(message) {
    this.feedbackTarget.textContent = message;
    this.feedbackTarget.classList.remove('is-error');
    document.body.dispatchEvent(new CustomEvent('jigsmith:connections-changed', { bubbles: true }));
  }

  async action(event, work) {
    event.preventDefault();
    const trigger = event.submitter || event.currentTarget;
    if (trigger.disabled) return;
    const { signal } = this.lifetime;
    trigger.disabled = true;
    try { await work(); }
    catch (error) {
      if (signal.aborted) return;
      this.feedbackTarget.textContent = error.message;
      this.feedbackTarget.classList.add('is-error');
      this.feedbackTarget.scrollIntoView({ block: 'nearest' });
    }
    finally { trigger.disabled = false; }
  }

  async create(event) {
    await this.action(event, async () => {
      this.clearCreateWarning();
      const revision = this.formRevision || 0;
      this.createErrorTarget.textContent = '';
      const data = Object.fromEntries(new FormData(this.createFormTarget));
      const [recipe, vendorProvider] = data.recipe.split(':');
      data.recipe = recipe;
      data.vendor_provider = vendorProvider;
      data.artifact_id = this.artifactIdValue;
      for (const field of ['daily_limit', 'cache_minutes']) {
        if (field in data) data[field] = Number(data[field] || 0);
      }
      if (!data.name.trim() || new TextEncoder().encode(data.name.trim()).length > 100) {
        this.createErrorTarget.textContent = data.name.trim() ? msg('connections.nameTooLong') : msg('connections.nameMissing');
        return;
      }
      const vendorWindow = data.recipe === 'vendor' ? window.open('about:blank', '_blank') : null;
      if (vendorWindow) vendorWindow.opener = null;
      try {
        if (data.recipe === 'github') {
          await this.beginGitHub(data.name);
          return;
        }
        if (data.recipe === 'vendor') {
          if (!vendorWindow) throw new Error(msg('connections.popupConnect'));
          const result = await this.connectVendor(data, vendorWindow);
          this.setupFinished(result.connection.id);
        } else {
          await this.saveNative(data, { revision });
        }
      } catch (error) {
        vendorWindow?.close();
        if (error.name === 'AbortError' || !this.hasCreateErrorTarget) throw error;
        this.feedbackTarget.textContent = '';
        this.createErrorTarget.textContent = error.message;
      }
    });
  }

  // The destination warning is a decision, not a failure: saving the same form
  // again with the person's confirmation is the only way past it.
  async saveNative(data, { confirmed = false, revision = this.formRevision || 0 } = {}) {
    try {
      const connection = await this.request('/api/connections', { method: 'POST', body: JSON.stringify(confirmed ? { ...data, confirm_origin_mismatch: true } : data) });
      this.setupFinished(connection.id);
    } catch (error) {
      if (error.code !== 'credential_origin_mismatch' || confirmed) throw error;
      // The answer describes the form as it was at submit time. If the person
      // edited it while the request was in flight, that warning is obsolete.
      if (revision !== (this.formRevision || 0)) return;
      this.pendingCreate = { data, revision };
      this.showCreateWarning(error.details);
    }
  }

  showCreateWarning(details) {
    const destination = hostOf(details.origin) || details.origin;
    const expected = hostOf(details.expected_origin) || details.expected_origin;
    this.createWarningTextTarget.textContent = msg('connections.warning', {
      credential: details.credential || msg('connections.credentialFallback'),
      expected,
      destination,
    });
    this.confirmButtonTarget.textContent = msg('connections.sendAnyway', { destination });
    this.createWarningTarget.hidden = false;
    this.createWarningTarget.scrollIntoView({ block: 'nearest' });
  }

  clearCreateWarning() {
    if (this.hasCreateWarningTarget) this.createWarningTarget.hidden = true;
    this.pendingCreate = null;
  }

  confirmCreate(event) {
    this.action(event, async () => {
      const pending = this.pendingCreate;
      this.clearCreateWarning();
      if (pending) await this.saveNative(pending.data, { confirmed: true, revision: pending.revision });
    });
  }

  async beginGitHub(name, connectionID) {
    const result = await this.request('/api/connections/oauth/github/begin', {
      method: 'POST',
      body: JSON.stringify({ ...this.signInContext, name, connection_id: connectionID, handoff: this.handoff }),
    });
    window.location.assign(result.url);
  }

  reconnect(event) {
    this.action(event, async () => {
      const { connectionId, connectionKind, provider, connectionName } = event.currentTarget.dataset;
      if (connectionKind === 'oauth') {
        await this.beginGitHub(connectionName, connectionId);
      } else if (connectionKind === 'vendor') {
        const popup = window.open('about:blank', '_blank');
        if (!popup) throw new Error(msg('connections.popupReconnect'));
        popup.opener = null;
        try {
          const result = await this.connectVendor({ name: connectionName, vendor_provider: provider, connection_id: connectionId }, popup);
          window.location.assign(result.return_url);
        } catch (error) { popup.close(); throw error; }
      }
    });
  }

  replace(event) {
    return this.action(event, async () => {
      const trigger = event.currentTarget;
      const { replacement, connectionId, confirm } = trigger.dataset;
      const accepted = confirm === 'true';
      const result = await this.request('/api/connections/' + encodeURIComponent(connectionId) + '/reconnect', {
        method: 'POST', body: JSON.stringify({ replacement, confirm: accepted }),
      });
      window.location.replace(accepted ? result.return_url : trigger.href);
    });
  }

  repair(event) {
    this.action(event, async () => {
      const form = event.currentTarget;
      const id = form.dataset.connectionId;
      const credentials = Object.fromEntries(new FormData(form));
      const connection = await this.request('/api/connections/' + encodeURIComponent(id) + '/reconnect', {
        method: 'POST', body: JSON.stringify(credentials),
      });
      form.reset();
      this.setupFinished(connection.id);
    });
  }

  setupFinished(connectionId) {
    const destination = this.accountURL(connectionId);
    if (this.requestIdValue) destination.searchParams.set('request', this.requestIdValue);
    destination.searchParams.set('connected', '1');
    destination.hash = this.artifactIdValue ? 'connection-access' : '';
    window.location.assign(destination.href);
  }

  revoke(event) {
    this.action(event, async () => {
      const { connectionId, connectionName } = event.currentTarget.dataset;
      if (!window.confirm(msg('connections.disconnectConfirm', { name: connectionName }))) return;
      await this.request('/api/connections/' + encodeURIComponent(connectionId), { method: 'DELETE' });
      this.changed(msg('connections.disconnected'));
    });
  }

  askRemove(event) {
    const trigger = event.currentTarget;
    const dialog = document.getElementById(trigger.getAttribute('aria-controls'));
    dialog.querySelector('.modal-error').textContent = '';
    modalFor(dialog).show(trigger);
  }

  async removeUnavailable(event) {
    const button = event.currentTarget;
    const dialog = button.closest('dialog');
    const modal = modalFor(dialog);
    if (!dialog.open || modal.pending) return;
    const { signal } = this.lifetime;
    const { connectionId } = button.dataset;
    const issue = dialog.querySelector('.modal-error');
    issue.textContent = '';
    try {
      await modal.run(() => this.request('/api/connections/' + encodeURIComponent(connectionId) + '/remove-unavailable', {
        method: 'POST', body: JSON.stringify({ confirm_local_removal: true }),
      }));
    } catch (error) {
      if (!signal.aborted) issue.textContent = error.message;
      return;
    }
    if (signal.aborted) return;
    modal.close();
    this.refreshDirectory(connectionId, msg('connections.removed'));
  }

  grant(event) {
    this.action(event, async () => {
      const data = new FormData(event.currentTarget);
      const connectionId = data.get('connection');
      // The server validates the reviewed sites and the account together.
      // A deferred site approval must never recreate an unlinked account.
      const grant = { connection_id: connectionId, review: this.review };
      if (data.get('approve_origins') === 'on') grant.approve_origins = data.getAll('origin');
      if (data.has('linked')) grant.linked_only = true;
      if (this.requestIdValue) grant.request_id = this.requestIdValue;
      await this.request(this.artifactPath('/connections'), { method: 'POST', body: JSON.stringify(grant) });
      window.location.replace(this.reviewUrlValue || this.accountURL(connectionId).href);
    });
  }

  ungrant(event) {
    this.action(event, async () => {
      const { connectionId } = event.currentTarget.dataset;
      await this.request(this.artifactPath('/connections/' + encodeURIComponent(connectionId)), { method: 'DELETE' });
      this.refreshDirectory(connectionId, msg('connections.unlinked'));
    });
  }

  refreshDirectory(connectionId, message) {
    const query = new URL(window.location.href).searchParams;
    if (query.get('connection') === connectionId || query.get('reconnect') === connectionId) {
      // Leaving review or recovery also restores the directory's header
      // and its link back to the artifact.
      window.location.replace(this.returnUrlValue);
      return;
    }
    this.changed(message);
  }

  clearData(event) {
    this.action(event, async () => {
      if (!window.confirm(msg('connections.clearDataConfirm'))) return;
      await this.request(this.artifactPath('/connection-data'), { method: 'DELETE' });
      this.changed(msg('connections.dataCleared'));
    });
  }

  saveRelay(event) {
    this.action(event, async () => {
      const data = new FormData(event.currentTarget);
      await this.request(this.artifactPath('/relay-grant'), { method: 'PUT', body: JSON.stringify({ allowed: data.get('allowed') === 'on' }) });
      this.changed(msg('connections.relaySaved'));
    });
  }

  schedule(event) {
    this.action(event, async () => {
      const data = Object.fromEntries(new FormData(event.currentTarget));
      data.interval_hours = Number(data.interval_hours);
      await this.request(this.artifactPath('/relay-schedules'), { method: 'POST', body: JSON.stringify(data) });
      this.changed(msg('connections.refreshScheduled'));
    });
  }

  deleteSchedule(event) {
    this.action(event, async () => {
      await this.request(this.artifactPath('/relay-schedules/' + encodeURIComponent(event.currentTarget.dataset.scheduleId)), { method: 'DELETE' });
      this.changed(msg('connections.refreshRemoved'));
    });
  }

  dismissRequest(event) {
    this.action(event, async () => {
      const id = event.currentTarget.closest('[data-connection-request]').dataset.connectionRequest;
      if (!await this.watchRequests().dismiss(id, this.lifetime.signal)) return;
      // Modify and Review access can both be mounted when the delete
      // finishes. Reconcile the exact request in every current list.
      for (const row of document.querySelectorAll(`[data-connection-request="${CSS.escape(id)}"]`)) {
        const list = row.parentElement;
        row.remove();
        this.dispatch('dismissed', { target: list });
        if (!list.childElementCount) list.remove();
      }
      this.changed(msg('connections.requestDismissed'));
      // Remove only this confirmation. A later action may already have
      // replaced its text node with another message or an error.
      const confirmation = this.feedbackTarget.firstChild;
      setTimeout(() => confirmation?.remove(), 2500);
    });
  }

  async connectVendor(data, popup) {
    const { signal } = this.lifetime;
    const result = await this.request('/api/connections/vendor/begin', {
      method: 'POST',
      body: JSON.stringify({ ...this.signInContext, provider: data.vendor_provider, connection_id: data.connection_id,
        handoff: data.connection_id ? this.handoff : undefined }),
    });
    popup.location.replace(result.url);
    this.feedbackTarget.textContent = msg('connections.consentPending');
    const deadline = Date.now() + 10 * 60 * 1000;
    while (Date.now() < deadline) {
      signal.throwIfAborted();
      const response = await this.request('/api/connections/vendor/complete', { method: 'POST', body: JSON.stringify({ session_id: result.session_id, name: data.name }) });
      if (response.status === 'connected' || response.status === 'review_replacement') {
        popup.close();
        return response;
      }
      if (popup.closed) throw new Error(msg('connections.popupClosed'));
      await new Promise(resolve => setTimeout(resolve, 2000));
    }
    throw new Error(msg('connections.sessionExpired'));
  }

  artifactPath(suffix) { return '/api/artifacts/' + encodeURIComponent(this.artifactIdValue) + suffix; }
}

// hostOf is the host an origin or credential URL names, for display only. It
// never leaves the browser, and it strips any credentials a pasted Basic URL
// carries rather than echoing them into the page.
function hostOf(value) {
  try {
    return new URL(value).host.toLowerCase();
  } catch {
    return '';
  }
}
