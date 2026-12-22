import { Controller } from '../stimulus/stimulus.js';
import { hasEditorChanges } from './editor-session.js';
import { apiFetch } from './api-module.js';
import { msg } from './messages.js';

export default class extends Controller {
  static targets = ['summary', 'status', 'pending'];

  connect() {
    this.element.addEventListener('change', () => this.syncPending());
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
    this.applyPending();
  }

  applyPending() {
    const pending = !!this.pendingChoices;
    if (this.hasPendingTarget) this.pendingTarget.hidden = !pending;
    const row = document.querySelector('[data-settings-row="actions-panel"]');
    if (row) row.dataset.pending = pending ? '1' : '0';
    document.body.dispatchEvent(new CustomEvent('exhibit:editor-changed'));
  }

  // Each new summary carrier arrives with the source and approval
  // generation for its own set of controls after an htmx swap.
  summaryTargetConnected(summary) {
    // What the server just rendered is the confirmed state.
    this.confirmed = this.choices();
    if (this.pendingChoices) {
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
    if (this.confirmation) {
      if (this.hasStatusTarget) this.statusTarget.textContent = this.confirmation;
      // Return focus to the section heading, the stable landmark the swap
      // does not replace, when this section is the one showing.
      if (document.body.dataset.currentSettingsSection === 'actions-panel') {
        this.element.closest('section')?.querySelector('h2')?.focus({ preventScroll: true });
      }
      this.confirmation = '';
    }
  }

  save() {
    if (hasEditorChanges()) {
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
    const { artifact, source, approval } = summary.dataset;
    const buttons = panel.querySelectorAll('button');
    buttons.forEach(button => { button.disabled = true; });
    this.statusTarget.textContent = msg('actionSettings.saving');
    try {
      const response = await apiFetch('/api/artifacts/' + encodeURIComponent(artifact) + '/actions/approval', {
        method: 'PUT',
        body: JSON.stringify({
          source_revision: source, approval, suspend,
          modify: !!panel.querySelector('input[name=modify]:checked'),
          grants: Array.from(panel.querySelectorAll('input[name=grant]:checked'), input => input.value)
        })
      });
      if (!summary.isConnected) return;
      if (!response.ok) {
        const result = await response.json();
        if (!summary.isConnected) return;
        this.statusTarget.textContent = result.error || msg('actionSettings.saveFailed');
        return;
      }
      // Applied: whatever refresh follows renders these as confirmed.
      this.pendingChoices = null;
      this.confirmation = suspend ? msg('actionSettings.paused') : msg('actionSettings.approved');
      this.statusTarget.textContent = this.confirmation;
      document.body.dispatchEvent(new CustomEvent('exhibit:action-policy-changed'));
    } catch {
      if (!summary.isConnected) return;
      this.statusTarget.textContent = msg('actionSettings.unconfirmed');
    } finally {
      buttons.forEach(button => { button.disabled = false; });
    }
  }
}
