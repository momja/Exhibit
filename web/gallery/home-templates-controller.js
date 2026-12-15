import { Controller } from '../stimulus/stimulus.js';
import { apiFetch } from './api-module.js';

export default class extends Controller {
  static targets = ['form', 'kind', 'title', 'summary', 'style', 'goal', 'status'];

  connect() {
    this.read = new AbortController();
    if (this.designs && this.formTarget.disabled) {
      // The previous POST can finish after a partial swap. Never repeat it.
      this.statusTarget.textContent = 'Could not confirm creation. Check your library before trying again.';
      this.formTarget.disabled = false;
    }
    this.load();
  }

  disconnect() {
    this.read.abort();
    this.busy = false;
  }

  async load() {
    if (!this.element.open || this.designs || this.busy) return;
    const { signal } = this.read;
    this.busy = true;
    this.statusTarget.textContent = 'Loading templates…';
    try {
      const response = await apiFetch('/api/home-templates', { signal });
      if (!response.ok) throw new Error('Could not open templates. Close and reopen to retry.');
      const { templates } = await response.json();
      if (signal.aborted) return;
      this.designs = templates;
      this.kindTarget.replaceChildren(...templates.map(item => new Option(item.title, item.kind)));
      this.change();
      this.formTarget.disabled = false;
      this.statusTarget.textContent = '';
    } catch (error) {
      if (!signal.aborted) this.statusTarget.textContent = error.message;
    } finally {
      if (!signal.aborted) this.busy = false;
    }
  }

  change() {
    const entry = this.designs.find(item => item.kind === this.kindTarget.value);
    this.titleTarget.value = entry.title;
    this.summaryTarget.textContent = entry.summary;
    this.styleTarget.replaceChildren(...entry.styles.map(value => new Option(value[0].toUpperCase() + value.slice(1), value)));
    this.styleTarget.disabled = this.styleTarget.parentElement.hidden = entry.styles.length === 0;
    this.goalTarget.value = entry.goal || '';
    this.goalTarget.disabled = this.goalTarget.parentElement.hidden = !entry.goal;
  }

  async create(event) {
    event.preventDefault();
    if (this.busy || this.formTarget.disabled) return;
    const input = { kind: this.kindTarget.value, title: this.titleTarget.value.trim() };
    if (!this.goalTarget.disabled) input.goal = this.goalTarget.valueAsNumber;
    if (!this.styleTarget.disabled) input.style = this.styleTarget.value;
    const { signal } = this.read;
    this.busy = this.formTarget.disabled = true;
    this.statusTarget.textContent = 'Creating tool…';
    try {
      const response = await apiFetch('/api/home-templates', { method: 'POST', body: JSON.stringify(input) });
      const data = await response.json();
      if (signal.aborted) return;
      if (!response.ok) {
        this.statusTarget.textContent = data.error || 'Could not save. Check the title and settings.';
        this.busy = this.formTarget.disabled = false;
        return;
      }
      location.assign('/artifacts/' + encodeURIComponent(data.tool.id) + '/edit#home-screen');
    } catch {
      if (signal.aborted) return;
      this.statusTarget.textContent = 'Could not confirm creation. Check your library before trying again.';
      this.busy = this.formTarget.disabled = false;
    }
  }
}
