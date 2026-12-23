import { Controller } from '../stimulus/stimulus.js';
import { announceEditorIssue, announceEditorNotice, beginPolicyRefresh, clearEditorNotice, clearSaveIssue, editorChanged, editorSaveStatus, endPolicyRefresh, hasEditorChanges, lockEditorSave, registerEditorSection, waitForPolicyRefresh } from './editor-session.js';
import { recoverFocus } from './focus-reveal.js';
import { apiFetch } from './api-module.js';
import { msg } from './messages.js';

export default class extends Controller {
  static targets = ['summary', 'status', 'pending', 'access', 'retry', 'dropped'];

  connect() {
    this.element.addEventListener('change', () => this.syncPending());
    // The dropped-choices notice belongs to its refresh: only a
    // genuinely different section withdraws it.
    this.lastShownSection = document.body.dataset?.currentSettingsSection || null;
    this.onSectionShown = event => {
      const id = event.detail?.id || null;
      const changed = !id || id !== this.lastShownSection;
      this.lastShownSection = id;
      if (changed) this.clearDroppedNotice();
      this.clearUnsavedEditsNotice();
      // The failed-refresh reason shows once (header or local).
      if (id && this.element.closest?.('section')?.id === id && this.refreshIssue &&
          this.hasStatusTarget && editorSaveStatus().issue === this.refreshIssue) {
        this.statusTarget.textContent = '';
      }
    };
    this.onIndexShown = () => { this.lastShownSection = null; };
    document.body.addEventListener('exhibit:settings-index-shown', this.onIndexShown);
    this.onEditorChanged = () => this.clearUnsavedEditsNotice();
    document.body.addEventListener('exhibit:editor-changed', this.onEditorChanged);
    document.body.addEventListener('exhibit:section-shown', this.onSectionShown);
    // Unapplied choices are unsaved work, but header Save must not
    // apply them silently: it opens this section instead.
    this.unregister = registerEditorSection('actions-panel', {
      saveLast: true,
      isDirty: () => this.isDirty(),
      // Delegated to save() so a failed refresh can outrank the reminder.
      save: origin => this.save(origin),
      discard: () => this.discardChoices()
    });
    // Watch the swap itself: a refresh can remove the summary (and
    // pending choices' home) entirely, and replaces the focused
    // control, whose landing must be recovered.
    this.element.addEventListener('htmx:before:swap', () => {
      const active = document.activeElement;
      if (active && this.element.contains(active)) this.starter = this.snapshotStarter(active);
    });
    this.element.addEventListener('htmx:after:swap', () => {
      // A refresh that removes the summary entirely (the manifest is
      // gone) lands no summary to release the approval lock either.
      if (!this.hasSummaryTarget) this.releasePendingLock();
      this.unknownControls?.clear();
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
    this.element.addEventListener('htmx:after:request', event => {
      const ctx = event.detail?.ctx;
      if ((ctx?.response?.status ?? 0) >= 400 && !ctx?.hx?.refresh) {
        event.preventDefault();
        this.refreshFailed = true;
      }
    });
    this.element.addEventListener('htmx:error', () => { this.refreshFailed = true; });
    this.element.addEventListener('htmx:before:request', event => {
      // htmx 4 requests are fetch-based: the abort handle really
      // offered is ctx.request.abort (there is no xhr).
      this.refreshAbort = event.detail?.ctx?.request?.abort || null;
      beginPolicyRefresh();
      this.armRefreshTimer();
    });
    this.element.addEventListener('htmx:finally:request', event => {
      this.disarmRefreshTimer();
      endPolicyRefresh();
      const ctx = event.detail?.ctx;
      const failed = this.refreshFailed || String(ctx?.status || '').startsWith('error:') || (ctx?.response?.status ?? 0) >= 400;
      this.refreshFailed = false;
      if (failed && !ctx?.hx?.refresh) this.onRefreshFailed();
    });
  }

  disconnect() {
    if (this.onSectionShown) document.body.removeEventListener('exhibit:section-shown', this.onSectionShown);
    if (this.onIndexShown) document.body.removeEventListener('exhibit:settings-index-shown', this.onIndexShown);
    if (this.onEditorChanged) document.body.removeEventListener('exhibit:editor-changed', this.onEditorChanged);
    this.disarmRefreshTimer();
    this.unregister?.();
  }

  // A policy refresh unanswered in 10s counts as failed: abort it.
  armRefreshTimer() {
    this.disarmRefreshTimer(true);
    this.refreshTimer = setTimeout(() => {
      this.refreshTimer = null;
      const abort = this.refreshAbort;
      this.refreshAbort = null;
      try { abort?.(); } catch { /* the timeout path below still applies */ }
      endPolicyRefresh();
      this.onRefreshFailed();
    }, 10000);
  }

  disarmRefreshTimer(keepAbort = false) {
    if (this.refreshTimer) clearTimeout(this.refreshTimer);
    this.refreshTimer = null;
    if (!keepAbort) this.refreshAbort = null;
  }

  clearUnsavedEditsNotice() {
    if (this.hasStatusTarget && this.statusTarget.textContent === msg('actionSettings.unsavedEdits') &&
        !hasEditorChanges('actions-panel')) {
      this.statusTarget.textContent = '';
    }
  }

  onRefreshFailed() {
    // Release the freeze, keep every last-known control, say so.
    this.releasePendingLock();
    const message = this.refreshContext === 'approved' ? msg('actionSettings.refreshFailedApproved')
      : this.refreshContext === 'paused' ? msg('actionSettings.refreshFailedPaused')
      : this.refreshContext === 'saved' ? msg('actionSettings.refreshFailedSaved')
      : msg('actionSettings.refreshFailed');
    // Remembered until a re-read lands (see save() below).
    this.refreshIssue = message;
    if (this.hasStatusTarget) this.statusTarget.textContent = message;
    // While Actions is hidden, the failure rides the header instead.
    const section = this.element.closest?.('section');
    const visible = !!section && typeof section.getClientRects === 'function' && section.getClientRects().length > 0;
    if (!visible) {
      announceEditorIssue({
        name: 'actions-refresh',
        message,
        area: 'actions-panel',
        focus: () => (this.hasRetryTarget && !this.retryTarget.hidden ? this.retryTarget
          : this.element.closest?.('section')?.querySelector('h2') || null),
      });
    }
    // The generation behind these controls is unknown until a re-read
    // lands: no second submission may be made from the stale one, but
    // the checkboxes stay editable as pending choices.
    if (this.generationUnknown) this.setApplyButtonsDisabled(true);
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
    clearSaveIssue('actions-refresh');
    beginPolicyRefresh();
    this.armRefreshTimer();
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
    const row = document.querySelector?.('[data-settings-row="actions-panel"]');
    if (row) {
      const value = row.querySelector('.settings-nav-value');
      if (value) value.textContent = word;
      row.classList?.toggle('is-attention', false);
      const icon = row.querySelector('[data-settings-attention]');
      if (icon) icon.hidden = true;
    }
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
    if (this.droppedMessage) clearEditorNotice(this.droppedMessage);
    this.droppedMessage = null;
  }

  // Access choices are tracked per control: `pending` maps a
  // control ('modify', or 'grant:<id>') to its wanted value, holding
  // only controls changed away from `serverChoices` (what the server
  // last said). A refresh adopts untouched controls from the server
  // and reapplies only these entries. `unknownControls` (a lost
  // approval's controls) stays pending until a re-read decides it.
  isDirty() {
    return (this.pending?.size ?? 0) > 0 || (this.unknownControls?.size ?? 0) > 0;
  }

  pendingMap() {
    this.pending ??= new Map();
    this.unknownControls ??= new Set();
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
    const next = new Map();
    for (const [key, checked] of this.domChoices()) {
      if (this.unknownControls.has(key) || checked !== this.serverChoices.get(key)) next.set(key, checked);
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
    this.droppedMessage = text;
    // Beside the Actions heading, where the choice vanished — not at
    // the foot of the panel. The section itself is gone only when no
    // summary landed, and then the page-level message carries it.
    if (this.hasDroppedTarget) { this.droppedTarget.textContent = text; this.droppedTarget.hidden = false; return; }
    // The Actions section itself is gone, so nowhere inside it can
    // carry the notice: the page-level live message does, and focus
    // lands where the user actually is once navigation has fallen
    // back from the vanished section.
    announceEditorNotice(text, () => {
      const shown = document.body?.dataset?.currentSettingsSection;
      if (shown && shown !== 'actions-panel') return document.getElementById(shown)?.querySelector('h2');
      if (typeof window !== 'undefined' && window.matchMedia?.('(min-width: 860px)').matches) {
        return document.getElementById('source-panel')?.querySelector('h2');
      }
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
    this.generationUnknown = false;
    this.disarmRefreshTimer();
    endPolicyRefresh();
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
    this.unknownControls.clear();
    let dropped = false;
    let droppedGrants = 0;
    let modifyDropped = false;
    for (const [key, wanted] of [...this.pending]) {
      const control = this.controlFor(key);
      if (!control) {
        this.pending.delete(key);
        dropped = true;
        if (key === 'modify') modifyDropped = true;
        else droppedGrants++;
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
    if (dropped) {
      this.announceDropped(droppedGrants > 0 && !modifyDropped
        ? msg('actionSettings.grantGone') : msg('actionSettings.choicesDropped'));
      // Focus may have vanished with the choice: land on the heading.
      if (!this.confirmation && (typeof document === 'undefined' || !document.activeElement || document.activeElement === document.body)) {
        const heading = this.element.closest('section')?.querySelector('h2');
        if (heading) recoverFocus(heading, heading, starter?.el || heading);
      }
    }
    // The policy refresh has landed: whatever held the page lock for
    // it (a first approval) can let go now, before focus is recovered.
    this.releasePendingLock();
    if (this.confirmation) {
      this.lastConfirmation = this.confirmation;
      if (this.hasStatusTarget && !dropped) this.statusTarget.textContent = this.confirmation;
      // Land on the apply button beside its confirmation together.
      if (document.body.dataset.currentSettingsSection === 'actions-panel') {
        const heading = this.element.closest('section')?.querySelector('h2');
        const applyButton = this.element.querySelector('[data-action="action-settings#save"], [data-action="action-settings#pause"]');
        recoverFocus(applyButton || heading, heading, starter?.el, this.hasStatusTarget ? this.statusTarget : null);
      }
      this.confirmation = '';
    } else if (starter && (typeof document === 'undefined' || !document.activeElement || document.activeElement === document.body)) {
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
    // A failed refresh outranks the pending reminder; wait
    // (bounded) for this save's own refresh to settle first.
    if (event?.shared) await waitForPolicyRefresh();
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
    // null: the server refused, generation still known. true: accepted,
    // generation unknown until the refresh lands. 'lost': unanswered.
    let accepted = null;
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
          this.generationUnknown = true;
          this.staleNotice = msg('actionSettings.accessChangedElsewhere');
          this.statusTarget.textContent = this.staleNotice;
          beginPolicyRefresh();
          this.armRefreshTimer();
          document.body.dispatchEvent(new CustomEvent('exhibit:action-policy-changed'));
        } else {
          this.statusTarget.textContent = response.status === 401
            ? msg('editorSession.signedOut')
            : result.error || msg('actionSettings.saveFailed');
        }

        return;
      }
      accepted = true;
      this.generationUnknown = true;
      if (suspend) {
        // Pausing suspends the policy without applying choices:
        // pending entries stay pending against the unchanged base
        // across the refresh (the server cannot hold them, so the
        // page simply keeps them).
      } else {
        // The submitted choices are the server's from here on,
        // before the refresh is even asked for: every pending entry
        // they settled is cleared, and a later edit compares
        // against them, so an untick after a failed refresh is
        // unsaved work, not a return to the pre-approval state.
        this.serverChoices = new Map(submitted);
        this.unknownControls.clear();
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
      this.refreshContext = suspend ? 'paused' : wasStatus === 'approved' ? 'saved' : 'approved';
      beginPolicyRefresh();
      this.armRefreshTimer();
      document.body.dispatchEvent(new CustomEvent('exhibit:action-policy-changed'));
    } catch {
      if (!summary.isConnected) return;
      failed = true;
      accepted = 'lost';
      this.generationUnknown = true;
      // The answer never arrived: the controls submitted as pending
      // stay pending until a re-read decides them (syncPending).
      // A lost pause applied no choices, so it adds none.
      if (!suspend) this.unknownControls = new Set(submittedPending);
      this.statusTarget.textContent = msg('actionSettings.unconfirmed');
    } finally {
      // A refusal changes nothing on the server: controls come back.
      // An accepted or lost submission leaves the generation unknown,
      // so the apply buttons stay disabled until a re-read lands; the
      // checkboxes are editable again either way.
      buttons.forEach(button => { button.disabled = false; });
      if (accepted !== null || this.generationUnknown) this.setApplyButtonsDisabled(true);
      if (this.hasAccessTarget) this.accessTarget.disabled = false;
      if (failed || !summary.isConnected) {
        // No refresh is coming to release the lock.
        this.releasePendingLock();
      }
      if (failed && summary.isConnected) {
        if (accepted === 'lost') {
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
          const applyButton = panel.querySelector('[data-action="action-settings#save"], [data-action="action-settings#pause"]');
          recoverFocus(clicked || applyButton, panel.closest?.('section')?.querySelector?.('h2'), this.starter?.el || clicked || applyButton,
            this.hasStatusTarget ? this.statusTarget : null);
        }
      }
    }
  }
}
