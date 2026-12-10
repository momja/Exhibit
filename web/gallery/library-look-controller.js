import { Controller } from '../stimulus/stimulus.js';
import { apiFetch } from './api-module.js';

/* Owner library default look (mct-4egj, owner slice): the Settings control.
 *
 * The server owns the persisted value (per-owner row, PUT /api/library/look)
 * and the artifact pages resolve it for shared views; this controller owns
 * the instant save and the failure path. Radios stay native so the choice is
 * readable with no script. Independent of the viewer's Appearance choice,
 * which never touches the store. */

export default class extends Controller {
  static targets = ['option', 'status'];

  connect() {
    this.busy = false;
  }

  say(message, error = false) {
    if (!this.hasStatusTarget) return;
    this.statusTarget.textContent = message;
    this.statusTarget.hidden = false;
    if (this.statusTarget.classList) this.statusTarget.classList.toggle('is-error', error);
  }

  async change(event) {
    const value = event.target && event.target.value;
    const look = value === 'folio' || value === 'studio' ? value : '';
    if (this.busy) return;
    this.busy = true;
    this.say('Saving library look…');
    try {
      const response = await apiFetch('/api/library/look', {
        method: 'PUT',
        body: JSON.stringify({ look }),
      });
      if (!this.element.isConnected) return;
      if (!response.ok) {
        const data = await response.json().catch(() => ({}));
        this.say('Couldn’t save: ' + (data.error || response.statusText), true);
        return;
      }
      this.say(look === '' ? 'Library default cleared.' : 'Library default saved.');
    } catch (err) {
      if (!this.element.isConnected) return;
      this.say('Couldn’t save: ' + (err && err.message ? err.message : err), true);
    } finally {
      this.busy = false;
    }
  }
}
