import { Controller } from '../stimulus/stimulus.js';
import { connectionChatFor } from './connection-return.js';
import { viewerFetch } from './api-module.js';

export default class extends Controller {
  static values = { artifactId: String, returnUrl: String, requestId: String };
  static targets = ['provider', 'fields', 'createForm', 'createError', 'feedback', 'destination', 'destinationHost', 'group', 'noMatches', 'chat', 'cancel', 'createWarning', 'createWarningText', 'confirmButton'];

  connect() { this.lifetime = new AbortController(); }

  disconnect() {
    this.lifetime.abort();
    this.clearCreateWarning();
  }

  // Only carry the current suggestion through setup and approval. Leaving
  // through the normal directory links deliberately ends this handoff.
  get handoff() {
    return new URL(window.location.href).searchParams.get('handoff') || undefined;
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
    link.querySelector('span').textContent = 'Continue conversation';
  }

  cancelTargetConnected(link) {
    if (this.returnToChat(link)) link.textContent = 'Back to chat';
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
    const response = await viewerFetch(path, { ...options, signal });
    const data = response.status === 204 ? null : await response.json().catch(() => null);
    // Disconnect can also happen after fetch resolves, during JSON parsing.
    signal.throwIfAborted();
    if (!response.ok) {
      const error = new Error(data?.error || 'The change could not be saved.');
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
    document.body.dispatchEvent(new CustomEvent('exhibit:connections-changed', { bubbles: true }));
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
        this.createErrorTarget.textContent = data.name.trim() ? 'Choose a shorter account name.' : 'Enter an account name.';
        return;
      }
      const vendorWindow = data.recipe === 'vendor' ? window.open('about:blank', '_blank') : null;
      if (vendorWindow) vendorWindow.opener = null;
      try {
        if (data.recipe === 'github') {
          const result = await this.request('/api/connections/oauth/github/begin', {
            method: 'POST',
            body: JSON.stringify({ name: data.name, artifact_id: this.artifactIdValue,
              handoff: this.handoff, request_id: this.requestIdValue || undefined }),
          });
          window.location.assign(result.url);
          return;
        }
        if (data.recipe === 'vendor') {
          if (!vendorWindow) throw new Error('Allow popups to connect this provider, then try again.');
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
    this.createWarningTextTarget.textContent = 'This looks like a ' + (details.credential || 'credential') +
      ', which normally goes to ' + expected + '. Saving it here sends it to ' + destination + ' instead.';
    this.confirmButtonTarget.textContent = 'Send to ' + destination + ' anyway';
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

  reconnect(event) {
    this.action(event, async () => {
      const { connectionId, connectionKind, provider, connectionName } = event.currentTarget.dataset;
      const context = { artifact_id: this.artifactIdValue, connection_id: connectionId };
      if (connectionKind === 'oauth') {
        const result = await this.request('/api/connections/oauth/github/begin', {
          method: 'POST', body: JSON.stringify({ ...context, name: connectionName, handoff: this.handoff }),
        });
        window.location.assign(result.url);
      } else if (connectionKind === 'vendor') {
        const popup = window.open('about:blank', '_blank');
        if (!popup) throw new Error('Allow popups to reconnect this account, then try again.');
        popup.opener = null;
        try {
          const result = await this.connectVendor({ name: connectionName, vendor_provider: provider, connection_id: connectionId }, popup);
          this.setupFinished(result.connection.id);
        } catch (error) { popup.close(); throw error; }
      }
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
      if (!window.confirm('Disconnect ' + connectionName + '? Artifacts using this account will lose access. Saved results will remain.')) return;
      await this.request('/api/connections/' + encodeURIComponent(connectionId), { method: 'DELETE' });
      this.changed('Account disconnected. Saved results remain.');
    });
  }

  grant(event) {
    this.action(event, async () => {
      const data = new FormData(event.currentTarget);
      const connectionId = data.get('connection');
      // The server validates the reviewed sites and the account together.
      // A deferred site approval must never recreate an unlinked account.
      const grant = { connection_id: connectionId };
      if (data.get('approve_origins') === 'on') grant.approve_origins = data.getAll('origin');
      if (data.has('linked')) grant.linked_only = true;
      if (this.requestIdValue) grant.request_id = this.requestIdValue;
      await this.request(this.artifactPath('/connections'), { method: 'POST', body: JSON.stringify(grant) });
      window.location.replace(this.accountURL(connectionId).href);
    });
  }

  ungrant(event) {
    this.action(event, async () => {
      const { connectionId } = event.currentTarget.dataset;
      await this.request(this.artifactPath('/connections/' + encodeURIComponent(connectionId)), { method: 'DELETE' });
      if (new URL(window.location.href).searchParams.get('connection') === connectionId) {
        // Leaving the focused review also restores the directory's header
        // and its link back to the artifact.
        window.location.replace(this.returnUrlValue);
        return;
      }
      this.changed('Account unlinked. Your saved results remain.');
    });
  }

  clearData(event) {
    this.action(event, async () => {
      if (!window.confirm('Permanently clear saved data for this artifact? If you own it, this also clears data in saved versions; otherwise, it clears your saved data. This cannot be undone. Account and network permissions stay unchanged. Open pages may still hold copies.')) return;
      await this.request(this.artifactPath('/connection-data'), { method: 'DELETE' });
      this.changed('Saved data cleared.');
    });
  }

  saveRelay(event) {
    this.action(event, async () => {
      const data = new FormData(event.currentTarget);
      await this.request(this.artifactPath('/relay-grant'), { method: 'PUT', body: JSON.stringify({ allowed: data.get('allowed') === 'on' }) });
      this.changed('Relay permissions saved.');
    });
  }

  schedule(event) {
    this.action(event, async () => {
      const data = Object.fromEntries(new FormData(event.currentTarget));
      data.interval_hours = Number(data.interval_hours);
      await this.request(this.artifactPath('/relay-schedules'), { method: 'POST', body: JSON.stringify(data) });
      this.changed('Refresh scheduled. The artifact can be closed.');
    });
  }

  deleteSchedule(event) {
    this.action(event, async () => {
      await this.request(this.artifactPath('/relay-schedules/' + encodeURIComponent(event.currentTarget.dataset.scheduleId)), { method: 'DELETE' });
      this.changed('Scheduled refresh removed.');
    });
  }

  dismissRequest(event) {
    this.action(event, async () => {
      await this.request(this.artifactPath('/connection-requests/' + encodeURIComponent(event.currentTarget.dataset.requestId)), { method: 'DELETE' });
      this.changed('Request dismissed.');
    });
  }

  async connectVendor(data, popup) {
    const { signal } = this.lifetime;
    const result = await this.request('/api/connections/vendor/begin', {
      method: 'POST',
      body: JSON.stringify({ provider: data.vendor_provider, artifact_id: this.artifactIdValue,
        connection_id: data.connection_id, request_id: this.requestIdValue || undefined }),
    });
    popup.location.replace(result.url);
    this.feedbackTarget.textContent = 'Sign in using the new window. This page will update automatically.';
    const deadline = Date.now() + 10 * 60 * 1000;
    while (Date.now() < deadline) {
      signal.throwIfAborted();
      const response = await this.request('/api/connections/vendor/complete', { method: 'POST', body: JSON.stringify({ session_id: result.session_id, name: data.name }) });
      if (response.status === 'connected') { popup.close(); return response; }
      if (popup.closed) throw new Error('The provider window was closed before connecting. Try again when ready.');
      await new Promise(resolve => setTimeout(resolve, 2000));
    }
    throw new Error('The connection session expired. Start again to reconnect.');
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
