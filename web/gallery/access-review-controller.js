import { Controller } from '../stimulus/stimulus.js';
import { apiFetch } from './api-module.js';
import { eventScope } from './event-scope.js';
import { modalFor } from './modal.js';
import { msg } from './messages.js';
import { refreshPreview } from './preview-refresh.js';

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
    this.events.on(window, 'pageshow', event => { if (event.persisted) this.check(); });
    this.events.on(document, 'visibilitychange', () => {
      if (document.visibilityState === 'visible') {
        if (this.held && !this.dialog.open) this.present();
        else this.check();
      }
    });
    if (!this.dialog) return;
    this.modal = modalFor(this.dialog);
    this.events.on(this.dialog, 'modal:before-close', event => this.beforeClose(event));
    this.events.on(this.dialog, 'modal:closed', () => this.finish());
    this.events.on(document, 'prerenderingchange', () => this.present());
    if (!this.held) {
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

  get held() { return Boolean(this.frame.dataset.reviewSrc); }
  get content() { return this.itemsTarget.firstElementChild; }
  get rows() { return [...this.content.querySelectorAll('[data-kind]')]; }
  get headers() { return { 'X-Exhibit-State-Channel': this.frame.dataset.artifactChannel }; }

  get canPresent() {
    return this.held && !this.dialog.open && !this.stale && !document.prerendering && document.visibilityState === 'visible';
  }

  async present() {
    if (!this.canPresent) return;
    // A background tab may still hold the requests another tab answered.
    // Check before opening, then recheck visibility before recording seen.
    const events = this.events;
    await this.check();
    if (events !== this.events || !this.canPresent) return;
    this.original = this.resumeValue ? null : new Set(this.rows.filter(row => row.hasAttribute('data-new')).map(row => row.dataset.key));
    this.show();
    // Only a foreground dialog counts as seen. Remember that even if the
    // tab is closed without answering. This grants no permissions.
    if (this.dialog.open && this.content.querySelector('[data-new]')) {
      this.modal.run(() => this.save('seen', ''));
    }
  }

  open() {
    this.original = null;
    this.doneTarget.textContent = this.doneTarget.dataset.doneLabel;
    this.show();
    this.check();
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

  arrange() {
    let hidden = false;
    for (const row of this.rows) {
      row.hidden = Boolean(this.original && !this.original.has(row.dataset.key));
      hidden ||= row.hidden;
    }
    this.allTarget.hidden = !hidden;
    this.laterTarget.hidden = Boolean(this.changed || !this.held || !this.content.querySelector('[data-unanswered]'));
    this.doneTarget.hidden = !this.laterTarget.hidden;
  }

  account(event) {
    if (this.modal.pending || this.stale) { event.preventDefault(); return; }
    // Back from sign-in must reopen this same review. A working frame
    // stays in place if the person started setup from the menu.
    if (this.held) {
      const url = new URL(location.href);
      url.searchParams.set('review_access', this.setupValue);
      history.replaceState(history.state, '', url);
    } else {
      event.currentTarget.target = '_blank';
      event.currentTarget.rel = 'noopener noreferrer';
    }
  }

  async choose(event) {
    const button = event.currentTarget;
    const key = button.closest('[data-key]').dataset.key;
    if (this.stale || this.modal.pending) return;
    await this.modal.run(() => this.save(button.dataset.decision, key));
    if (this.events && this.dialog.open) {
      this.rows.find(row => row.dataset.key === key)?.querySelector('h3')?.focus({ preventScroll: true });
    }
  }

  async beforeClose(event) {
    if (this.stale || this.failed || !this.content.querySelector('[data-unanswered]')) return;
    event.preventDefault();
    const saved = await this.modal.run(() => this.save('defer', ''));
    if (this.events && saved) this.modal.close();
  }

  async save(decision, item) {
    const request = this.request = new AbortController();
    const timer = setTimeout(() => request.abort(), 15000);
    try {
      const response = await apiFetch(this.path, {
        method: 'PUT', headers: this.headers, signal: request.signal,
        body: JSON.stringify({ decision, item, revision: this.content.dataset.revision }),
      });
      if (!this.events || request !== this.request) return false;
      if ([409, 204].includes(response.status)) { this.outdated(decision === 'seen'); return false; }
      if ([403, 404].includes(response.status)) { this.outdated(); return false; }
      if (!response.ok || !response.headers.get('Content-Type')?.startsWith('text/html')) throw new Error();
      const text = await response.text();
      if (!this.events || request !== this.request) return false;
      window.htmx.swap({ sourceElement: this.dialog, target: this.itemsTarget, text, swap: 'innerHTML settle:0' });
      if (this.content.dataset.setupId !== this.setupValue) { this.outdated(); return false; }
      this.changed ||= decision === 'allow' || decision === 'decline';
      this.granted ||= decision === 'allow';
      this.failed = false;
      this.errorTarget.hidden = true;
      if (decision !== 'seen') this.statusTarget.textContent = msg('accessReview.saved');
      this.arrange();
      return true;
    } catch {
      if (this.events && this.request === request) {
        this.failed = true;
        this.errorTarget.hidden = false;
        this.errorTarget.querySelector('span').textContent = msg('accessReview.failed');
      }
      return false;
    } finally {
      clearTimeout(timer);
      if (this.request === request) this.request = null;
    }
  }

  async finish() {
    if (!this.held) {
      if (this.granted) this.offerUpdate(true);
      return;
    }
    const url = new URL(location.href);
    url.searchParams.delete('review_access');
    history.replaceState(history.state, '', url);
    // The site's CSP, connection policy, and host bridges must all see
    // the same grants. No code or user input exists in this frame yet.
    if (this.granted || this.stale) { location.replace(url); return; }
    // A tab can remain in the background longer than a render token lives.
    // Renew it even on Not now. Never replay a document that already ran.
    const result = await refreshPreview(this.frame, this.idValue,
      () => this.events && this.held && !this.dialog.open && !this.stale);
    if (!this.events || this.dialog.open || result === 'requested' || result === 'ignored') return;
    if (this.held) location.replace(url);
    else this.offerUpdate(false);
  }

  async check() {
    if (!this.frame || this.stale || this.request || document.visibilityState !== 'visible') return;
    const revision = this.dialog?.querySelector('[data-revision]')?.dataset.revision;
    const events = this.events;
    try {
      const response = await apiFetch(this.path + '?check=1', { headers: this.headers, signal: AbortSignal.timeout(5000) });
      if (!response.ok) return;
      const current = response.status === 204 ? null : await response.json();
      if (!events || events !== this.events || this.request ||
          revision !== this.dialog?.querySelector('[data-revision]')?.dataset.revision) return;
      if ((current?.id || '') !== this.setupValue || (revision && current?.revision !== revision)) this.outdated();
    } catch { /* An offline check grants nothing. Writes always revalidate. */ }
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
