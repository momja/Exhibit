import { Controller } from '../stimulus/stimulus.js';
import { announceEditorIssue, announceEditorNotice, clearSaveIssue, editorChanged, editorSaveStatus, hasEditorChanges, lockEditorSave, registerEditorSection } from './editor-session.js';
import { recoverFocus } from './focus-reveal.js';
import { apiFetch } from './api-module.js';
import { updateSettingsRow } from './settings-navigation-controller.js';
import { msg } from './messages.js';

export default class extends Controller {
  static targets = ['summary', 'status', 'pending', 'access', 'retry', 'dropped'];

  connect() {
    // Every element listener lives for this connection only: aborting
    // on disconnect leaves a reconnect with exactly one set, and a
    // removed controller's late htmx events decide nothing.
    this.listenAbort = new AbortController();
    const listen = (type, fn) => this.element.addEventListener(type, fn, { signal: this.listenAbort.signal });
    listen('change', () => this.syncPending());
    // The dropped-choices notice belongs to its refresh: only a
    // genuinely different effective section withdraws it, and
    // navigation alone says whether this showing is one.
    this.onSectionShown = event => {
      const id = event.detail?.id || null;
      if (event.detail?.changed !== false) this.clearDroppedNotice();
      this.clearUnsavedEditsNotice();
      // The failed-refresh reason shows once (header or local).
      if (id && this.element.closest?.('section')?.id === id && this.refreshIssue &&
          this.hasStatusTarget && editorSaveStatus().issue === this.refreshIssue) {
        this.statusTarget.textContent = '';
      }
    };
    this.onEditorChanged = () => this.clearUnsavedEditsNotice();
    document.body.addEventListener('exhibit:editor-changed', this.onEditorChanged);
    document.body.addEventListener('exhibit:section-shown', this.onSectionShown);
    // Unapplied choices are unsaved work, but header Save must not
    // apply them silently: it opens this section instead.
    this.unregister = registerEditorSection('actions-panel', {
      idle: () => this.whenRefreshSettled(),
      isDirty: () => this.isDirty(),
      // Delegated to save() so a failed refresh can outrank the reminder.
      save: origin => this.save(origin),
      discard: () => this.discardChoices()
    });
    // Watch the swap itself: a refresh can remove the summary (and
    // pending choices' home) entirely, and replaces the focused
    // control, whose landing must be recovered.
    listen('htmx:before:swap', () => {
      const active = document.activeElement;
      if (active && this.element.contains(active)) this.starter = this.snapshotStarter(active);
    });
    listen('htmx:after:swap', () => {
      // A refresh that removes the summary entirely (the manifest is
      // gone) lands no summary to release the approval lock either.
      if (!this.hasSummaryTarget) this.releasePendingLock();
      this.unresolved = null;
      if (this.hasSummaryTarget || !this.pending?.size) return;
      // No summary and no controls are left for the pending choices
      // to land on: they are dropped, said so once.
      this.pending.clear();
      this.serverChoices = this.domChoices();
      this.applyPending();
      this.announceDropped();
    });
    // Only a successful policy response may replace these controls:
    // a failed response never swaps, and the finally handler
    // releases the freeze and offers a re-read-only Retry.
    listen('htmx:after:request', event => {
      const ctx = event.detail?.ctx;
      if ((ctx?.response?.status ?? 0) >= 400 && !ctx?.hx?.refresh) {
        event.preventDefault();
        const record = this.refreshFor(ctx);
        if (record) record.failed = true;
      }
    });
    listen('htmx:error', () => {
      const record = this.refreshFor(null);
      if (record) record.failed = true;
    });
    listen('htmx:before:request', event => {
      let record = this.refresh;
      if (!record || record.started) record = this.startRefresh(record?.context ?? null);
      record.started = true;
      const abort = event.detail?.ctx?.request?.abort;
      if (abort) {
        record.abort = abort;
        (this.refreshAborts ??= new Map()).set(abort, record);
      }
    });
    listen('htmx:finally:request', event => {
      const ctx = event.detail?.ctx;
      const record = this.refreshFor(ctx);
      if (!record) return;
      const failed = record.failed || String(ctx?.status || '').startsWith('error:') || (ctx?.response?.status ?? 0) >= 400;
      if (failed && !ctx?.hx?.refresh) this.failRefresh(record);
      else this.finishRefresh(record);
    });
  }

  disconnect() {
    this.listenAbort?.abort();
    if (this.onSectionShown) document.body.removeEventListener('exhibit:section-shown', this.onSectionShown);
    if (this.onEditorChanged) document.body.removeEventListener('exhibit:editor-changed', this.onEditorChanged);
    const record = this.refresh;
    if (record) {
      try { record.abort?.(); } catch { /* already gone */ }
      this.finishRefresh(record);
    }
    this.releasePendingLock();
    this.unregister?.();
  }

  // One owned refresh lifecycle: identity, abort handle, 10s timer,
  // promise and the approval freeze all belong to the current
  // record. A superseded record settles its waiters but can never
  // finish, fail or release the freeze of the current one.
  startRefresh(context = this.refreshContext) {
    const previous = this.refresh;
    let resolve;
    const promise = new Promise(r => { resolve = r; });
    const record = { promise, resolve, context, timer: null, abort: null, failed: false, started: false, settled: false };
    this.refresh = record;
    record.timer = setTimeout(() => this.failRefresh(record), 10000);
    if (previous) this.finishRefresh(previous);
    return record;
  }

  finishRefresh(record) {
    if (!record || record.settled) return;
    record.settled = true;
    clearTimeout(record.timer);
    if (record.abort) this.refreshAborts?.delete(record.abort);
    if (this.refresh === record) this.refresh = null;
    record.resolve();
  }

  failRefresh(record) {
    if (!record || record.settled || this.refresh !== record) return;
    try { record.abort?.(); } catch { /* the timeout path below still applies */ }
    this.finishRefresh(record);
    this.onRefreshFailed(record.context);
  }

  // The record an htmx event belongs to, by its request's abort
  // handle; a superseded record's events decide nothing. Events
  // naming no request belong to the current refresh.
  refreshFor(ctx) {
    const abort = ctx?.request?.abort;
    const record = abort ? this.refreshAborts?.get(abort) : undefined;
    if (record) return record.settled ? null : record;
    return this.refresh || this.startRefresh();
  }

  async whenRefreshSettled() {
    while (this.refresh) await this.refresh.promise;
  }

  clearUnsavedEditsNotice() {
    if (this.hasStatusTarget && this.statusTarget.textContent === msg('actionSettings.unsavedEdits') &&
        !hasEditorChanges('actions-panel')) {
      this.statusTarget.textContent = '';
    }
  }

  onRefreshFailed(context = this.refreshContext) {
    this.refreshContext = context;
    // Release the freeze, keep every last-known control, say so.
    this.releasePendingLock();
    const message = context === 'approved' ? msg('actionSettings.refreshFailedApproved')
      : context === 'paused' ? msg('actionSettings.refreshFailedPaused')
      : context === 'saved' ? msg('actionSettings.refreshFailedSaved')
      : msg('actionSettings.refreshFailed');
    // Remembered until a re-read lands (see save() below).
    this.refreshIssue = message;
    this.refreshDismiss?.();
    if (this.hasStatusTarget) this.statusTarget.textContent = message;
    // While Actions is hidden, the failure rides the header instead.
    const section = this.element.closest?.('section');
    const visible = !!section && typeof section.getClientRects === 'function' && section.getClientRects().length > 0;
    if (!visible) {
      this.refreshDismiss = announceEditorIssue({
        name: 'actions-refresh',
        message,
        area: 'actions-panel',
        focus: () => (this.hasRetryTarget && !this.retryTarget.hidden ? this.retryTarget
          : this.element.closest?.('section')?.querySelector('h2') || null),
      });
    }
    // The generation behind these controls is unknown until a re-read
    // lands: no submission may be made from the stale one, but the
    // checkboxes stay editable as pending choices.
    this.setApplyButtonsDisabled(true);
    if (this.hasRetryTarget) {
      this.retryTarget.hidden = false;
      // A running shared Save owns focus and lands on Retry itself.
      if (!editorSaveStatus().saving) {
        recoverFocus(this.retryTarget, null, this.starter?.el || this.retryTarget, this.hasStatusTarget ? this.statusTarget : null);
      }
    }
  }

  // The starter record: the pressed button, else whoever had focus.
  snapshotStarter(el) {
    return el ? { el, action: el.dataset?.action || null, name: el.name || null, value: el.value ?? null } : null;
  }

  retryRefresh(event) {
    // Retry stays visible until the refresh lands (focus).
    this.starter = this.snapshotStarter(event?.currentTarget || document.activeElement);
    this.refreshDismiss?.();
    this.startRefresh();
    document.body.dispatchEvent(new CustomEvent('exhibit:action-policy-changed'));
  }

  // An accepted submission is already true on the server: stop
  // saying the old state at once, refresh or not.
  showAcceptedStatus(status) {
    const word = status === 'approved' ? msg('settingsNav.approved') : msg('settingsNav.paused');
    if (this.hasSummaryTarget) {
      this.summaryTarget.dataset.actionStatus = status;
      this.summaryTarget.textContent = word;
    }
    updateSettingsRow('actions-panel', { value: word, attention: false });
    if (status === 'approved') {
      const applyButton = this.element.querySelector('[data-action="action-settings#save"]');
      if (applyButton) applyButton.textContent = msg('actionSettings.saveAccess');
    }
  }

  setApplyButtonsDisabled(disabled) {
    this.element.querySelectorAll('[data-action="action-settings#save"], [data-action="action-settings#pause"]')
      .forEach(button => { button.disabled = disabled; });
  }

  clearDroppedNotice() {
    if (this.hasDroppedTarget) { this.droppedTarget.textContent = ''; this.droppedTarget.hidden = true; }
    this.droppedDismiss?.();
  }

  // Three facts: the server's last choices, pending choices by
  // control (changed away from those), and an unresolved submission
  // ({ controls, suspend, accepted }) whose generation no re-read
  // has decided yet. An unaccepted submission is unsaved work even
  // with nothing ticked (a lost Pause); an accepted one is known
  // server state awaiting only its refresh.
  isDirty() {
    return (this.pending?.size ?? 0) > 0 || !!(this.unresolved && !this.unresolved.accepted);
  }

  // Lazy: a summary target can connect before connect() runs.
  pendingMap() {
    this.pending ??= new Map();
    this.serverChoices ??= new Map();
    return this.pending;
  }

  domChoices() {
    const choices = new Map();
    const modify = this.element.querySelector('input[name=modify]');
    if (modify) choices.set('modify', modify.checked);
    this.element.querySelectorAll('input[name=grant]').forEach(box => choices.set('grant:' + box.value, box.checked));
    return choices;
  }

  controlFor(key) {
    return key === 'modify'
      ? this.element.querySelector('input[name=modify]')
      : this.element.querySelector('input[name=grant][value="' + key.slice('grant:'.length) + '"]');
  }

  discardChoices() {
    this.pendingMap();
    for (const box of this.element.querySelectorAll('input[name=modify], input[name=grant]')) {
      const key = box.name === 'modify' ? 'modify' : 'grant:' + box.value;
      if (this.serverChoices.has(key)) box.checked = this.serverChoices.get(key);
    }
    this.pending.clear();
    if (this.hasStatusTarget && (this.statusTarget.textContent === this.staleNotice)) {
      this.statusTarget.textContent = '';
      this.staleNotice = null;
    }
    this.applyPending();
  }

  syncPending() {
    this.clearDroppedNotice();
    this.pendingMap();
    const unknown = this.unresolved && !this.unresolved.accepted ? this.unresolved.controls : null;
    const next = new Map();
    for (const [key, checked] of this.domChoices()) {
      if (unknown?.has(key) || checked !== this.serverChoices.get(key)) next.set(key, checked);
    }
    this.pending = next;
    // A fresh tick makes the previous confirmation (or the stale-
    // generation review message) stale: neither may sit over
    // choices that have changed since it was shown.
    if (this.hasStatusTarget && this.statusTarget.textContent &&
        (this.statusTarget.textContent === this.lastConfirmation || this.statusTarget.textContent === this.staleNotice)) {
      this.statusTarget.textContent = '';
      this.staleNotice = null;
    }
    this.applyPending();
  }

  announceDropped(text = msg('actionSettings.choicesDropped')) {
    // Beside the Actions heading, where the choice vanished — not at
    // the foot of the panel. The section itself is gone only when no
    // summary landed, and then the page-level message carries it.
    if (this.hasDroppedTarget) { this.droppedTarget.textContent = text; this.droppedTarget.hidden = false; return; }
    // The Actions section itself is gone, so nowhere inside it can
    // carry the notice: the page-level live message does, and focus
    // lands where the user actually is once navigation has fallen
    // back from the vanished section.
    this.droppedDismiss = announceEditorNotice(text, () => {
      // Navigation has already fallen back from the vanished section:
      // wide it shows the source heading, narrow the index, whose
      // source row is the landing. No breakpoint knowledge here.
      const shown = document.body?.dataset?.currentSettingsSection;
      if (shown && shown !== 'actions-panel') return document.getElementById(shown)?.querySelector('h2');
      return document.querySelector?.('[data-settings-row="source-panel"]');
    });
  }

  releasePendingLock() {
    this.pendingUnlock?.();
    this.pendingUnlock = null;
  }

  applyPending() {
    const pending = (this.pending?.size ?? 0) > 0;
    if (this.hasPendingTarget) this.pendingTarget.hidden = !pending;
    const row = document.querySelector('[data-settings-row="actions-panel"]');
    if (row) row.dataset.pending = this.isDirty() ? '1' : '0';
    // The same editorChanged path as every other section runs: it is
    // what lets the session drop a kept header report when this
    // section goes clean, instead of reviving it on the next tick.
    editorChanged();
  }

  // Each new summary carrier arrives with the source and approval
  // generation for its own set of controls after an htmx swap.
  summaryTargetConnected(summary) {
    const starter = this.starter;
    this.starter = null;
    // A successful policy response: any refresh-failure offer is
    // spent, the generation is known again, and a fresh summary
    // supersedes an older dropped notice.
    const refreshIssueMessage = this.refreshIssue;
    this.refreshContext = null;
    this.refreshIssue = null;
    this.unresolved = null;
    this.finishRefresh(this.refresh);
    this.refreshDismiss?.();
    this.refreshDismiss = null;
    clearSaveIssue('actions-refresh');
    // The same failure may be filed under this section's name when a
    // shared Save reported it: a landed re-read spends either filing.
    if (refreshIssueMessage && editorSaveStatus().issue === refreshIssueMessage) clearSaveIssue('actions-panel');
    if (this.hasRetryTarget) this.retryTarget.hidden = true;
    this.clearDroppedNotice();
    this.pendingMap();
    // What the server just rendered is the base for every control.
    // Each pending entry is then reapplied to its own control: the
    // server holding the wanted value settles the entry, and a
    // control this refresh no longer offers drops it with the
    // notice below. Untouched controls simply show the server —
    // this assignment IS the reconciliation for a lost submission
    // (landed, not landed, or a third value), with no branch on the
    // outcome and nothing carried across controls.
    this.serverChoices = this.domChoices();
    const dropped = [];
    for (const [key, wanted] of [...this.pending]) {
      const control = this.controlFor(key);
      if (!control) {
        this.pending.delete(key);
        dropped.push(key);
        continue;
      }
      if (this.serverChoices.get(key) === wanted) this.pending.delete(key);
      else control.checked = wanted;
    }
    this.applyPending();
    if (this.staleNotice && this.hasStatusTarget) this.statusTarget.textContent = this.staleNotice;
    if (summary.dataset.approval) {
      document.body.dispatchEvent(new CustomEvent('exhibit:protected-data', { detail: { protected: true } }));
    }
    if (dropped.length) {
      this.announceDropped(dropped.every(key => key !== 'modify')
        ? msg('actionSettings.grantGone') : msg('actionSettings.choicesDropped'));
      // Focus may have vanished with the choice: land on the heading.
      if (!this.confirmation && (!document.activeElement || document.activeElement === document.body)) {
        const heading = this.element.closest('section')?.querySelector('h2');
        if (heading) recoverFocus(heading, heading, starter?.el || heading);
      }
    }
    // The policy refresh has landed: whatever held the page lock for
    // it (a first approval) can let go now, before focus is recovered.
    this.releasePendingLock();
    if (this.confirmation) {
      this.lastConfirmation = this.confirmation;
      if (this.hasStatusTarget && !dropped.length) this.statusTarget.textContent = this.confirmation;
      // Land on the apply button beside its confirmation together.
      if (document.body.dataset.currentSettingsSection === 'actions-panel') {
        const heading = this.element.closest('section')?.querySelector('h2');
        const applyButton = this.element.querySelector('[data-action="action-settings#save"], [data-action="action-settings#pause"]');
        recoverFocus(applyButton || heading, heading, starter?.el, this.hasStatusTarget ? this.statusTarget : null);
      }
      this.confirmation = '';
    } else if (starter && (!document.activeElement || document.activeElement === document.body)) {
      // The swap removed the focused control: land on its
      // replacement or the heading, never on <body>.
      const heading = this.element.closest('section')?.querySelector('h2');
      let replacement = null;
      if (starter.action && starter.action !== 'action-settings#retryRefresh') {
        replacement = this.element.querySelector(`[data-action="${starter.action}"]`);
      } else if (starter.name) {
        replacement = [...this.element.querySelectorAll('input')].find(input =>
          input.name === starter.name && String(input.value) === String(starter.value));
      }
      recoverFocus(replacement || heading, heading, starter.el);
    }
  }

  async save(event) {
    // Own-button refusal: applying access while other edits are
    // unsaved would judge them against the wrong generation.
    if (!event?.shared && hasEditorChanges('actions-panel')) {
      this.statusTarget.textContent = msg('actionSettings.unsavedEdits');
      return;
    }
    // The session waited on idle() first: a refresh that landed the
    // wanted choices leaves nothing to report (D10), and a failed
    // refresh outranks the pending reminder.
    if (event?.shared && !this.isDirty()) return true;
    if (event?.shared && this.refreshIssue) {
      if (this.hasStatusTarget) this.statusTarget.textContent = '';
      return {
        message: this.refreshIssue,
        standalone: true,
        focus: () => (this.hasRetryTarget && !this.retryTarget.hidden ? this.retryTarget
          : this.element.closest?.('section')?.querySelector('h2') || null),
      };
    }
    if (event?.shared) {
      return {
        pending: true,
        message: msg('editorSession.applyActions'),
        focus: () => this.element.closest('section')?.querySelector('h2') || null,
      };
    }
    return this.update(false, event?.currentTarget);
  }

  pause(event) {
    return this.update(true, event?.currentTarget);
  }

  async update(suspend, pressedButton) {
    // Claimed synchronously, before the refresh wait below: a second
    // press (Save, or Save then Pause) during that wait is ignored.
    if (this.submitting) return;
    this.submitting = true;
    try { return await this.submit(suspend, pressedButton); }
    finally { this.submitting = false; }
  }

  async submit(suspend, pressedButton) {
    // Never submit against a generation a refresh still in flight
    // is about to replace: wait for it (bounded), then read the
    // settled controls. A failed refresh holds the submission.
    await this.whenRefreshSettled();
    if (this.refreshIssue) {
      if (this.hasStatusTarget) this.statusTarget.textContent = this.refreshIssue;
      return;
    }
    if (!this.hasSummaryTarget) return;
    const panel = this.element;
    const summary = this.summaryTarget;
    // Freeze until the following refresh lands: saved data must not
    // stay editable underneath an approval about to protect it.
    this.releasePendingLock();
    this.pendingUnlock = lockEditorSave({ freeze: msg('actionSettings.applying') });
    // The press that started this submission owns its focus recovery.
    this.starter = this.snapshotStarter(pressedButton ?? document.activeElement);
    this.pendingMap();
    const submittedPending = new Set(this.pending.keys());
    const clicked = panel.querySelector(suspend ? '[data-action="action-settings#pause"]' : '[data-action="action-settings#save"]');
    const { artifact, source, approval } = summary.dataset;
    const buttons = panel.querySelectorAll('button');
    buttons.forEach(button => { button.disabled = true; });
    // The whole access fieldset locks with the buttons: a tick made while
    // the PUT is in flight is not in the submitted choices and must not be
    // silently cleared by the success path below.
    if (this.hasAccessTarget) this.accessTarget.disabled = true;
    const submitted = this.domChoices();
    const wasStatus = summary.dataset.actionStatus;
    let failed = false;
    let lost = false;
    this.statusTarget.textContent = msg('actionSettings.applying');
    try {
      const response = await apiFetch('/api/artifacts/' + encodeURIComponent(artifact) + '/actions/approval', {
        method: 'PUT',
        body: JSON.stringify({
          source_revision: source, approval, suspend,
          modify: !!submitted.get('modify'),
          grants: [...submitted].filter(([key, checked]) => key.startsWith('grant:') && checked).map(([key]) => key.slice('grant:'.length))
        })
      });
      if (!summary.isConnected) return;
      if (!response.ok) {
        failed = true;
        const result = await response.json().catch(() => ({}));
        if (!summary.isConnected) return;
        if (response.status === 409) {
          // Stale generation: another writer changed these choices.
          // Refresh to show the latest with pending entries
          // reapplied, and say so; nothing more is submitted until
          // the owner presses again.
          this.unresolved = { controls: new Set(submittedPending), suspend, accepted: false };
          this.staleNotice = msg('actionSettings.accessChangedElsewhere');
          this.statusTarget.textContent = this.staleNotice;
          this.startRefresh();
          document.body.dispatchEvent(new CustomEvent('exhibit:action-policy-changed'));
        } else if (response.status >= 500) {
          // A 5xx may have committed: unresolved exactly like a lost
          // answer, never a definite refusal the page then calls clean.
          lost = true;
          this.unresolved = { controls: new Set(submittedPending), suspend, accepted: false };
          this.statusTarget.textContent = msg('actionSettings.unconfirmed');
        } else {
          this.statusTarget.textContent = response.status === 401
            ? msg('editorSession.signedOut')
            : result.error || msg('actionSettings.saveFailed');
        }

        return;
      }
      this.unresolved = { controls: new Set(submittedPending), suspend, accepted: true };
      if (suspend) {
        // Pausing applies no choices: pending entries stay pending
        // against the unchanged base across the refresh.
      } else {
        // The submitted choices are the server's now: settled
        // pending entries clear, and a later edit compares against
        // them, so an untick after a failed refresh stays unsaved.
        this.serverChoices = new Map(submitted);
        this.pending.clear();
        // Anything that changed while the PUT was away (the fieldset
        // locks in the browser, but the model is the same) is
        // pending against the submitted base, never cleared by it.
        this.syncPending();
      }
      this.confirmation = suspend ? msg('actionSettings.paused')
        : wasStatus === 'approved' ? msg('actionSettings.accessSaved') : msg('actionSettings.approved');
      this.lastConfirmation = this.confirmation;
      this.statusTarget.textContent = this.confirmation;
      this.showAcceptedStatus(suspend ? 'paused' : 'approved');
      this.applyPending();
      // A successful approval protects saved data at once, before any
      // refresh: the server has applied it whatever the re-read does.
      if (!suspend) document.body.dispatchEvent(new CustomEvent('exhibit:protected-data', { detail: { protected: true } }));
      this.startRefresh(suspend ? 'paused' : wasStatus === 'approved' ? 'saved' : 'approved');
      document.body.dispatchEvent(new CustomEvent('exhibit:action-policy-changed'));
    } catch {
      if (!summary.isConnected) return;
      failed = true;
      lost = true;
      // The answer never arrived: unresolved until a re-read decides
      // (for a Pause too, though it ticked no controls).
      this.unresolved = { controls: new Set(submittedPending), suspend, accepted: false };
      this.statusTarget.textContent = msg('actionSettings.unconfirmed');
    } finally {
      // A refusal changes nothing on the server: controls come back.
      // An accepted or lost submission leaves the generation unknown,
      // so the apply buttons stay disabled until a re-read lands; the
      // checkboxes are editable again either way.
      buttons.forEach(button => { button.disabled = false; });
      if (this.unresolved) this.setApplyButtonsDisabled(true);
      if (this.hasAccessTarget) this.accessTarget.disabled = false;
      if (!this.refresh) {
        // No refresh is coming to release the freeze (a refusal, a
        // lost answer); an accepted or stale submission's refresh
        // releases it when it lands or fails.
        this.releasePendingLock();
      }
      if (failed && summary.isConnected) {
        if (lost) {
          // The answer was lost: the submission may have landed. Offer
          // the same re-read Retry as a failed refresh — never a re-PUT.
          if (this.hasRetryTarget) {
            this.retryTarget.hidden = false;
            recoverFocus(this.retryTarget, null, this.starter?.el || clicked, this.hasStatusTarget ? this.statusTarget : null);
          }
        } else {
          // The apply button was disabled for the flight, dropping focus
          // to <body>: on refusal put it back on the button that failed
          // (with its message), for the starter alone.
          recoverFocus(clicked, panel.closest?.('section')?.querySelector?.('h2'), this.starter?.el || clicked,
            this.hasStatusTarget ? this.statusTarget : null);
        }
      }
    }
  }
}
