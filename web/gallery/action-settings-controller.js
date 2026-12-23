import { Controller } from '../stimulus/stimulus.js';
import { announceEditorIssue, announceEditorNotice, beginPolicyRefresh, clearEditorNotice, clearSaveIssue, editorChanged, editorSaveStatus, endPolicyRefresh, hasEditorChanges, lockEditorSave, registerEditorSection, waitForPolicyRefresh } from './editor-session.js';
import { recoverFocus } from './focus-reveal.js';
import { differsFromAny } from './unknown-outcome.js';
import { apiFetch } from './api-module.js';
import { msg } from './messages.js';

export default class extends Controller {
  static targets = ['summary', 'status', 'pending', 'access', 'retry', 'dropped'];

  connect() {
    this.element.addEventListener('change', () => this.syncPending());
    // The dropped-choices notice belongs to the refresh that dropped
    // them: the next navigation or edit withdraws it.
    // Only a genuinely different section withdraws the dropped
    // notice: the navigation re-showing the section already up
    // (around the very swap that dropped the choices) must not.
    this.lastShownSection = document.body.dataset?.currentSettingsSection || null;
    this.onSectionShown = event => {
      const id = event.detail?.id || null;
      const changed = !id || id !== this.lastShownSection;
      this.lastShownSection = id;
      if (changed) this.clearDroppedNotice();
      this.clearUnsavedEditsNotice();
      // The failed-refresh reason shows once: while the header
      // carries it (behind Show, or as the Save report), the local
      // line beside Retry stays empty instead of repeating it.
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
    // Unapplied choices are unsaved work for the leave check and header,
    // but header Save must not apply them silently: it opens this section
    // and says to use the button here. Discard reverts to confirmed.
    this.unregister = registerEditorSection('actions-panel', {
      saveLast: true,
      isDirty: () => !!this.pendingChoices,
      // The outcome is the whole report: the shared session opens this
      // section, focuses it, and words the header message. The ticked
      // choices themselves stay put for the button below. Delegated to
      // save() so a failed policy refresh can outrank the reminder.
      save: origin => this.save(origin),
      discard: () => this.discardChoices()
    });
    // A refresh can remove the actions (and with them the summary
    // carrier) entirely: no summary connects to say so, so watch the
    // swap itself and drop pending choices that no longer have a home.
    // Remember the focused control before a swap replaces it, so its
    // landing can be recovered onto the replacement control (or the
    // heading) instead of dropping to <body>.
    this.element.addEventListener('htmx:before:swap', () => {
      const active = document.activeElement;
      if (active && this.element.contains(active)) this.starter = this.snapshotStarter(active);
    });
    this.element.addEventListener('htmx:after:swap', () => {
      // A refresh that removes the summary entirely (the manifest is
      // gone) lands no summary to release the approval lock either.
      if (!this.hasSummaryTarget) this.releasePendingLock();
      this.unknown = null;
      if (this.hasSummaryTarget || !this.pendingChoices) return;
      this.pendingChoices = null;
      this.confirmed = this.choices();
      this.applyPending();
      this.announceDropped();
    });
    // htmx 4 names: after:request (detail.ctx.response), error for a
    // transport failure, finally:request for every outcome. Only a
    // successful policy response may replace these controls — a 503
    // or 404 fragment carries no summary and would read as "the
    // manifest is gone" — so a failed response never swaps (the
    // HX-Refresh session-recovery path is left to htmx), and the
    // finally handler releases the freeze and offers Retry, which
    // re-reads only. Pending choices are untouched by construction:
    // with no swap, no new summary connects to reinterpret them.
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

  // A policy refresh that has not answered in 10s counts as failed:
  // abort it, release the freeze and offer Retry, instead of holding
  // the page until the request eventually gives up.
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
    // Always release the freeze, keep every last-known control, and
    // say so beside them. The message names what just succeeded
    // (an approval, a pause, a save) when the refresh followed one.
    this.releasePendingLock();
    const message = this.refreshContext === 'approved' ? msg('actionSettings.refreshFailedApproved')
      : this.refreshContext === 'paused' ? msg('actionSettings.refreshFailedPaused')
      : this.refreshContext === 'saved' ? msg('actionSettings.refreshFailedSaved')
      : msg('actionSettings.refreshFailed');
    // Remembered until a re-read lands: a header Save with pending
    // choices reports this failure, not the pending reminder (see
    // save() below), and Retry stays offered with its reason.
    this.refreshIssue = message;
    if (this.hasStatusTarget) this.statusTarget.textContent = message;
    // While Actions is hidden (the phone index, or another section),
    // that line is invisible: the same failure rides the header
    // message behind its Show button until a re-read lands.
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
      // While a shared Save is running it owns focus: it will land
      // on Retry itself when the save reports this failure (see
      // save()). Snatching focus now would read as "the person
      // moved elsewhere", deferring that landing behind Show and
      // leaving Retry below the fold under the heading reveal.
      if (!editorSaveStatus().saving) {
        recoverFocus(this.retryTarget, null, this.starter?.el || this.retryTarget, this.hasStatusTarget ? this.statusTarget : null);
      }
    }
  }

  // The one starter record for every operation this panel starts or
  // lands: the pressed button where there was one (a tap may never
  // have focused it), else whoever held focus at the press.
  snapshotStarter(el) {
    return el ? { el, action: el.dataset?.action || null, name: el.name || null, value: el.value ?? null } : null;
  }

  retryRefresh(event) {
    // Capture the starter before anything hides: a pressed button is
    // the starter even where the tap never focused it (Safari).
    // Retry stays visible until the refresh has landed; hiding it
    // here is what stranded focus on <body>.
    this.starter = this.snapshotStarter(event?.currentTarget || document.activeElement);
    clearSaveIssue('actions-refresh');
    beginPolicyRefresh();
    this.armRefreshTimer();
    document.body.dispatchEvent(new CustomEvent('exhibit:action-policy-changed'));
  }

  // An accepted submission is already true on the server, whatever the
  // refresh does: the carrier, the index row and the apply button stop
  // saying the old state at once. The fresh markup says the same when
  // the re-read lands.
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
    this.clearDroppedNotice();
    const current = this.choices();
    // While a submission's outcome is unknown, current is unsaved work
    // whenever it differs from EITHER the last confirmed choices or
    // the submitted ones: unticking after a lost approval must not
    // read as "back to confirmed" when the server may hold the tick.
    this.pendingChoices = this.unknown && this.confirmed
      ? (differsFromAny(current, [this.confirmed, this.unknown.submitted], (a, b) => this.sameChoices(a, b)) ? current : null)
      : (this.confirmed && !this.sameChoices(current, this.confirmed) ? current : null);
    // A fresh tick makes the previous confirmation stale: it must not
    // sit over choices that have not been applied yet.
    if (this.pendingChoices && this.lastConfirmation && this.hasStatusTarget &&
        this.statusTarget.textContent === this.lastConfirmation) {
      this.statusTarget.textContent = '';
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
    const starter = this.starter;
    this.starter = null;
    // A successful policy response: any refresh-failure offer is
    // spent, the generation is known again, and a fresh summary
    // supersedes an older dropped notice.
    this.refreshContext = null;
    this.refreshIssue = null;
    this.generationUnknown = false;
    this.disarmRefreshTimer();
    endPolicyRefresh();
    clearSaveIssue('actions-refresh');
    if (this.hasRetryTarget) this.retryTarget.hidden = true;
    this.clearDroppedNotice();
    // What the server just rendered is the confirmed state — this
    // assignment IS the reconciliation for a lost submission
    // (landed, not landed, or a third value): whichever the server
    // holds becomes the base, there is no branch to take on the
    // outcome, and the on-screen choices stay pending against it
    // below, clearing only if they now match it. (The pure
    // three-way function branches where a caller must choose —
    // artifact and Home — not where the server state simply
    // becomes the base.)
    const serverChoices = this.choices();
    this.unknown = null;
    this.confirmed = serverChoices;
    let dropped = false;
    let droppedGrants = 0;
    let modifyDropped = false;
    if (this.pendingChoices) {
      // Choices for grants (or a Modify switch) this refresh no longer
      // offers are dropped with the manifest change that removed them,
      // and said so once — never left pending with nothing to apply.
      const offered = new Set([...this.element.querySelectorAll('input[name=grant]')].map(box => box.value));
      const modifyOffered = !!this.element.querySelector('input[name=modify]');
      const kept = this.pendingChoices.grants.filter(grant => offered.has(grant));
      droppedGrants = this.pendingChoices.grants.length - kept.length;
      modifyDropped = !modifyOffered && this.pendingChoices.modify !== null;
      dropped = droppedGrants > 0 || modifyDropped;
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
      document.body.dispatchEvent(new CustomEvent('exhibit:protected-data', { detail: { protected: true } }));
    }
    if (dropped) {
      this.announceDropped(droppedGrants > 0 && !modifyDropped
        ? msg('actionSettings.grantGone') : msg('actionSettings.choicesDropped'));
    }
    // The policy refresh has landed: whatever held the page lock for
    // it (a first approval) can let go now, before focus is recovered.
    this.releasePendingLock();
    if (this.confirmation) {
      this.lastConfirmation = this.confirmation;
      if (this.hasStatusTarget && !dropped) this.statusTarget.textContent = this.confirmation;
      // Land on the apply button beside its confirmation, revealing
      // both together: the heading and the confirmation line are a
      // panel apart, and at phone height only one pair can be on
      // screen. Falls back to the heading when no button remains. The
      // refresh landed after an await, so this is a recovery for the
      // control that started it, never a steal from typing elsewhere.
      if (document.body.dataset.currentSettingsSection === 'actions-panel') {
        const heading = this.element.closest('section')?.querySelector('h2');
        const applyButton = this.element.querySelector('[data-action="action-settings#save"], [data-action="action-settings#pause"]');
        recoverFocus(applyButton || heading, heading, starter?.el, this.hasStatusTarget ? this.statusTarget : null);
      }
      this.confirmation = '';
    } else if (starter && (typeof document === 'undefined' || !document.activeElement || document.activeElement === document.body)) {
      // The swap removed the focused control (a choice mid-refresh,
      // or Retry itself): land on its replacement, or the Actions
      // heading, never on <body> — through recoverFocus with the
      // starter alone, like every other operation. A person typing
      // in a field (the Safari tap case included) keeps their focus:
      // recoverFocus refuses to take it, whichever button started this.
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
    // The own-button refusal: applying access while other edits are
    // still unsaved would judge them against the wrong generation.
    // The shared header Save reaches this section last, with the
    // others already saved (or the loop already stopped), so it
    // never refuses here — and must never return no outcome at all.
    if (!event?.shared && hasEditorChanges('actions-panel')) {
      this.statusTarget.textContent = msg('actionSettings.unsavedEdits');
      return;
    }
    // Under the shared header Save, a failed refresh outranks the
    // pending-choices reminder: the header reports the refresh
    // failure (once — the local line steps aside), the section
    // opens on Retry with its reason in the header above it. The
    // refresh this very save triggered (artifact-saved re-reads the
    // policy) may still be in flight: wait for its answer (bounded)
    // before deciding which report is the true one.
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
    // The freeze lock, held until the policy refresh that follows a
    // successful submit has landed (summaryTargetConnected releases
    // it): saved data must not stay editable underneath an approval
    // that is about to protect it. Its running message rides the
    // header notice, since the frozen page's live regions are silenced.
    this.releasePendingLock();
    this.pendingUnlock = lockEditorSave({ freeze: msg('actionSettings.applying') });
    // The press that started this submission owns its focus recovery.
    this.starter = this.snapshotStarter(pressedButton ?? document.activeElement);
    const pendingBefore = this.pendingChoices;
    const clicked = panel.querySelector(suspend ? '[data-action="action-settings#pause"]' : '[data-action="action-settings#save"]');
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
    // null: the server refused, generation still known. true: accepted,
    // generation unknown until the refresh lands. 'lost': unanswered.
    let accepted = null;
    this.statusTarget.textContent = msg('actionSettings.applying');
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
        this.statusTarget.textContent = response.status === 401
          ? msg('editorSession.signedOut')
          : response.status === 409
            ? msg('actionSettings.conflict')
            : result.error || msg('actionSettings.saveFailed');

        return;
      }
      accepted = true;
      this.generationUnknown = true;
      const now = this.choices();
      if (suspend) {
        // Pausing suspends the policy without applying choices: choices
        // that were pending stay pending across the refresh (the server
        // cannot hold them, so the page simply keeps them).
        this.pendingChoices = pendingBefore || (this.confirmed && !this.sameChoices(now, this.confirmed) ? now : null);
      } else {
        // The submitted choices are the confirmed ones from here on,
        // before the refresh is even asked for: a later edit compares
        // against them, so an untick after a failed refresh is unsaved
        // work, not a return to the pre-approval state. Anything ticked
        // since (only possible programmatically now the fieldset is
        // locked) stays pending against this confirmed state.
        this.confirmed = submitted;
        this.pendingChoices = this.sameChoices(now, submitted) ? null : now;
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
      // The answer never arrived: base is still the last confirmed
      // choices, submitted is what the lost request carried. Until a
      // re-read reconciles them, choices differing from either are
      // unsaved work (syncPending), never "Saved".
      this.unknown = { base: this.confirmed, submitted };
      this.pendingChoices = submitted;
      this.statusTarget.textContent = msg('actionSettings.unconfirmed');
    } finally {
      // A refusal changes nothing on the server: controls come back.
      // An accepted or lost submission leaves the generation unknown,
      // so the apply buttons stay disabled until a re-read lands; the
      // checkboxes are editable again either way.
      buttons.forEach(button => { button.disabled = false; });
      if (accepted !== null) this.setApplyButtonsDisabled(true);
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
