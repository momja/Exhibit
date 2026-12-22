import { Controller } from '../stimulus/stimulus.js';
import { apiFetch } from './api-module.js';
import { editorChanged, hasEditorChanges, lockEditorSave, registerEditorSection } from './editor-session.js';
import { focusAndReveal } from './focus-reveal.js';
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
    'previewBlock', 'saveRow', 'discardDraft',
    'conflict', 'difference', 'remote', 'compatibility', 'confirm',
    'versions', 'comparison', 'comparisonNote', 'current', 'earlier', 'reuse'
  ];

  connect() {
    this.mode = 'choices';
    this.lifetime = new AbortController();
    this.path = '/api/artifacts/' + encodeURIComponent(this.idValue);
    this.url = this.path + '/home-widget';
    this.unregister = registerEditorSection('home-screen', {
      isDirty: () => this.dirty(), save: () => this.save(), discard: () => this.discard(),
      saveMessage: () => this.statusTarget.textContent
    });
    document.body.addEventListener('exhibit:artifact-saved', () => {
      if (this.base && this.base.source_revision !== document.getElementById('body')?.dataset.revision) {
        this.clearPreview();
        this.statusTarget.textContent = msg('home.editor.sourceChanged');
        if (!this.dirty() && !this.busy) this.refresh();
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
    if (!this.busy) this.refresh();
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
    // in layout mode no trigger shows, so the group steps aside with it.
    this.generationTarget.hidden = !this.base || mode === 'layout';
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

  openSelf() {
    document.body.dispatchEvent(new CustomEvent('exhibit:show-section', { detail: { id: this.element.id } }));
  }

  chooseLayout() {
    this.mode = 'layout';
    this.layoutRepick = !!this.sourceTarget.value.trim();
    this.update();
    focusAndReveal(this.starterTarget);
  }

  writeJson() {
    this.mode = 'json';
    this.definitionDetailsTarget.open = true;
    this.update();
    focusAndReveal(this.sourceTarget);
  }

  // Going back changes only the view: a draft in progress stays, and
  // discarding it is its own explicit control in the choices.
  backToChoices() {
    if (this.busy || !this.base) return;
    this.mode = 'choices';
    this.layoutRepick = false;
    this.clearPreview();
    this.statusTarget.textContent = '';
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
    this.validate();
    // The picker row steps aside once content exists; land on Save.
    focusAndReveal(this.saveTarget);
  }

  async request(path, options = {}) {
    const { signal } = this.lifetime;
    const response = await apiFetch(path, { ...options, signal });
    const data = await response.json().catch(() => null);
    signal.throwIfAborted();
    if (!response.ok) {
      const message = data?.error || msg('home.editor.requestFailed');
      throw response.status === 409 ? new SaveConflict(message) : new Error(message);
    }
    if (!data) throw new Error(msg('home.editor.unreadable'));
    return data;
  }

  async run(work) {
    if (this.busy || this.lifetime.signal.aborted) return false;
    const { signal } = this.lifetime;
    this.busy = true;
    this.update();
    try {
      await work(signal);
      return !signal.aborted;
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
      if (!signal.aborted) {
        // A validation response for text that has since changed is stale:
        // drop it instead of reporting an error against the new draft.
        const staleValidation = this.validating && this.validatingBody !== undefined &&
          this.validatingBody !== this.sourceTarget.value;
        if (!staleValidation) {
          this.statusTarget.textContent = error.message;
          if (this.wasGenerating) this.setGenerationStatus(error.message);
          // A failed Check speaks once beside the Check button with a
          // fixed sentence; the parser's detail sits beside the editor.
          if (this.validating && this.hasCheckIssueTarget) {
            this.checkIssueTarget.textContent = msg('home.editor.invalidJson');
            this.checkIssueTarget.hidden = false;
            if (this.hasDefinitionIssueTarget) {
              this.definitionIssueTarget.textContent = error.message;
              this.definitionIssueTarget.hidden = false;
            }
            this.statusTarget.textContent = '';
            this.checkFailed = true;
          }
        }
      }
      return false;
    } finally {
      this.validating = false;
      this.validatingBody = undefined;
      if (!signal.aborted) {
        this.busy = false;
        this.update();
        if (this.checkFailed) {
          this.checkFailed = false;
          focusAndReveal(this.previewTarget);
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
    if (summary) summary.textContent = current.body ? msg('home.editor.available') : msg('home.editor.noWidget');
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
    this.adopt(this.newer, true);
    this.validate();
  }

  discard() {
    if (!this.base) return;
    this.confirmTarget.checked = false;
    this.layoutRepick = false;
    this.adopt(this.newer ?? this.base);
    if (!this.base.body) this.mode = 'choices';
    this.update();
    this.statusTarget.textContent = msg('home.editor.discarded');
    focusAndReveal(this.element.querySelector('h2'));
  }

  async save(event) {
    if (!this.base || this.busy || this.newer) return false;
    if (this.needsCheck && !this.confirmTarget.checked) {
      this.statusTarget.textContent = msg('home.editor.confirmFirst');
      this.openSelf();
      return false;
    }
    const body = this.sourceTarget.value;
    if (!body.trim()) {
      this.statusTarget.textContent = msg('home.editor.useDelete');
      this.openSelf();
      return false;
    }
    const draft = basedOn(this.base, body, this.confirmTarget.checked);
    const saved = await this.run(async () => {
      this.statusTarget.textContent = msg('home.editor.saving');
      const current = await this.request(this.url, { method: 'PUT', body: JSON.stringify(draft) });
      this.adopt(current, this.sourceTarget.value !== body);
      this.published();
      this.statusTarget.textContent = this.dirty() ? msg('home.editor.savedWithEdits') : msg('home.editor.saved');
    });
    if (saved && !this.dirty()) await this.validate();
    if (!saved) this.openSelf();
    else if (event) focusAndReveal(this.element.querySelector('h2'));
    return saved && !this.dirty();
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
    const saved = await modal.run(() => this.run(async () => {
      const draft = basedOn(this.base, '');
      this.adopt(await this.request(this.url, { method: 'DELETE', body: JSON.stringify(draft) }));
      this.published();
      this.statusTarget.textContent = msg('home.editor.deleted');
    }));
    if (signal.aborted) return;
    if (saved || this.newer) {
      modal.close();
      if (saved) focusAndReveal(this.element.querySelector('h2'));
    }
    else this.deleteIssueTarget.textContent = this.statusTarget.textContent;
  }

  validate() {
    if (!this.base || this.newer || !this.sourceTarget.value.trim()) return;
    return this.run(() => this.preview());
  }

  async preview(control) {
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
    this.run(() => this.preview(control.dataset.preview));
  }

  async generate() {
    if (!this.generateValue || this.busy || this.newer) return;
    if (hasEditorChanges()) {
      this.statusTarget.textContent = msg('home.editor.saveFirst');
      return;
    }
    const unlock = lockEditorSave();
    this.wasGenerating = true;
    try {
      await this.run(async signal => {
        this.generation = new AbortController();
        this.update();
        this.statusTarget.textContent = msg('home.editor.agentChecking');
        this.setGenerationStatus(msg('home.editor.agentChecking'));
        try {
          await generateHome(this.idValue, this.generation.signal);
          signal.throwIfAborted();
          this.published();
          await this.load(signal);
        } finally {
          if (!signal.aborted) this.generation = null;
        }
      });
    } finally {
      this.wasGenerating = false;
      unlock();
    }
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
