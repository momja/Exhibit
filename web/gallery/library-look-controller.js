import { Controller } from '../stimulus/stimulus.js';
import { apiFetch } from './api-module.js';

export default class extends Controller {
  static targets = ['option', 'status'];

  report(message, failed = false) {
    this.statusTarget.hidden = false;
    this.statusTarget.textContent = message;
    this.statusTarget.classList.toggle('is-error', failed);
  }

  async change(event) {
    if (this.saving) return;
    this.saving = true;
    const look = event.target.value;
    for (const option of this.optionTargets) option.disabled = true;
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
      document.body.dispatchEvent(new CustomEvent('exhibit:library-look-changed'));
    } catch (error) {
      if (!this.element.isConnected) return;
      // Read the latest server-rendered defaults, including any htmx swap.
      for (const option of this.optionTargets) option.checked = option.defaultChecked;
      this.report('Couldn’t save: ' + error.message, true);
    } finally {
      for (const option of this.optionTargets) option.disabled = false;
      this.saving = false;
    }
  }
}
