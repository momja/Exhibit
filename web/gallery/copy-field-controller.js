import { Controller } from '../stimulus/stimulus.js';
import { msg } from './messages.js';

export default class extends Controller {
  static targets = ['input', 'button', 'icon', 'status', 'shareButton'];

  connect() {
    this.connection = Symbol();
    this.sharing = false;
    if (this.hasShareButtonTarget) {
      this.shareButtonTarget.hidden = typeof navigator.share !== 'function' ||
        (typeof navigator.canShare === 'function' && !navigator.canShare({ url: this.inputTarget.value }));
    }
  }

  disconnect() {
    this.connection = null;
    clearTimeout(this.resetTimer);
    this.reset();
  }

  reset() {
    this.buttonTarget.disabled = false;
    this.iconTarget.className = 'ph ph-copy';
    this.announce('', false);
  }

  // The status is one live region: a success message stays screen-reader-only
  // because the check icon already confirms it, while a failure is shown inside
  // the line the component reserves, so neither moves the page.
  announce(message, visible) {
    this.statusTarget.textContent = message;
    this.statusTarget.classList.toggle('sr-only', !visible);
  }

  // The field is read-only, and Chromium moves no caret there, so Home and End
  // would do nothing. Scroll the native scrollport to the value's start or end
  // instead, so a keyboard reaches every byte that touch and trackpad can.
  scrollToEdge(event) {
    if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
    if (event.key !== 'Home' && event.key !== 'End') return;
    event.preventDefault();
    const field = this.inputTarget;
    field.scrollLeft = event.key === 'Home' ? 0 : field.scrollWidth;
  }

  async copy() {
    if (this.sharing || this.buttonTarget.disabled) return;
    const connection = this.connection;
    clearTimeout(this.resetTimer);
    this.reset();
    this.buttonTarget.disabled = true;
    try {
      await navigator.clipboard.writeText(this.inputTarget.value);
      if (this.connection !== connection) return;
      this.iconTarget.className = 'ph ph-check';
      this.announce(msg('copyField.copied'), false);
      this.resetTimer = setTimeout(() => this.reset(), 2000);
    } catch {
      if (this.connection !== connection) return;
      this.inputTarget.focus();
      this.inputTarget.select();
      this.announce(msg('copyField.failed'), true);
    } finally {
      if (this.connection === connection) this.buttonTarget.disabled = false;
    }
  }

  async share() {
    // The field can be absent while its region shows an error fragment.
    if (!this.hasInputTarget || !this.hasButtonTarget) return;
    if (this.sharing || this.buttonTarget.disabled || this.shareButtonTarget.hidden) return;
    const connection = this.connection;
    this.sharing = true;
    clearTimeout(this.resetTimer);
    this.reset();
    try {
      await navigator.share({
        title: this.shareButtonTarget.dataset.shareTitle,
        url: this.inputTarget.value,
      });
    } catch (error) {
      if (this.connection === connection && error.name !== 'AbortError') {
        this.announce('Could not share. Use Copy link.', true);
      }
    } finally {
      if (this.connection === connection) this.sharing = false;
    }
  }
}
