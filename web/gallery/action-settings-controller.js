import { Controller } from '../stimulus/stimulus.js';
import { hasEditorChanges } from './editor-session.js';
import { apiFetch } from './api-module.js';
import { msg } from './messages.js';

export default class extends Controller {
  static targets = ['summary', 'status'];

  // The details element stays open across swaps. Each new summary carries
  // the source and approval generation for its own set of controls.
  summaryTargetConnected(summary) {
    if (summary.dataset.approval) {
      document.body.dispatchEvent(new CustomEvent('jigsmith:protected-data'));
    }
    if (this.confirmation) {
      if (this.hasStatusTarget) this.statusTarget.textContent = this.confirmation;
      if (this.element.open) summary.focus({ preventScroll: true });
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
    const buttons = panel.querySelectorAll('.panel-body button');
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
      this.confirmation = suspend ? msg('actionSettings.paused') : msg('actionSettings.approved');
      this.statusTarget.textContent = this.confirmation;
      document.body.dispatchEvent(new CustomEvent('jigsmith:action-policy-changed'));
    } catch {
      if (!summary.isConnected) return;
      this.statusTarget.textContent = msg('actionSettings.unconfirmed');
    } finally {
      buttons.forEach(button => { button.disabled = false; });
    }
  }
}
