import { Controller } from '../stimulus/stimulus.js';
import { apiFetch } from './api-module.js';

/* Owner library default look (mct-4egj, owner slice): the Settings control.
 *
 * The server owns the persisted value (per-owner row, PUT /api/library/look)
 * and the artifact pages resolve it for shared views; this controller owns
 * the instant save and the failure path. Radios stay native so the choice is
 * readable with no script. Independent of the viewer's Appearance choice,
 * which never touches the store.
 *
 * While a save is pending the radios are disabled: a second click mid-flight
 * would otherwise check a value the server never stored, and a failed save
 * restores the persisted selection so the control never shows a value the
 * server never stored. On success the controller dispatches
 * exhibit:library-look-changed and htmx re-fetches the server-rendered
 * #library-look-body fragment, which is what makes the checked default the
 * persisted one rather than the optimistic one. */

export default class extends Controller {
  static targets = ['option', 'status'];

  connect() {
    this.busy = false;
    this.persisted = this.readPersisted();
    this.sync();
  }

  say(message, error = false) {
    if (!this.hasStatusTarget) return;
    this.statusTarget.textContent = message;
    this.statusTarget.hidden = false;
    if (this.statusTarget.classList) this.statusTarget.classList.toggle('is-error', error);
  }

  readPersisted() {
    for (const option of this.optionTargets) {
      if (option.checked) return option.value === 'folio' || option.value === 'studio' ? option.value : '';
    }
    return '';
  }

  sync() {
    for (const option of this.optionTargets) {
      option.checked = option.value === this.persisted;
    }
  }

  setDisabled(disabled) {
    for (const option of this.optionTargets) option.disabled = disabled;
  }

  async change(event) {
    const value = event.target && event.target.value;
    const look = value === 'folio' || value === 'studio' ? value : '';
    if (this.busy) {
      this.sync();
      return;
    }
    if (look === this.persisted) return;
    this.busy = true;
    this.setDisabled(true);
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
        this.sync();
        return;
      }
      this.persisted = look;
      this.sync();
      this.say(look === '' ? 'Library default cleared.' : 'Library default saved.');
      document.body.dispatchEvent(new CustomEvent('exhibit:library-look-changed'));
    } catch (err) {
      if (!this.element.isConnected) return;
      this.say('Couldn’t save: ' + (err && err.message ? err.message : err), true);
      this.sync();
    } finally {
      this.setDisabled(false);
      this.busy = false;
    }
  }
}
