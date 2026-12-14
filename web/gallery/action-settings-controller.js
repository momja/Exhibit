import { Controller } from '../stimulus/stimulus.js';
import { hasEditorChanges } from './editor-session.js';
import { apiFetch } from './api-module.js';

export default class extends Controller {
  static targets = ['status'];

  connect() {
    if (this.element.dataset.approval) {
      document.body.dispatchEvent(new CustomEvent('exhibit:protected-data'));
    }
  }

  save() {
    if (hasEditorChanges()) {
      this.statusTarget.textContent = 'Save or discard your edits before reviewing permissions.';
      return;
    }
    return this.update(false);
  }

  pause() {
    return this.update(true);
  }

  async update(suspend) {
    const panel = this.element;
    const { artifact, source, approval } = panel.dataset;
    const buttons = panel.querySelectorAll('button');
    buttons.forEach(button => { button.disabled = true; });
    this.statusTarget.textContent = 'Saving…';
    try {
      const response = await apiFetch('/api/artifacts/' + encodeURIComponent(artifact) + '/actions/approval', {
        method: 'PUT',
        body: JSON.stringify({
          source_revision: source, approval, suspend,
          modify: !!panel.querySelector('input[name=modify]:checked'),
          grants: Array.from(panel.querySelectorAll('input[name=grant]:checked'), input => input.value)
        })
      });
      if (!panel.isConnected) return;
      if (!response.ok) {
        const result = await response.json();
        if (!panel.isConnected) return;
        this.statusTarget.textContent = result.error || 'Could not save permissions.';
        return;
      }
      this.statusTarget.textContent = suspend ? 'Actions paused.' : 'Actions approved.';
      document.body.dispatchEvent(new CustomEvent('exhibit:action-policy-changed'));
    } catch {
      if (!panel.isConnected) return;
      this.statusTarget.textContent = 'Change unconfirmed. Reload to check permissions.';
    } finally {
      buttons.forEach(button => { button.disabled = false; });
    }
  }
}
