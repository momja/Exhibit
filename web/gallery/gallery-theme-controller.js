import { Controller } from '../stimulus/stimulus.js';
import { apiFetch } from './api-module.js';
import { applyGalleryTheme, parseGalleryThemeCookie } from './gallery-theme.js';

/* Gallery theme pilot (mct-4egj): the Settings appearance control.
 *
 * The server owns the persisted value (host-only cookie, POST
 * /api/gallery-theme) and renders it onto <html> for a paint with no flash;
 * this controller owns the instant apply and the failure path. Radios stay
 * native so the choice is readable and reversible with no script at all. */

export default class extends Controller {
  static targets = ['option', 'status'];

  connect() {
    this.busy = false;
    this.current = this.readCurrent();
    this.sync();
  }

  /* The head prepaint (or another tab) may know better than the server
   * render this page arrived with, so the document wins over the radios. */
  readCurrent() {
    const root = typeof document !== 'undefined' ? document.documentElement : null;
    const rendered = root && root.getAttribute ? root.getAttribute('data-gallery-theme') : null;
    if (rendered === 'studio' || rendered === 'folio') return rendered;
    const cookie = typeof document !== 'undefined' ? document.cookie : '';
    return parseGalleryThemeCookie(cookie);
  }

  sync() {
    for (const option of this.optionTargets) {
      option.checked = option.value === this.current;
      if (option.getAttribute) {
        if (option.checked) option.setAttribute('checked', '');
        else option.removeAttribute('checked');
      }
    }
  }

  say(message, error = false) {
    if (!this.hasStatusTarget) return;
    this.statusTarget.textContent = message;
    this.statusTarget.hidden = false;
    if (this.statusTarget.classList) this.statusTarget.classList.toggle('is-error', error);
  }

  async change(event) {
    const theme = event.target && event.target.value === 'studio' ? 'studio' : 'folio';
    if (this.busy || theme === this.current) return;
    const previous = this.current;
    this.busy = true;
    this.say('Saving appearance…');
    try {
      const response = await apiFetch('/api/gallery-theme', {
        method: 'POST',
        body: JSON.stringify({ theme }),
      });
      if (!this.element.isConnected) return;
      if (!response.ok) {
        let message = (await response.text()).trim() || `Request failed (${response.status})`;
        try {
          message = JSON.parse(message).error || message;
        } catch {
          /* plain text */
        }
        throw new Error(message);
      }
      this.current = theme;
      applyGalleryTheme(theme, typeof document !== 'undefined' ? document.documentElement : null);
      this.sync();
      this.say(theme === 'studio' ? 'Studio applied in this browser.' : 'Folio applied in this browser.');
    } catch (err) {
      this.current = previous;
      this.sync();
      this.say(err && err.message ? err.message : 'Could not save appearance.', true);
    } finally {
      this.busy = false;
    }
  }
}
