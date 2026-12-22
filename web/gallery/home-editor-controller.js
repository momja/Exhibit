import { Controller } from '../stimulus/stimulus.js';
import { apiFetch } from './api-module.js';
import { announceEditorNotice, editorChanged, hasEditorChanges, lockEditorSave, registerEditorSection } from './editor-session.js';
import { focusAndReveal, recoverFocus } from './focus-reveal.js';
import { modalFor } from './modal.js';
import { drawPreview, drawAccess } from './home-preview.js';
import { generateHome } from './home-generation.js';
import { msg } from './messages.js';

class SaveConflict extends Error {}

export function basedOn(document, body, confirm = false) {
  return {
    body, confirm_source: confirm,
    expected_home_widget_revision: document.home_widget_revision,
    expected_source_revision: document.source_revision
  };
}

export function revisionsDiffer(a, b) {
  return a.source_revision !== b.source_revision || a.home_widget_revision !== b.home_widget_revision;
}

// Preserve a byte-for-byte working copy. The only JSON parse of a definition
// happens on the server, where duplicate keys and unsafe numbers are rejected.
export default class extends Controller {
  static values = { id: String, generate: Boolean };
  static targets = [
    'form', 'source', 'status', 'size', 'preview', 'save', 'remove', 'tile', 'dialog', 'deleteIssue',
    'choices', 'editorBody', 'definitionDetails',
    'loadIssue', 'loadMessage', 'starterRow', 'starter', 'generate', 'generateLabel', 'cancel', 'accessPanel', 'access',
    'checkIssue', 'backToChoices', 'generation', 'generationStatus', 'definitionIssue',
    'previewBlock', 'saveRow', 'discardDraft', 'saveStatus',
    'conflict', 'difference', 'remote', 'compatibility', 'confirm',
    'versions', 'comparison', 'comparisonNote', 'current', 'earlier', 'reuse', 'generationNote'
  ];

  connect() {
    this.mode = 'choices';
    this.lifetime = new AbortController();
    this.path = '/api/artifacts/' + encodeURIComponent(this.idValue);
    this.url = this.path + '/home-widget';
    this.unregister = registerEditorSection('home-screen', {
      isDirty: () => this.dirty(), save: origin => this.save(origin), discard: () => this.discard(),
      idle: () => this.currentOperation || null,
    });
    document.body.addEventListener('exhibit:artifact-saved', () => {
      if (this.base && this.base.source_revision !== document.getElementById('body')?.dataset.revision) {
        this.clearPreview();
        this.statusTarget.textContent = msg('home.editor.sourceChanged');
        if (!this.dirty() && !this.busy) {
          // Read the widget back against the new source revision: a
          // save that landed both may have left it incompatible, and
          // "Saved" alone would hide that.
          this.refresh().then(() => {
            if (this.base?.body && this.base.compatible === false) {
              const text = msg('home.editor.sourceSavedConfirm');
              this.statusTarget.textContent = text;
              announceEditorNotice(text);
            }
          });
        }
      }
    }, { signal: this.lifetime.signal });
    // The settings navigation shows this section and announces it; that
    // announcement (or the dataset it sets first) is the refresh trigger,
    // in any script load order.
    document.body.addEventListener('exhibit:section-shown', event => {
      if (event.detail?.id === this.element.id) this.open();
    }, { signal: this.lifetime.signal });
    if (document.body.dataset.currentSettingsSection === this.element.id) this.open();
  }

  disconnect() {
    this.lifetime.abort();
    this.unregister();
    this.cancel();
    this.busy = false;
    editorChanged();
  }

  open() {
    // Opening the section to show a save error must not refresh it away:
    // the failed result sits beside Save, and a reload would replace it
    // with checking/preview status. The flag is set by every save that
    // hands an outcome to the shared session and consumed here once.
    if (this.suppressNextOpen) { this.suppressNextOpen = false; return; }
    if (!this.busy) this.refresh();
  }

  // The save result lives beside Save, apart from load/check/preview
  // status: a failed PUT must never read as a checking or ready preview.
  setSaveStatus(text) {
    if (this.hasSaveStatusTarget) {
      this.saveStatusTarget.textContent = text;
      this.saveStatusTarget.hidden = !text;
    }
  }

  dirty() {
    return !!this.base && (this.sourceTarget.value !== this.base.body || this.confirmTarget.checked);
  }

  update() {
    const ready = !!this.base && !this.busy && !this.newer;
    const content = !!this.sourceTarget.value.trim();
    this.formTarget.disabled = !this.base;
    this.versionsTarget.disabled = !!this.busy;
    this.previewTarget.disabled = !ready || !content;
    this.removeTarget.hidden = !this.base?.body;
    this.removeTarget.disabled = !ready || this.dirty();
    this.saveTarget.disabled = !ready || !this.dirty() || !content || (this.needsCheck && !this.confirmTarget.checked);
    // No widget and no draft yet: three choices until one is picked. From a
    // layout, only the picker, its preview and Save show (the JSON stays
    // closed); from Write JSON the editor leads. A saved widget, a draft
    // carried over, or a conflict to resolve shows the preview-first editor.
    const mode = this.base?.body || this.newer ? 'editor'
      : this.mode === 'layout' || this.mode === 'json' || this.mode === 'choices' ? this.mode
      : content ? 'json' : 'choices';
    this.effectiveMode = mode;
    this.editorBodyTarget.dataset.mode = mode;
    const showChoices = mode === 'choices' && !!this.base;
    // Generate lives in both the empty-state choices and the actions row;
    // keep every copy in step (the label follows the saved widget too). The
    // layout path shows Save only, so its copy steps aside there.
    for (const button of this.element.querySelectorAll('[data-home-editor-target="generate"]')) {
      button.disabled = !ready || !this.generateValue || this.dirty();
      button.hidden = mode === 'layout' && this.editorBodyTarget.contains(button);
    }
    this.cancelTarget.hidden = !this.generation;
    // One generation group, beside whichever Generate trigger is showing;
    // in layout mode no trigger shows, so the group steps aside with it
    // — unless a run is active, when it never hides.
    this.generationTarget.hidden = !this.base || (mode === 'layout' && !this.generation);
    for (const choice of this.element.querySelectorAll('[data-action="home-editor#chooseLayout"], [data-action="home-editor#writeJson"]')) {
      choice.disabled = !!this.generation;
    }
    this.placeGeneration(showChoices);
    this.backToChoicesTarget.hidden = mode !== 'layout' && mode !== 'json';
    if (this.hasDiscardDraftTarget) this.discardDraftTarget.hidden = !content || content === (this.base?.body || '');
    // The layout step is only the picker and Use layout until a layout
    // fills the draft (or the owner comes back to pick a different one):
    // no preview, Check, Save or agent copy yet.
    const layoutStep = mode === 'layout' && (!content || this.layoutRepick);
    if (this.hasPreviewBlockTarget) this.previewBlockTarget.hidden = layoutStep;
    if (this.hasSaveRowTarget) this.saveRowTarget.hidden = layoutStep;
    this.reuseTarget.disabled = !ready || this.dirty() || !this.previous?.body;
    this.starterRowTarget.hidden = mode !== 'layout' || !ready || (content && !this.layoutRepick) || !this.starters?.length;
    this.definitionDetailsTarget.hidden = mode === 'layout';
    this.compatibilityTarget.hidden = !this.needsCheck;
    this.conflictTarget.hidden = !this.newer;
    this.choicesTarget.hidden = !showChoices;
    this.editorBodyTarget.hidden = showChoices || !this.base;
    this.element.setAttribute('aria-busy', String(!!this.busy));
  }

  placeGeneration(showChoices) {
    if (!this.hasGenerationTarget) return;
    const buttons = [...this.element.querySelectorAll('[data-home-editor-target="generate"]')];
    const active = showChoices
      ? buttons.find(button => this.choicesTarget.contains(button))
      : buttons.find(button => this.editorBodyTarget.contains(button) && !button.hidden);
    if (active && active.nextSibling !== this.generationTarget) active.after(this.generationTarget);
  }

  setGenerationStatus(text) {
    if (this.hasGenerationStatusTarget) this.generationStatusTarget.textContent = text;
  }

  chooseLayout() {
    this.setGenerationStatus('');
    this.mode = 'layout';
    this.layoutRepick = !!this.sourceTarget.value.trim();
    this.update();
    focusAndReveal(this.starterTarget);
  }

  writeJson() {
    this.setGenerationStatus('');
    this.mode = 'json';
    this.definitionDetailsTarget.open = true;
    this.update();
    focusAndReveal(this.sourceTarget);
  }

  // Going back changes only the view: a draft in progress stays, and
  // discarding it is its own explicit control in the choices.
  backToChoices() {
    if (this.busy || !this.base) return;
    this.setGenerationStatus('');
    this.mode = 'choices';
    this.layoutRepick = false;
    this.clearPreview();
    this.statusTarget.textContent = '';
    this.setSaveStatus('');
    if (this.hasCheckIssueTarget) { this.checkIssueTarget.textContent = ''; this.checkIssueTarget.hidden = true; }
    if (this.hasDefinitionIssueTarget) { this.definitionIssueTarget.textContent = ''; this.definitionIssueTarget.hidden = true; }
    this.update();
    editorChanged();
    const choice = this.element.querySelector('[data-home-editor-target="choices"] .home-choice:not(:disabled)');
    focusAndReveal(choice);
  }

  confirmationChanged() {
    this.update();
    editorChanged();
  }

  edit() {
    this.setSaveStatus('');
    if (this.hasCheckIssueTarget) { this.checkIssueTarget.textContent = ''; this.checkIssueTarget.hidden = true; }
    if (this.hasDefinitionIssueTarget) { this.definitionIssueTarget.textContent = ''; this.definitionIssueTarget.hidden = true; }
    this.clearPreview();
    this.statusTarget.textContent = this.sourceTarget.value.trim()
      ? msg('home.editor.draftChanged') : msg('home.editor.useDelete');
    this.confirmationChanged();
  }

  insert() {
    if (this.busy) return;
    const item = this.starters.find(item => item.kind === this.starterTarget.value);
    if (!item) return;
    // Replacing a draft with a layout is destructive: say so and ask.
    if (this.sourceTarget.value.trim() && !window.confirm(msg('home.editor.replaceDraftConfirm'))) return;
    this.layoutRepick = false;
    this.sourceTarget.value = item.body;
    this.edit();
    // The picker row steps aside once content exists; land on Save —
    // but only once the check settles and the button is enabled again,
    // which is what the operation runner's deferred focus is for.
    this.focusAfterRun = this.saveTarget;
    this.validate();
  }

  async request(path, options = {}) {
    const { signal } = this.lifetime;
    let response;
    try {
      response = await apiFetch(path, { ...options, signal });
    } catch (error) {
      if (signal.aborted) throw error;
      const unreachable = new Error(msg('editorSession.unreachable'));
      unreachable.network = true;
      throw unreachable;
    }
    const data = await response.json().catch(() => null);
    signal.throwIfAborted();
    if (!response.ok) {
      const message = data?.error || msg('home.editor.requestFailed');
      const error = response.status === 409 ? new SaveConflict(message) : new Error(message);
      error.status = response.status;
      throw error;
    }
    if (!data) throw new Error(msg('home.editor.unreadable'));
    return data;
  }

  // Every operation reports on its own line, beside its own trigger:
  // load failures in the load notice, check failures by Check (with the
  // parser's detail by the editor for validation responses only), save
  // failures by Save, generation failures in the generation group, and
  // nothing is mirrored into another operation's status.
  reportError(error, kind) {
    if (this.validating) {
      // A validation response for text that has since changed is stale:
      // drop it instead of reporting an error against the new draft.
      if (this.validatingBody !== undefined && this.validatingBody !== this.sourceTarget.value) return;
      if (this.hasCheckIssueTarget) {
        const validation = error.status === 400 || error.status === 422;
        this.checkIssueTarget.textContent = validation
          ? msg('home.editor.fixJsonError') : msg('home.editor.checkFailed');
        this.checkIssueTarget.hidden = false;
        if (this.hasDefinitionIssueTarget) {
          this.definitionIssueTarget.textContent = validation ? error.message : '';
          this.definitionIssueTarget.hidden = !validation;
        }
        this.statusTarget.textContent = '';
        this.focusAfterRun = this.previewTarget;
        this.focusCompanion = this.checkIssueTarget;
      }
      return;
    }
    if (kind === 'save') {
      // The plain reason (or the Definition pointer for a validation
      // refusal) is this save's outcome; the local line beside Save
      // carries it only when Save itself was pressed — under the
      // shared header Save the header shows the one report. Either
      // way a failed save ends any preview verdict still on screen.
      const failure = this.saveFailureFor(error);
      this.saveFailure = failure;
      this.statusTarget.textContent = '';
      this.setSaveStatus(this.saveLocal ? failure.local : '');
      return;
    }
    if (kind === 'delete') {
      this.deleteIssueTarget.textContent = error.message;
      return;
    }
    if (kind === 'generate') {
      this.setGenerationStatus(error.message);
      return;
    }
    this.statusTarget.textContent = error.message;
  }

  // The plain reason a failed save reports, captured when it fails:
  // a validation refusal points at Definition JSON (with the server's
  // detail beside the editor), anything else surfaces the server's
  // own reason, and a network failure the shared unreachable sentence
  // (request() already rewrites fetch rejections to it).
  saveFailureFor(error) {
    if (error.status === 400 || error.status === 422) {
      if (this.hasDefinitionIssueTarget) {
        this.definitionIssueTarget.textContent = error.message;
        this.definitionIssueTarget.hidden = false;
      }
      return {
        message: msg('home.editor.fixJsonError'),
        local: msg('home.editor.fixJsonError'),
        focus: () => {
          this.mode = 'json';
          this.definitionDetailsTarget.open = true;
          this.update();
          return { el: this.sourceTarget, also: this.hasDefinitionIssueTarget ? this.definitionIssueTarget : null };
        },
      };
    }
    return {
      message: error.message,
      local: msg('home.editor.saveFailedReason', { reason: error.message }),
      focus: () => ({ el: this.saveTarget, also: this.saveLocal ? this.saveStatusTarget : null }),
    };
  }

  async run(work, kind = 'misc') {
    if (this.busy || this.lifetime.signal.aborted) return false;
    const { signal } = this.lifetime;
    // Whoever held focus when this operation started owns the right
    // to get it back at the end — and only they: typing elsewhere
    // during the run is never overridden (focus-reveal's rule).
    const starter = document.activeElement;
    this.busy = true;
    this.update();
    const operation = (async () => { await work(signal); return !signal.aborted; })();
    this.currentOperation = operation;
    try {
      return await operation;
    } catch (error) {
      if (signal.aborted) return false;
      if (error instanceof SaveConflict) {
        try {
          const current = await this.request(this.url);
          if (this.base && revisionsDiffer(this.base, current)) {
            this.compareNewer(current);
            return false;
          }
        } catch { /* The original failure still matters. */ }
      }
      if (!signal.aborted) this.reportError(error, kind);
      return false;
    } finally {
      if (this.currentOperation === operation) this.currentOperation = null;
      this.validating = false;
      this.validatingBody = undefined;
      if (!signal.aborted) {
        this.busy = false;
        this.update();
        // Deferred focus lands here, once: after the operation finished
        // and controls hold their final enabled state.
        if (this.focusAfterRun) {
          const target = this.focusAfterRun;
          const companion = this.focusCompanion;
          this.focusAfterRun = null;
          this.focusCompanion = null;
          recoverFocus(target, null, starter, companion);
        }
        if (this.pendingHistory) this.history();
      }
    }
  }

  refresh() {
    return this.run(signal => this.load(signal));
  }

  async load(signal) {
    this.loadIssueTarget.hidden = true;
    this.statusTarget.textContent = msg('home.editor.checking');
    try {
      const current = await this.request(this.url);
      if (this.dirty() && revisionsDiffer(this.base, current)) return this.compareNewer(current);
      this.adopt(current, this.dirty());
      if (!this.starters) {
        const { templates } = await this.request('/api/home-templates');
        this.starters = templates;
        this.starterTarget.replaceChildren(...templates.map(item => new Option(item.title, item.kind)));
      }
    } catch (error) {
      if (signal.aborted) return;
      this.statusTarget.textContent = '';
      this.loadMessageTarget.textContent = error.message;
      this.loadIssueTarget.hidden = false;
      return;
    }
    if (this.sourceTarget.value) await this.preview();
    else this.statusTarget.textContent = '';
  }

  adopt(current, keepText = false) {
    this.loadIssueTarget.hidden = true;
    const differentSource = this.base && this.base.source_revision !== current.source_revision;
    // Revisiting the section with unchanged revisions is not a new
    // adoption: the owner's layout/json choice and their compatibility
    // tick survive the round trip.
    const unchanged = !!this.base && !revisionsDiffer(this.base, current);
    this.needsCheck = !current.compatible || (keepText && (this.needsCheck || differentSource));
    // A former head can now be compared. Drop the stale version list.
    if (this.base && this.base.head_seq !== current.head_seq) {
      this.comparisonTarget.closest('details').open = false;
      this.versionsTarget.replaceChildren();
    }
    this.base = current;
    this.newer = null;
    this.previous = null;
    this.comparisonTarget.hidden = true;
    if (!unchanged) this.confirmTarget.checked = false;
    const summary = document.querySelector('[data-home-summary]');
    const needsReviewRow = !!current.body && this.needsCheck && !current.compatible;
    if (summary) summary.textContent = needsReviewRow ? msg('home.editor.needsReview')
      : current.body ? msg('home.editor.available') : msg('home.editor.noWidget');
    const row = document.querySelector('[data-settings-row="home-screen"]');
    if (row) {
      row.classList.toggle('is-attention', needsReviewRow);
      const attention = row.querySelector('[data-settings-attention]');
      if (attention) attention.hidden = !needsReviewRow;
    }
    if (this.hasGenerationNoteTarget) {
      this.generationNoteTarget.textContent = current.body
        ? msg('home.editor.generateNoteSaved') : msg('home.editor.generateNote');
    }
    for (const label of this.element.querySelectorAll('[data-home-editor-target="generateLabel"]')) {
      label.textContent = current.body ? msg('home.editor.fix') : msg('home.editor.generate');
    }
    if (current.body) this.mode = 'editor';
    else if (!unchanged) this.mode = 'choices';
    // Unchanged and bodiless: keep the mode the owner chose (layout,
    // json or choices) instead of snapping back to choices.
    if (!keepText) this.sourceTarget.value = current.body;
    this.clearPreview();
    this.update();
    editorChanged();
  }

  compareNewer(current) {
    this.loadIssueTarget.hidden = true;
    this.newer = current;
    this.clearPreview();
    const source = this.base.source_revision !== current.source_revision;
    const changed = this.base.home_widget_revision !== current.home_widget_revision;
    const version = current.head_seq;
    this.differenceTarget.textContent = source && changed ? msg('home.editor.newerBoth', { version })
      : source ? msg('home.editor.newerSource', { version }) : msg('home.editor.newerWidget', { version });
    this.remoteTarget.textContent = current.body || msg('home.editor.none');
    this.statusTarget.textContent = msg('home.editor.draftKept');
  }

  keep() {
    if (this.busy || !this.newer) return;
    // What the draft still needs decides where keeping it lands:
    // text that differs from the server is edited in the definition
    // (open, editor showing — never the choices, which would hide
    // both the draft and the tick the next Save asks for); text that
    // already matches the server is missing only the confirmation,
    // so the checkbox itself takes focus.
    const onlyConfirmation = this.sourceTarget.value === (this.newer.body || '');
    this.adopt(this.newer, true);
    if (onlyConfirmation && this.needsCheck) {
      this.update();
      focusAndReveal(this.confirmTarget);
    } else if (this.sourceTarget.value.trim()) {
      this.mode = 'json';
      this.definitionDetailsTarget.open = true;
      this.update();
      focusAndReveal(this.sourceTarget, this.hasDefinitionIssueTarget ? this.definitionIssueTarget : null);
    } else {
      this.update();
    }
    this.validate();
  }

  discard() {
    if (!this.base) return;
    this.setSaveStatus('');
    this.confirmTarget.checked = false;
    this.layoutRepick = false;
    this.adopt(this.newer ?? this.base);
    if (!this.base.body) this.mode = 'choices';
    this.update();
    this.statusTarget.textContent = msg('home.editor.discarded');
    focusAndReveal(this.element.querySelector('h2'));
  }

  async save(origin) {
    if (!this.base || this.busy || this.newer) return false;
    const starter = document.activeElement;
    // The shared header Save passes { shared: true }; this section's
    // own button passes its click event. Only the latter writes the
    // local line beside Save — the session composes the header report
    // from the plain reason returned either way.
    const local = !origin?.shared;
    this.saveLocal = local;
    // Every refusal is an outcome the shared session can report and
    // focus; the same words also sit beside Save for the local button.
    // suppressNextOpen keeps the session's section-opening from
    // refreshing the result away (see open()).
    const refused = (message, el = this.saveTarget) => {
      if (local) this.setSaveStatus(message);
      this.suppressNextOpen = true;
      return { message, focus: () => ({ el, also: local ? this.saveStatusTarget : null }) };
    };
    if (this.needsCheck && !this.confirmTarget.checked) {
      return refused(msg('home.editor.confirmFirst'), this.confirmTarget);
    }
    // A stale check error must not sit beside this save's own result.
    if (this.hasCheckIssueTarget) { this.checkIssueTarget.textContent = ''; this.checkIssueTarget.hidden = true; }
    const body = this.sourceTarget.value;
    if (!body.trim()) return refused(msg('home.editor.useDelete'));
    const confirmed = this.confirmTarget.checked;
    const draft = basedOn(this.base, body, confirmed);
    this.saveFailure = null;
    this.setSaveStatus('');
    const saved = await this.run(async () => {
      this.setSaveStatus(msg('home.editor.saving'));
      const current = await this.request(this.url, { method: 'PUT', body: JSON.stringify(draft) });
      this.adopt(current, this.sourceTarget.value !== body);
      // A successful PUT consumes the compatibility confirmation: ticking
      // it was the only outstanding edit in a confirm-only save, and
      // leaving it ticked would keep the section unsaved forever.
      if (confirmed && this.sourceTarget.value === body) {
        this.needsCheck = false;
        this.confirmTarget.checked = false;
        this.update();
        editorChanged();
      }
      this.published();
      this.setSaveStatus(this.sourceTarget.value !== body ? msg('home.editor.savedWithEdits') : msg('home.editor.saved'));
    }, 'save');
    if (saved && !this.dirty()) {
      if (local) this.focusAfterRun = this.element.querySelector('h2');
      await this.validate();
    }
    if (!saved) {
      this.suppressNextOpen = true;
      let outcome;
      if (this.newer) {
        // A real conflict: the comparison panel already shows what
        // changed. The save status must not sit on "Saving…", and
        // focus lands on keeping the draft, revealed with the
        // difference it is keeping against.
        const message = msg('home.editor.changedSinceStarted');
        this.setSaveStatus(local ? message : '');
        outcome = {
          message,
          focus: () => ({
            el: this.element.querySelector('[data-action="home-editor#keep"]'),
            also: this.hasDifferenceTarget ? this.differenceTarget : null,
          }),
        };
      } else {
        const failure = this.saveFailure;
        outcome = {
          message: failure?.message || msg('home.editor.saveFailed'),
          focus: failure?.focus || (() => ({ el: this.saveTarget, also: local ? this.saveStatusTarget : null })),
        };
      }
      // Under the section's own button nobody else lands this focus:
      // the run disabled Save mid-flight and dropped it to <body> —
      // unless the owner typed elsewhere meanwhile (the shared rule).
      if (local) {
        const focused = outcome.focus();
        const el = focused?.el || focused;
        recoverFocus(el, null, starter, focused?.also);
      }
      return outcome;
    }
    // Newer typing during the save is not a failure: the submitted
    // text saved, the newer text stays an unsaved draft, and Save
    // continues with the other sections instead of stopping.
    if (this.dirty()) recoverFocus(this.sourceTarget, null, starter, this.saveStatusTarget);
    return true;
  }

  published() {
    document.body.dispatchEvent(new CustomEvent('exhibit:home-widget-saved', { detail: { artifactId: this.idValue } }));
  }

  askRemove(event) {
    if (!this.base?.body || this.dirty() || this.busy) return;
    this.deleteIssueTarget.textContent = '';
    modalFor(this.dialogTarget).show(event.currentTarget);
  }

  async remove() {
    if (!this.base?.body || this.dirty() || this.busy) return;
    const { signal } = this.lifetime;
    const modal = modalFor(this.dialogTarget);
    const submittedBody = this.sourceTarget.value;
    const saved = await modal.run(() => this.run(async () => {
      const draft = basedOn(this.base, '');
      // Only replace what was sent: text typed while the DELETE is in
      // flight is newer than the submitted buffer and stays as a draft.
      this.adopt(await this.request(this.url, { method: 'DELETE', body: JSON.stringify(draft) }), this.sourceTarget.value !== submittedBody);
      this.published();
      this.statusTarget.textContent = msg('home.editor.deleted');
    }, 'delete'));
    if (signal.aborted) return;
    if (saved || this.newer) {
      modal.close();
      if (saved) focusAndReveal(this.element.querySelector('h2'));
    }
    // Otherwise the dialog stays open and the runner has already put
    // the failure in deleteIssue, beside the confirmation.
  }

  validate() {
    if (!this.base || this.newer || !this.sourceTarget.value.trim()) return;
    this.setGenerationStatus('');
    // pressed Check itself: its focus returns when the check settles
    if (document.activeElement === this.previewTarget) this.focusAfterRun = this.previewTarget;
    return this.run(() => this.preview(), 'preview');
  }

  async preview(control) {
    this.setGenerationStatus('');
    this.validating = true;
    if (this.hasCheckIssueTarget) { this.checkIssueTarget.textContent = ''; this.checkIssueTarget.hidden = true; }
    if (this.hasDefinitionIssueTarget) { this.definitionIssueTarget.textContent = ''; this.definitionIssueTarget.hidden = true; }
    const body = this.sourceTarget.value;
    this.validatingBody = body;
    const query = new URLSearchParams({ zone: Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC' });
    if (control) {
      query.set('simulate', control);
      query.set('freshness', this.value.freshness);
    }
    this.statusTarget.textContent = msg('home.editor.checkingPreview');
    const result = await this.request(this.url + '/preview?' + query, {
      method: 'POST', body: JSON.stringify(basedOn(this.base, body))
    });
    if (body !== this.sourceTarget.value) return;
    this.value = result.projection;
    this.simulated = !!control;
    this.draw();
    this.accessPanelTarget.hidden = false;
    drawAccess(this.accessTarget, result.access);
    this.statusTarget.textContent = control ? msg('home.editor.previewOnly')
      : this.value.status === 'repair' ? msg('home.editor.repair')
      : msg('home.editor.valid');
  }

  clearPreview() {
    this.value = null;
    this.simulated = false;
    this.accessPanelTarget.hidden = true;
    this.accessTarget.replaceChildren();
    this.draw();
  }

  draw() {
    drawPreview(this.tileTarget, this.value, this.sizeTarget.value, this.simulated);
  }

  simulate(event) {
    const control = event.target.closest('button[data-preview]');
    if (!control || !this.value || this.simulated) return;
    this.run(() => this.preview(control.dataset.preview), 'preview');
  }

  async generate() {
    if (!this.generateValue || this.busy || this.newer) return;
    // The refusal uses the one generation status beside its trigger —
    // the general status line is hidden in choices mode, which is where
    // it used to vanish.
    if (hasEditorChanges()) {
      this.setGenerationStatus(msg('home.editor.saveFirst'));
      return;
    }
    // A generation holds only Save (no freeze): the owner keeps
    // navigating and typing, and Stop stays usable throughout.
    const unlock = lockEditorSave();
    try {
      const generated = await this.run(async signal => {
        this.generation = new AbortController();
        this.update();
        // Starting a generation lands focus on Stop, the one control
        // the user needs while it runs.
        focusAndReveal(this.cancelTarget);
        this.setGenerationStatus(msg('home.editor.agentChecking'));
        try {
          await generateHome(this.idValue, this.generation.signal);
          signal.throwIfAborted();
          this.published();
          await this.load(signal);
        } finally {
          if (!signal.aborted) this.generation = null;
        }
      }, 'generate');
      // A run that ends well clears its status; the preview status then
      // speaks for the loaded widget.
      if (generated) this.setGenerationStatus('');
    } finally {
      unlock();
    }
    // Stop has hidden itself and Generate holds its final enabled state:
    // put focus on the visible Generate trigger (the other copy may
    // sit inside the hidden choices) — but only if focus is not with
    // a person typing somewhere else (Stop was the starter here).
    const buttons = [...this.element.querySelectorAll('[data-home-editor-target="generate"]')];
    const trigger = buttons.find(button => !button.hidden && button.getClientRects?.().length) || buttons.find(button => !button.hidden);
    if (trigger) recoverFocus(trigger, null, this.cancelTarget);
  }

  cancel() {
    this.generation?.abort();
    this.generation = null;
  }

  history() {
    const open = this.comparisonTarget.closest('details').open;
    this.pendingHistory = open && this.busy;
    if (!open || this.pendingHistory) return;
    return this.run(async () => {
      const { versions } = await this.request(this.path + '/versions');
      this.versionsTarget.replaceChildren(new Option(msg('home.editor.chooseVersion'), ''),
        ...versions.filter(entry => !entry.current).map(entry => new Option(msg('home.editor.version', { version: entry.seq }), String(entry.seq))));
      this.comparisonTarget.hidden = true;
    });
  }

  compare() {
    const seq = this.versionsTarget.value;
    this.comparisonTarget.hidden = true;
    if (!seq) return;
    this.run(async () => {
      const [now, past] = await Promise.all([this.request(this.url), this.request(this.url + '?version=' + encodeURIComponent(seq))]);
      if (this.versionsTarget.value !== seq) return;
      if (this.base && revisionsDiffer(this.base, now)) this.compareNewer(now);
      this.previous = past;
      this.earlierTarget.textContent = past.body || msg('home.editor.none');
      this.currentTarget.textContent = now.body || msg('home.editor.none');
      const sameDefinition = past.body === now.body;
      const sameSource = past.source_revision === now.source_revision;
      this.comparisonNoteTarget.textContent = sameDefinition
        ? (sameSource ? msg('home.editor.sameBoth') : msg('home.editor.sameDefinition'))
        : (sameSource ? msg('home.editor.sameSource') : msg('home.editor.differentBoth'));
      this.comparisonTarget.hidden = false;
    });
  }

  reuse() {
    if (this.busy || this.dirty() || this.newer || !this.previous?.body) return;
    this.needsCheck ||= !this.previous.compatible || this.previous.source_revision !== this.base.source_revision;
    this.sourceTarget.value = this.previous.body;
    if (!this.base.body) this.mode = 'json';
    // The reused definition lands in the Definition disclosure: open it
    // and focus the editor inside, or the draft would be invisible.
    this.definitionDetailsTarget.open = true;
    this.edit();
    focusAndReveal(this.sourceTarget);
    this.validate();
  }
}
