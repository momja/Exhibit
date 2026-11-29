/* Exh-mwgn — the agent window's view of the stored key.
 *
 * Setup is a different page (/settings#agent) and often a different tab, so the
 * chat has to notice a key that appeared or changed while it was open, without
 * being reloaded. These cases drive the shipped module against a key route whose
 * answer the test changes underneath it.
 */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const asset = name => fileURLToPath(new URL('../../internal/api/assets/gallery/' + name, import.meta.url));
const flush = async () => { for (let i = 0; i < 12; i++) await Promise.resolve(); };
const ok = body => ({ ok: true, status: 200, json: async () => body });
const CREATED = id => ({ ok: true, status: 201, json: async () => ({ id, sse_ticket: 'ticket-' + id }) });

const NO_KEY = { configured: false };
const SAVED = {
  configured: true, provider: 'anthropic', model: 'claude-sonnet-4-5',
  thinking_level: 'high', key_hint: 'sk-…1234',
};

const BRIEF_KEY = 'exhibit:agent-brief';

// A sessionStorage stand-in the test keeps a handle on. agent.js reads and
// writes storage directly, so a trip to Settings and back is state this object
// carries across the two boots.
function storage(initial = {}) {
  const items = new Map(Object.entries(initial));
  return {
    getItem: key => (items.has(key) ? items.get(key) : null),
    setItem: (key, value) => { items.set(key, String(value)); },
    removeItem: key => { items.delete(key); },
    has: key => items.has(key),
  };
}

// The chat page, booted. `state.key` is what GET /api/agent/key answers from
// now on, so a test changes it the way Settings would have.
async function chat({ key = NO_KEY, artifact = null, stored = storage(), startStatus = 0 } = {}) {
  const calls = [];
  const state = { key, startStatus };
  const timers = new Map();
  let timerId = 0;
  let sessionCount = 0;
  const page = loadPageScript([asset('state-api.js')], {
    TOKEN: '', READ_ONLY: false, BYOK: true, artifact, AbortController,
    sessionStorage: stored,
    apiFetch: async (path, options = {}) => {
      calls.push({ path, method: options.method || 'GET',
        body: options.body ? JSON.parse(options.body) : undefined });
      if (path === '/api/agent/key') {
        return state.refuse ? { ok: false, status: state.refuse, json: async () => ({}) } : ok(state.key);
      }
      if (path === '/api/agent/sessions') {
        if (state.startStatus) return { ok: false, status: state.startStatus, json: async () => ({ error: 'refused' }) };
        if (state.holdStart) await state.holdStart;
        return CREATED('s' + (++sessionCount));
      }
      return ok({});
    },
    apiEventSource: () => ({ close() {} }),
    setTimeout: (fn, delay) => { const id = ++timerId; timers.set(id, { fn, delay }); return id; },
    clearTimeout: id => timers.delete(id),
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    CustomEvent: class { constructor(type, options = {}) { this.type = type; Object.assign(this, options); } },
  });
  await page.loadModule(asset('agent.js'));
  await flush();
  const tick = async delay => {
    for (const [id, timer] of [...timers]) if (timer.delay === delay) { timers.delete(id); timer.fn(); }
    await flush();
  };
  const type = async text => {
    page.byId('input').value = text;
    await page.byId('input').dispatchEvent({ type: 'input' });
  };
  return { ...page, calls, state, stored, tick, type };
}

const starts = page => page.calls.filter(call => call.path === '/api/agent/sessions');
const prompts = page => page.calls.filter(call => call.path.endsWith('/prompt'));
const deletes = page => page.calls.filter(call => call.method === 'DELETE');
const notes = page => page.byId('messages').children.filter(message => message.className === 'msg sys');

test('a key saved in another tab is picked up on pageshow, and Send starts a session', async () => {
  const page = await chat();
  assert.equal(page.byId('messages').children.some(message => /needs your own API key/.test(message.textContent)), true,
    'the page opens saying there is no key — that is what Settings is about to change');

  page.state.key = SAVED;                 // saved in Settings, in another tab
  await page.dispatchOnWindow('pageshow');
  await page.type('build me a timer');
  await page.window.send();

  assert.equal(starts(page).length, 1, 'Send no longer stops at the missing key');
  assert.equal(prompts(page)[0].path, '/api/agent/sessions/s1/prompt');
  assert.equal(prompts(page)[0].body.message, 'build me a timer');
});

test('a key saved while the page sat on the key message is re-checked by Send itself', async () => {
  const page = await chat();
  page.state.key = SAVED;
  await page.type('build me a timer');
  await page.window.send();

  assert.equal(starts(page).length, 1, 'Send re-reads the key rather than trusting its boot answer');
});

test('a key changed elsewhere discards a prepared session and the next Send prepares another', async () => {
  const page = await chat({ key: SAVED });
  await page.type('hello there');
  await page.tick(300);
  assert.equal(starts(page).length, 1, 'typing prepared a session');

  // The owner changed the model in Settings while this page waited.
  page.state.key = { ...SAVED, model: 'claude-opus-4-8' };
  await page.setVisibility('visible');

  assert.deepEqual(deletes(page).map(call => call.path), ['/api/agent/sessions/s1'],
    'a session prepared under the old settings is closed rather than used');

  await page.window.send();
  assert.equal(prompts(page)[0].path, '/api/agent/sessions/s2/prompt',
    'the message goes to a session started with the settings that now apply');
});

test('a key change under a conversation that is already attached is noted, and the session kept', async () => {
  const page = await chat({ key: SAVED });
  await page.type('hello there');
  await page.window.send();
  assert.equal(prompts(page).length, 1);

  page.state.key = { ...SAVED, thinking_level: 'low' };
  await page.dispatchOnWindow('pageshow');

  assert.deepEqual(deletes(page), [], 'the conversation on screen is not torn down');
  assert.equal(notes(page).at(-1).textContent, 'Your agent settings changed. They apply to new conversations.');
  assert.equal(starts(page).length, 1, 'and nothing new was started behind it');
});

// A brief from /new is the user's own words, typed on a page they have already
// left. Following "Set it up in Settings" and coming back — a new page load —
// must not lose them, so the brief is spent when it is sent, not when it is read.
test('a brief survives the trip to Settings and is spent when it is sent', async () => {
  const brief = { title: 'Session timer', description: 'Keep my session time' };
  const stored = storage({ [BRIEF_KEY]: JSON.stringify(brief) });

  // Arriving from /new with no key: nothing can be sent, and the page says where
  // setup lives.
  const before = await chat({ stored });
  assert.match(before.byId('input').value, /Title: Session timer/, 'the brief is in the composer');
  assert.equal(stored.has(BRIEF_KEY), true, 'and it waits in storage while the page has nothing to do with it');

  // Set up in Settings, then back: a new page load over the same storage, which
  // the brief survived. The brief met a page with no key, so it is held: it
  // fills the composer and waits for the person, never spending calls by itself.
  const after = await chat({ stored, key: SAVED });
  assert.match(after.byId('input').value, /What it should do: Keep my session time/,
    'the draft is still there for the send that follows');
  await flush();
  assert.equal(prompts(after).length, 0, 'a held brief is not sent without a Send press');

  await after.window.send();
  assert.match(prompts(after)[0].body.message, /Title: Session timer/);
  assert.equal(stored.has(BRIEF_KEY), false, 'the brief is spent once its message is sent');
});

// Review round 2: a refused check is not a changed key. On hosted instances a
// tab coming back often meets an expired session cookie before ClerkJS renews it.
test('a refused key check on return changes nothing', async () => {
  const page = await chat({ key: SAVED });
  await page.type('hello there');
  await page.tick(300);
  assert.equal(starts(page).length, 1, 'typing prepared a session');

  page.state.refuse = 401;
  await page.setVisibility('visible');
  page.state.refuse = 0;
  await page.setVisibility('visible');

  assert.deepEqual(deletes(page), [], 'the prepared session is kept');
  assert.equal(notes(page).some(note => /settings changed/.test(note.textContent)), false, 'and nothing claims a change');
});

test('a key removed under an attached conversation says the agent has stopped', async () => {
  const page = await chat({ key: SAVED });
  await page.type('hello there');
  await page.window.send();

  page.state.key = NO_KEY;
  await page.dispatchOnWindow('pageshow');

  assert.match(notes(page).at(-1).textContent, /Your API key was removed\./);
  assert.equal(notes(page).some(note => /apply to new conversations/.test(note.textContent)), false,
    'no promise that the conversation carries on');
});

// Review round 3: a Send that was waiting for its session when the settings
// changed underneath it says so, instead of doing nothing.
test('a send whose session is discarded by a settings change says to send again', async () => {
  const page = await chat({ key: SAVED });
  let release;
  page.state.holdStart = new Promise(resolve => { release = resolve; });
  await page.type('hello there');
  const sending = page.window.send();
  await flush();

  page.state.key = { ...SAVED, model: 'claude-opus-4-8' };
  await page.setVisibility('visible');
  release();
  await sending;
  await flush();

  assert.equal(prompts(page).length, 0, 'nothing was sent on the old settings');
  assert.match(notes(page).at(-1).textContent, /changed while sending/);
  assert.equal(page.byId('input').value, 'hello there', 'and the words are still there');
});

test('a brief whose first send was refused waits for Send on the next load', async () => {
  const brief = { title: 'Session timer', description: 'Keep my session time' };
  const stored = storage({ [BRIEF_KEY]: JSON.stringify(brief) });
  const before = await chat({ stored, key: SAVED, startStatus: 412 });
  await flush();
  assert.equal(prompts(before).length, 0, 'the first load tried to start a session and was refused');
  assert.equal(starts(before).length, 1);

  const after = await chat({ stored, key: SAVED });
  await flush();
  assert.equal(prompts(after).length, 0, 'the reload fills the brief in but does not send it by itself');
  assert.match(after.byId('input').value, /Title: Session timer/);
});
