import { applyPageTheme } from './page-theme.js';
import { Controller } from '../stimulus/stimulus.js';
import { apiFetch } from './api-module.js';
import { msg } from './messages.js';

export default class extends Controller {
  static targets = ['choices', 'option', 'status'];

  report(message, failed = false) {
    this.statusTarget.hidden = false;
    this.statusTarget.textContent = message;
    this.statusTarget.classList.toggle('is-error', failed);
  }

  refreshFailed() {
    this.report(msg('libraryLook.refreshFailed'), true);
  }

  checkRefresh(event) {
    if (event.detail.ctx.response.status >= 400) {
      event.preventDefault();
      this.refreshFailed();
    }
  }

  restoreFocus() {
    if (!this.hadFocus) return;
    this.hadFocus = false;
    // htmx re-enables the fieldset just after its finally:request event.
    queueMicrotask(() => {
      if (this.element.isConnected && document.activeElement === document.body) {
        this.optionTargets.find(option => option.checked)?.focus({ preventScroll: true });
      }
    });
  }

  async change(event) {
    const choices = this.choicesTarget;
    if (choices.disabled) return;
    this.hadFocus = document.activeElement === event.target;
    choices.disabled = true;
    const look = event.target.value;
    this.report(msg('libraryLook.saving'));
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
      applyPageTheme(look, event.target.dataset);
      for (const option of this.optionTargets) option.defaultChecked = option.value === look;
      this.report(msg('libraryLook.saved'));
    } catch (error) {
      if (!this.element.isConnected) return;
      // Read the latest server-rendered defaults, including any htmx swap.
      for (const option of this.optionTargets) option.checked = option.defaultChecked;
      this.report(msg('libraryLook.saveFailed', { error: error.message }), true);
      this.restoreFocus();
      return;
    } finally {
      choices.disabled = false;
    }
    // hx-disable keeps the same fieldset locked while htmx replaces its radios.
    document.body.dispatchEvent(new CustomEvent('jigsmith:library-look-changed'));
  }
}
