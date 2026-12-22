import { Controller } from '../stimulus/stimulus.js';
import { announceEditorNotice, editorChanged, hasEditorChanges, lockEditorSave, registerEditorSection } from './editor-session.js';
import { focusAndReveal, recoverFocus } from './focus-reveal.js';
import { apiFetch } from './api-module.js';
import { msg } from './messages.js';

export default class extends Controller {
  static targets = ['summary', 'status', 'pending', 'access'];

  connect() {
    this.element.addEventListener('change', () => this.syncPending());
    // Unapplied choices are unsaved work for the leave check and header,
    // but header Save must not apply them silently: it opens this section
    // and says to use the button here. Discard reverts to confirmed.
    this.unregister = registerEditorSection('actions-panel', {
      saveLast: true,
      isDirty: () => !!this.pendingChoices,
      // The outcome is the whole report: the shared session opens this
      // section, focuses it, and words the header message. The ticked
      // choices themselves stay put for the button below.
      save: () => ({
        pending: true,
        message: msg('editorSession.applyActions'),
        focus: () => this.element.closest('section')?.querySelector('h2') || null,
      }),
      discard: () => this.discardChoices()
    });
    // A refresh can remove the actions (and with them the summary
    // carrier) entirely: no summary connects to say so, so watch the
    // swap itself and drop pending choices that no longer have a home.
    this.element.addEventListener('htmx:after:swap', () => {
      // A refresh that removes the summary entirely (the manifest is
      // gone) lands no summary to release the approval lock either.
      if (!this.hasSummaryTarget) this.releasePendingLock();
      if (this.hasSummaryTarget || !this.pendingChoices) return;
      this.pendingChoices = null;
      this.confirmed = this.choices();
      this.applyPending();
      this.announceDropped();
    });
    // The approval lock is released when the refreshed summary lands;
    // a failed refresh must release it too, or the page stays locked.
    this.element.addEventListener('htmx:afterRequest', event => {
      if (event.detail?.successful === false) this.releasePendingLock();
    });
    this.element.addEventListener('htmx:sendError', () => this.releasePendingLock());
  }

  disconnect() {
    this.unregister?.();
  }

  discardChoices() {
    if (this.confirmed) {
      const modify = this.element.querySelector('input[name=modify]');
      if (modify && this.confirmed.modify !== null) modify.checked = this.confirmed.modify;
      this.element.querySelectorAll('input[name=grant]').forEach(box => { box.checked = this.confirmed.grants.includes(box.value); });
    }
    this.pendingChoices = null;
    this.applyPending();
  }

  // The choices the server last confirmed, read off the rendered controls
  // each time a fresh summary arrives. Ticked-but-unapplied choices are
  // remembered on this controller (which htmx swaps do not replace, only
  // its inner markup) and reapplied to each fresh set, so a header Save or
  // any other refresh of this panel cannot silently clear them.
  choices() {
    return {
      modify: this.element.querySelector('input[name=modify]')?.checked ?? null,
      grants: [...this.element.querySelectorAll('input[name=grant]:checked')].map(input => input.value)
    };
  }

  sameChoices(a, b) {
    return a.modify === b.modify && a.grants.length === b.grants.length && a.grants.every(g => b.grants.includes(g));
  }

  syncPending() {
    const current = this.choices();
    this.pendingChoices = this.confirmed && !this.sameChoices(current, this.confirmed) ? current : null;
    // A fresh tick makes the previous confirmation stale: it must not
    // sit over choices that have not been applied yet.
    if (this.pendingChoices && this.lastConfirmation && this.hasStatusTarget &&
        this.statusTarget.textContent === this.lastConfirmation) {
      this.statusTarget.textContent = '';
    }
    this.applyPending();
  }

  announceDropped() {
    const text = msg('actionSettings.choicesDropped');
    if (this.hasStatusTarget) { this.statusTarget.textContent = text; return; }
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
    const pending = !!this.pendingChoices;
    if (this.hasPendingTarget) this.pendingTarget.hidden = !pending;
    const row = document.querySelector('[data-settings-row="actions-panel"]');
    if (row) row.dataset.pending = pending ? '1' : '0';
    // The same editorChanged path as every other section runs: it is
    // what lets the session drop a kept header report when this
    // section goes clean, instead of reviving it on the next tick.
    editorChanged();
  }

  // Each new summary carrier arrives with the source and approval
  // generation for its own set of controls after an htmx swap.
  summaryTargetConnected(summary) {
    // What the server just rendered is the confirmed state.
    this.confirmed = this.choices();
    let dropped = false;
    if (this.pendingChoices) {
      // Choices for grants (or a Modify switch) this refresh no longer
      // offers are dropped with the manifest change that removed them,
      // and said so once — never left pending with nothing to apply.
      const offered = new Set([...this.element.querySelectorAll('input[name=grant]')].map(box => box.value));
      const modifyOffered = !!this.element.querySelector('input[name=modify]');
      const kept = this.pendingChoices.grants.filter(grant => offered.has(grant));
      dropped = kept.length !== this.pendingChoices.grants.length ||
        (!modifyOffered && this.pendingChoices.modify !== null);
      if (dropped) {
        this.pendingChoices = { modify: modifyOffered ? this.pendingChoices.modify : null, grants: kept };
      }
      const modify = this.element.querySelector('input[name=modify]');
      if (modify && this.pendingChoices.modify !== null) modify.checked = this.pendingChoices.modify;
      const grantBoxes = this.element.querySelectorAll('input[name=grant]');
      if (grantBoxes.length) grantBoxes.forEach(box => { box.checked = this.pendingChoices.grants.includes(box.value); });
      if (this.sameChoices(this.choices(), this.confirmed)) this.pendingChoices = null;
    }
    this.applyPending();
    if (summary.dataset.approval) {
      document.body.dispatchEvent(new CustomEvent('exhibit:protected-data'));
    }
    if (dropped) this.announceDropped();
    // The policy refresh has landed: whatever held the page lock for
    // it (a first approval) can let go now, before focus is recovered.
    this.releasePendingLock();
    if (this.confirmation) {
      this.lastConfirmation = this.confirmation;
      if (this.hasStatusTarget && !dropped) this.statusTarget.textContent = this.confirmation;
      // Land on the apply button beside its confirmation, revealing
      // both together: the heading and the confirmation line are a
      // panel apart, and at phone height only one pair can be on
      // screen. Falls back to the heading when no button remains.
      if (document.body.dataset.currentSettingsSection === 'actions-panel') {
        const applyButton = this.element.querySelector('[data-action="action-settings#save"], [data-action="action-settings#pause"]');
        if (applyButton) focusAndReveal(applyButton, this.hasStatusTarget ? this.statusTarget : null);
        else focusAndReveal(this.element.closest('section')?.querySelector('h2'), this.hasStatusTarget ? this.statusTarget : null);
      }
      this.confirmation = '';
    }
  }

  save() {
    if (hasEditorChanges('actions-panel')) {
      this.statusTarget.textContent = msg('actionSettings.unsavedEdits');
      return;
    }
    return this.update(false);
  }

  pause() {
    return this.update(true);
  }

  async update(suspend) {
    const panel = this.element;
    const summary = this.summaryTarget;
    // The freeze lock, held until the policy refresh that follows a
    // successful submit has landed (summaryTargetConnected releases
    // it): saved data must not stay editable underneath an approval
    // that is about to protect it. Its running message rides the
    // header notice, since the frozen page's live regions are silenced.
    this.releasePendingLock();
    this.pendingUnlock = lockEditorSave({ freeze: msg('actionSettings.saving') });
    const { artifact, source, approval } = summary.dataset;
    const buttons = panel.querySelectorAll('button');
    buttons.forEach(button => { button.disabled = true; });
    // The whole access fieldset locks with the buttons: a tick made while
    // the PUT is in flight is not in the submitted choices and must not be
    // silently cleared by the success path below.
    if (this.hasAccessTarget) this.accessTarget.disabled = true;
    const submitted = this.choices();
    const wasStatus = summary.dataset.actionStatus;
    let failed = false;
    this.statusTarget.textContent = msg('actionSettings.saving');
    try {
      const response = await apiFetch('/api/artifacts/' + encodeURIComponent(artifact) + '/actions/approval', {
        method: 'PUT',
        body: JSON.stringify({
          source_revision: source, approval, suspend,
          modify: !!submitted.modify,
          grants: submitted.grants
        })
      });
      if (!summary.isConnected) return;
      if (!response.ok) {
        failed = true;
        const result = await response.json().catch(() => ({}));
        if (!summary.isConnected) return;
        this.statusTarget.textContent = response.status === 409
          ? msg('actionSettings.conflict')
          : result.error || msg('actionSettings.saveFailed');

        return;
      }
      // Clear only the submitted choices. Anything ticked since (only
      // possible programmatically now the fieldset is locked) stays
      // pending against the newly confirmed state.
      const now = this.choices();
      this.pendingChoices = this.sameChoices(now, submitted) ? null : now;
      this.confirmation = suspend ? msg('actionSettings.paused')
        : wasStatus === 'approved' ? msg('actionSettings.accessSaved') : msg('actionSettings.approved');
      this.lastConfirmation = this.confirmation;
      this.statusTarget.textContent = this.confirmation;
      this.applyPending();
      document.body.dispatchEvent(new CustomEvent('exhibit:action-policy-changed'));
    } catch {
      if (!summary.isConnected) return;
      failed = true;
      this.statusTarget.textContent = msg('actionSettings.unconfirmed');

    } finally {
      buttons.forEach(button => { button.disabled = false; });
      if (this.hasAccessTarget) this.accessTarget.disabled = false;
      if (failed || !summary.isConnected) {
        // No refresh is coming to release the lock.
        this.releasePendingLock();
      }
      // The apply button was disabled for the flight, dropping focus
      // to <body>: on failure put it back on the button that failed
      // (with its message). On success the refreshed summary lands
      // focus beside the confirmation when it connects.
      if (failed && summary.isConnected) {
        const applyButton = panel.querySelector('[data-action="action-settings#save"], [data-action="action-settings#pause"]');
        recoverFocus(
          applyButton,
          panel.closest?.('section')?.querySelector?.('h2'));
        if (applyButton && this.hasStatusTarget) focusAndReveal(applyButton, this.statusTarget);
      }
    }
  }
}
