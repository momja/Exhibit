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
    this.onSectionShown = event => {
      const id = event.detail?.id || null;
      // A drop announced while this section was hidden is kept until
      // the section opens, then moves beside the heading; leaving for
      // a genuinely different section spends it, unless a running Save
      // did the leaving: then it is there again on return.
      if (event.detail?.changed !== false) {
        if (this.droppedBeside && editorSaveStatus().saving) this.droppedBeside = false;
        else if (this.droppedBeside) this.clearDroppedNotice();
        else if (id === 'actions-panel' && this.droppedMessage) this.showDroppedBeside();
      }
      this.clearUnsavedEditsNotice();
      // The failed-refresh reason shows once (header or local): when
      // the header carries it, the local line steps aside.
      if (id && this.element.closest?.('section')?.id === id && this.refreshInHeader) {
        this.setStatus('');
      }
    };
    this.onEditorChanged = () => this.clearUnsavedEditsNotice();
    document.body.addEventListener('jigsmith:editor-changed', this.onEditorChanged);
    document.body.addEventListener('jigsmith:section-shown', this.onSectionShown);
    // Unapplied choices are unsaved work, but header Save must not
    // apply them silently: it opens this section instead.
    this.unregister = registerEditorSection('actions-panel', {
      idle: () => this.whenRefreshSettled(),
      isDirty: () => this.isDirty(),
      // Delegated to save() so a failed refresh can outrank the reminder.
      save: origin => this.save(origin),
      discard: () => this.discardChoices()
    });
    // A refresh can remove the summary and the focused control.
    listen('htmx:before:swap', () => {
      const active = document.activeElement;
      if (active && this.element.contains(active)) this.starter = this.snapshotStarter(active);
    });
    listen('htmx:after:swap', () => {
      if (!this.hasSummaryTarget) {
        this.releasePendingLock();
        this.clearRefreshReport();
      }
      this.unresolved = null;
      if (this.hasSummaryTarget || !this.pending?.size) return;
      this.pending.clear();
      this.serverChoices = this.domChoices();
      this.applyPending();
      this.announceDropped();
    });
    // Only a successful policy response may replace these controls.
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
    if (this.onSectionShown) document.body.removeEventListener('jigsmith:section-shown', this.onSectionShown);
    if (this.onEditorChanged) document.body.removeEventListener('jigsmith:editor-changed', this.onEditorChanged);
    const record = this.refresh;
    if (record) {
      try { record.abort?.(); } catch { /* already gone */ }
      this.finishRefresh(record);
    }
    this.releasePendingLock();
    this.unregister?.();
  }

  // One owned refresh lifecycle: identity, abort, timer, promise
  // and freeze belong to the current record alone.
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

  // The one owned status line: recorded with its kind, so later
  // decisions branch on the kind, never on rendered text.
  setStatus(message, kind = 'failed') {
    this.status = message ? { kind, message } : null;
    if (this.hasStatusTarget) this.statusTarget.textContent = message || '';
  }

  clearStatus(...kinds) {
    if (this.status && (!kinds.length || kinds.includes(this.status.kind))) this.setStatus('');
  }

  // Land focus after an operation settles: on the target, else the
  // section heading, only for the control that started the operation.
  landFocus(target, companion = null, headingFallback = true, starterEl) {
    const heading = headingFallback ? this.element.closest('section')?.querySelector('h2') : null;
    recoverFocus(target, heading, starterEl ?? this.starter?.el ?? target, companion);
  }

  clearUnsavedEditsNotice() {
    if (this.status?.kind === 'unsaved' && !hasEditorChanges('actions-panel')) this.setStatus('');
  }

  // A refresh report is spent by any successful refresh, empty or not.
  clearRefreshReport() {
    this.refreshIssue = null;
    this.refreshInHeader = false;
    this.refreshDismiss?.();
    this.refreshDismiss = null;
    clearSaveIssue('actions-refresh');
    if (this.status?.kind === 'refresh-failed') this.setStatus('');
  }

  onRefreshFailed(context = this.refreshContext) {
    this.refreshContext = context;
    this.releasePendingLock();
    // With no Actions section there is no Retry to offer, so a failed
    // refresh of the empty panel is not reported at all.
    if (!this.hasSummaryTarget) {
      this.clearRefreshReport();
      return;
    }
    // Retry is offered only where a Retry control exists; without one
    // (the disabled-section partial) the outcome is said plainly.
    const message = !this.hasRetryTarget
      ? (context === 'approved' ? msg('actionSettings.approved')
        : context === 'paused' ? msg('actionSettings.paused')
        : context === 'saved' ? msg('actionSettings.accessSaved')
        : msg('actionSettings.refreshFailedNoRetry'))
      : context === 'approved' ? msg('actionSettings.refreshFailedApproved')
      : context === 'paused' ? msg('actionSettings.refreshFailedPaused')
      : context === 'saved' ? msg('actionSettings.refreshFailedSaved')
      : msg('actionSettings.refreshFailed');
    // A confirmation showing when its own submission's refresh fails is
    // remembered: only that refresh's landing (see summaryTargetConnected)
    // may show it again. Any other refresh failing spends it.
    if (this.status?.kind === 'confirmation' && context && context === this.confirmationContext)
      this.refreshConfirmation = { message: this.status.message, status: this.confirmationStatus, context };
    this.refreshIssue = message;
    this.refreshInHeader = false;
    this.refreshDismiss?.();
    this.setStatus(message, 'refresh-failed');
    const section = this.element.closest?.('section');
    const visible = !!section && typeof section.getClientRects === 'function' && section.getClientRects().length > 0;
    if (!visible) {
      this.refreshInHeader = true;
      this.refreshDismiss = announceEditorIssue({
        name: 'actions-refresh',
        message,
        area: 'actions-panel',
        focus: () => (this.hasRetryTarget && !this.retryTarget.hidden ? this.retryTarget
          : this.element.closest?.('section')?.querySelector('h2') || null),
      });
    }
    // The generation is unknown until a re-read lands: no submission
    // from the stale one, but choices stay editable as pending.
    this.setApplyButtonsDisabled(true);
    if (this.hasRetryTarget) {
      this.retryTarget.hidden = false;
      if (!editorSaveStatus().saving) {
        this.landFocus(this.retryTarget, this.hasStatusTarget ? this.statusTarget : null, false);
      }
    }
  }

  snapshotStarter(el) {
    return el ? { el, action: el.dataset?.action || null, name: el.name || null, value: el.value ?? null } : null;
  }

  retryRefresh(event) {
    this.starter = this.snapshotStarter(event?.currentTarget || document.activeElement);
    this.refreshDismiss?.();
    this.startRefresh();
    document.body.dispatchEvent(new CustomEvent('jigsmith:action-policy-changed'));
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
    this.droppedDismiss = null;
    this.droppedMessage = null;
    this.droppedBeside = false;
  }

  showDroppedBeside() {
    if (this.hasDroppedTarget && this.droppedMessage) {
      this.droppedTarget.textContent = this.droppedMessage;
      this.droppedTarget.hidden = false;
    }
    this.droppedBeside = true;
    this.droppedDismiss?.();
    this.droppedDismiss = null;
  }

  // Three facts: server choices, pending by control, and any
  // unresolved submission (accepted or not) awaiting a re-read.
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
    this.clearStatus('stale');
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
    this.clearStatus('confirmation', 'stale');
    this.applyPending();
  }

  announceDropped(text = msg('actionSettings.choicesDropped')) {
    this.droppedMessage = text;
    // Beside the heading only where the owner can see it now (Actions
    // showing); while the section is hidden — at Source, or at the
    // phone index — the header carries it instead, and opening
    // Actions moves it beside the heading (onSectionShown).
    if (document.body?.dataset?.currentSettingsSection === 'actions-panel' && this.hasDroppedTarget) {
      this.showDroppedBeside();
      return;
    }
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
    // editorChanged lets the session drop a kept report when this
    // section goes clean, instead of reviving it on the next tick.
    editorChanged();
  }

  summaryTargetConnected(summary) {
    const starter = this.starter;
    this.starter = null;
    const previousSource = this.summarySource;
    this.summarySource = summary.dataset?.source;
    const codeChanged = previousSource !== undefined && previousSource !== this.summarySource;
    const refreshIssueMessage = this.refreshIssue;
    const refreshInHeader = this.refreshInHeader;
    const landedContext = this.refresh?.context ?? this.refreshContext;
    this.refreshContext = null;
    this.unresolved = null;
    this.finishRefresh(this.refresh);
    this.clearRefreshReport();
    // The same failure may be filed under this section's name when a
    // shared Save reported it (refreshInHeader): a landed re-read
    // spends either filing, by name, never by comparing its text.
    if (refreshIssueMessage && refreshInHeader) clearSaveIssue('actions-panel');
    // A confirmation belongs to the refresh of its own submission
    // only: another refresh landing, or one showing the opposite
    // state, must not resurrect it under the wrong summary.
    let confirmation = null;
    let confirmationStatus = null;
    if (this.status?.kind === 'confirmation' &&
        (this.confirmationContext === undefined || this.confirmationContext === landedContext)) {
      confirmation = this.status.message;
      confirmationStatus = this.confirmationStatus;
    } else if (this.refreshConfirmation && this.refreshConfirmation.context === landedContext) {
      confirmation = this.refreshConfirmation.message;
      confirmationStatus = this.refreshConfirmation.status;
    }
    if (confirmation && confirmationStatus && summary.dataset?.actionStatus &&
        summary.dataset.actionStatus !== confirmationStatus) confirmation = null;
    this.refreshConfirmation = null;
    if (this.hasRetryTarget) this.retryTarget.hidden = true;
    if (this.droppedBeside && !editorSaveStatus().saving) this.clearDroppedNotice();
    this.pendingMap();
    // The rendered controls are the base; each pending entry is
    // reapplied to its own control, settled or dropped with notice.
    this.serverChoices = this.domChoices();
    const dropped = [];
    const codeDropped = [];
    for (const [key, wanted] of [...this.pending]) {
      const control = this.controlFor(key);
      if (!control) {
        this.pending.delete(key);
        dropped.push(key);
        continue;
      }
      if (this.serverChoices.get(key) === wanted) this.pending.delete(key);
      // Changed code was never reviewed for these ticks: granting
      // choices drop, while a removal (narrowing) is safe to keep.
      else if (codeChanged && wanted === true) {
        this.pending.delete(key);
        dropped.push(key);
        codeDropped.push(key);
      }
      else control.checked = wanted;
    }
    this.applyPending();
    if (this.status?.kind === 'stale') {
      if (codeChanged) this.setStatus('');
      else this.setStatus(this.status.message, 'stale');
    }
    else if (this.status?.kind !== 'confirmation') this.status = null;
    if (summary.dataset.approval) {
      document.body.dispatchEvent(new CustomEvent('jigsmith:protected-data', { detail: { protected: true } }));
    }
    if (dropped.length) {
      this.announceDropped(codeDropped.length ? msg('actionSettings.codeChangedChoicesDropped')
        : dropped.every(key => key !== 'modify')
          ? msg('actionSettings.grantGone') : msg('actionSettings.choicesDropped'));
      // Focus may have vanished with the choice: land on the heading.
      if (!confirmation && (!document.activeElement || document.activeElement === document.body)) {
        const heading = this.element.closest('section')?.querySelector('h2');
        if (heading) this.landFocus(heading, null, true, starter?.el);
      }
    }
    this.releasePendingLock();
    if (confirmation) {
      if (!dropped.length) this.setStatus(confirmation, 'confirmation');
      if (document.body.dataset.currentSettingsSection === 'actions-panel') {
        const heading = this.element.closest('section')?.querySelector('h2');
        const applyButton = this.element.querySelector('[data-action="action-settings#save"], [data-action="action-settings#pause"]');
        this.landFocus(applyButton || heading, this.hasStatusTarget ? this.statusTarget : null, true, starter?.el);
      }
    } else if (starter && (!document.activeElement || document.activeElement === document.body)) {
      // The swap removed the focused control: land on its
      // replacement or the heading, never on <body>.
      let replacement = null;
      if (starter.action && starter.action !== 'action-settings#retryRefresh') {
        replacement = this.element.querySelector(`[data-action="${starter.action}"]`);
      } else if (starter.name) {
        replacement = [...this.element.querySelectorAll('input')].find(input =>
          input.name === starter.name && String(input.value) === String(starter.value));
      }
      this.landFocus(replacement || this.element.closest('section')?.querySelector('h2'), null, true, starter.el);
    }
  }

  async save(event) {
    if (!event?.shared && hasEditorChanges('actions-panel')) {
      this.setStatus(msg('actionSettings.unsavedEdits'), 'unsaved');
      return;
    }
    // The session waited on idle() first: a refresh that landed the
    // wanted choices leaves nothing to report (D10), and a failed
    // refresh outranks the pending reminder.
    if (event?.shared && !this.isDirty()) return true;
    if (event?.shared && this.refreshIssue) {
      this.setStatus('');
      this.refreshInHeader = true;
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
    // Claimed synchronously, before the refresh wait: a second
    // press during that wait is ignored.
    if (this.submitting) return;
    this.submitting = true;
    try { return await this.submit(suspend, pressedButton); }
    finally { this.submitting = false; }
  }

  async submit(suspend, pressedButton) {
    // Never submit against a generation a refresh still in flight
    // is about to replace: wait for it (bounded), then read the
    // settled controls. A failed refresh holds the submission.
    const reviewed = this.hasSummaryTarget ? { ...this.summaryTarget.dataset } : {};
    await this.whenRefreshSettled();
    if (this.refreshIssue) {
      this.setStatus(this.refreshIssue, 'refresh-failed');
      return;
    }
    if (!this.hasSummaryTarget) return;
    const panel = this.element;
    const summary = this.summaryTarget;
    const { artifact, source, approval } = summary.dataset;
    // An approval covers only what was on screen at the press. Pausing
    // narrows access, so it goes ahead against whatever is current.
    if (!suspend && (source !== reviewed.source || approval !== reviewed.approval)) {
      this.setStatus(msg('actionSettings.accessChangedElsewhere'), 'stale');
      return;
    }
    // Freeze until the following refresh lands: saved data must not
    // stay editable under an approval about to protect it.
    this.releasePendingLock();
    this.pendingUnlock = lockEditorSave({ freeze: msg('actionSettings.applying') });
    this.starter = this.snapshotStarter(pressedButton ?? document.activeElement);
    this.pendingMap();
    const submittedPending = new Set(this.pending.keys());
    const clicked = panel.querySelector(suspend ? '[data-action="action-settings#pause"]' : '[data-action="action-settings#save"]');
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
    this.setStatus(msg('actionSettings.applying'), 'applying');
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
          // Stale generation: refresh with pending entries reapplied;
          // nothing more is submitted until the owner presses again.
          this.unresolved = { controls: new Set(submittedPending), suspend, accepted: false };
          this.setStatus(msg('actionSettings.accessChangedElsewhere'), 'stale');
          this.startRefresh();
          document.body.dispatchEvent(new CustomEvent('jigsmith:action-policy-changed'));
        } else if (response.status >= 500) {
          // A 5xx may have committed: unresolved exactly like a lost
          // answer, never a definite refusal the page then calls clean.
          lost = true;
          this.unresolved = { controls: new Set(submittedPending), suspend, accepted: false };
          this.setStatus(this.hasRetryTarget ? msg('actionSettings.unconfirmed') : msg('actionSettings.unconfirmedNoRetry'), 'unconfirmed');
        } else {
          this.setStatus(response.status === 401
            ? msg('editorSession.signedOut')
            : result.error || msg('actionSettings.saveFailed'));
        }

        return;
      }
      this.unresolved = { controls: new Set(submittedPending), suspend, accepted: true };
      if (!suspend) {
        // Submitted choices are the server's now: pending entries clear
        // against them, so a later untick stays unsaved.
        this.serverChoices = new Map(submitted);
        this.pending.clear();
        this.syncPending();
      }
      this.confirmationStatus = suspend ? 'paused' : 'approved';
      this.confirmationContext = suspend ? 'paused' : wasStatus === 'approved' ? 'saved' : 'approved';
      this.refreshConfirmation = null;
      this.setStatus(suspend ? msg('actionSettings.paused')
        : wasStatus === 'approved' ? msg('actionSettings.accessSaved') : msg('actionSettings.approved'), 'confirmation');
      this.showAcceptedStatus(suspend ? 'paused' : 'approved');
      this.applyPending();
      if (!suspend) document.body.dispatchEvent(new CustomEvent('jigsmith:protected-data', { detail: { protected: true } }));
      this.startRefresh(this.confirmationContext);
      document.body.dispatchEvent(new CustomEvent('jigsmith:action-policy-changed'));
    } catch {
      if (!summary.isConnected) return;
      failed = true;
      lost = true;
      // The answer never arrived: unresolved until a re-read decides
      // (for a Pause too, though it ticked no controls).
      this.unresolved = { controls: new Set(submittedPending), suspend, accepted: false };
      this.setStatus(this.hasRetryTarget ? msg('actionSettings.unconfirmed') : msg('actionSettings.unconfirmedNoRetry'), 'unconfirmed');
    } finally {
      // A refusal changes nothing: controls come back. Accepted or
      // lost leaves apply disabled until a re-read lands.
      buttons.forEach(button => { button.disabled = false; });
      if (this.unresolved) this.setApplyButtonsDisabled(true);
      if (this.hasAccessTarget) this.accessTarget.disabled = false;
      if (!this.refresh) {
        this.releasePendingLock();
      }
      if (failed && summary.isConnected) {
        if (lost) {
          // Lost: offer the re-read Retry, never a re-PUT.
          if (this.hasRetryTarget) {
            this.retryTarget.hidden = false;
            this.landFocus(this.retryTarget, this.hasStatusTarget ? this.statusTarget : null, false);
          }
        } else {
          // On refusal, focus returns to the button that failed.
          this.landFocus(clicked, this.hasStatusTarget ? this.statusTarget : null);
        }
      }
    }
  }
}
