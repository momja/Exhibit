import { Controller } from '../stimulus/stimulus.js';
import { apiFetch, readMutationResponse } from './api-module.js';
import { announceEditorNotice, clearSaveIssue, editorChanged, hasEditorChanges, lockEditorSave, registerEditorSection } from './editor-session.js';
import { focusAndReveal, mayRecoverFocus, recoverFocus } from './focus-reveal.js';
import { modalFor } from './modal.js';
import { drawPreview, drawAccess } from './home-preview.js';
import { generateHome } from './home-generation.js';
import { msg } from './messages.js';
import { createWriteRecovery, isUnsettledStatus } from './unknown-outcome.js';
import { updateSettingsRow } from './settings-navigation-controller.js';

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

// A saved widget definition is only a representation while it names
// its body and both revisions: a successful answer without them
// confirms nothing and is treated as an unreadable success.
function validHomeDefinition(data) {
  return !!data && typeof data.body === 'string' &&
    typeof data.source_revision === 'string' && typeof data.home_widget_revision === 'string';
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
    'previewBlock', 'saveRow', 'discardDraft', 'discardStatus', 'saveStatus',
    'conflict', 'difference', 'remote', 'compatibility', 'confirm',
    'versions', 'comparison', 'comparisonNote', 'current', 'earlier', 'reuse', 'generationNote'
  ];

  connect() {
    this.mode = 'choices';
    this.lifetime = new AbortController();
    this.path = '/api/artifacts/' + encodeURIComponent(this.idValue);
    this.url = this.path + '/home-widget';
    this.unregister = registerEditorSection('home-screen', {
      isDirty: () => this.dirty(), save: origin => this.save(origin), discard: () => this.discardNow(),
      idle: () => this.readback || this.currentOperation || null,
    });
    document.body.addEventListener('jigsmith:artifact-saved', () => {
      // This page's own save changed the source under the widget: re-read
      // the widget once as part of that save (the shared session waits on
      // idle() before reporting), whether or not this section was ever
      // opened and whether or not newer typing is sitting here.

      if (this.base && this.base.source_revision === document.getElementById('body')?.dataset.revision) return;
      this.scheduleReadback();
    }, { signal: this.lifetime.signal });
    // The settings navigation shows this section and announces it; that
    // announcement (or the dataset it sets first) is the refresh trigger,
    // in any script load order.
    document.body.addEventListener('jigsmith:section-shown', event => {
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

  // Lazily created so tooling can drive the controller without a
  // Stimulus connect. The one record: submitted body against its base.
  get recoveryWrites() {
    if (!this._recoveryWrites) {
      this._recoveryWrites = createWriteRecovery({
        read: signal => this.request(this.url, { signal }, 10000),
        decode: raw => validHomeDefinition(raw) ? { values: { body: raw.body } } : null,
        adopt: (key, value, { outcome, base, submitted, raw }) => {
          // A confirmation-only write (submitted == base) adopts
          // nothing: its 409 is a moved source to compare, not a
          // landed body to install over the owner's draft.
          if (outcome !== 'landed' || submitted === base) return;
          this.setSaveStatus('');
          this.adopt(raw, this.sourceTarget.value !== submitted);
        },
      });
    }
    return this._recoveryWrites;
  }

  dirty() {
    // An open comparison is outstanding work until the owner chooses,
    // and text matching the old base but not a lost save's submitted
    // body is still unsaved: the server may be holding the submitted
    // body. Neither may read clean.

    return !!this.base && (!!this.newer || this.sourceTarget.value !== this.base.body ||
      this.confirmTarget.checked || this.recoveryWrites.isDirty('body', this.sourceTarget.value));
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
    if (this.hasDiscardDraftTarget) this.discardDraftTarget.hidden = !content || this.sourceTarget.value === (this.base?.body || '');
    // The layout step is only the picker and Use layout until a layout
    // fills the draft (or the owner comes back to pick a different one):
    // no preview, Check, Save or agent copy yet.
    const layoutStep = mode === 'layout' && this.pickingLayout;
    if (this.hasPreviewBlockTarget) this.previewBlockTarget.hidden = layoutStep;
    if (this.hasSaveRowTarget) this.saveRowTarget.hidden = layoutStep;
    this.reuseTarget.disabled = !ready || this.dirty() || !this.previous?.body;
    this.starterRowTarget.hidden = !layoutStep || !ready || !this.starters?.length;
    // The layout step hides the definition; once a layout fills the
    // draft it returns as a collapsed disclosure beside Save.
    this.definitionDetailsTarget.hidden = layoutStep;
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

  clearDiscardStatus() {
    if (this.hasDiscardStatusTarget) { this.discardStatusTarget.textContent = ''; this.discardStatusTarget.hidden = true; }
  }

  clearCheckIssues() {
    if (this.hasCheckIssueTarget) { this.checkIssueTarget.textContent = ''; this.checkIssueTarget.hidden = true; }
    if (this.hasDefinitionIssueTarget) { this.definitionIssueTarget.textContent = ''; this.definitionIssueTarget.hidden = true; }
  }

  chooseLayout() {
    this.clearDiscardStatus();
    this.setGenerationStatus('');
    this.mode = 'layout';
    this.pickingLayout = true;
    this.update();
    focusAndReveal(this.starterTarget);
  }

  writeJson() {
    this.clearDiscardStatus();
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
    this.clearDiscardStatus();
    this.setGenerationStatus('');
    this.mode = 'choices';
    this.pickingLayout = false;
    this.clearPreview();
    this.statusTarget.textContent = '';
    this.setSaveStatus('');
    this.clearCheckIssues();
    this.update();
    editorChanged();
    const choice = this.element.querySelector('[data-home-editor-target="choices"] .home-choice:not(:disabled)');
    focusAndReveal(choice);
  }

  confirmationChanged() {
    // Ticking the confirmation withdraws the "confirm first" issue:
    // its cause is gone.
    if (this.confirmTarget.checked && this.confirmRefused) {
      this.confirmRefused = false;
      clearSaveIssue('home-screen');
    }
    this.update();
    editorChanged();
  }

  edit() {
    // Correcting the text a validation refusal named spends its
    // header failure; an unresolved write failure keeps its report
    // until its deciding read, so it is never cleared here.
    if (this.failedValidationBody !== undefined && this.sourceTarget.value !== this.failedValidationBody) {
      this.failedValidationBody = undefined;
      clearSaveIssue('home-screen');
    }
    this.setSaveStatus('');
    this.clearCheckIssues();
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
    this.pickingLayout = false;
    this.sourceTarget.value = item.body;
    this.definitionDetailsTarget.open = false;
    this.edit();
    // The picker row steps aside once content exists; land on Save —
    // but only once the check settles and the button is enabled again,
    // which is what the operation runner's deferred focus is for.
    this.focusAfterRun = this.saveTarget;
    this.validate();
  }

  // timeoutMs bounds one read the caller cannot wait on forever
  // (the read-back after a source save, like Actions' policy
  // refresh): expiry aborts the fetch and surfaces as the same
  // unreachable failure a dropped connection would.

  async request(path, options = {}, timeoutMs = 0) {
    const { signal, ...rest } = options;
    const signals = [this.lifetime.signal];
    if (signal) signals.push(signal);
    let timer = null;
    if (timeoutMs) {
      const controller = new AbortController();
      timer = setTimeout(() => controller.abort(), timeoutMs);
      signals.push(controller.signal);
    }
    const effective = signals.length === 1 ? signals[0]
      : typeof AbortSignal !== 'undefined' && AbortSignal.any
        ? AbortSignal.any(signals) : signals[signals.length - 1];
    try {
      let response;
      try {
        response = await apiFetch(path, { ...rest, signal: effective });
      } catch (error) {
        if (this.lifetime.signal.aborted) throw error;
        const unreachable = new Error(msg('editorSession.unreachable'));
        unreachable.network = true;
        throw unreachable;
      }
      const result = await readMutationResponse(response);
      this.lifetime.signal.throwIfAborted();
      if (result.kind === 'ok') {
        if (!Object.keys(result.data).length) {
          const error = new Error(msg('home.editor.unreadable'));
          error.unreadable = true;
          throw error;
        }
        return result.data;
      }
      const message = result.reason || msg('home.editor.requestFailed');
      const error = response.status === 409 ? new SaveConflict(message) : new Error(message);
      error.status = response.status;
      // Only a marked server sentence may be shown for a 5xx; the
      // classification lives here, where the response was read.
      error.serverReason = result.kind === 'unsettled' && response.status >= 500 ? result.reason : null;
      throw error;
    } finally {
      if (timer) clearTimeout(timer);
    }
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
        if (validation) {
          // As header Save does: reveal the field and its specific
          // error together, even at phone height — the generic line
          // alone leaves the useful sentence off screen.
          this.mode = 'json';
          this.definitionDetailsTarget.open = true;
          this.update();
          this.focusAfterRun = this.sourceTarget;
          this.focusCompanion = this.hasDefinitionIssueTarget ? this.definitionIssueTarget : this.checkIssueTarget;
        } else {
          this.focusAfterRun = this.previewTarget;
          this.focusCompanion = this.checkIssueTarget;
        }
      }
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

  saveFailureFor(error, submittedBody = this.sourceTarget.value) {
    this.failedValidationBody = undefined;
    const saveFocus = () => ({ el: this.saveTarget, also: this.saveLocal ? this.saveStatusTarget : null });
    if (error.status === 401) {
      return {
        message: msg('editorSession.signedOut'),
        local: msg('editorSession.signedOut'),
        standalone: true,
        focus: saveFocus,
      };
    }
    if (error.status === 400 || error.status === 422) {
      this.failedValidationBody = submittedBody;
      // The refusal describes the submitted text, not one typed since.
      if (this.sourceTarget.value !== submittedBody) {
        const message = msg('home.editor.draftChanged');
        return { message, local: message, standalone: true, focus: saveFocus };
      }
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
    if (error.network || error.unreadable || error.status >= 500) {
      // A 5xx may have committed: the next save decides it by a read,
      // exactly like a lost answer. The server's own error sentence is
      // kept; a bare status text never shows.
      const serverReason = !error.network && !error.unreadable && error.status >= 500 ? (error.serverReason || null) : null;
      const message = serverReason || msg('home.editor.unreachableWidget');
      return {
        message,
        local: serverReason ? msg('home.editor.saveFailedReason') : message,
        standalone: !serverReason,
        network: true,
        focus: saveFocus,
      };
    }
    return {
      message: error.message,
      local: msg('home.editor.saveFailedReason'),
      network: !!error.network,
      focus: saveFocus,
    };
  }

  // The one operation wrapper: currentOperation covers the whole life
  // of an operation, so idle() resolves only when another save is
  // safe. Focus returns only to whoever held it at the start.
  async run(work, kind = 'misc', starterOverride) {
    if (this.busy || this.lifetime.signal.aborted) return false;
    const { signal } = this.lifetime;
    const starter = starterOverride ?? document.activeElement;
    this.busy = true;
    this.update();
    const operation = (async () => {
      try {
        await work(signal);
        return !signal.aborted;
      } catch (error) {
        if (signal.aborted) return false;
        if (error instanceof SaveConflict) {
          try {
            if (await this.recoverFromConflict()) return false;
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
          // Deferred focus lands here, once: after the operation
          // finished and controls hold their final enabled state.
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
    })();
    this.currentOperation = operation;
    return operation;
  }

  // Decide an outstanding write against one bounded read: status is
  // the verdict, data the server definition, adopted when a landed
  // write installed it as the base.
  async settleOutstanding() {
    if (!this.recoveryWrites.hasOutstanding()) return { status: 'none', data: null, adopted: false };
    const result = await this.recoveryWrites.read();
    if (!result.ok) return { status: result.reason, data: result.raw, adopted: false };
    return { status: result.outcomes.get('body'), data: result.raw, adopted: this.base === result.raw };
  }

  // A 409 is unsettled like any other write: a landed adoption stands,
  // a conflict or moved revision compares. Nothing outstanding: a
  // moved revision still compares.
  async recoverFromConflict() {
    const settled = await this.settleOutstanding();
    if (settled.status === 'none') {
      const current = await this.request(this.url, {}, 10000);
      if (this.base && revisionsDiffer(this.base, current)) {
        this.compareNewer(current);
        return true;
      }
      return false;
    }
    if (settled.status === 'landed' && settled.adopted) return true;
    if (settled.data && (settled.status === 'conflict' || (this.base && revisionsDiffer(this.base, settled.data)))) {
      this.compareNewer(settled.data);
      return true;
    }
    return false;
  }

  // Queue the read-back behind any operation already running (a local
  // save's automatic preview), exactly once until it settles.
  scheduleReadback() {
    if (this.readback) return this.readback;
    const settled = (this.currentOperation || Promise.resolve()).catch(() => {});
    const run = settled.then(async () => {
      try { await this.readbackAfterSourceSave(); }
      finally { if (this.readback === run) this.readback = null; }
    });
    this.readback = run;
    return run;
  }

  async readbackAfterSourceSave() {
    if (this.lifetime.signal.aborted || !this.element.isConnected) return;
    // The save landed but the widget could not be checked (or the
    // read-back passed its 10s bound): say so in the header, with
    // the row left exactly as it was.
    const failedRead = () => {
      const text = msg('home.editor.checkWidgetFailed');
      this.widgetNotice = announceEditorNotice(text);
    };
    let current;
    const settled = await this.settleOutstanding();
    if (settled.status === 'conflict') {
      this.compareNewer(settled.data);
      return;
    }
    if (settled.status === 'read-failed' || settled.status === 'signed-out') {
      if (!this.lifetime.signal.aborted) failedRead();
      return;
    }
    if (settled.status !== 'none') {
      current = settled.data;
      if (settled.status === 'landed' && settled.adopted) return;
    } else {
      try {
        current = await this.request(this.url, {}, 10000);
      } catch {
        if (this.lifetime.signal.aborted) return;
        failedRead();
        return;
      }
    }
    if (this.lifetime.signal.aborted) return;
    const draftKept = this.dirty();
    // Same path as load(): a draft present and the WIDGET revision or
    // body moved means someone else saved over us — compare, never
    // rebase the draft onto their widget. Only a source-only change
    // keeps the draft and asks for the tick.

    const widgetMoved = !this.base || this.base.home_widget_revision !== current.home_widget_revision ||
      (this.base.body || '') !== (current.body || '');
    if (draftKept && widgetMoved) {
      this.compareNewer(current);
      return;
    }
    const sourceChanged = !this.base || this.base.source_revision !== current.source_revision;
    this.adopt(current, draftKept);
    if (draftKept && sourceChanged) {
      // The draft stays; the next save compares it with the new source.
      this.statusTarget.textContent = msg('home.editor.sourceChanged');
    } else if (current.body && !current.compatible) {
      // Said once: by the status line while Home is open (its
      // compatibility checkbox owns it there), else in the header.
      const text = msg('home.editor.sourceSavedConfirm');
      if (document.body?.dataset?.currentSettingsSection === 'home-screen') this.statusTarget.textContent = text;
      else this.widgetNotice = announceEditorNotice(text);
    }
  }

  refresh() {
    return this.run(signal => this.load(signal));
  }

  async load(signal) {
    this.loadIssueTarget.hidden = true;
    this.statusTarget.textContent = msg('home.editor.checking');
    try {
      const settled = await this.settleOutstanding();
      if (settled.status !== 'none') {
        if (settled.status === 'conflict' && this.dirty()) return this.compareNewer(settled.data);
        if (settled.status === 'read-failed' || settled.status === 'conflict') throw new Error(msg('home.editor.requestFailed'));
        if (settled.status === 'signed-out') throw new Error(msg('editorSession.signedOut'));
        // A landed read already adopted its representation (keeping
        // any newer typing as the draft); anything else adopts here.
        if (!(settled.status === 'landed' && settled.adopted)) this.adopt(settled.data, this.dirty());
      }
      else {
        const current = await this.request(this.url);
        if (this.dirty() && revisionsDiffer(this.base, current)) return this.compareNewer(current);
        this.adopt(current, this.dirty());
      }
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
    if (this.sourceTarget.value === (current.body || '')) this.failedValidationBody = undefined;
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
    this.setHomeRow(current);
    // The compatibility notice dies with its cause: once the widget is
    // compatible (or gone), the header stops demanding confirmation.
    if ((current.compatible || !current.body)) this.widgetNotice?.();
    // With no agent available the server's own explanation stands;
    // only swap between the two allowance notes when generation runs.
    if (this.hasGenerationNoteTarget && this.generateValue) {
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

  // The index row is the server fact: a saved widget the saved source
  // no longer matches reads Needs review, draft or no draft.
  setHomeRow(current) {
    const needsReviewRow = !!current.body && !current.compatible;
    updateSettingsRow('home-screen', {
      value: needsReviewRow ? msg('home.editor.needsReview')
        : current.body ? msg('home.editor.available') : msg('home.editor.noWidget'),
      attention: needsReviewRow,
    });
  }

  compareNewer(current) {
    this.loadIssueTarget.hidden = true;
    this.setHomeRow(current);
    this.newer = current;
    this.clearPreview();
    const source = this.base.source_revision !== current.source_revision;
    const changed = this.base.home_widget_revision !== current.home_widget_revision;
    const version = current.head_seq;
    this.differenceTarget.textContent = source && changed ? msg('home.editor.newerBoth', { version })
      : source ? msg('home.editor.newerSource') : msg('home.editor.newerWidget', { version });
    this.remoteTarget.textContent = current.body || msg('home.editor.none');
    this.statusTarget.textContent = msg('home.editor.draftKept');
    // The comparison supersedes the last save attempt's local line:
    // a stale unreachable report must not sit beside it.
    this.setSaveStatus('');
    // Whoever calls this (header save, read-back, lost PUT), the
    // comparison is the section's state now: shown, with the
    // ordinary Save disabled behind it, immediately.
    this.update();
    editorChanged();
  }

  keep() {
    if (this.busy || !this.newer) return;
    // Keeping the draft against the newer version resolves the conflict
    // the header and the line beside Save were reporting, and spends
    // the remembered write: the next save PUTs against the new base
    // instead of deciding the old submission against it again.
    this.recoveryWrites.reset();
    this.setSaveStatus('');
    clearSaveIssue('home-screen');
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
      focusAndReveal(this.confirmTarget, this.compatibilityTarget);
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

  // Own Discard: with a write outstanding, read the server first and
  // show what it holds (the base alone would hide a landed widget).
  async discard(event) {
    if (!this.base || this.busy) return;
    if (!this.recoveryWrites.hasOutstanding()) { this.discardNow(); return; }
    const starter = event?.currentTarget || document.activeElement;
    this.clearDiscardStatus();
    // run() holds the section and the session's place in line.
    await this.run(async () => {
      this.element.inert = true;
      try {
        const settled = await this.settleOutstanding();
        if (!settled.data) {
          // Beside the visible button: in choices mode that is the
          // Discard button itself; in the editor the save line shows.
          const text = msg('home.editor.discardCheckFailed');
          const besideChoices = this.hasDiscardStatusTarget && this.hasDiscardDraftTarget && !this.discardDraftTarget.hidden;
          if (besideChoices) {
            this.discardStatusTarget.textContent = text;
            this.discardStatusTarget.hidden = false;
          } else {
            this.setSaveStatus(text);
          }
          this.focusAfterRun = starter;
          this.focusCompanion = besideChoices ? this.discardStatusTarget : null;
          return;
        }
        // Discard decides nothing: the server wins, records gone.
        this.recoveryWrites.reset();
        this.confirmTarget.checked = false;
        this.pickingLayout = false;
        this.adopt(settled.data);
        if (!this.base.body) this.mode = 'choices';
        this.setSaveStatus('');
        clearSaveIssue('home-screen');
        this.update();
        this.statusTarget.textContent = msg('home.editor.discarded');
        this.focusAfterRun = this.element.querySelector('h2');
      } finally {
        this.element.inert = false;
      }
    }, 'discard', starter?.nodeType === 1 ? starter : undefined);
  }

  // The leave dialog's Discard: local only, no read — leaving needs
  // none, and nothing is written either way.
  discardNow() {
    if (!this.base) return;
    const starter = document.activeElement;
    this.recoveryWrites.reset();
    this.setSaveStatus('');
    clearSaveIssue('home-screen');
    this.confirmTarget.checked = false;
    this.pickingLayout = false;
    this.adopt(this.newer ?? this.base);
    if (!this.base.body) this.mode = 'choices';
    this.update();
    this.statusTarget.textContent = msg('home.editor.discarded');
    recoverFocus(this.element.querySelector('h2'), null, starter);
  }

  // The one conflict outcome: the comparison panel shows what changed
  // and focus lands on keeping the draft, with its difference.
  changedOutcome() {
    this.suppressNextOpen = true;
    return {
      message: msg('home.editor.changedSinceStarted'),
      standalone: true,
      focus: () => ({
        el: this.element.querySelector('[data-action="home-editor#keep"]'),
        also: this.hasDifferenceTarget ? this.differenceTarget : null,
      }),
    };
  }

  async save(origin) {
    if (!this.base || this.busy) return false;
    // The starter: the session's pressed button for a shared save,
    // this button (its click event) for a local one.
    const starter = origin?.starter ?? origin?.currentTarget ?? document.activeElement;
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

    // Local focus is deferred to the run's settle (focusAfterRun):
    // landing it now would aim at a still-disabled Save and strand
    // focus on <body> with the message off screen. recoverFocus at
    // settle still refuses to move a person typing elsewhere.
    const deferOutcome = outcome => {
      if (!local) return;
      const focused = outcome.focus();
      this.focusAfterRun = focused?.el || focused;
      this.focusCompanion = focused?.also || null;
    };
    const refused = (message, el = this.saveTarget, standalone = false) => {
      if (local) this.setSaveStatus(message);
      this.suppressNextOpen = true;
      const outcome = { message, standalone, focus: () => ({ el, also: el === this.confirmTarget ? this.compatibilityTarget : local ? this.saveStatusTarget : null }) };
      if (local && this.busy) deferOutcome(outcome);
      return outcome;
    };
    // With the comparison open there is nothing to save into: the
    // owner chooses there first. Said plainly by the header Save
    // instead of the generic unsaved-attention line.
    if (this.newer) {
      return refused(msg('home.editor.compareBeforeSaving'), this.element.querySelector('[data-action="home-editor#keep"]'), true);
    }
    // One operation under run(), so idle() covers the deciding read,
    // the gates and the PUT alike. `outcome` ends it without a PUT
    // (a refusal, a landed clean draft) or carries a PUT failure.
    let outcome = null;
    const showConflict = newer => {
      this.compareNewer(newer);
      outcome = this.changedOutcome();
      this.setSaveStatus(local ? outcome.message : '');
      deferOutcome(outcome);
    };
    const saved = await this.run(async () => {
      const settled = await this.settleOutstanding();
      if (settled.status === 'signed-out') { outcome = refused(msg('editorSession.signedOut'), this.saveTarget, true); return; }
      if (settled.status === 'conflict') {
        showConflict(settled.data);
        return;
      }
      // Sending with the old revisions would only manufacture a
      // conflict: stop at the failed check.
      if (settled.status === 'read-failed') { outcome = refused(msg('home.editor.saveCheckFailed'), this.saveTarget, true); return; }
      if (settled.status === 'landed' && !this.dirty()) {
        if (local) this.setSaveStatus(msg('home.editor.saved'));
        outcome = true;
        return;
      }
      // Landed with newer typing, or not landed: fall through to the
      // ordinary PUT against the base the read established.
      if (this.needsCheck && !this.confirmTarget.checked) {
        this.confirmRefused = true;
        outcome = refused(msg('home.editor.confirmFirst'), this.confirmTarget, true);
        return;
      }
      // A stale check error must not sit beside this save's own result.
      if (this.hasCheckIssueTarget) { this.checkIssueTarget.textContent = ''; this.checkIssueTarget.hidden = true; }
      const body = this.sourceTarget.value;
      if (!body.trim()) { outcome = refused(msg('home.editor.useDelete')); return; }
      const confirmed = this.confirmTarget.checked;
      const baseBody = this.base.body || '';
      const draft = basedOn(this.base, body, confirmed);
      this.setSaveStatus(msg('home.editor.saving'));
      try {
        const current = await this.request(this.url, { method: 'PUT', body: JSON.stringify(draft) });
        if (!validHomeDefinition(current)) {
          const error = new Error(msg('home.editor.unreadable'));
          error.unreadable = true;
          throw error;
        }
        this.adopt(current, this.sourceTarget.value !== body);
        // A successful PUT consumes the compatibility confirmation:
        // ticking it was the only outstanding edit in a confirm-only
        // save, and leaving it ticked would keep the section unsaved.
        if (confirmed && this.sourceTarget.value === body) {
          this.needsCheck = false;
          this.confirmTarget.checked = false;
          this.update();
          editorChanged();
        }
        this.published();
        this.setSaveStatus(this.sourceTarget.value !== body ? msg('home.editor.savedWithEdits') : msg('home.editor.saved'));
      } catch (error) {
        // A lost answer, a 409, a 5xx and an unreadable success are
        // all unsettled: remember base and submitted for the next
        // read to decide. A clear refusal records nothing.
        if (error.network || error.unreadable || isUnsettledStatus(error.status))
          this.recoveryWrites.record('body', baseBody, body);
        if (error instanceof SaveConflict) {
          const decided = await this.settleOutstanding();
          if (decided.status === 'landed' && decided.adopted) {
            outcome = true;
            if (local) this.setSaveStatus(this.dirty() ? msg('home.editor.savedWithEdits') : msg('home.editor.saved'));
            return;
          }
          if (decided.status === 'conflict' || (decided.data && this.base && revisionsDiffer(this.base, decided.data))) {
            showConflict(decided.data);
            return;
          }
        }
        // A failed PUT's outcome, captured here; the local line and
        // focus recovery are for this section's own button only.
        this.suppressNextOpen = true;
        const failure = this.saveFailureFor(error, body);
        this.statusTarget.textContent = '';
        this.setSaveStatus(local ? failure.local : '');
        outcome = { message: failure.message || msg('home.editor.saveFailed'), standalone: !!failure.standalone, focus: failure.focus };
        deferOutcome(outcome);
      }
    }, 'save', starter?.nodeType === 1 ? starter : undefined);
    if (outcome !== null) return outcome;
    if (saved && !this.dirty()) {
      if (local && mayRecoverFocus(starter)) this.focusAfterRun = this.element.querySelector('h2');
      await this.validate(starter);
    }
    // Newer typing during the save is not a failure: the submitted
    // text saved, the newer text stays an unsaved draft, and Save
    // continues with the other sections instead of stopping. Focus
    // recovery is for this section's own button only; under a shared
    // save the session alone moves focus.

    if (local && this.dirty()) recoverFocus(this.sourceTarget, null, starter, this.saveStatusTarget);
    return true;
  }

  published() {
    document.body.dispatchEvent(new CustomEvent('jigsmith:home-widget-saved', { detail: { artifactId: this.idValue } }));
  }

  askRemove(event) {
    if (!this.base?.body || this.dirty() || this.busy) return;
    this.deleteIssueTarget.textContent = '';
    modalFor(this.dialogTarget).show(event.currentTarget);
  }

  async remove() {
    if (!this.base?.body || this.dirty() || this.busy) return;
    const starter = document.activeElement;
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
      if (saved) recoverFocus(this.element.querySelector('h2'), null, starter);
    }
    // Otherwise the dialog stays open and the runner has already put
    // the failure in deleteIssue, beside the confirmation.
  }

  validate(starterArg) {
    if (!this.base || this.newer || !this.sourceTarget.value.trim()) return;
    this.setGenerationStatus('');
    // Pressed Check itself: its focus returns when the check settles. An
    // automatic check after a save carries the save's own starter (an
    // element) and has no right of its own to move focus; the Stimulus
    // action passes its click event here instead, which is not one.

    const starterOverride = starterArg?.nodeType === 1 ? starterArg : undefined;
    if (!starterOverride && document.activeElement === this.previewTarget) this.focusAfterRun = this.previewTarget;
    return this.run(() => this.preview(), 'preview', starterOverride);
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
    if (!control && this.value.status !== 'repair') {
      // A successful check resolves whatever a failed save reported:
      // the header stops demanding a fix that is no longer needed.
      clearSaveIssue('home-screen');
      if (this.focusAfterRun) this.focusCompanion = this.statusTarget;
    }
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
