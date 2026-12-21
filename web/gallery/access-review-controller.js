import { Controller } from '../stimulus/stimulus.js';
import { apiFetch, lostViewer } from './api-module.js';
import { visibleSuggestion } from './connection-requests.js';
import { eventScope } from './event-scope.js';
import { modalFor } from './modal.js';
import { msg } from './messages.js';
import { refreshPreview } from './preview-refresh.js';
import { checkPageSetup, removeReview, reviewActive } from './reviewed-access.js';

// Only the first review holds the frame. A running tool may have unsaved
// input, so a later permission change or source edit offers a fresh tab.
export default class extends Controller {
  static values = { id: String, setup: String, resume: Boolean };
  static targets = ['items', 'all', 'later', 'done', 'error', 'status', 'latest', 'notice', 'update', 'refresh'];

  connect() {
    this.events = eventScope();
    this.frame = this.element.querySelector('#live-artifact-frame');
    this.dialog = this.element.querySelector('#access-review');
    this.path = '/api/artifacts/' + encodeURIComponent(this.idValue) + '/setup';
    this.events.on(document, 'exhibit:setup-changed', () => this.check());
    this.events.on(window, 'pagehide', () => this.suspend());
    this.events.on(window, 'pageshow', event => { if (event.persisted) this.resume(); });
    this.events.on(document, 'visibilitychange', () => {
      if (document.visibilityState === 'visible') this.resume();
      else this.suspend();
    });
    if (!this.dialog) return;
    this.button = this.element.querySelector('#review-access-open');
    this.suggestions = this.dialog.hasAttribute('data-suggestions');
    const connectionsChanged = () => {
      this.connectionsVersion = {};
      this.check();
    };
    this.events.on(document.body, 'exhibit:connections-changed', connectionsChanged);
    this.events.on(document.body, 'exhibit:connection-requested', connectionsChanged);
    this.events.on(document, 'connections:refused', () => this.forgetReview());
    // Native close is non-bubbling. Recheck after any competing prompt,
    // including one that opened while the foreground check was in flight.
    this.events.on(document, 'close', () => {
      if (this.waiting) this.resume();
    }, true);
    this.modal = modalFor(this.dialog);
    this.events.on(this.dialog, 'modal:before-close', event => this.beforeClose(event));
    this.events.on(this.dialog, 'modal:closed', () => this.finish());
    this.events.on(document, 'prerenderingchange', () => this.present());
    if (!this.held) {
      // Linking the final suggestion can leave nothing to reopen.
      this.clearReviewURL();
      this.latestTarget.target = '_blank';
      this.latestTarget.rel = 'noopener noreferrer';
    }
    this.present();
  }

  disconnect() {
    this.events.disconnect();
    this.events = null;
    this.request?.abort();
  }

  // An account can change in another tab. Keep even an open dialog out of
  // view until a fresh check returns for this visit to the foreground.
  suspend() {
    this.waiting = false;
    this.visit = null;
    if (this.dialog?.open) {
      this.dialog.inert = true;
      this.dialog.style.display = 'none';
    }
  }

  resume() {
    this.waiting = false;
    if (this.held && !this.dialog.open) this.present();
    else this.check({ returning: true });
  }

  get held() { return Boolean(this.frame.dataset.reviewSrc); }
  get content() { return this.itemsTarget.firstElementChild; }
  get revision() { return this.dialog?.querySelector('[data-revision]')?.dataset.revision; }
  get rows() { return [...this.content.querySelectorAll('[data-kind]')]; }
  get headers() { return { 'X-Exhibit-State-Channel': this.frame.dataset.artifactChannel }; }

  canPresent() {
    if (reviewActive(this.dialog) || this.stale || document.prerendering || document.visibilityState !== 'visible') return false;
    this.waiting = !this.held && !!document.querySelector('dialog[open]');
    return !this.waiting;
  }

  newRequests() {
    // A live conversation can cover an Exhibit suggestion, including one
    // on a manifest row. It cannot answer a new manifest decision.
    const shown = new Set();
    if (!this.held) {
      for (const row of document.querySelectorAll('#agent-connection-requests [data-connection-request]')) {
        if (visibleSuggestion(row.querySelector('h3'))) shown.add(row.dataset.connectionRequest);
      }
    }
    return new Set(this.rows
      .filter(row => row.hasAttribute('data-new') || (row.dataset.unseenRequest && !shown.has(row.dataset.unseenRequest)))
      .map(row => row.dataset.key));
  }

  async present(returning = false) {
    if ((!this.held && !returning) || !this.canPresent()) return;
    // A background tab may still hold the requests another tab answered.
    // Check before opening, then recheck visibility before recording seen.
    if (!await this.check({ opening: true }) || !this.canPresent()) return;
    this.original = this.held && this.resumeValue ? null : this.newRequests();
    if (!this.rows.length || this.original?.size === 0) {
      if (this.held) this.finish();
      return;
    }
    if (returning) this.doneTarget.textContent = this.doneTarget.dataset.doneLabel;
    this.show();
    // Only a foreground dialog counts as seen. Remember that even if the
    // tab is closed without answering. This grants no permissions.
    if (this.dialog.open && this.content.querySelector('[data-new]')) {
      this.modal.run(() => this.save('seen', ''));
    }
  }

  async open() {
    const dialog = this.dialog;
    if (reviewActive(dialog)) return;
    // Give the owner's click priority over first-use prompts while we
    // verify the viewer. Keep the review private until the check returns.
    dialog.dataset.opening = 'true';
    try {
      if (!await this.check({ opening: true }) || document.querySelector('dialog[open]') || !this.rows.length) return;
      this.original = null;
      this.doneTarget.textContent = this.doneTarget.dataset.doneLabel;
      this.show();
    } finally {
      delete dialog.dataset.opening;
      // No modal:closed event will release queued site reports in this case.
      if (!dialog.open && dialog.isConnected) dialog.dispatchEvent(new Event('exhibit:review-cancelled'));
    }
  }

  show() {
    this.arrange();
    this.modal.show(document.getElementById('pip-more'));
  }

  showAll() {
    this.original = null;
    this.arrange();
    this.dialog.querySelector('h3')?.focus();
  }

  updateSuggestions(pending) {
    this.suggestions = Boolean(pending);
    if (this.button) this.button.hidden = !pending && !this.dialog.querySelector('[data-kind]:not([data-connection-request])');
  }

  dismissed() {
    this.updateSuggestions(this.content.querySelector('[data-connection-request]'));
    this.arrange();
    const next = this.rows.find(row => !row.hidden);
    if (!next) this.modal.close();
    else next.querySelector('h3')?.focus();
  }

  arrange() {
    let hidden = false;
    for (const row of this.rows) {
      row.hidden = Boolean(this.original && !this.original.has(row.dataset.key));
      hidden ||= row.hidden;
    }
    this.allTarget.hidden = !hidden;
    const pending = this.content.querySelector('[data-unanswered]:not([hidden]), [data-connection-request]:not([hidden])');
    this.laterTarget.hidden = this.changed || !pending || (!this.held && !this.original);
    this.doneTarget.hidden = !this.laterTarget.hidden;
  }

  account(event) {
    const link = event.target.closest('[data-kind="connection"] a');
    if (!link) return;
    if (this.modal.pending || this.stale) { event.preventDefault(); return; }
    if (link.closest('[data-connection-request]')) {
      const url = new URL(link.href);
      url.searchParams.set('handoff', 'review');
      link.href = url.href;
    }
    // Back from sign-in must reopen this same review. A working frame
    // stays in place if the person started setup from the menu.
    if (this.held) {
      history.replaceState(history.state, '', this.reviewURL());
    } else {
      link.target = '_blank';
      link.rel = 'noopener noreferrer';
    }
  }

  reviewURL() {
    const url = new URL(location.href);
    url.searchParams.set('review_access', this.setupValue || 'connections');
    return url.href;
  }

  clearReviewURL() {
    const url = new URL(location.href);
    if (url.searchParams.has('review_access')) {
      url.searchParams.delete('review_access');
      history.replaceState(history.state, '', url);
    }
    return url;
  }

  // Removing a review must never run its normal close handler. That would
  // record a deferral or start the artifact in the previous owner's page.
  forgetReview({ offline = false } = {}) {
    if (this.denied) return;
    this.denied = true;
    this.request?.abort();
    this.request = null;
    const resume = this.held && this.dialog.open && this.reviewURL();
    removeReview(this.frame, this.dialog);
    this.element.querySelector('#agent-connection-requests')?.remove();
    this.button?.remove();
    const reopen = () => {
      if (resume && resume !== location.href) location.replace(resume);
      else location.reload();
    };
    if (this.held && !offline) { reopen(); return; }
    if (!this.dialog) return;

    // Never reload in a loop during an outage. Keep a running frame in
    // place and let its owner reopen the review in a fresh tab.
    this.offerUpdate(false);
    this.updateTarget.textContent = msg('accessReview.unverified');
    const link = this.noticeTarget.querySelector('a');
    link.textContent = link.dataset.retryLabel;
    if (this.held) {
      this.noticeTarget.querySelector('button').hidden = true;
      this.events.on(link, 'click', event => { event.preventDefault(); reopen(); });
    } else if (offline) {
      link.href = this.reviewURL();
    }
  }

  async choose(event) {
    const button = event.currentTarget;
    const key = button.closest('[data-key]').dataset.key;
    if (this.stale || this.modal.pending) return;
    await this.modal.run(() => this.save(button.dataset.decision, key));
    if (this.events && !this.denied && this.dialog.open) {
      this.rows.find(row => row.dataset.key === key)?.querySelector('h3')?.focus({ preventScroll: true });
    }
  }

  async beforeClose(event) {
    if (this.dialog.inert || this.denied) { event.preventDefault(); return; }
    if (this.stale || this.failed || !this.content.querySelector('[data-unanswered]:not([hidden])')) return;
    event.preventDefault();
    const saved = await this.modal.run(() => this.save('defer', ''));
    if (this.events && saved) this.modal.close();
  }

  async save(decision, item) {
    const connections = this.connectionsVersion;
    const request = this.request = new AbortController();
    const timer = setTimeout(() => request.abort(), 15000);
    try {
      const response = await apiFetch(this.path, {
        method: 'PUT', headers: this.headers, signal: request.signal, redirect: 'manual',
        body: JSON.stringify({ decision, item, revision: this.revision }),
      });
      if (!this.events || request !== this.request) return false;
      if (lostViewer(response)) { this.forgetReview(); return false; }
      if ([409, 204].includes(response.status)) { this.outdated(decision === 'seen'); return false; }
      if (!response.ok || !response.headers.get('Content-Type')?.startsWith('text/html')) throw new Error();
      const text = await response.text();
      if (!this.events || request !== this.request) return false;
      if (this.stale || !this.replaceItems(text)) return false;
      this.changed ||= decision === 'allow' || decision === 'decline';
      this.granted ||= decision === 'allow';
      this.failed = false;
      this.errorTarget.hidden = true;
      if (decision !== 'seen') this.statusTarget.textContent = msg('accessReview.saved');
      this.arrange();
      return true;
    } catch {
      if (this.events && this.request === request && !this.stale) {
        this.failed = true;
        this.errorTarget.hidden = false;
        this.errorTarget.querySelector('span').textContent = msg('accessReview.failed');
      }
      return false;
    } finally {
      clearTimeout(timer);
      if (this.request === request) {
        this.request = null;
        // A tab switch or a concurrent dismissal needs a fresh account
        // list. Keep the saved consent revision and never replay the write.
        if (this.events && (this.dialog?.inert || connections !== this.connectionsVersion)) {
          await this.check({ opening: this.dialog.open });
        }
      }
    }
  }

  async finish() {
    if (this.denied) return;
    if (!this.held) {
      if (this.granted) this.offerUpdate(true);
      return;
    }
    const url = this.clearReviewURL();
    // The site's CSP, connection policy, and host bridges must all see
    // the same grants. No code or user input exists in this frame yet.
    if (this.granted || this.stale) { location.replace(url); return; }
    // A tab can remain in the background longer than a render token lives.
    // Renew it even on Not now. Never replay a document that already ran.
    const result = await refreshPreview(this.frame, this.idValue,
      () => this.events && this.held && !this.dialog.open && !this.stale && !this.denied);
    if (!this.events || this.denied || this.dialog.open || result === 'requested' || result === 'ignored') return;
    if (this.held) location.replace(url);
    else this.offerUpdate(false);
  }

  // Saves may advance consent. A read may only refresh presentation for
  // the same version of the artifact and the same access decisions.
  replaceItems(text, expectedRevision) {
    const fragment = new DOMParser().parseFromString(text, 'text/html');
    const root = fragment.body.firstElementChild;
    if (!root?.matches('[data-setup-id][data-revision]')) {
      this.forgetReview();
      return false;
    }
    if (!checkPageSetup(this.frame, root.dataset.setupId) || (expectedRevision && root.dataset.revision !== expectedRevision)) {
      this.outdated();
      return false;
    }
    window.htmx.swap({ sourceElement: this.dialog, target: this.itemsTarget, text, swap: 'innerHTML settle:0' });
    this.updateSuggestions(root.querySelector('[data-connection-request], [data-unseen-request]'));
    return true;
  }

  async check({ opening = false, returning = false, retry = true } = {}) {
    if (!this.frame || this.denied || document.visibilityState !== 'visible') return false;
    const presenting = opening || this.dialog?.inert;
    if (presenting && this.request) return false; // save() resumes the check.
    const refreshAccounts = presenting && (this.suggestions || !!this.dialog?.querySelector('[data-kind="connection"] a'));
    const contentType = refreshAccounts ? 'text/html' : 'application/json';
    const revision = this.revision;
    const connections = this.connectionsVersion;
    const events = this.events;
    const visit = this.visit ??= {};
    // Every refusal in this visit matters. Only the latest presentation
    // can reveal the dialog or replace the list of saved accounts.
    if (presenting) visit.presentation = {};
    const { presentation } = visit;
    const active = () => events && events === this.events && visit === this.visit && !this.denied;
    const latest = () => active() && presentation === visit.presentation;
    try {
      const response = await apiFetch(refreshAccounts ? this.path : this.path + '?check=1', {
        headers: this.headers, signal: AbortSignal.timeout(5000), redirect: 'manual',
      });
      if (!active()) return false;
      if (lostViewer(response) || (response.ok && response.status !== 204 &&
          !response.headers.get('Content-Type')?.startsWith(contentType))) {
        this.forgetReview();
        return false;
      }
      if (!response.ok) throw new Error();
      const current = response.status === 204 ? null : await (refreshAccounts ? response.text() : response.json());
      if (latest()) {
        // A dismissal can finish after the server rendered these rows.
        // Drop stale status checks. For an open or a return to the
        // foreground, fetch the remaining services again.
        if (connections !== this.connectionsVersion) {
          return (presenting || returning) && this.check({ opening, returning, retry });
        }
        // A decision may change the revision, never the setup ID. An edit
        // that replaces the setup wins even while a save is in flight.
        const unchanged = !this.request && revision === this.revision;
        if (refreshAccounts && current !== null) {
          if (unchanged && this.replaceItems(current, revision) && this.dialog.open) {
            if (this.original) for (const key of this.newRequests()) this.original.add(key);
            this.arrange();
          }
        } else if (!checkPageSetup(this.frame, current?.id) || (unchanged && revision && current?.revision !== revision)) {
          this.outdated();
        } else if (this.dialog && unchanged) {
          this.updateSuggestions(current?.suggestions);
          // A tab may have started with only an AI or site declaration.
          // Fetch any newly discovered accounts before choosing visible rows.
          if (presenting && current?.suggestions) return this.check({ opening, returning, retry });
          if (!current) {
            for (const row of this.rows) row.remove();
          } else if (returning && current.missed && !this.dialog.open) {
            return this.present(true);
          }
        }
      }
    } catch {
      // A failed check cannot identify the viewer. Retry a transient
      // read once before offering a way back without showing cached data.
      if (!presenting || !latest()) return false;
      if (retry) return this.check({ opening, returning, retry: false });
      this.forgetReview({ offline: true });
      return false;
    }
    if (!latest()) return false;
    if (this.dialog?.inert) {
      this.dialog.style.removeProperty('display');
      this.dialog.inert = false;
      if (this.content && !this.rows.some(row => !row.hidden)) this.modal.close();
    }
    return true;
  }

  outdated(recordingSeen = false) {
    this.stale = true;
    // A grant can change the host policy as well as the dialog. Only an
    // unstarted frame can safely reload. Keep explicit account returns.
    if (this.held && (!this.dialog.open || recordingSeen)) {
      location.reload();
      return;
    }
    if (this.dialog) {
      this.itemsTarget.inert = true;
      this.errorTarget.hidden = false;
    }
    if (!this.held) this.offerUpdate(false);
  }

  offerUpdate(permissions) {
    this.updateTarget.hidden = permissions;
    this.refreshTarget.hidden = !permissions;
    this.noticeTarget.hidden = false;
  }

  dismiss() { this.noticeTarget.hidden = true; }
}
