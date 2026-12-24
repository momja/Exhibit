import { Controller } from '../stimulus/stimulus.js';
import { apiFetch } from './api-module.js';
import { msg } from './messages.js';

/* Settings → Agent (Exh-mwgn). Owns the one place a self-hosted owner sets up
 * their agent: provider, model, thinking level and the API key itself.
 *
 * It moved here from a dialog on /agent, where setup sat inside one
 * conversation. The routes and payloads are the same as they were there
 * (`GET`/`PUT`/`DELETE /api/agent/key`); what changed is that the form is on
 * the page rather than behind a button, so there is no working copy to seed and
 * no dialog to lock.
 *
 * The key is write-only. Load puts a masked stand-in in the password field
 * rather than the secret, a save that leaves the stand-in alone sends an empty
 * api_key (the server keeps the stored one), and switching provider clears the
 * stand-in because the stored key belongs to the provider it was entered for.
 */
const MODEL_SUGGESTIONS = {
  'anthropic':   ['claude-sonnet-4-5', 'claude-opus-4-8', 'claude-haiku-4-5'],
  'openai':      ['gpt-5.2', 'gpt-5-mini'],
  'google':      ['gemini-2.5-pro', 'gemini-2.5-flash'],
  'openrouter':  ['anthropic/claude-sonnet-4.5'],
  // image-capable models first — snippet mode attaches screenshots
  'opencode-go': ['kimi-k2.7-code', 'minimax-m3', 'qwen3.6-plus', 'mimo-v2.5', 'glm-5.2', 'deepseek-v4-pro'],
  'jigsmith-mock': ['jigsmith-mock-1'],
};

// The masked stand-in is a single unit, not editable text: it can only be
// cleared in full, never edited in place.
const MASKED_KEY = '••••••••';

export default class AgentSettingsController extends Controller {
  static targets = ['provider', 'model', 'suggestions', 'thinking', 'secret', 'replace', 'current', 'status', 'save', 'remove'];

  connect() { this.load(); }

  // One live region reports every outcome, so a refusal and a save cannot both
  // be on screen saying different things. It is rendered, and stays in the
  // accessibility tree, whatever it currently says: a live region that is
  // inserted — or unhidden — in the same step as its text is not reliably
  // announced. Empty means no chrome (settings.css), not no element.
  say(text, isError = false) {
    const status = this.statusTarget;
    status.textContent = text;
    status.classList.toggle('is-error', isError);
    status.classList.toggle('is-empty', !text);
  }

  async request(method, body) {
    try {
      return await apiFetch('/api/agent/key', { method, ...(body ? { body: JSON.stringify(body) } : {}) });
    } catch {
      return { ok: false, json: async () => ({ error: msg('agentSettings.unreachable') }) };
    }
  }

  async load() {
    const response = await this.request('GET');
    const saved = await response.json().catch(() => ({}));
    if (!response.ok) {
      this.say(saved.error || msg('agentSettings.loadFailed'), true);
      return;
    }
    this.show(saved);
  }

  // Put a server answer on the form. GET, PUT and DELETE all end here, so the
  // fields and the summary describe what the server now holds rather than what
  // the last form submission happened to send.
  show(saved) {
    const configured = !!saved.configured;
    this.configuredProvider = configured ? saved.provider : null;
    if (configured) this.providerTarget.value = saved.provider;
    this.modelTarget.value = saved.model || '';
    this.thinkingTarget.value = saved.thinking_level || '';
    if (configured) this.showMaskedKey(); else this.clearMaskedKey();
    this.currentTarget.hidden = false;
    this.currentTarget.textContent = configured
      ? this.savedSummary(this.providerLabel(saved.provider), saved.model, saved.key_hint)
      : msg('agentSettings.noKey');
    this.removeTarget.hidden = !configured;
    this.providerChanged();
  }

  // The saved summary names the model and the key's ending when the server
  // knows them. Each combination is a whole message, so a translation never
  // receives a stand-in phrase in place of a value.
  savedSummary(provider, model, keyHint) {
    if (model && keyHint) return msg('agentSettings.savedFor', { provider, model, keyHint });
    if (model) return msg('agentSettings.savedForKeySaved', { provider, model });
    if (keyHint) return msg('agentSettings.savedForDefaultModel', { provider, keyHint });
    return msg('agentSettings.savedForDefaultModelKeySaved', { provider });
  }

  providerLabel(provider) {
    return this.providerTarget.querySelector(`option[value="${provider}"]`)?.textContent || provider;
  }

  // Suggested models follow the selected provider. The field is only filled
  // when a person picks a provider — a saved key with no model means "the
  // provider's default", and turning that into an explicit model on load would
  // quietly change what is saved.
  providerChanged(event) {
    const provider = this.providerTarget.value;
    const suggestions = MODEL_SUGGESTIONS[provider] || [];
    this.suggestionsTarget.replaceChildren(...suggestions.map(model => {
      const option = document.createElement('option');
      option.value = model;
      return option;
    }));
    if (event && !this.modelTarget.value) this.modelTarget.value = suggestions[0] || '';
    if (this.secretTarget.dataset.masked === 'true' && provider !== this.configuredProvider) {
      this.clearMaskedKey();
    }
  }

  showMaskedKey() {
    const secret = this.secretTarget;
    secret.value = MASKED_KEY;
    secret.readOnly = true;
    secret.dataset.masked = 'true';
    this.replaceTarget.hidden = false;
  }

  clearMaskedKey() {
    const secret = this.secretTarget;
    secret.value = '';
    secret.readOnly = false;
    secret.dataset.masked = 'false';
    this.replaceTarget.hidden = true;
  }

  // The way to replace a stored key that works on a phone. A masked field is
  // read-only, so tapping it opens no keyboard, and the keydown this class
  // otherwise listens for arrives from Android as "Unidentified".
  replaceKey() {
    this.clearMaskedKey();
    this.secretTarget.focus();
  }

  maskedKeydown(event) {
    if (this.secretTarget.dataset.masked !== 'true') return;
    if (event.key === 'Backspace' || event.key === 'Delete') {
      event.preventDefault();
      this.clearMaskedKey();
    } else if (!['Tab', 'Shift', 'Control', 'Alt', 'Meta', 'Escape'].includes(event.key)) {
      event.preventDefault();
    }
  }

  maskedPaste(event) {
    if (this.secretTarget.dataset.masked === 'true') event.preventDefault();
  }

  async save(event) {
    event.preventDefault();
    if (this.pending) return;
    const provider = this.providerTarget.value;
    const model = this.modelTarget.value.trim();
    const thinking_level = this.thinkingTarget.value;
    // Masked means "keep the stored key", which the server understands as an
    // empty api_key. It only ever reaches the server when the provider still
    // matches the stored one: providerChanged clears the mask otherwise.
    const api_key = this.secretTarget.dataset.masked === 'true' ? '' : this.secretTarget.value.trim();
    if (api_key === '' && provider !== this.configuredProvider) {
      this.say(msg('agentSettings.enterKey', { provider: this.providerLabel(provider) }), true);
      this.secretTarget.focus();
      return;
    }
    await this.run(async () => {
      const response = await this.request('PUT', { provider, model, api_key, thinking_level });
      const saved = await response.json().catch(() => ({}));
      if (!response.ok) {
        this.say(saved.error || msg('agentSettings.saveFailed'), true);
        return;
      }
      this.show(saved);
      this.say(msg('agentSettings.saved'));
    });
  }

  async remove() {
    if (this.pending) return;
    if (!window.confirm(msg('agentSettings.removeConfirm'))) return;
    await this.run(async () => {
      const response = await this.request('DELETE');
      if (!response.ok) {
        const failed = await response.json().catch(() => ({}));
        this.say(failed.error || msg('agentSettings.removeFailed'), true);
        return;
      }
      this.show({ configured: false });
      this.say(msg('agentSettings.removed'));
    });
  }

  // Both mutations lock the same two controls, so a second click cannot send a
  // second write while the first is in flight.
  async run(work) {
    this.pending = true;
    this.saveTarget.disabled = true;
    this.removeTarget.disabled = true;
    try {
      await work();
    } finally {
      this.pending = false;
      this.saveTarget.disabled = false;
      this.removeTarget.disabled = false;
    }
  }
}
