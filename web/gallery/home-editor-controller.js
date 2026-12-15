import { Controller } from '../stimulus/stimulus.js';
import { apiFetch } from './api-module.js';
import { editorChanged, hasEditorChanges, registerEditorSection } from './editor-session.js';
import { modalFor } from './modal.js';
import { drawPreview, drawAccess } from './home-preview.js';
import { generateHome } from './home-generation.js';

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
    'summary', 'form', 'source', 'status', 'size', 'preview', 'save', 'remove', 'tile', 'dialog', 'deleteIssue',
    'starterRow', 'starter', 'generate', 'generateLabel', 'cancel', 'accessPanel', 'access',
    'conflict', 'difference', 'remote', 'compatibility', 'confirm',
    'versions', 'comparison', 'comparisonNote', 'current', 'earlier', 'reuse'
  ];

  connect() {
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
        this.statusTarget.textContent = 'The source changed. Check the server version and compare your draft before saving.';
        if (!this.dirty() && !this.busy) this.refresh();
      }
    }, { signal: this.lifetime.signal });
    this.navigate();
    this.open();
  }

  disconnect() {
    this.lifetime.abort();
    this.unregister();
    this.cancel();
    this.busy = false;
    editorChanged();
  }

  navigate() {
    if (location.hash !== '#' + this.element.id) return;
    this.element.open = true;
    this.element.scrollIntoView({ block: 'start' });
  }

  open() {
    if (this.element.open && !this.busy) this.refresh();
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
    this.generateTarget.disabled = !ready || !this.generateValue || this.dirty();
    this.cancelTarget.hidden = !this.generation;
    this.reuseTarget.disabled = !ready || this.dirty() || !this.previous?.body;
    this.starterRowTarget.hidden = !ready || content || !this.starters?.length;
    this.compatibilityTarget.hidden = !this.needsCheck;
    this.conflictTarget.hidden = !this.newer;
    this.element.setAttribute('aria-busy', String(!!this.busy));
  }

  confirmationChanged() {
    this.update();
    editorChanged();
  }

  edit() {
    this.clearPreview();
    this.statusTarget.textContent = this.sourceTarget.value.trim()
      ? 'Draft changed. Check the preview before saving.' : 'Use Delete definition to remove a saved widget.';
    this.confirmationChanged();
  }

  insert() {
    if (this.busy || this.sourceTarget.value.trim()) return;
    const item = this.starters.find(item => item.kind === this.starterTarget.value);
    if (!item) return;
    this.sourceTarget.value = item.body;
    this.edit();
    this.validate();
  }

  async request(path, options = {}) {
    const { signal } = this.lifetime;
    const response = await apiFetch(path, { ...options, signal });
    const data = await response.json().catch(() => null);
    signal.throwIfAborted();
    if (!response.ok) {
      const message = data?.error || 'Check the server and try again.';
      throw response.status === 409 ? new SaveConflict(message) : new Error(message);
    }
    if (!data) throw new Error('Could not read the server response. Check the server version.');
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
      if (!signal.aborted) this.statusTarget.textContent = error.message;
      return false;
    } finally {
      if (!signal.aborted) {
        this.busy = false;
        this.update();
        if (this.pendingHistory) this.history();
      }
    }
  }

  refresh() {
    return this.run(async () => {
      this.statusTarget.textContent = 'Checking the saved widget…';
      const current = await this.request(this.url);
      if (this.dirty() && revisionsDiffer(this.base, current)) return this.compareNewer(current);
      this.adopt(current, this.dirty());
      if (!this.starters) {
        const { templates } = await this.request('/api/home-templates');
        this.starters = templates;
        this.starterTarget.replaceChildren(...templates.map(item => new Option(item.title, item.kind)));
      }
      if (this.sourceTarget.value) await this.preview();
      else this.statusTarget.textContent = 'Start with a layout, write a definition or ask the agent.';
    });
  }

  adopt(current, keepText = false) {
    const differentSource = this.base && this.base.source_revision !== current.source_revision;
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
    this.confirmTarget.checked = false;
    this.summaryTarget.textContent = current.body ? 'Available' : 'No widget';
    this.generateLabelTarget.textContent = current.body ? 'Fix with agent' : 'Generate with agent';
    if (!keepText) this.sourceTarget.value = current.body;
    this.clearPreview();
    this.update();
    editorChanged();
  }

  compareNewer(current) {
    this.newer = current;
    this.clearPreview();
    const source = this.base.source_revision !== current.source_revision;
    const changed = this.base.home_widget_revision !== current.home_widget_revision;
    this.differenceTarget.textContent = 'Version ' + current.head_seq + ' changed ' +
      (source && changed ? 'the tool source and widget.' : source ? 'the tool source.' : 'the widget.');
    this.remoteTarget.textContent = current.body || 'No Home Screen widget';
    this.statusTarget.textContent = 'Your draft is still here. Compare it with the server before saving.';
  }

  keep() {
    if (this.busy || !this.newer) return;
    this.adopt(this.newer, true);
    this.validate();
  }

  discard() {
    if (!this.base) return;
    this.adopt(this.newer ?? this.base);
    this.statusTarget.textContent = 'Discarded local changes.';
  }

  async save() {
    if (!this.base || this.busy || this.newer) return false;
    if (this.needsCheck && !this.confirmTarget.checked) {
      this.statusTarget.textContent = 'Check the new source and confirm compatibility before saving.';
      return false;
    }
    const body = this.sourceTarget.value;
    if (!body.trim()) {
      this.statusTarget.textContent = 'Use Delete definition to remove a saved widget.';
      return false;
    }
    const draft = basedOn(this.base, body, this.confirmTarget.checked);
    const saved = await this.run(async () => {
      this.statusTarget.textContent = 'Saving…';
      const current = await this.request(this.url, { method: 'PUT', body: JSON.stringify(draft) });
      this.adopt(current, this.sourceTarget.value !== body);
      this.published();
      this.statusTarget.textContent = this.dirty() ? 'Saved. Newer edits are still in your draft.' : 'Home Screen saved.';
    });
    if (saved && !this.dirty()) await this.validate();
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
      this.statusTarget.textContent = 'Deleted the Home Screen definition. The tool and its saved data remain.';
    }));
    if (signal.aborted) return;
    if (saved || this.newer) modal.close();
    else this.deleteIssueTarget.textContent = this.statusTarget.textContent;
  }

  validate() {
    if (!this.base || this.newer || !this.sourceTarget.value.trim()) return;
    return this.run(() => this.preview());
  }

  async preview(control) {
    const body = this.sourceTarget.value;
    const query = new URLSearchParams({ zone: Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC' });
    if (control) {
      query.set('simulate', control);
      query.set('freshness', this.value.freshness);
    }
    this.statusTarget.textContent = 'Checking the preview…';
    const result = await this.request(this.url + '/preview?' + query, {
      method: 'POST', body: JSON.stringify(basedOn(this.base, body))
    });
    if (body !== this.sourceTarget.value) return;
    this.value = result.projection;
    this.simulated = !!control;
    this.draw();
    this.accessPanelTarget.hidden = false;
    drawAccess(this.accessTarget, result.access);
    this.statusTarget.textContent = control ? 'Preview only. Check again to reset.'
      : this.value.status === 'repair' ? 'Saved data does not match the definition. Check the keys and field types.'
      : this.dirty() ? 'Valid draft. Review the preview and save when ready.' : 'Showing the saved widget and live data.';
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
      this.statusTarget.textContent = 'Save or discard your edits first. Generation uses the saved tool.';
      return;
    }
    await this.run(async signal => {
      this.generation = new AbortController();
      this.update();
      this.statusTarget.textContent = 'The agent is checking the saved tool…';
      try {
        await generateHome(this.idValue, this.generation.signal);
        signal.throwIfAborted();
        this.published();
        const current = await this.request(this.url);
        if (this.dirty()) this.compareNewer(current);
        else { this.adopt(current); await this.preview(); }
      } finally {
        if (!signal.aborted) this.generation = null;
      }
    });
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
      this.versionsTarget.replaceChildren(new Option('Choose a version', ''),
        ...versions.filter(entry => !entry.current).map(entry => new Option('Version ' + entry.seq, String(entry.seq))));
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
      this.earlierTarget.textContent = past.body || 'No Home Screen widget';
      this.currentTarget.textContent = now.body || 'No Home Screen widget';
      this.comparisonNoteTarget.textContent = (past.body === now.body ? 'Same definition.' : 'Different definitions.') +
        (past.source_revision === now.source_revision ? ' Same source.' : ' The source has also changed. Check compatibility.');
      this.comparisonTarget.hidden = false;
    });
  }

  reuse() {
    if (this.busy || this.dirty() || this.newer || !this.previous?.body) return;
    this.needsCheck ||= !this.previous.compatible || this.previous.source_revision !== this.base.source_revision;
    this.sourceTarget.value = this.previous.body;
    this.edit();
    this.sourceTarget.focus();
    this.validate();
  }
}
