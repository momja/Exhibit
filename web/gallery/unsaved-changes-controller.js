import { Controller } from '../stimulus/stimulus.js';
import { modalFor } from './modal.js';
import { hasEditorChanges, saveEditorChanges, discardEditorChanges, waitForEditorSave, editorSaveStatus, focusEditorIssue } from './editor-session.js';
import { recoverFocus } from './focus-reveal.js';
import { msg } from './messages.js';

export default class UnsavedChangesController extends Controller {
  static targets = ['dialog', 'status', 'saveButton', 'saveMessage', 'saveMessageText'];

  connect() {
    this.modal = modalFor(this.dialogTarget);
    // The save message floats under the fixed header, so its height is
    // measured into a custom property the edit page spends as top padding
    // instead of guessing a fixed allowance that gaps or overlaps.
    this.messageObserver = new ResizeObserver(() => this.measureSaveMessage());
    this.messageObserver.observe(this.saveMessageTarget);
    this.restore();
  }

  disconnect() {
    this.messageObserver?.disconnect();
  }

  measureSaveMessage() {
    const root = document.documentElement;
    if (!root?.style?.setProperty) return;
    const target = this.hasSaveMessageTarget ? this.saveMessageTarget : null;
    const height = target && !target.hidden ? target.offsetHeight : 0;
    root.style.setProperty('--save-message-height', `${height}px`);
  }

  restore() {
    // A browser Back can revive this same controller from the page cache.
    this.allowLeave = false;
    this.modal.pending = false;
    this.modal.close();
    this.refresh();
  }

  refresh() {
    const dirty = hasEditorChanges();
    const { saving, issue, locked } = editorSaveStatus();
    this.statusTarget.dataset.state = saving ? 'saving' : dirty ? (issue ? 'attention' : 'dirty') : 'saved';
    this.statusTarget.textContent = saving ? msg('unsaved.saving') : dirty ? (issue ? msg('unsaved.review') : msg('unsaved.unsaved')) : msg('unsaved.saved');
    const button = this.saveButtonTarget;
    button.classList.toggle('btn-sec', !dirty);
    button.disabled = saving || locked || !dirty;
    this.measureSaveMessage();
    button.setAttribute('aria-busy', String(saving));
    // The session's report is already the whole sentence (section plus
    // reason); the shared notice supplies its own icon.
    this.saveMessageTextTarget.textContent = dirty && !saving ? issue : '';
    this.saveMessageTarget.hidden = !dirty || saving || !issue;
    this.measureSaveMessage();
  }

  async save() {
    await saveEditorChanges();
    // A clean save disables this button under the keyboard user and drops
    // focus to <body>: land on the showing section's heading (or the
    // title field on the index) once the operation has settled.
    if (!hasEditorChanges() && (document.activeElement === document.body || document.activeElement === this.saveButtonTarget)) {
      const section = document.body.dataset.currentSettingsSection
        ? document.getElementById(document.body.dataset.currentSettingsSection) : null;
      recoverFocus(section?.querySelector('h2'), document.getElementById('title'));
    }
  }

  navigate(event) {
    const link = event.target.closest('a[href]');
    if (!link || event.defaultPrevented || event.button > 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || link.hasAttribute('download') || (link.target && link.target !== '_self')) return;
    const destination = new URL(link.href, location.href);
    if (destination.pathname === location.pathname && destination.search === location.search && destination.hash) return;
    if (!hasEditorChanges()) return;
    event.preventDefault();
    this.destination = link.href;
    this.modal.show(link);
  }

  beforeUnload(event) {
    if (this.allowLeave || !hasEditorChanges()) return;
    event.preventDefault();
    event.returnValue = '';
  }

  allowExit() {
    this.allowLeave = true;
  }

  beforeClose(event) {
    if (event.detail.reason === 'backdrop') event.preventDefault();
  }

  closed() {
    this.destination = null;
  }

  async discard() {
    if (this.modal.pending) return;
    const discarded = await this.modal.run(async () => {
      // A Save already submitted must settle before its confirmed snapshot
      // can be used to discard later edits. This never starts another save.
      await waitForEditorSave();
      discardEditorChanges();
      return true;
    });
    if (discarded) this.leave();
  }

  async saveAndLeave() {
    if (this.modal.pending) return;
    const saved = await this.modal.run(saveEditorChanges);
    if (saved === undefined) return; // The dialog was removed during this save.
    if (saved) this.leave();
    else {
      // Close first, then land on the failing section: closing alone
      // would hand focus back to the link that opened this dialog (often
      // View artifact), which must not look like the destination now.
      this.modal.close();
      focusEditorIssue();
    }
  }

  leave() {
    const destination = this.destination;
    this.modal.close();
    this.allowLeave = true;
    location.assign(destination);
  }

}
