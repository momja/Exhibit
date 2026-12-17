import { Controller } from '../stimulus/stimulus.js';
import { apiFetch } from './api-module.js';
import { modalFor } from './modal.js';
import { msg } from './messages.js';

function isIOSHomeScreenApp() {
  // iPadOS may present a desktop Mac user agent.
  const isiOS = /iPhone|iPad|iPod/.test(navigator.userAgent) ||
    (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
  return navigator.standalone === true ||
    (isiOS && matchMedia('(display-mode: standalone)').matches);
}

export default class extends Controller {
  static targets = ['menu', 'download', 'open', 'dialog', 'status', 'fallback', 'address', 'shareButton'];

  connect() {
    this.downloadTarget.hidden = isIOSHomeScreenApp();
    this.openTarget.hidden = !this.downloadTarget.hidden;
  }

  disconnect() {
    this.reset();
  }

  reset() {
    this.preparation?.abort();
    this.preparation = null;
    this.file = null;
  }

  async open() {
    const modal = modalFor(this.dialogTarget);
    if (!modal.show(this.menuTarget)) return;

    this.fallbackTarget.hidden = true;
    this.shareButtonTarget.hidden = false;
    this.shareButtonTarget.disabled = true;
    if (typeof navigator.share !== 'function' || typeof navigator.canShare !== 'function') {
      this.showSafariFallback(msg('artifactExport.sharingUnavailable'));
      return;
    }

    this.statusTarget.textContent = msg('artifactExport.preparing');
    const preparation = new AbortController();
    this.preparation = preparation;
    try {
      const response = await apiFetch(this.downloadTarget.getAttribute('href'), {
        signal: preparation.signal,
        redirect: 'error',
      });
      // The export endpoint supplies a quoted ASCII filename. Require the
      // attachment header so an HTML error page can't be shared as the export.
      const disposition = response.headers.get('Content-Disposition');
      const filename = /^attachment; filename="([a-zA-Z0-9._-]+\.html)"$/.exec(disposition)?.[1];
      if (!response.ok || !filename) throw new Error('Missing export attachment');
      const blob = await response.blob();
      if (preparation.signal.aborted) return;

      const file = new File([blob], filename, { type: 'text/html' });
      if (!navigator.canShare({ files: [file] })) {
        this.showSafariFallback(msg('artifactExport.cannotShare'));
        return;
      }
      this.file = file;
      this.statusTarget.textContent = msg('artifactExport.saveHint');
      this.shareButtonTarget.disabled = false;
    } catch {
      if (!preparation.signal.aborted) this.showSafariFallback(msg('artifactExport.prepareFailed'));
    } finally {
      if (this.preparation === preparation) this.preparation = null;
    }
  }

  async share() {
    const file = this.file;
    if (!file || this.shareButtonTarget.disabled) return;
    this.shareButtonTarget.disabled = true;
    try {
      // Call share directly from the tap, after the file is ready.
      await navigator.share({ files: [file] });
    } catch (error) {
      if (this.file !== file) return;
      if (error.name !== 'AbortError') {
        this.showSafariFallback(msg('artifactExport.shareSheetFailed'));
        return;
      }
    }
    if (this.file === file) modalFor(this.dialogTarget).close();
  }

  showSafariFallback(message) {
    this.file = null;
    this.statusTarget.textContent = message;
    this.shareButtonTarget.hidden = true;
    this.addressTarget.value = location.origin + location.pathname;
    this.fallbackTarget.hidden = false;
  }
}
