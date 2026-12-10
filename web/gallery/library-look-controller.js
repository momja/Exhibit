import { Controller } from '../stimulus/stimulus.js';
import { apiFetch } from './api-module.js';

export default class extends Controller {
  static targets = ['choices', 'option', 'status'];

  report(message, failed = false) {
    this.statusTarget.hidden = false;
    this.statusTarget.textContent = message;
    this.statusTarget.classList.toggle('is-error', failed);
  }

  refreshFailed() {
    this.report('Library default saved. Reload to refresh the choices.', true);
  }

  checkRefresh(event) {
    if (event.detail.ctx.response.status >= 500) {
      event.preventDefault();
      this.refreshFailed();
    }
  }

  async change(event) {
    const choices = this.choicesTarget;
    if (choices.disabled) return;
    choices.disabled = true;
    const look = event.target.value;
    this.report('Saving library look…');
    try {
      const response = await apiFetch('/api/library/look', {
        method: 'PUT',
        body: JSON.stringify({ look }),
      });
      if (!response.ok) {
        const data = await response.json().catch(() => ({}));
        throw new Error(data.error || response.statusText);
      }
      if (!this.element.isConnected) return;
      for (const option of this.optionTargets) option.defaultChecked = option.value === look;
      this.report(look === '' ? 'Library default cleared.' : 'Library default saved.');
    } catch (error) {
      if (!this.element.isConnected) return;
      // Read the latest server-rendered defaults, including any htmx swap.
      for (const option of this.optionTargets) option.checked = option.defaultChecked;
      this.report('Couldn’t save: ' + error.message, true);
      return;
    } finally {
      choices.disabled = false;
    }
    // hx-disable keeps the same fieldset locked while htmx replaces its radios.
    document.body.dispatchEvent(new CustomEvent('exhibit:library-look-changed'));
  }
}
