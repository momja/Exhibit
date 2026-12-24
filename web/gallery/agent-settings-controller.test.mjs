/* Settings → Agent (Exh-mwgn). The controller owns the whole setup surface:
 * load, save, remove, the provider's model suggestions and the masked-key
 * stand-in. These cases drive the shipped module over the same fields the
 * partial renders, so what is proved is the interaction the page performs, not
 * that two files mention each other.
 */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const script = fileURLToPath(new URL('../../internal/api/assets/gallery/agent-settings-controller.js', import.meta.url));
const MASKED = '••••••••';
const flush = async () => { for (let i = 0; i < 12; i++) await Promise.resolve(); };

const SAVED = {
  configured: true, provider: 'anthropic', model: 'claude-sonnet-4-5',
  thinking_level: 'high', key_hint: 'sk-…1234',
};

// A settings page: the controller's targets, and an apiFetch that answers from
// a queue. Anything not queued answers the same shape the real routes do, so a
// test only spells out the answer it is about.
async function setup({ saved = SAVED, responses = [], confirm = true } = {}) {
  const calls = [];
  const queue = [...responses];
  const page = loadPageScript([], {
    CustomEvent,
    confirm: () => confirm,
    apiFetch: async (path, options = {}) => {
      calls.push({ path, method: options.method || 'GET', body: options.body ? JSON.parse(options.body) : null });
      const queued = queue.shift();
      if (queued) return queued;
      if ((options.method || 'GET') === 'GET') return Response.json(saved);
      if (options.method === 'DELETE') return new Response(null, { status: 204 });
      return Response.json({ ...saved, ...JSON.parse(options.body), configured: true });
    },
  }, {
    // The template renders these hidden, and the status region empty with its
    // chrome suppressed; the miniature DOM would otherwise have them showing
    // before the first answer arrived.
    'agent-current': { hidden: true },
    'agent-remove': { hidden: true },
    'agent-replace': { hidden: true },
  });
  page.byId('agent-status').classList.add('is-empty');
  const { default: AgentSettings } = await page.loadModule(script);
  const controller = Object.create(AgentSettings.prototype);
  const provider = page.byId('agent-provider');
  // A real select answers with the option's label; the miniature DOM has no
  // options, so the label the browser would read is supplied here.
  const labels = {
    anthropic: 'Anthropic', openai: 'OpenAI', google: 'Google Gemini',
    openrouter: 'OpenRouter', 'opencode-go': 'OpenCode Go', 'jigsmith-mock': 'Jigsmith Mock',
  };
  provider.querySelector = selector => {
    const value = selector.match(/option\[value="(.+)"\]/)?.[1];
    return labels[value] ? { textContent: labels[value] } : null;
  };
  Object.assign(controller, {
    providerTarget: provider,
    modelTarget: page.byId('agent-model'),
    suggestionsTarget: page.byId('agent-model-suggestions'),
    thinkingTarget: page.byId('agent-thinking'),
    secretTarget: page.byId('agent-secret'),
    replaceTarget: page.byId('agent-replace'),
    currentTarget: page.byId('agent-current'),
    statusTarget: page.byId('agent-status'),
    saveTarget: page.byId('agent-save'),
    removeTarget: page.byId('agent-remove'),
  });
  controller.suggestionsTarget.children = [];
  // Answers queued for a later request, after the load this helper's callers
  // usually perform first.
  return { ...page, controller, provider, calls, answer: (...next) => queue.push(...next) };
}

// The form's submit: the controller must prevent a real navigation.
const submit = { preventDefault() {} };

test('load fills the saved provider, model, thinking level and a masked key', async () => {
  const page = await setup();
  await page.controller.load();
  assert.equal(page.calls[0].path, '/api/agent/key');
  assert.equal(page.calls[0].method, 'GET');
  assert.equal(page.provider.value, 'anthropic');
  assert.equal(page.byId('agent-model').value, 'claude-sonnet-4-5');
  assert.equal(page.byId('agent-thinking').value, 'high');
  assert.equal(page.byId('agent-secret').value, MASKED);
  assert.equal(page.byId('agent-secret').readOnly, true, 'the saved key is never handed back to the page');
  assert.equal(page.byId('agent-secret').dataset.masked, 'true');
  assert.equal(page.byId('agent-current').hidden, false);
  assert.match(page.byId('agent-current').textContent, /Saved for Anthropic: claude-sonnet-4-5, key sk-…1234\./);
  assert.equal(page.byId('agent-remove').hidden, false, 'a stored key can be removed');
  assert.equal(page.byId('agent-replace').hidden, false, 'and replaced without a keyboard');
  assert.equal(page.byId('agent-status').classList.contains('is-empty'), true,
    'nothing to report on a clean load: the region is empty, not missing');
  assert.equal(page.byId('agent-status').hidden, false,
    'and it stays in the accessibility tree, so a save is announced when it lands');
});

test('load with nothing stored asks for a key and offers no removal', async () => {
  const page = await setup({ saved: { configured: false } });
  await page.controller.load();
  assert.equal(page.byId('agent-secret').value, '');
  assert.equal(page.byId('agent-secret').dataset.masked, 'false');
  assert.match(page.byId('agent-current').textContent, /No API key saved yet/);
  assert.equal(page.byId('agent-remove').hidden, true);
  assert.equal(page.byId('agent-replace').hidden, true, 'there is nothing to replace yet');
});

test('a first save requires the key itself', async () => {
  const page = await setup({ saved: { configured: false } });
  await page.controller.load();
  page.calls.length = 0;
  page.provider.value = 'openai';
  await page.controller.save(submit);

  assert.deepEqual(page.calls, [], 'nothing is sent without a key to send');
  assert.equal(page.byId('agent-status').classList.contains('is-empty'), false);
  assert.equal(page.byId('agent-status').textContent, 'Enter the API key for OpenAI.');
  assert.equal(page.byId('agent-status').classList.contains('is-error'), true);
});

test('saving a new key sends provider, model, thinking level and the secret', async () => {
  const page = await setup({ saved: { configured: false } });
  await page.controller.load();
  page.calls.length = 0;
  page.provider.value = 'openai';
  page.byId('agent-model').value = 'gpt-5.2';
  page.byId('agent-thinking').value = 'low';
  page.byId('agent-secret').value = 'sk-new-key';
  await page.controller.save(submit);

  assert.deepEqual(page.calls, [{
    path: '/api/agent/key', method: 'PUT',
    body: { provider: 'openai', model: 'gpt-5.2', api_key: 'sk-new-key', thinking_level: 'low' },
  }]);
  assert.equal(page.byId('agent-status').textContent, 'Agent settings saved. New conversations use them.');
  assert.equal(page.byId('agent-status').classList.contains('is-error'), false);
  assert.equal(page.byId('agent-remove').hidden, false, 'the saved key can now be removed');
  assert.equal(page.byId('agent-secret').value, MASKED);
});

test('an untouched masked key is kept when only the model or thinking level changes', async () => {
  const page = await setup();
  await page.controller.load();
  page.calls.length = 0;
  page.byId('agent-model').value = 'claude-opus-4-8';
  page.byId('agent-thinking').value = '';
  await page.controller.save(submit);

  const put = page.calls.find(call => call.method === 'PUT');
  assert.equal(put.body.api_key, '', 'an empty api_key means keep the stored one');
  assert.equal(put.body.thinking_level, '', 'the server default is an explicit empty value');
  assert.equal(put.body.model, 'claude-opus-4-8');
});

test('changing provider drops the mask, because the stored key belongs to the old provider', async () => {
  const page = await setup({ saved: { ...SAVED, thinking_level: 'off' } });
  await page.controller.load();
  page.provider.value = 'openai';
  page.controller.providerChanged({ type: 'change' });
  assert.equal(page.byId('agent-secret').value, '');
  assert.equal(page.byId('agent-secret').readOnly, false);

  page.calls.length = 0;
  await page.controller.save(submit);
  assert.deepEqual(page.calls, [], 'a new provider cannot reuse the old secret');
  assert.equal(page.byId('agent-status').textContent, 'Enter the API key for OpenAI.');
});

test('a saved provider with no model is left blank rather than given one on load', async () => {
  const page = await setup({ saved: { ...SAVED, model: '' } });
  await page.controller.load();
  assert.equal(page.byId('agent-model').value, '', 'an empty model means the provider default');
  page.provider.value = 'openai';
  page.controller.providerChanged({ type: 'change' });
  assert.equal(page.byId('agent-model').value, 'gpt-5.2', 'picking a provider suggests its first model');
});

test('provider suggestions follow the select', async () => {
  const page = await setup();
  await page.controller.load();
  assert.deepEqual(page.controller.suggestionsTarget.children.map(option => option.value),
    ['claude-sonnet-4-5', 'claude-opus-4-8', 'claude-haiku-4-5']);
  page.provider.value = 'jigsmith-mock';
  page.controller.providerChanged({ type: 'change' });
  assert.deepEqual(page.controller.suggestionsTarget.children.map(option => option.value), ['jigsmith-mock-1']);
});

test('the masked key cannot be edited in place, only cleared', async () => {
  const page = await setup();
  await page.controller.load();
  let prevented = false;
  page.controller.maskedKeydown({ key: 'a', preventDefault() { prevented = true; } });
  assert.equal(prevented, true, 'typing into the stand-in would edit a secret the page does not have');
  page.controller.maskedKeydown({ key: 'Backspace', preventDefault() {} });
  assert.equal(page.byId('agent-secret').value, '', 'the mask clears in one action');
  assert.equal(page.byId('agent-secret').readOnly, false);
});

// The masked field is read-only, so a phone opens no keyboard for it, and the
// Backspace this controller otherwise listens for arrives from Android as
// "Unidentified". Replace key is the action that needs neither.
test('Replace key clears the mask and puts the cursor in the field', async () => {
  const page = await setup();
  await page.controller.load();
  assert.equal(page.byId('agent-secret').readOnly, true);

  page.controller.replaceKey();

  assert.equal(page.byId('agent-secret').value, '', 'the stand-in is gone');
  assert.equal(page.byId('agent-secret').readOnly, false, 'so a keyboard opens for the new key');
  assert.equal(page.byId('agent-secret').dataset.masked, 'false');
  assert.equal(page.byId('agent-secret').focused, true, 'and the field is where typing goes');
  assert.equal(page.byId('agent-replace').hidden, true, 'there is nothing left to replace');
});

test('Replace key sends the new secret on the next save', async () => {
  const page = await setup();
  await page.controller.load();
  page.calls.length = 0;
  page.controller.replaceKey();
  page.byId('agent-secret').value = 'sk-replacement';
  await page.controller.save(submit);

  assert.equal(page.calls.find(call => call.method === 'PUT').body.api_key, 'sk-replacement');
});

test('a refused save keeps the form and shows the server wording', async () => {
  const page = await setup();
  await page.controller.load();
  page.answer(Response.json({ error: 'unsupported provider' }, { status: 400 }));
  page.byId('agent-model').value = 'claude-opus-4-8';
  await page.controller.save(submit);

  assert.equal(page.byId('agent-status').textContent, 'unsupported provider');
  assert.equal(page.byId('agent-status').classList.contains('is-error'), true);
  assert.equal(page.byId('agent-model').value, 'claude-opus-4-8', 'the working copy survives a refusal');
  assert.equal(page.byId('agent-save').disabled, false, 'and the control is usable again');
});

test('an unreachable server is reported as a retry, not as a silent failure', async () => {
  const page = await setup({ responses: [Promise.reject(new Error('offline'))] });
  await page.controller.load();
  assert.equal(page.byId('agent-status').textContent, 'Could not reach the server. Try again.');
  assert.equal(page.byId('agent-status').classList.contains('is-empty'), false);
});

test('remove deletes the key, clears the form and says the agent is off', async () => {
  const page = await setup();
  await page.controller.load();
  page.calls.length = 0;
  await page.controller.remove();

  assert.deepEqual(page.calls, [{ path: '/api/agent/key', method: 'DELETE', body: null }]);
  assert.equal(page.byId('agent-status').textContent, 'API key removed. The agent is off until you add one.');
  assert.match(page.byId('agent-current').textContent, /No API key saved yet/);
  assert.equal(page.byId('agent-secret').value, '');
  assert.equal(page.byId('agent-remove').hidden, true);
  assert.equal(page.byId('agent-thinking').value, '', 'the cleared settings are what the server now holds');
});

test('cancelling remove changes nothing', async () => {
  const page = await setup({ confirm: false });
  await page.controller.load();
  page.calls.length = 0;
  await page.controller.remove();
  assert.deepEqual(page.calls, []);
  assert.equal(page.byId('agent-current').hidden, false);
});

test('a failed remove keeps the stored key on screen', async () => {
  const page = await setup();
  await page.controller.load();
  page.answer(Response.json({ error: 'Could not remove the key.' }, { status: 500 }));
  await page.controller.remove();
  assert.equal(page.byId('agent-secret').value, MASKED);
  assert.equal(page.byId('agent-status').textContent, 'Could not remove the key.');
  assert.equal(page.byId('agent-remove').hidden, false);
});
