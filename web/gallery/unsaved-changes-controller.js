import { Controller } from '../stimulus/stimulus.js';
import { modalFor } from './modal.js';
import { bindNoticeWithdrawal, hasEditorChanges, saveEditorChanges, discardEditorChanges, waitForEditorSave, editorSaveStatus, focusEditorIssue, showEditorIssue } from './editor-session.js';
import { recoverFocus } from './focus-reveal.js';
import { msg } from './messages.js';

export default class UnsavedChangesController extends Controller {
  static targets = ['dialog', 'status', 'saveButton', 'saveMessage', 'saveMessageText', 'showIssue', 'leaveStatus'];

  connect() {
    this.modal = modalFor(this.dialogTarget);
    // The save message floats under the fixed header, so its height is
    // measured into a custom property the edit page spends as top padding
    // instead of guessing a fixed allowance that gaps or overlaps.
    this.messageObserver = new ResizeObserver(() => this.measureSaveMessage());
    this.messageObserver.observe(this.saveMessageTarget);
    this.releaseNotices = bindNoticeWithdrawal();
    this.restore();
  }

  disconnect() {
    this.messageObserver?.disconnect();
    this.releaseNotices?.();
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
    const { saving, issue, shown, frozen, locked, showIssue } = editorSaveStatus();
    this.statusTarget.dataset.state = saving ? 'saving' : dirty ? (issue ? 'attention' : 'dirty') : 'saved';
    this.statusTarget.textContent = saving ? msg('unsaved.saving') : dirty ? (issue ? msg('unsaved.review') : msg('unsaved.unsaved')) : msg('unsaved.saved');
    const button = this.saveButtonTarget;
    button.classList.toggle('btn-sec', !dirty);
    button.disabled = saving || locked || !dirty;
    button.setAttribute('aria-busy', String(saving));
    // The session decides which one message shows (its `shown`):
    // the freeze's running message over an older issue, then the
    // issue, then a page-level notice. A notice shows even on a
    // clean page: dropping the choices is exactly what made it clean.
    this.saveMessageTextTarget.textContent = !saving && shown ? shown : '';
    this.saveMessageTarget.hidden = saving || !shown;
    // A report kept while its owner worked elsewhere waits behind Show:
    // opening its section is that press's own doing, not the save's.
    if (this.hasShowIssueTarget) this.showIssueTarget.hidden = saving || !showIssue;
    // A freeze's running message is progress, not a warning: the busy
    // timer replaces the warning triangle while it speaks.
    const icon = this.saveMessageTarget.querySelector('i');
    if (icon) { icon.classList.toggle('ph-warning', !frozen); icon.classList.toggle('ph-timer', !!frozen); }
    this.measureSaveMessage();
  }

  showIssue() {
    showEditorIssue();
  }

  async save(event) {
    await saveEditorChanges(event?.currentTarget);
    // A clean save disables this button under the keyboard user and drops
    // focus to <body>: land on the showing section's heading (or the
    // title field on the index) once the operation has settled.
    if (!hasEditorChanges() && (document.activeElement === document.body || document.activeElement === this.saveButtonTarget)) {
      const section = document.body.dataset.currentSettingsSection
        ? document.getElementById(document.body.dataset.currentSettingsSection) : null;
      recoverFocus(section?.querySelector('h2'), document.getElementById('title'), this.saveButtonTarget);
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
    if (this.hasLeaveStatusTarget) { this.leaveStatusTarget.textContent = ''; this.leaveStatusTarget.hidden = true; }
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

  async saveAndLeave(event) {
    if (this.modal.pending) return;
    const pressedButton = event?.currentTarget;
    const saved = await this.modal.run(() => saveEditorChanges(pressedButton));
    if (saved === undefined) return; // The dialog was removed during this save.
    if (saved) this.leave();
    else if (editorSaveStatus().locked) {
      // A generation (or another page-wide operation) owns the page:
      // refuse inside the dialog, with the reason where the user is,
      // instead of closing as if the save had failed.
      if (this.hasLeaveStatusTarget) {
        this.leaveStatusTarget.textContent = msg(editorSaveStatus().frozen ? 'unsaved.leaveFrozen' : 'unsaved.leaveLocked');
        this.leaveStatusTarget.hidden = false;
      }
    } else {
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
