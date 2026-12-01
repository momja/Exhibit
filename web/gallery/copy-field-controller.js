import { Controller } from '../stimulus/stimulus.js';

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
    this.statusTarget.textContent = '';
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
      this.statusTarget.textContent = 'Copied.';
      this.resetTimer = setTimeout(() => this.reset(), 2000);
    } catch {
      if (this.connection !== connection) return;
      this.inputTarget.focus();
      this.inputTarget.select();
      this.statusTarget.textContent = 'Could not copy. Copy the selected text manually.';
    } finally {
      if (this.connection === connection) this.buttonTarget.disabled = false;
    }
  }

  async share() {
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
        this.statusTarget.textContent = 'Could not open the share sheet. Use the copy button to copy the link.';
      }
    } finally {
      if (this.connection === connection) this.sharing = false;
    }
  }
}
