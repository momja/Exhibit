/* Package D's session: one startup, one prompt in flight, the single queued
 * slot, questions and Stop (Exh-64uv, design §2 and §5).
 *
 * Drives the shipped module (web/gallery/modify-session.js) through
 * web/gallery/testdom.mjs with a mocked credential client and a mocked
 * EventSource, so the tests exercise the file a browser gets rather than a
 * copy of its logic. Nothing here waits on a real timer: the module's
 * setTimeout is a clock the test advances. */
import { test } from 'node:test';
import { webcrypto } from 'node:crypto';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';
import { connectModifyPrivacy } from './modify-privacy.js';
import { diagnosticsTime } from './modify-diagnostics.js';

const modulePath = fileURLToPath(new URL('./modify-session.js', import.meta.url));

const json = (status, body = {}, headers = {}) => {
  const values = Object.fromEntries(Object.entries(headers)
    .map(([name, value]) => [name.toLowerCase(), String(value)]));
  return {
    ok: status < 400,
    status,
    headers: { get: name => values[String(name).toLowerCase()] ?? null },
    json: async () => body
  };
};

function clock() {
  const timers = new Map();
  let serial = 0;
  let now = 0;
  const flush = async () => { for (let i = 0; i < 16; i++) await Promise.resolve(); };
  return {
    setTimeout(fn, delay = 0) {
      const id = ++serial;
      timers.set(id, { fn, at: now + Math.max(0, delay) });
      return id;
    },
    clearTimeout(id) { timers.delete(id); },
    async advance(milliseconds = 0) {
      const target = now + milliseconds;
      for (;;) {
        const due = [...timers].filter(([, timer]) => timer.at <= target).sort((a, b) => a[1].at - b[1].at)[0];
        if (!due) break;
        now = due[1].at;
        timers.delete(due[0]);
        due[1].fn();
        await flush();
      }
      now = target;
      await flush();
    },
    pending: () => timers.size
  };
}

// One mocked agent API: what the session creates, prompts, aborts and mints
// tickets against, plus the two reads a continued conversation makes (the head
// it checked, and the restore it asked for). Every call is logged so a test can
// assert on the wire.
function agentApi() {
  const calls = [];
  const overrides = {};
  const answer = (name, call) => (overrides[name] || (() => json(200)))(call);
  const apiFetch = async (url, options = {}) => {
    // The stream cursor (Exh-j8wc) rides as a query; the route is the path.
    const [path, query = ''] = String(url).split('?');
    const call = { path, query, method: options.method || 'GET', body: options.body,
      headers: options.headers || {}, signal: options.signal };
    calls.push(call);
    if (call.method === 'POST' && path === '/api/agent/sessions') {
      return (overrides.create || (() => json(201, { id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1' })))(call);
    }
    if (call.method === 'POST' && path.endsWith('/ticket')) {
      return (overrides.ticket || (() => json(201, { sse_ticket: 'ticket-2' })))(call);
    }
    if (call.method === 'POST' && path.endsWith('/prompt')) return answer('prompt', call);
    if (call.method === 'POST' && path.endsWith('/abort')) return answer('abort', call);
    if (call.method === 'PUT' && path.endsWith('/privacy')) return answer('privacy', call);
    if (call.method === 'GET' && path.endsWith('/privacy')) return answer('privacyReport', call);
    if (call.method === 'POST' && path.includes('/versions/') && path.endsWith('/restore')) {
      return answer('restore', call);
    }
    if (call.method === 'GET' && path === '/api/artifacts/art-1') {
      return (overrides.artifact || (() => json(200, { version_seq: 7 })))(call);
    }
    if (call.method === 'DELETE') return answer('close', call);
    return json(200);
  };
  return {
    apiFetch, calls,
    set(name, handler) { overrides[name] = handler; },
    posts: suffix => calls.filter(call => call.method === 'POST' && (!suffix || call.path.endsWith(suffix))),
    creates: () => calls.filter(call => call.method === 'POST' && call.path === '/api/agent/sessions'),
    tickets: () => calls.filter(call => call.method === 'POST' && call.path.endsWith('/ticket')),
    restores: () => calls.filter(call => call.method === 'POST' && call.path.endsWith('/restore')),
    deletes: () => calls.filter(call => call.method === 'DELETE'),
    prompts: () => calls.filter(call => call.method === 'POST' && call.path.endsWith('/prompt')),
    promptBodies: () => calls.filter(call => call.method === 'POST' && call.path.endsWith('/prompt'))
      .map(call => typeof call.body === 'string'
        ? JSON.parse(call.body) : JSON.parse(call.body.get('request'))),
    promptHeaders: () => calls.filter(call => call.method === 'POST' && call.path.endsWith('/prompt'))
      .map(call => call.headers || {}),
    bodies: suffix => calls.filter(call => call.method === 'POST' && call.path.endsWith(suffix))
      .map(call => JSON.parse(call.body))
  };
}

// A stand-in for api.js's ticket-bearing EventSource: one object per connect,
// so a test can see every reconnection and deliver events to the current one.
function eventStreams() {
  const sources = [];
  function apiEventSource(url, ticket) {
    const [path, query = ''] = String(url).split('?');
    const named = {};
    const source = {
      path, query, ticket, closed: false,
      close() { source.closed = true; },
      open() { source.onopen?.(); },
      addEventListener(type, fn) { named[type] = fn; },
      // `id` is the SSE record's id (the replay cursor); a named record reaches
      // only its addEventListener listener, as in a browser.
      deliver(event, { id, type } = {}) {
        const record = { data: typeof event === 'string' ? event : JSON.stringify(event),
          lastEventId: id === undefined ? '' : String(id), type: type || 'message' };
        if (type && type !== 'message') named[type]?.(record);
        else source.onmessage?.(record);
      },
      fail() { source.onerror?.(); }
    };
    sources.push(source);
    return source;
  }
  return { apiEventSource, sources, latest: () => sources[sources.length - 1] };
}

// The conversation's reply control is a form with a textarea and a button. The
// harness creates elements on demand rather than parsing A's markup, so the
// test supplies the two lookups the module makes.
function wireReply(page) {
  const form = page.byId('modify-reply');
  const input = page.byId('modify-reply-input');
  const button = page.byId('modify-reply-send');
  form.querySelector = selector => {
    if (selector === 'textarea') return input;
    if (selector.includes('button')) return button;
    return null;
  };
  return { form, input, button };
}

async function harness(options = {}) {
  const api = agentApi();
  for (const [name, handler] of Object.entries(options.responses || {})) api.set(name, handler);
  const streams = eventStreams();
  const ticks = clock();
  const runs = [];
  const finished = [];
  const ready = [];
  const restored = [];
  const admitted = [];
  const swaps = [];
  const observerEnds = [];
  const externalChanges = [];
  const attachmentStates = [];
  let finishedGate = null;

  const page = loadPageScript([], {
    sessionStorage: options.sessionStorage,
    crypto: { getRandomValues: bytes => webcrypto.getRandomValues(bytes) },
    apiFetch: api.apiFetch,
    apiEventSource: streams.apiEventSource,
    AbortController,
    FormData,
    File,
    ...(options.intl ? { Intl: options.intl } : {}),
    setTimeout: ticks.setTimeout,
    clearTimeout: ticks.clearTimeout,
    htmx: { swap(args) { swaps.push(args); } }
  }, {
    'interaction-load-error': { hidden: true },
    'modify-notes': { hidden: true },
    'modify-return-draft': { hidden: true },
    'modify-queue': { hidden: true },
    'modify-workspace': { hidden: true },
    'modify-view-saved-conversation': { hidden: true }
  });
  const history = page.window.history;
  history.state = options.historyState ?? null;
  history.replaceState = (state, title, url) => {
    history.state = state;
    page.window.location.href = String(url);
  };
  const reply = wireReply(page);
  const questionCards = new Map();
  const byId = page.document.getElementById;
  page.document.getElementById = id => questionCards.get(id) || byId(id);

  const module = await page.loadModule(modulePath);
  const session = module.connectModifySession({
    root: page.byId('modify-mode'),
    artifactId: 'art-1',
    beforeSend: options.beforeSend || (async () => ({ headSeq: 7, frameCurrent: true })),
    onRun: run => runs.push(run),
    onFinished: result => {
      finished.push(result);
      return finishedGate ? finishedGate.promise : undefined;
    },
    onRestoreDraft: draft => { restored.push(draft); return options.restore?.(draft) ?? true; },
    hasConnection: options.hasConnection,
    hasDraftAttachments: options.hasDraftAttachments,
    privacy: options.privacy,
    readDiagnostics: options.readDiagnostics,
    onQuestionReady: question => ready.push(question),
    onAdmitted: draft => admitted.push(draft),
    onAttachments: state => {
      attachmentStates.push(state);
      options.onAttachments?.(state);
    },
    onObserverEnded: id => observerEnds.push(id),
    onExternalChange: () => externalChanges.push(true)
  });

  const settle = async () => { for (let i = 0; i < 5; i++) await ticks.advance(0); };
  const stream = () => {
    const source = streams.latest();
    assert.ok(source, 'the session must be connected to a stream');
    return source;
  };
  const emit = event => stream().deliver(event);
  const echo = (text, timestamp = 1) => emit({
    type: 'message_end',
    message: { role: 'user', content: [{ type: 'text', text }], timestamp }
  });
  const queueRow = {
    hidden: () => page.byId('modify-queue').hidden,
    prompt: () => page.byId('modify-queue-prompt').textContent,
    status: () => page.byId('modify-queue-status').textContent,
    restoreHidden: () => page.byId('modify-queue-restore').hidden,
    sendHidden: () => page.byId('modify-queue-send').hidden,
    remove: () => page.byId('modify-queue-remove').click(),
    restore: () => page.byId('modify-queue-restore').click(),
    send: () => page.byId('modify-queue-send').click(),
    sendHidden: () => page.byId('modify-queue-send').hidden
  };
  const stopHidden = () => page.byId('modify-stop').hidden;
  const savedButton = () => page.byId('modify-view-saved-conversation');
  const messages = () => page.byId('messages').children;
  return {
    page, api, streams, ticks, runs, finished, ready, restored, admitted, swaps,
    observerEnds, externalChanges, attachmentStates, savedButton, messages,
    session, settle,
    reply, questionCards, queueRow, stopHidden, emit, echo, stream,
    setFinishedGate(gate) { finishedGate = gate; },
    lastRun: () => runs[runs.length - 1],
    dispose: () => session.dispose()
  };
}

function draft(text, marks = []) {
  return { id: 'draft-1', text, marks, frameGeneration: 1, frameVersionSeq: 7 };
}

function attachedDraft(text, attachments = [{ id: 'file-1', name: 'notes.txt', mime_type: 'text/plain', size: 12 }]) {
  return { ...draft(text), id: 'attached-draft-1', attachments, attachmentRevision: 0 };
}

function multipartOf(call) {
  if (!call.body || typeof call.body === 'string') return null;
  return {
    request: JSON.parse(call.body.get('request')),
    files: call.body.getAll('files').map(file => ({
      name: file.name, type: file.type, size: file.size, text: () => file.text()
    }))
  };
}

function acceptedSubmission(status = 'accepted') {
  return {
    ok: true,
    status: 202,
    headers: {
      get: name => {
        const key = String(name).toLowerCase();
        if (key === 'x-jigsmith-submission-status') return status;
        return null;
      }
    },
    json: () => { throw new Error('a 202 answer body must not be read'); }
  };
}

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((yes, no) => { resolve = yes; reject = no; });
  return { promise, resolve, reject };
}

// History's saved transcript: server-rendered message elements the panel was
// showing. testdom does not parse or clone markup, so a seeded message is a
// stand-in that records being cloned and, later, removed.
function historyBox(texts) {
  const node = text => ({
    id: '',
    textContent: text,
    children: [],
    removed: false,
    cloneNode() { return { ...node(text) }; },
    remove() { this.removed = true; }
  });
  return { children: texts.map(node) };
}

// A base64 body of `bytes` decoded bytes, for the image caps: four characters
// per three bytes, rounded up to a whole group. The client never decodes these,
// so the characters only have to be base64-shaped.
const imageData = bytes => 'A'.repeat(Math.ceil(bytes / 3) * 4);
const MIB = 1024 * 1024;

// --- one startup, one prompt in flight -------------------------------------

for (const [period, initialRevision] of [['', 0], [undefined, 0], ['later', 0], ['initial', 0], ['initial', 1], ['', 1]]) {
  const label = period === undefined ? 'missing' : period || 'empty';
  test(`after an unused session expires, check the replacement (${label} period, revision ${initialRevision} → 0)`, async t => {
    const root = { dataset: { previewPeriod: 'initial' }, querySelector: () => ({}) };
    const privacy = connectModifyPrivacy({ root });
    t.after(() => privacy.dispose());
    const time = t.mock.method(performance, 'now', () => 100);
    let starts = 0;
    const h = await harness({ privacy, responses: {
      create: () => json(201, {
        id: 'session-' + ++starts, artifact_id: 'art-1', sse_ticket: 'ticket-' + starts,
        private_state: false, privacy_revision: starts === 1 ? initialRevision : 0,
        preview_period: starts === 1 ? 'initial' : period
      })
    } });
    t.after(() => h.dispose());
    assert.equal(await h.session.prepare(), true);
    const first = initialRevision === 0 ? 0 : diagnosticsTime();
    assert.equal(privacy.diagnosticsSince(initialRevision), first);
    await h.ticks.advance(90_001);
    time.mock.mockImplementation(() => 100_000);
    await h.session.submit(draft('debug'));
    assert.equal(starts, 2);
    const cutoff = period === 'initial' ? first : diagnosticsTime();
    assert.equal(privacy.diagnosticsSince(0), cutoff);
    time.mock.mockImplementation(() => 101_000);
    h.emit({ type: 'jigsmith_privacy', private_state: false, privacy_revision: 0 });
    assert.equal(privacy.diagnosticsSince(0), cutoff, 'an ordinary stream report keeps the cutoff');
  });
}

test('Modify prepares one session and Send claims it instead of starting another', async () => {
  const h = await harness();
  assert.equal(await h.session.prepare(), true);
  assert.equal(await h.session.prepare(), true, 'preparation is coalesced');
  assert.equal(h.api.posts('/api/agent/sessions').length, 1);

  const result = await h.session.submit(draft('Rename the heading to “To read”'));
  assert.equal(result.kind, 'accepted');
  assert.equal(h.api.posts('/api/agent/sessions').length, 1, 'Send claimed the prepared session');
  // time_zone is the browser's, for get_current_time (Exh-yv8y).
  const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
  assert.deepEqual(h.api.promptBodies(), [{ message: 'Rename the heading to “To read”', images: [], snippets: [], time_zone: zone }]);
  assert.equal(h.lastRun().phase, 'working');
  assert.equal(h.lastRun().sessionId, 'session-1');
  h.dispose();
});

test('a second Send waits in the one slot and a third is refused', async () => {
  const h = await harness();
  await h.session.submit(draft('First change'));
  const second = await h.session.submit(draft('Second change'));
  assert.equal(second.kind, 'queued');
  assert.equal(h.api.prompts().length, 1, 'no second prompt while the turn runs');
  assert.equal(h.queueRow.hidden(), false);
  assert.equal(h.queueRow.status(), 'Sends if the current change succeeds.');

  const third = await h.session.submit(draft('Third change'));
  assert.equal(third.kind, 'rejected');
  assert.equal(third.message, 'One change is already waiting. Try again after it’s sent or removed.');
  assert.equal(h.api.prompts().length, 1);
  h.dispose();
});

test('a clean settle advances the queued text-only change once the outcome is handled', async () => {
  const h = await harness();
  const gate = deferred();
  h.setFinishedGate(gate);
  await h.session.submit(draft('First change'));
  await h.session.submit(draft('Second change'));

  h.echo('First change');
  h.emit({ type: 'agent_start' });
  h.emit({ type: 'agent_settled' });
  await h.settle();

  assert.equal(h.finished.length, 1);
  assert.equal(h.finished[0].outcome, 'done');
  assert.equal(h.finished[0].complete, true);
  assert.equal(h.finished[0].startSeq, 7);
  assert.equal(h.finished[0].sessionId, 'session-1', 'the first send started the session, and its result names it for Undo');
  assert.equal(h.finished[0].draftId, 'draft-1');
  assert.match(h.finished[0].anchor, /^modify-message-/);
  assert.equal(h.api.prompts().length, 1, 'auto-admission waits for onFinished');

  gate.resolve();
  await h.settle();
  assert.deepEqual(h.api.promptBodies().map(body => body.message), ['First change', 'Second change']);
  assert.equal(h.queueRow.hidden(), true, 'the slot was consumed');
  h.dispose();
});

test('the echoed prompt is drawn once, as the person wrote it', async () => {
  const h = await harness();
  await h.session.submit(draft('Change the heading'));
  h.echo('Change the heading\n\n(The user selected 1 element in the artifact preview — read it with get_selection.)');
  h.echo('Change the heading\n\n(The user selected 1 element in the artifact preview — read it with get_selection.)');
  await h.settle();
  const bubbles = h.page.byId('messages').children.filter(node => node.classList?.contains('modify-message-user'));
  assert.equal(bubbles.length, 1, 'a replayed echo is not drawn twice');
  assert.equal(bubbles[0].textContent, 'Change the heading');
  h.dispose();
});

// --- holding queued work ---------------------------------------------------

test('a dropped stream holds the queue and reports the run as incomplete', async () => {
  const h = await harness();
  await h.session.submit(draft('First change'));
  await h.session.submit(draft('Second change'));
  h.echo('First change');

  h.stream().fail();
  await h.settle();
  assert.equal(h.queueRow.hidden(), false);
  assert.equal(h.queueRow.status(), 'Lost the connection to the agent. This change won’t send automatically.');
  assert.equal(h.lastRun().phase, 'working', 'a lost connection is not an idle result');

  // The reconnect replays the backlog: this turn has to prove itself again.
  await h.ticks.advance(1000);
  assert.equal(h.streams.sources.length, 2, 'a fresh ticket reconnects the stream');
  h.echo('First change');
  h.emit({ type: 'agent_settled' });
  await h.settle();

  assert.equal(h.finished.length, 1);
  assert.equal(h.finished[0].complete, false);
  assert.equal(h.api.prompts().length, 1, 'nothing is sent automatically after a gap');
  assert.equal(h.queueRow.hidden(), false, 'the queued change is still waiting');
  h.dispose();
});

test('an unmatched prompt makes the turn foreign: no Undo, no automatic send', async () => {
  const h = await harness();
  await h.session.submit(draft('First change'));
  await h.session.submit(draft('Second change'));
  h.echo('Something another tab asked for');
  h.emit({ type: 'agent_settled' });
  await h.settle();

  assert.equal(h.finished.length, 1);
  assert.equal(h.finished[0].complete, false);
  assert.equal(h.finished[0].outcome, 'done');
  assert.equal(h.api.prompts().length, 1);
  h.dispose();
});

test('a failed turn holds queued work for the person', async () => {
  const h = await harness();
  await h.session.submit(draft('First change'));
  await h.session.submit(draft('Second change'));
  h.echo('First change');
  h.emit({ type: 'agent_end', willRetry: false,
    messages: [{ role: 'assistant', stopReason: 'error', errorMessage: 'provider exploded' }] });
  h.emit({ type: 'agent_settled' });
  await h.settle();

  assert.equal(h.finished[0].outcome, 'failed');
  assert.equal(h.queueRow.hidden(), false);
  assert.equal(h.queueRow.status(), 'The previous change may be incomplete. Check the artifact before sending this change.');
  assert.equal(h.api.prompts().length, 1);
  h.dispose();
});

test('a refused admission returns to idle with the draft kept', async () => {
  const h = await harness({ responses: { prompt: () => json(502, { error: 'The agent is not running.' }) } });
  const result = await h.session.submit(draft('First change'));
  assert.equal(result.kind, 'rejected');
  assert.equal(result.message, 'The agent is not running.');
  assert.equal(h.lastRun().phase, 'idle');
  h.dispose();
});

test('a POST whose answer was lost is held, never retried on its own', async () => {
  const h = await harness({ responses: { prompt: () => { throw new Error('network down'); } } });
  const result = await h.session.submit(draft('First change'));
  assert.equal(result.kind, 'held');
  assert.match(result.message, /may not have reached the agent/);
  assert.equal(h.finished[0].outcome, 'unknown');
  assert.equal(h.finished[0].complete, false);
  // The composer kept the draft, so the queue row stays empty: the same request
  // in two places is two things to keep in step.
  assert.equal(h.queueRow.hidden(), true);
  await h.settle();
  assert.equal(h.api.prompts().length, 1, 'an unknown POST is never repeated');
  h.dispose();
});

// --- marks and the admission gate ------------------------------------------

test('a marked request whose frame moved on is held instead of sent', async () => {
  const h = await harness();
  const mark = { id: 'm1', number: 1, generation: 2, versionSeq: 5, gesture: 'arrow',
    rect: { x: 4, y: 8, width: 40, height: 12 }, elements: [], detached: false, note: 'Rename this' };
  const result = await h.session.submit(draft('Rename this', [mark]));
  assert.equal(result.kind, 'held');
  assert.match(result.message, /changed since you marked it/);
  assert.equal(h.api.prompts().length, 0, 'stale marks are never resolved against new code');
  h.dispose();
});

test('an attached connection travels beside the words and cannot send a blank request', async () => {
  const h = await harness();
  const attached = { ...draft('  '), connectionId: 'work-calendar' };
  await h.session.submit(attached);
  assert.equal(h.api.prompts().length, 0);
  const result = await h.session.submit({ ...attached, text: 'Add my meetings' });
  assert.equal(result.kind, 'accepted');
  const body = h.api.promptBodies()[0];
  assert.equal(body.message, 'Add my meetings');
  assert.equal(body.connection_id, 'work-calendar');
  h.dispose();
});

test('the prompt is the words and the bounded snippets, never an instruction of this page’s own', async () => {
  const h = await harness();
  const mark = {
    id: 'm2', number: 2, generation: 1, versionSeq: 7, gesture: 'arrow',
    rect: { x: 1.4, y: 2.6, width: 30, height: 12 },
    elements: [{ selector: '#heading', tag: 'h1', id: 'heading', classes: ['title'],
      text: 'Up next', outerHTML: '<h1 id="heading">Up next</h1>',
      rect: { x: 1, y: 2, width: 30, height: 12 }, coverage: 0.9, detached: false }],
    note: ''
  };
  const result = await h.session.submit(draft('Keep the rest as it is.', [mark]));
  assert.equal(result.kind, 'accepted');
  const body = h.api.promptBodies()[0];
  assert.equal(body.message, 'Keep the rest as it is.',
    'a mark with no note is context, not a line of its own — and not a line of this page’s either');
  assert.doesNotMatch(body.message, /Mark 2:/);
  // The model is still told the marks are numbered and that the edit should be
  // surgical; the server says it in its selection notice, which it strips again
  // on the way back out (Exh-xj41). An instruction composed here would travel as
  // the person’s own words.
  assert.doesNotMatch(body.message, /get_selection|numbered/);
  assert.equal(body.snippets.length, 1);
  const snippet = JSON.parse(body.snippets[0]);
  assert.equal(snippet.mark, 2);
  assert.equal(snippet.gesture, 'arrow');
  assert.deepEqual({ ...snippet.rect }, { x: 1, y: 3, width: 30, height: 12 });
  assert.equal(snippet.elements[0].text, 'Up next');
  assert.equal(snippet.elements[0].selector, '#heading');
  h.dispose();
});

test('a note a mark still carries is listed, and words alone carry nothing else', async () => {
  const h = await harness();
  const noted = { id: 'm4', number: 4, generation: 1, versionSeq: 7, gesture: 'point',
    rect: { x: 1, y: 2, width: 3, height: 4 }, elements: [], detached: false, note: 'Rename this' };
  await h.session.submit(draft('Fix the heading', [noted]));
  assert.equal(h.api.promptBodies()[0].message, [
    'Fix the heading',
    'Mark 4: Rename this'
  ].join('\n'));

  h.dispose();

  const words = await harness();
  await words.session.submit(draft('Make the headings match'));
  assert.equal(words.api.promptBodies()[0].message, 'Make the headings match');
  words.dispose();
});

test('a request with no words is refused until it says what to change', async () => {
  const h = await harness();
  const empty = await h.session.submit(draft('   '));
  assert.equal(empty.kind, 'rejected');
  assert.match(empty.message, /Type a message first/);
  const marked = await h.session.submit(draft('', [{ id: 'm2', number: 2, generation: 1, versionSeq: 7,
    rect: { x: 0, y: 0, width: 1, height: 1 }, elements: [], detached: false, note: '' }]));
  assert.equal(marked.kind, 'rejected', 'marks are context: they are not a request on their own');
  assert.match(marked.message, /Type a message first/);
  const detached = await h.session.submit(draft('Rename it', [{ id: 'm1', number: 1, detached: true, note: '' }]));
  assert.equal(detached.kind, 'rejected');
  assert.match(detached.message, /no longer on screen/);
  assert.equal(h.api.calls.length, 0, 'a refused draft spends nothing');
  h.dispose();
});

test('a request that is sent from the slot gives its marks up; one restored does not', async () => {
  const h = await harness();
  const mark = { id: 'm7', number: 7, generation: 1, versionSeq: 7, gesture: 'point',
    rect: { x: 1, y: 1, width: 4, height: 4 }, elements: [], detached: false, note: 'Rename it' };
  await h.session.submit(draft('First change'));
  const queued = await h.session.submit(draft('Rename it', [mark]));
  assert.equal(queued.kind, 'queued');

  // The queued request keeps its marks in the pen, so the marks gate can still
  // check them against the head when it is finally admitted (design §2).
  h.echo('First change');
  h.emit({ type: 'agent_settled' });
  await h.settle();

  assert.equal(h.api.prompts().length, 2, 'the clean settle sent the queued request');
  assert.equal(h.admitted.length, 1);
  assert.deepEqual(h.admitted[0].marks.map(item => item.id), ['m7'],
    'the pen is told which marks the send carried away');
  h.dispose();
});

// --- one copy of a draft ---------------------------------------------------

test('a request that could not be admitted keeps its draft and fills no queue row', async () => {
  const h = await harness({ responses: { prompt: () => json(502, { error: 'The agent is not running.' }) } });
  const result = await h.session.submit(draft('First change'));

  assert.equal(result.kind, 'rejected');
  assert.equal(h.queueRow.hidden(), true, 'the composer still has the draft; a second copy would fork it');
  h.dispose();
});

// --- questions ------------------------------------------------------------

test('a pending question pauses the run, and the reply goes through the question endpoint', async () => {
  const h = await harness();
  await h.session.submit(draft('Change the heading'));
  h.echo('Change the heading');

  h.questionCards.set('agent-interaction-q1', { querySelector: selector => selector === 'form' || selector === 'legend' ? {} : null });
  h.emit({ type: 'jigsmith_interaction', kind: 'questions', blocking: true, requestId: 'q1', pending: true });
  await h.settle();
  assert.equal(h.lastRun().phase, 'asking');
  assert.deepEqual([...h.lastRun().pending], ['q1']);
  assert.equal(h.ready.length, 1);
  assert.deepEqual({ ...h.ready[0] }, { sessionId: 'session-1', requestId: 'q1',
    focusTarget: '#agent-interaction-q1 legend' });

  // agent-questions-controller.js owns the answer endpoint: it answers the event with a
  // promise for its own POST.
  const asked = [];
  h.page.document.addEventListener('jigsmith:question-message', event => {
    asked.push(event.detail);
    event.detail.response = Promise.resolve(true);
  });
  const reply = await h.session.submit(draft('Use “To read”'));
  assert.equal(reply.kind, 'accepted');
  assert.equal(asked.length, 1);
  assert.equal(asked[0].sessionId, 'session-1');
  assert.equal(asked[0].requestId, 'q1');
  assert.equal(asked[0].message, 'Use “To read”');
  assert.deepEqual([...asked[0].images], []);
  assert.deepEqual([...asked[0].snippets], [], 'a question reply carries no selection');
  assert.equal(h.api.prompts().length, 1, 'a question reply is not a second prompt');

  h.emit({ type: 'jigsmith_interaction', kind: 'questions', blocking: true, requestId: 'q1', pending: false });
  await h.settle();
  assert.equal(h.lastRun().phase, 'working');
  h.dispose();
});

test('a resolved question returns the run to work even before its event arrives', async () => {
  const h = await harness();
  await h.session.submit(draft('Change the heading'));
  h.questionCards.set('agent-interaction-q1', { querySelector: () => ({}) });
  h.emit({ type: 'jigsmith_interaction', kind: 'questions', blocking: true, requestId: 'q1', pending: true });
  await h.settle();
  assert.equal(h.lastRun().phase, 'asking');
  await h.page.document.dispatchEvent({ type: 'jigsmith:interaction-resolved',
    detail: { sessionId: 'session-1', requestId: 'q1' } });
  await h.settle();
  assert.equal(h.lastRun().phase, 'working');
  h.dispose();
});

// A question is answered, not queued behind. A request that carries marks must
// not become the answer: answering it would send the words and silently drop
// the marks the person pointed at, so it is held instead.
test('a marked request waits while the agent is asking rather than answering for it', async () => {
  const h = await harness();
  await h.session.submit(draft('Change the heading'));
  h.echo('Change the heading');
  h.questionCards.set('agent-interaction-q1', { querySelector: () => ({}) });
  h.emit({ type: 'jigsmith_interaction', kind: 'questions', blocking: true, requestId: 'q1', pending: true });
  await h.settle();

  const asked = [];
  h.page.document.addEventListener('jigsmith:question-message', event => {
    asked.push(event.detail);
    event.detail.response = Promise.resolve(true);
  });
  const mark = { id: 'm1', number: 1, generation: 1, versionSeq: 7, gesture: 'arrow',
    rect: { x: 0, y: 0, width: 10, height: 10 }, elements: [], detached: false, note: 'Rename this' };
  const marked = await h.session.submit(draft('Rename this', [mark]));

  const attached = await h.session.submit({ ...draft('Show the meetings'), connectionId: 'calendar' });
  assert.equal(attached.kind, 'held');
  assert.equal(marked.kind, 'held');
  assert.match(marked.message, /waiting for your answer/);
  assert.equal(asked.length, 0, 'the question is not answered with a change request');
  assert.equal(h.api.prompts().length, 1, 'and nothing else is sent');
  assert.equal(h.lastRun().phase, 'asking', 'the question is still the agent’s question');

  // Words alone are still the answer they look like.
  const answer = await h.session.submit(draft('Use “To read”'));
  assert.equal(answer.kind, 'accepted');
  assert.equal(asked.length, 1);
  h.dispose();
});


test('an attached change waits while a question is pending instead of answering it', async () => {
  const h = await harness();
  await h.session.submit(draft('Change the heading'));
  h.echo('Change the heading');
  h.questionCards.set('agent-interaction-q1', { querySelector: () => ({}) });
  h.emit({ type: 'jigsmith_interaction', kind: 'questions', blocking: true, requestId: 'q1', pending: true });
  await h.settle();

  const asked = [];
  h.page.document.addEventListener('jigsmith:question-message', event => {
    asked.push(event.detail);
    event.detail.response = Promise.resolve(true);
  });
  const attached = await h.session.submit({
    ...draft('Show this screenshot'), id: 'attached-question', attachmentRevision: 0,
    attachments: [{ id: 'att-1', name: 'shot.png', mime_type: 'image/png', size: 10 }]
  });
  assert.equal(attached.kind, 'held');
  assert.match(attached.message, /waiting for your answer/);
  assert.equal(asked.length, 0, 'an attached change is not sent as the question answer');
  assert.equal(h.api.prompts().length, 1, 'and nothing else is sent');

  const answer = await h.session.submit(draft('Use the first option'));
  assert.equal(answer.kind, 'accepted');
  assert.equal(asked.length, 1);
  assert.equal(h.api.prompts().length, 1);
  h.dispose();
});

// --- the run's own controls ------------------------------------------------

// Stop, and the queue's two review actions, are rendered hidden by the markup and
// nothing else un-hides them, so these assert `hidden` on the controls themselves
// rather than clicking a button the person could never see.
test('Stop is visible while a turn is in flight and hidden once it settles', async () => {
  const h = await harness();
  assert.equal(h.stopHidden(), true, 'nothing to stop before the first send');

  await h.session.submit(draft('First change'));
  assert.equal(h.stopHidden(), false, 'a running turn can be stopped');

  h.echo('First change');
  h.emit({ type: 'agent_settled' });
  await h.settle();
  assert.equal(h.stopHidden(), true, 'and the settled turn cannot');
  h.dispose();
});

test('a waiting request shows its own words, and held offers its two review actions', async () => {
  const h = await harness();
  await h.session.submit(draft('First change'));
  assert.equal(h.queueRow.hidden(), true, 'nothing waits yet');

  await h.session.submit(draft('Rename the heading to “To read”'));
  assert.equal(h.queueRow.hidden(), false);
  assert.equal(h.queueRow.prompt(), 'Rename the heading to “To read”', 'the row says what is waiting');
  assert.equal(h.queueRow.restoreHidden(), true, 'a queued request is still going to send itself');
  assert.equal(h.queueRow.sendHidden(), true);

  h.echo('First change');
  h.emit({ type: 'agent_end', willRetry: false,
    messages: [{ role: 'assistant', stopReason: 'error', errorMessage: 'provider exploded' }] });
  h.emit({ type: 'agent_settled' });
  await h.settle();

  assert.equal(h.queueRow.hidden(), false, 'a held request stays where the person can act on it');
  assert.equal(h.queueRow.prompt(), 'Rename the heading to “To read”');
  assert.equal(h.queueRow.restoreHidden(), false, 'held work can go back to the composer…');
  assert.equal(h.queueRow.sendHidden(), false, '…or be sent after review');
  assert.equal(h.queueRow.status(), 'The previous change may be incomplete. Check the artifact before sending this change.');
  h.dispose();
});

// --- Stop and the slot's own actions ---------------------------------------

test('Stop aborts the turn, waits for the settle and reports a stopped run', async () => {
  const h = await harness();
  await h.session.submit(draft('First change'));
  await h.session.submit(draft('Second change'));
  h.echo('First change');

  await h.page.byId('modify-stop').click();
  await h.settle();
  assert.equal(h.api.posts('/abort').length, 1);
  assert.match(h.queueRow.status(), /stopped this change/);
  assert.equal(h.lastRun().phase, 'working', 'Stop waits for the settle');
  assert.equal(h.queueRow.sendHidden(), true, 'held, but Send waits for the turn still in flight');

  h.emit({ type: 'agent_settled' });
  await h.settle();
  assert.equal(h.finished[0].outcome, 'stopped');
  assert.equal(h.queueRow.hidden(), false);
  assert.equal(h.queueRow.sendHidden(), false, 'once it settles, the held request can be sent');
  assert.equal(h.api.prompts().length, 1);
  h.dispose();
});

test('a draft in the message box keeps the queued change available for another restore attempt', async () => {
  const h = await harness({ restore: () => false });
  await h.session.submit(draft('First change'));
  await h.session.submit(draft('Second change'));
  h.echo('First change');
  h.emit({ type: 'agent_end', willRetry: false,
    messages: [{ role: 'assistant', stopReason: 'error', errorMessage: 'provider unavailable' }] });
  h.emit({ type: 'agent_settled' });
  await h.settle();

  await h.queueRow.restore();
  assert.equal(h.queueRow.status(), 'Copy any text you want to keep. Clear the message box and remove any attached app, then try again.');
  assert.equal(h.queueRow.prompt(), 'Second change');
  assert.equal(h.queueRow.restoreHidden(), false);
  assert.equal(h.api.prompts().length, 1);
  h.dispose();
});

test('a held queued request can be restored to the composer or removed', async () => {
  const h = await harness();
  await h.session.submit(draft('First change'));
  await h.session.submit(draft('Second change'));
  h.echo('First change');
  // A failure holds the request that was waiting behind it, which is when its
  // own two actions become live.
  h.emit({ type: 'agent_end', willRetry: false,
    messages: [{ role: 'assistant', stopReason: 'error', errorMessage: 'provider exploded' }] });
  h.emit({ type: 'agent_settled' });
  await h.settle();
  assert.equal(h.queueRow.restoreHidden(), false);
  assert.equal(h.queueRow.sendHidden(), false);

  await h.queueRow.restore();
  await h.settle();
  assert.equal(h.restored.length, 1);
  assert.equal(h.restored[0].text, 'Second change');
  assert.equal(h.queueRow.hidden(), true, 'restoring clears the slot');
  assert.deepEqual(h.admitted, [], 'restoring gives the marks back, it does not send them');

  await h.session.submit(draft('Third change'));
  await h.session.submit(draft('Fourth change'));
  assert.equal(h.queueRow.hidden(), false, 'the next request takes the empty slot');
  await h.queueRow.remove();
  await h.settle();
  assert.equal(h.queueRow.hidden(), true, 'removing clears the slot');
  assert.equal(h.restored.length, 1, 'removing does not restore a draft');
  assert.deepEqual(h.admitted.map(item => item.text), ['Fourth change'],
    'a removed request gives up its marks like a sent one');
  h.dispose();
});

test('the transcript draws the server’s Markdown and every tool step as one quiet row', async () => {
  const h = await harness();
  await h.session.submit(draft('Change the heading'));
  h.echo('Change the heading');
  h.emit({ type: 'message_update', assistantMessageEvent: { type: 'text_delta', delta: 'Editing' },
    jigsmithMessageHTML: '<div><p>Editing</p></div>' });
  assert.equal(h.swaps.length, 1);
  assert.equal(h.swaps[0].text, '<div><p>Editing</p></div>');
  assert.equal(h.swaps[0].swap, 'innerHTML settle:0');

  h.emit({ type: 'tool_execution_start', toolCallId: 'call-1', toolName: 'get_selection', args: {} });
  h.emit({ type: 'tool_execution_start', toolCallId: 'call-1', toolName: 'get_selection', args: {} });
  h.emit({ type: 'tool_execution_end', toolCallId: 'call-1', isError: false });
  const rows = h.page.byId('messages').children.filter(node => node.classList?.contains('modify-message-tool'));
  assert.equal(rows.length, 1, 'a replayed tool call is one row');
  assert.equal(rows[0].textContent, 'Reading selection');
  assert.equal(rows[0].classList.contains('is-done'), true);

  h.emit({ type: 'tool_execution_start', toolCallId: 'call-2', toolName: 'ask_user', args: {} });
  assert.equal(h.page.byId('messages').children.length, 3, 'the question card is not a tool row');
  h.dispose();
});

test('the agent page is offered only when the agent has no key to start with', async () => {
  const h = await harness({ responses: { create: () => json(412, { error: 'Add an API key to use the agent.' }) } });
  assert.equal(h.page.byId('modify-workspace').hidden, true, 'the conversation is this panel, not a second page');
  await h.session.submit(draft('Change the heading'));
  assert.equal(h.page.byId('modify-workspace').hidden, false, 'a missing key is set up on the agent page');
  h.dispose();
});

test('closing the page releases the session and stops reconnecting', async () => {
  const h = await harness();
  await h.session.prepare();
  await h.page.dispatchOnWindow('pagehide');
  assert.equal(h.api.calls.filter(call => call.method === 'DELETE').length, 1);
  h.dispose();
});

// --- private saved data (Exh-uf6a) ------------------------------------------

test('an unavailable preview is not shown as a successful check', async () => {
  const h = await harness();
  await h.session.submit(draft('check my preview'));
  h.echo('check my preview');
  h.emit({ type: 'tool_execution_start', toolCallId: 'read', toolName: 'get_diagnostics', args: {} });
  h.emit({ type: 'tool_execution_end', toolCallId: 'read', isError: false,
    result: { details: { jigsmith: 'diagnostics_unavailable' } } });
  assert.equal(h.messages().at(-1).textContent, 'Couldn’t reach the live preview');
  assert.equal(h.messages().at(-1).classList.contains('is-done'), false);
  h.dispose();
});

test('a repeated tool ID belongs to the new turn, including a Private refusal', async () => {
  const h = await harness();
  const start = { type: 'tool_execution_start', toolCallId: 'read', toolName: 'get_diagnostics', args: {} };
  for (const outcome of ['diagnostics_read', 'diagnostics_unavailable', 'state_private']) {
    await h.session.submit(draft(outcome));
    h.emit({ type: 'agent_start' });
    h.echo(outcome);
    h.emit(start);
    h.emit(start); // replayed within this turn
    h.emit({ ...start, type: 'tool_execution_end', isError: outcome === 'state_private',
      result: { details: { jigsmith: outcome } } });
    h.emit({ type: 'agent_settled', ok: true });
  }
  const rows = h.messages().filter(row => row.classList.contains('modify-message-tool'));
  assert.equal(rows.length, 3);
  assert.ok(rows[0].classList.contains('is-done'));
  assert.equal(rows[1].textContent, 'Couldn’t reach the live preview');
  assert.ok(rows[2].classList.contains('is-failed'));
  assert.ok(h.messages().some(row => row.textContent.includes('Private mode kept the agent from reading preview errors')));
  h.dispose();
});

test('only the page with a matching active turn answers a preview query, with privacy checked again after reading', async () => {
  const pending = deferred();
  const privacy = privacyStub(false);
  privacy.diagnosticsSince = at => !privacy.enabled && at === 0 ? 123 : null;
  const reads = [];
  const response = { channel: 'viewer', preview: { version: 7, events: [] } };
  const h = await harness({ privacy, readDiagnostics(since) {
    reads.push(since);
    return reads.length === 1 ? response : pending.promise;
  }, responses: {
    create: () => json(201, { id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1',
      stream_id: 'stream-1', private_state: false, privacy_revision: 0 })
  } });
  const request = id => h.emit({ type: 'jigsmith_diagnostics_requested', request_id: id, privacy_revision: 0 });
  await h.session.submit(draft('debug'));
  request('early');
  assert.deepEqual(reads, []);
  h.echo('debug');
  request('active');
  await h.settle();
  assert.deepEqual(h.api.bodies('/diagnostics'), [{ request_id: 'active', preview: response.preview }]);
  assert.equal(h.api.posts('/diagnostics')[0].query, 'stream_id=stream-1');
  assert.equal(h.api.promptBodies()[0].preview, undefined);
  request('pending');
  await h.settle();
  h.emit({ type: 'jigsmith_privacy', private_state: true, privacy_revision: 1 });
  pending.resolve(response);
  request('private');
  await h.settle();
  h.emit({ type: 'agent_settled', ok: true });
  privacy.enabled = false;
  request('late');
  await h.settle();
  assert.deepEqual(reads, [123, 123]);
  assert.equal(h.api.posts('/diagnostics').length, 1);
  h.dispose();
});

test('a tab whose identical prompt was refused does not send its own preview', async () => {
  const privacy = privacyStub(false);
  privacy.diagnosticsSince = () => 0;
  const admission = deferred();
  let reads = 0;
  const h = await harness({ privacy, readDiagnostics() { reads++; }, responses: {
    create: () => json(201, { id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1',
      stream_id: 'stream-1', private_state: false, privacy_revision: 0 }),
    prompt: () => admission.promise
  } });
  const send = h.session.submit(draft('same prompt'));
  await h.settle();
  h.echo('same prompt');
  h.emit({ type: 'jigsmith_diagnostics_requested', request_id: 'other-tab', privacy_revision: 0 });
  await h.settle();
  admission.resolve(json(409));
  await send;
  await h.settle();
  assert.equal(reads, 0);
  h.dispose();
});

// What modify-privacy.js gives the session: what the person means a message
// to run under, and the two ways it hears what the server holds the
// conversation to.
function privacyStub(intended) {
  const calls = [];
  const stub = {
    calls, intended, enabled: undefined, doubted: false,
    show(value, at) { return !stub.doubted && (stub.settle(value, at), true); },
    settle(value, at) { calls.push(['show', value, at]); stub.enabled = value; stub.doubted = false; },
    adopt(value, at) { calls.push(['adopt', value, at]); stub.doubted = false; },
    hold() { calls.push(['hold']); },
    release() { calls.push(['release']); },
    doubt() { calls.push(['doubt']); stub.doubted = true; }
  };
  return stub;
}

const privacyPuts = h => h.api.calls.filter(call => call.method === 'PUT' && call.path.endsWith('/privacy'));
const notices = h => h.messages().filter(node => node.classList?.contains('modify-message-notice')).map(node => node.textContent);

test('a press with no conversation starts one and changes that, and prompts cannot change the choice', async () => {
  const privacy = privacyStub();
  const h = await harness({ privacy, responses: {
    create: () => json(201, { id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', private_state: false, privacy_revision: 0 }),
    privacy: call => json(200, { private_state: JSON.parse(call.body).private_state, privacy_revision: 1 })
  } });
  h.page.window.location.href = 'https://app.test/artifacts/art-1?modify=1';
  await h.session.setPrivate(true);
  assert.deepEqual(privacyPuts(h).map(call => [call.path, JSON.parse(call.body)]),
    [['/api/agent/sessions/session-1/privacy', { private_state: true }]]);
  assert.deepEqual(privacy.calls, [['show', false, 0], ['show', true, 1]], 'the toggle shows what the server reports');
  assert.equal(new URL(h.page.window.location.href).searchParams.get('saved_session'), 'session-1',
    'a conversation holding a choice is named by the address, so a reload comes back to it rather than closing it');

  await h.session.submit(draft('Tidy the layout'));
  assert.equal(h.api.calls.filter(call => call.method === 'POST' && call.path === '/api/agent/sessions').length, 1,
    'the send continues the conversation the press started');
  assert.equal('private_state' in h.api.promptBodies()[0], false);
  h.dispose();
});

test('a press and a send made together share one startup', async () => {
  const privacy = privacyStub();
  const h = await harness({ privacy, responses: {
    privacy: call => json(200, { private_state: JSON.parse(call.body).private_state, privacy_revision: 1 })
  } });
  const changing = h.session.setPrivate(true);
  const sending = h.session.submit(draft('Tidy the layout'));
  await changing;
  await sending;
  assert.equal(h.api.calls.filter(call => call.method === 'POST' && call.path === '/api/agent/sessions').length, 1);
  assert.ok(!privacy.calls.some(([kind]) => kind === 'adopt'),
    'the conversation the press started is the one it was for, so the press is not forgotten');
  h.dispose();
});

test('moving to another conversation forgets a lock change made for the last one', async () => {
  const privacy = privacyStub();
  const answer = deferred();
  const h = await harness({ privacy, responses: { privacy: () => answer.promise } });
  await h.session.submit(draft('Tidy the layout'));
  h.echo('Tidy the layout');
  h.emit({ type: 'agent_settled', ok: true });
  await h.settle();
  h.session.setPrivate(true);
  await h.settle();

  h.api.set('create', () => json(201, { id: 'session-2', artifact_id: 'art-1', sse_ticket: 'ticket-2',
    private_state: false, privacy_revision: 0 }));
  assert.equal((await h.session.resume({ conversationId: 'kept-1' })).kind, 'continued');
  assert.deepEqual(privacy.calls.at(-1), ['adopt', false, 0]);
  assert.equal((await h.session.submit(draft('Summarize my entries'))).kind, 'accepted',
    'its first message does not wait for a change meant for another conversation');
  answer.resolve(json(200, { private_state: true, privacy_revision: 1 }));
  await h.settle();
  assert.deepEqual(privacy.calls.at(-1), ['adopt', false, 0], 'nor does that change’s answer reach the toggle');
  h.dispose();
});

test('a prompt sent while a lock change is on its way waits for it, so its turn is held to it', async () => {
  const privacy = privacyStub();
  const answer = deferred();
  const h = await harness({ privacy, responses: { privacy: () => answer.promise } });
  await h.session.submit(draft('Tidy the layout'));
  h.echo('Tidy the layout');
  h.emit({ type: 'agent_settled', ok: true });
  await h.settle();

  const changing = h.session.setPrivate(true);
  await h.settle();
  const sending = h.session.submit(draft('Summarize my entries'));
  await h.settle();
  const order = () => h.api.calls.filter(call => call.path.endsWith('/prompt') || call.path.endsWith('/privacy')).map(call => call.method);
  assert.deepEqual(order(), ['POST', 'PUT'], 'the second prompt has not left');
  answer.resolve(json(200, { private_state: true, privacy_revision: 1 }));
  await changing;
  await sending;
  assert.deepEqual(order(), ['POST', 'PUT', 'POST']);
  h.dispose();
});

test('a change that gets no answer asks what holds, and says it is unknown only when that fails too', async () => {
  const privacy = privacyStub();
  const lost = () => Promise.reject(new TypeError('network'));
  const h = await harness({ privacy, responses: { privacy: lost,
    create: () => json(201, { id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1' }) } });
  await h.session.submit(draft('Tidy the layout'));

  h.api.set('privacyReport', () => json(200, { private_state: true, privacy_revision: 2 }));
  await h.session.setPrivate(true);
  assert.deepEqual(privacy.calls.at(-1), ['show', true, 2], 'it landed after all');
  assert.equal(h.api.calls.filter(call => call.method === 'GET' && call.path.endsWith('/privacy'))[0].query,
    'stream_id=stream-1', 'asked of the same process');

  h.api.set('privacyReport', () => json(200, { private_state: true, privacy_revision: 2 }));
  await h.session.setPrivate(false);
  h.api.set('privacyReport', lost);
  await h.session.setPrivate(false);
  assert.deepEqual(notices(h), [
    'Private mode couldn’t be turned off. The Private button shows what the agent can use. Try again.',
    'Jigsmith couldn’t confirm whether private mode changed, so the agent may be able to use saved data. Press Private to turn it on.'
  ]);

  assert.deepEqual(privacy.calls.at(-1), ['doubt'], 'and the page stops claiming either setting');

  // A proxy's 504 may come after the change was made: unknown, not refused.
  h.api.set('privacy', () => json(504));
  h.api.set('privacyReport', () => json(200, { private_state: false, privacy_revision: 3 }));
  await h.session.setPrivate(false);
  assert.deepEqual(privacy.calls.at(-1), ['show', false, 3]);
  assert.equal(notices(h).length, 2, 'it landed, so nothing more is said');
  h.dispose();
});

test('in doubt, a late report asks the server again, and a refused retry is said', async () => {
  const privacy = privacyStub();
  const lost = () => Promise.reject(new TypeError('network'));
  const h = await harness({ privacy, responses: { privacy: lost, privacyReport: lost,
    create: () => json(201, { id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1',
      private_state: true, privacy_revision: 1 }) } });
  await h.session.submit(draft('Tidy the layout'));
  await h.session.setPrivate(false);
  assert.equal(privacy.doubted, true);

  h.api.set('privacy', () => json(403));
  await h.session.setPrivate(true);
  assert.equal(notices(h).length, 2, 'the retry is not silent');
  assert.match(notices(h).at(-1), /^Jigsmith couldn’t confirm whether private mode changed/);
  assert.equal(privacy.doubted, true, 'a refusal says nothing about the earlier change');

  // The report left before the change landed; asked now, the server says off.
  h.api.set('privacyReport', () => json(200, { private_state: false, privacy_revision: 2 }));
  h.emit({ type: 'jigsmith_privacy', private_state: true, privacy_revision: 1 });
  await h.settle();
  assert.deepEqual(privacy.calls.at(-1), ['show', false, 2]);
  assert.ok(!privacy.calls.slice(privacy.calls.findIndex(([name]) => name === 'doubt'))
    .some(([name, value]) => name === 'show' && value === true), 'the old report was never shown');
  h.dispose();
});

test('leaving the page gives up an attachment that never answers, so a return is not held by it', async () => {
  const privacy = privacyStub();
  const h = await harness({ privacy });
  h.api.set('ticket', call => new Promise((_, reject) =>
    call.signal.addEventListener('abort', () => reject(new Error('aborted')))));
  const attaching = h.session.attachExisting('session-9');
  await h.settle();
  await h.page.dispatchOnWindow('pagehide', { persisted: true });
  assert.equal((await attaching).cancelled, true);
  assert.deepEqual(privacy.calls, [['hold'], ['release']]);
  h.dispose();
});

test('a privacy change still on its way when the page closes leaves no timer behind', async () => {
  const privacy = privacyStub();
  const h = await harness({ privacy, responses: { privacy: () => new Promise(() => {}) } });
  await h.session.submit(draft('Tidy the layout'));
  const before = h.ticks.pending();
  h.session.setPrivate(true);
  await h.settle();
  assert.equal(h.ticks.pending(), before + 1, 'the change is timed');
  h.dispose();
  assert.equal(h.ticks.pending(), before);
});

test('a conversation the native app now runs is no longer this page’s, and it stops reconnecting', async () => {
  const h = await harness();
  await h.session.submit(draft('Tidy the layout'));
  h.echo('Tidy the layout');
  h.emit({ type: 'agent_settled', ok: true });
  await h.settle();
  h.api.set('ticket', () => json(409, { error: 'This conversation is active on another device.' }));
  h.stream().fail();
  await h.ticks.advance(1000);
  await h.settle();
  const asked = h.api.tickets().length;
  assert.equal(h.lastRun().sessionId, null);
  assert.ok(h.messages().some(node => node.textContent === 'This agent session ended. Your next message starts a new one.'));
  await h.ticks.advance(60000);
  await h.settle();
  assert.equal(h.api.tickets().length, asked, 'no more reconnects');
  h.dispose();
});

test('a press keeps its conversation from the moment it is asked for, whatever becomes of the answer', async () => {
  const privacy = privacyStub();
  const answer = deferred();
  const h = await harness({ privacy, responses: {
    create: () => json(201, { id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1',
      private_state: false, privacy_revision: 0 }),
    privacy: () => answer.promise,
    privacyReport: () => json(504)
  } });
  h.page.window.location.href = 'https://app.test/artifacts/art-1?modify=1';
  const changing = h.session.setPrivate(true);
  await h.settle();
  assert.equal(new URL(h.page.window.location.href).searchParams.get('saved_session'), 'session-1',
    'the change may land before its answer comes back, so a reload comes back to the conversation');

  h.emit({ type: 'jigsmith_privacy', private_state: true, privacy_revision: 1 });
  answer.resolve(json(504));
  await changing;
  assert.deepEqual(notices(h), [], 'the stream confirmed the change, so nothing is said though both requests failed');
  assert.equal(new URL(h.page.window.location.href).searchParams.get('saved_session'), 'session-1');
  await h.page.dispatchOnWindow('pagehide', { persisted: false });
  assert.deepEqual(h.api.deletes(), [], 'leaving does not close the conversation, and the choice with it');
  h.dispose();
});

test('a prepared conversation shows what it will be held to before anything is sent', async () => {
  const privacy = privacyStub();
  const h = await harness({ privacy, responses: {
    create: () => json(201, { id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', private_state: false, privacy_revision: 0 })
  } });
  assert.equal(await h.session.prepare(), true);
  assert.deepEqual(privacy.calls, [['show', false, 0]], 'a default changed since the page was drawn reaches the toggle');
  h.dispose();
});

test('a privacy change that does not land leaves the toggle as it was and says so', async () => {
  const privacy = privacyStub();
  const h = await harness({ privacy, responses: { privacy: () => json(404) } });
  await h.session.submit(draft('Tidy the layout'));
  await h.session.setPrivate(true);
  await h.session.setPrivate(false);
  assert.deepEqual(notices(h), [
    'Private mode couldn’t be turned on. The Private button shows what the agent can use. Try again.',
    'Private mode couldn’t be turned off. The Private button shows what the agent can use. Try again.'
  ]);
  assert.deepEqual(privacy.calls.filter(([kind]) => kind === 'show'), [['show', undefined, undefined]],
    'nothing unconfirmed is shown: only what the conversation reported when it started');
  h.dispose();
});

test('a watching page follows the conversation’s privacy, may protect it, and lets go when it ends', async () => {
  const privacy = privacyStub();
  const h = await harness({ privacy, responses: {
    privacy: call => json(200, { private_state: JSON.parse(call.body).private_state, privacy_revision: 5 })
  } });
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket-live', private_state: true, privacy_revision: 3 }));
  await h.session.attachExisting('session-9');
  assert.deepEqual(privacy.calls, [['hold'], ['adopt', true, 3], ['release']],
    'the toggle claims nothing until it hears what that conversation is held to');

  h.emit({ type: 'jigsmith_privacy', private_state: false, privacy_revision: 4 });
  assert.deepEqual(privacy.calls.at(-1), ['show', false, 4], 'a change from another tab reaches this one');

  await h.session.setPrivate(true);
  assert.deepEqual(privacyPuts(h).map(call => call.path), ['/api/agent/sessions/session-9/privacy'],
    'privacy only ever protects, so any page watching may change it');
  assert.deepEqual(privacy.calls.at(-1), ['show', true, 5]);

  h.emit({ type: 'jigsmith_session_closed' });
  await h.settle();
  assert.deepEqual(privacy.calls.at(-1), ['adopt', undefined, undefined], 'no conversation: the artifact’s default again');
  h.dispose();
});

test('a send whose startup began first still waits for a press made meanwhile', async () => {
  const privacy = privacyStub();
  const started = deferred();
  const h = await harness({ privacy, responses: {
    create: () => started.promise,
    privacy: call => json(200, { private_state: JSON.parse(call.body).private_state, privacy_revision: 1 })
  } });
  const sending = h.session.submit(draft('Summarize my entries'));
  await h.settle();
  const changing = h.session.setPrivate(true);
  started.resolve(json(201, { id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1',
    private_state: false, privacy_revision: 0 }));
  await changing;
  await sending;
  const order = h.api.calls.filter(call => call.path.endsWith('/prompt') || call.path.endsWith('/privacy'));
  assert.deepEqual(order.map(call => call.method), ['PUT', 'POST'], 'the press lands before the prompt leaves');
  assert.equal(new URLSearchParams(order[0].query).get('stream_id'), 'stream-1', 'the change names the process it is for');
  h.dispose();
});

test('a prompt names what the toggle meant, and one the server refuses for it is kept', async () => {
  const privacy = privacyStub(true);
  const h = await harness({ privacy, responses: {
    prompt: () => json(409, { code: 'privacy_changed', error: 'Private mode changed.', private_state: false, privacy_revision: 3 })
  } });
  const result = await h.session.submit(draft('Summarize my entries'));
  assert.equal(h.api.promptBodies()[0].expect_private_state, true, 'sent meaning private');
  assert.equal(result.kind, 'rejected');
  assert.equal(result.message,
    'This message wasn’t sent, because private mode changed or didn’t switch as shown when you sent it. Check the Private button and send it again.');
  assert.deepEqual(privacy.calls.at(-1), ['show', false, 3], 'the toggle shows what the conversation is held to');
  assert.equal(h.lastRun().phase, 'idle');
  h.dispose();
});

test('a queued request keeps what the toggle meant when it was sent', async () => {
  const privacy = privacyStub(false);
  const h = await harness({ privacy });
  await h.session.submit(draft('Tidy the layout'));
  privacy.intended = true;
  assert.equal((await h.session.submit(draft('Summarize my entries'))).kind, 'queued');
  privacy.intended = false;
  h.echo('Tidy the layout');
  h.emit({ type: 'agent_settled', ok: true });
  await h.settle();
  assert.deepEqual(h.api.promptBodies().map(body => body.expect_private_state), [false, true]);
  h.dispose();
});

test('Stop pressed while the conversation starts, or while a lock change settles, keeps the request', async () => {
  const privacy = privacyStub();
  const started = deferred();
  const answer = deferred();
  const h = await harness({ privacy, responses: { create: () => started.promise, privacy: () => answer.promise } });
  const starting = h.session.submit(draft('Tidy the layout'));
  await h.settle();
  await h.page.byId('modify-stop').click();
  started.resolve(json(201, { id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1' }));
  const first = await starting;
  assert.equal(first.kind, 'rejected');
  assert.equal(first.message, 'You stopped this change.');
  assert.equal(h.api.prompts().length, 0, 'nothing left');
  assert.equal(h.api.posts('/abort').length, 0, 'and there was nothing to abort');

  const changing = h.session.setPrivate(true);
  const waiting = h.session.submit(draft('Summarize my entries'));
  await h.settle();
  await h.page.byId('modify-stop').click();
  await h.settle();
  answer.resolve(json(200, { private_state: true, privacy_revision: 1 }));
  await changing;
  const second = await waiting;
  assert.equal(second.message, 'You stopped this change.');
  assert.equal(h.api.prompts().length, 0);
  h.dispose();
});

test('the line that opens a stream says what the conversation is held to', async () => {
  const privacy = privacyStub();
  const h = await harness({ privacy });
  await h.session.submit(draft('Tidy the layout'));
  h.emit({ type: 'jigsmith_privacy', private_state: true, privacy_revision: 2 });
  assert.deepEqual(privacy.calls.at(-1), ['show', true, 2]);
  h.stream().deliver({ type: 'jigsmith_privacy', private_state: false, privacy_revision: 3 }, { id: 4 });
  assert.deepEqual(privacy.calls.at(-1), ['show', false, 3], 'and a change on the stream, which has an id');
  h.dispose();
});

test('a private refusal reads as the person’s choice, never as the model’s instruction', async () => {
  const h = await harness();
  await h.session.submit(draft('Summarize my entries'));
  h.echo('Summarize my entries');
  h.emit({ type: 'tool_execution_start', toolCallId: 'call-1', toolName: 'get_state', args: {} });
  h.emit({ type: 'tool_execution_end', toolCallId: 'call-1', isError: true, result: {
    content: [{ type: 'text', text: 'The owner keeps this artifact’s saved data private from agents. Do not retry.' }],
    details: { jigsmith: 'state_private' }
  } });
  const kinds = h.messages().map(node => ['tool', 'notice', 'error'].find(kind => node.classList?.contains('modify-message-' + kind)));
  assert.deepEqual(kinds.filter(Boolean), ['tool', 'notice']);
  assert.equal(h.messages().at(-1).textContent, 'Blocked: the agent tried to use saved data while it’s private.');
  assert.ok(!h.messages().some(node => /Do not retry/.test(node.textContent || '')));
  h.dispose();
});

// --- watching a conversation another tab is running (Exh-xj41) -------------

// attachExisting is the Activity live link: the detail page has already
// validated the session against this owner and artifact, so all that is left is
// a ticket. No session is created, nothing is prompted, nothing is deleted.
test('attaching to a live conversation spends one ticket and creates nothing', async () => {
  const h = await harness();
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket-live' }));

  assert.deepEqual({ ...await h.session.attachExisting('session-9') }, { kind: 'attached' });

  assert.deepEqual(h.api.tickets().map(call => call.path), ['/api/agent/sessions/session-9/ticket']);
  assert.deepEqual(h.api.creates(), [], 'a live attach never starts a session');
  assert.equal(h.stream().path, '/api/agent/sessions/session-9/events');
  assert.equal(h.stream().ticket, 'ticket-live');
  assert.equal(h.lastRun().observing, true);
  assert.equal(h.lastRun().sessionId, 'session-9');

  // The retained backlog is the transcript: replaying it is how this tab shows
  // a run that began before it arrived.
  h.echo('An earlier request', 5);
  h.emit({ type: 'agent_start' });
  await h.settle();
  assert.equal(h.lastRun().phase, 'working', 'a replayed start says the run is still going');
  h.emit({ type: 'agent_settled' });
  await h.settle();

  const bubbles = h.messages().filter(node => node.classList?.contains('modify-message-user'));
  assert.equal(bubbles.length, 1);
  assert.equal(bubbles[0].textContent, 'An earlier request');
  assert.equal(h.lastRun().phase, 'idle');

  // Read-only: no prompt, no queue, no Stop.
  const refused = await h.session.submit(draft('Change it'));
  assert.equal(refused.kind, 'rejected');
  assert.equal(h.api.prompts().length, 0);
  assert.equal(h.queueRow.hidden(), true, 'a watched run has no queue of its own');
  assert.equal(h.stopHidden(), true, 'Stop belongs to whoever is running the turn');

  h.dispose();
  assert.deepEqual(h.api.deletes(), [], 'leaving a watched run never closes it');
});

test('attaching to a conversation that has gone reports it as missing', async () => {
  const h = await harness({ responses: { ticket: () => json(404, { error: 'session not found' }) } });

  assert.deepEqual({ ...await h.session.attachExisting('expired') }, { kind: 'missing' });
  assert.equal(h.streams.sources.length, 0, 'nothing to watch means no stream');
  assert.deepEqual(h.api.deletes(), []);
  h.dispose();
});

test('a ticket the server refuses leaves the page as it was', async () => {
  const h = await harness({ responses: { ticket: () => json(503, { error: 'agent support is not enabled' }) } });

  const result = await h.session.attachExisting('session-9');

  assert.equal(result.kind, 'rejected');
  assert.equal(h.streams.sources.length, 0);
  assert.equal(h.lastRun().sessionId, null);
  h.dispose();
});

test('a page already in a conversation does not attach to another', async () => {
  const h = await harness();
  await h.session.submit(draft('First change'));

  const refused = await h.session.attachExisting('session-9');

  assert.equal(refused.kind, 'rejected');
  assert.deepEqual(h.api.tickets(), [], 'the refusal came before any request');
  h.dispose();
});

test('a watched stream that stops coming back ends the observation and keeps the conversation', async () => {
  const h = await harness();
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket-live' }));
  await h.session.attachExisting('session-9');

  // Every reconnect after the first failure: the session is gone.
  h.api.set('ticket', () => json(404, { error: 'gone' }));
  h.stream().fail();
  await h.ticks.advance(1000);
  await h.settle();

  assert.deepEqual(h.observerEnds, ['session-9'], 'the shell is told once, with the id it can read');
  assert.equal(h.savedButton().hidden, false, 'and offered the kept conversation');
  assert.equal(h.lastRun().observing, false);
  assert.equal(h.lastRun().sessionId, null);
  assert.deepEqual(h.api.deletes(), [], 'a watched session is never deleted here');
  assert.equal(h.externalChanges.length, 1, 'fallback checks for a version change in the events we missed');
  h.dispose();
});

test('a reconnect keeps watching the same run instead of taking it over', async () => {
  const h = await harness();
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket-live' }));
  await h.session.attachExisting('session-9');

  h.stream().fail();
  await h.ticks.advance(1000);
  await h.settle();

  assert.equal(h.streams.sources.length, 2, 'a fresh ticket reconnects the stream');
  h.echo('A replay after the gap', 9);
  h.emit({ type: 'agent_settled' });
  await h.settle();
  assert.equal(h.lastRun().observing, true, 'a gap does not make this page the owner');
  assert.equal(h.api.prompts().length, 0);
  h.dispose();
});

// The retained backlog is the whole of what a watching tab shows, so a reconnect
// replays every turn it already drew. The transcript is rebuilt from that replay
// rather than added to — otherwise every bubble and every notice appears twice
// (Exh-xj41).
const watchedReply = {
  type: 'message_update',
  assistantMessageEvent: { type: 'text_delta', delta: 'Editing' },
  jigsmithMessageHTML: '<div><p>Editing</p></div>'
};

test('a watching page attaches after the server’s prefix and resumes after its cursor (Exh-j8wc)', async () => {
  const h = await harness();
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket-live', stream_id: 'stream-9',
    transcript_since: 4, transcript_html: '<div class="msg user">Settled earlier</div>' }));
  await h.session.attachExisting('session-9');

  assert.equal(h.api.tickets()[0].query, '', 'the first ticket asks for the baseline');
  const query = () => new URLSearchParams(h.stream().query);
  assert.equal(query().get('since'), '4', 'the stream resumes after the prefix');
  assert.equal(query().get('stream_id'), 'stream-9');
  assert.equal(query().get('attach'), '1', 'the installed prefix may still be replaced');
  assert.equal(h.swaps.at(-1)?.text, '<div class="msg user">Settled earlier</div>');

  h.stream().deliver({ type: 'message_end',
    message: { role: 'user', content: [{ type: 'text', text: 'An earlier request' }], timestamp: 9 } }, { id: 5 });
  h.stream().deliver(watchedReply, { id: 6 });
  h.stream().deliver({ type: 'jigsmith_artifact_saved', artifactId: 'art-1', action: 'updated' }, { id: 7 });
  await h.settle();

  const of = kind => h.page.byId('messages').children.filter(node => node.classList?.contains('modify-message-' + kind));
  const notices = () => of('notice').map(node => node.textContent);
  assert.equal(of('user').length, 1);
  assert.equal(of('assistant').length, 1);
  assert.deepEqual(notices(), [
    'This conversation is running in another tab. You can answer Jigsmith’s questions here.',
    'Saved a change to the artifact.'
  ]);

  h.stream().fail();
  await h.ticks.advance(1000);
  await h.settle();
  const ticket = new URLSearchParams(h.api.tickets().at(-1).query);
  assert.equal(ticket.get('since'), '7', 'the reconnect ticket names the cursor, so no baseline is sent');
  assert.equal(query().get('since'), '7');
  assert.equal(query().get('attach'), null, 'an applied event confirmed the prefix');

  // Anything at or before the cursor is not drawn again.
  h.stream().deliver({ type: 'jigsmith_artifact_saved', artifactId: 'art-1', action: 'updated' }, { id: 7 });
  h.stream().deliver({ type: 'jigsmith_widget_saved', artifactId: 'art-1' }, { id: 8 });
  await h.settle();
  assert.equal(of('user').length, 1, 'the prompt is still one bubble');
  assert.equal(of('assistant').length, 1, 'and the reply is one reply');
  assert.equal(notices().filter(text => text === 'Saved a change to the artifact.').length, 1,
    'a record at the cursor is not a second copy');
  assert.ok(notices().includes('Saved the glance.'), 'what came after the cursor is applied');
  h.dispose();
});

test('a stale prefix is replaced by the stream’s attachment, keeping what the page added', async () => {
  const h = await harness();
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket-live', stream_id: 'stream-9',
    transcript_since: 4, transcript_html: '<div>old</div>' }));
  await h.session.attachExisting('session-9');
  const installed = h.swaps.length;
  h.stream().deliver(JSON.stringify('<div>settled</div>'), { id: 12, type: 'jigsmith_attachment' });
  await h.settle();
  assert.equal(h.swaps.length, installed + 1);
  assert.equal(h.swaps.at(-1).text, '<div>settled</div>');
  assert.equal(h.swaps.at(-1).swap, 'afterbegin settle:0');
  // Once replaced the prefix is spoken for: a second attachment is ignored.
  h.stream().deliver(JSON.stringify('<div>again</div>'), { id: 13, type: 'jigsmith_attachment' });
  await h.settle();
  assert.equal(h.swaps.length, installed + 1);
  h.dispose();
});

test('a retention gap drops the partial block and no longer vouches for the run', async () => {
  const h = await harness();
  await h.session.submit(draft('Make the header blue'));
  await h.settle();
  h.echo('Make the header blue');
  h.emit(watchedReply);
  await h.settle();
  const of = kind => h.page.byId('messages').children.filter(node => node.classList?.contains('modify-message-' + kind));
  assert.equal(of('assistant').length, 1);
  h.stream().deliver({ type: 'jigsmith_stream_gap' }, { id: 20 });
  await h.settle();
  assert.equal(of('assistant').length, 0, 'the partial reply goes; the suffix may repeat it whole');
  assert.ok(of('notice').some(node => node.textContent === 'Some earlier updates were missed.'));
  h.stream().deliver({ type: 'agent_settled' }, { id: 21 });
  await h.settle();
  assert.equal(h.finished.length, 1, 'the run still settles');
  assert.equal(h.finished[0].complete, false, 'but it is not attributed for Undo');
  h.dispose();
});

test('the agent’s question is answerable while watching, through the question endpoint', async () => {
  const h = await harness();
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket-live' }));
  await h.session.attachExisting('session-9');

  h.questionCards.set('agent-interaction-q1', { querySelector: () => ({}) });
  h.emit({ type: 'jigsmith_interaction', kind: 'questions', blocking: true, requestId: 'q1', pending: true });
  await h.settle();

  assert.equal(h.lastRun().phase, 'asking', 'the panel says an answer is needed');
  assert.equal(h.lastRun().observing, true);
  assert.equal(h.ready.length, 1, 'and the question is mounted and focused like any other');

  const asked = [];
  h.page.document.addEventListener('jigsmith:question-message', event => {
    asked.push(event.detail);
    event.detail.response = Promise.resolve(true);
  });
  const answer = await h.session.submit(draft('Use the second option'));

  assert.equal(answer.kind, 'accepted');
  assert.equal(asked.length, 1);
  assert.equal(asked[0].sessionId, 'session-9');
  assert.equal(asked[0].requestId, 'q1');
  assert.equal(h.api.prompts().length, 0, 'an answer to a question is not a prompt');

  // A change request is still not this page's to send.
  const mark = { id: 'm1', number: 1, generation: 1, versionSeq: 7, gesture: 'arrow',
    rect: { x: 0, y: 0, width: 10, height: 10 }, elements: [], detached: false, note: '' };
  h.emit({ type: 'jigsmith_interaction', kind: 'questions', blocking: true, requestId: 'q2', pending: true });
  await h.settle();
  const attached = await h.session.submit({ ...draft('Show the meetings'), connectionId: 'calendar' });
  assert.equal(attached.kind, 'rejected');
  const refused = await h.session.submit(draft('Rename it', [mark]));
  assert.equal(refused.kind, 'rejected');
  assert.equal(asked.length, 1);
  h.dispose();
});

test('an observed save refreshes the notices at once and the frame at the settle', async () => {
  const h = await harness();
  const saved = [];
  const requested = [];
  h.page.document.body.addEventListener('jigsmith:artifact-saved', event => saved.push(event.detail));
  h.page.document.body.addEventListener('jigsmith:connection-requested', event => requested.push(event.detail));
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket-live' }));
  await h.session.attachExisting('session-9');

  h.emit({ type: 'agent_start' });
  h.emit({ type: 'jigsmith_artifact_saved', artifactId: 'art-1', action: 'updated' });
  h.emit({ type: 'jigsmith_connection_requested', artifactId: 'other', requestId: 'foreign' });
  h.emit({ type: 'jigsmith_connection_requested', artifactId: 'art-1', provider: 'basic', requestId: 'mine' });
  const slot = h.page.byId('agent-connection-requests');
  const revealed = [];
  slot.querySelectorAll = () => ['foreign', 'mine'].map(id => ({
    dataset: { connectionRequest: id }, scrollIntoView: () => revealed.push(id)
  }));
  await slot.dispatchEvent({ type: 'htmx:after:swap' });
  await slot.dispatchEvent({ type: 'htmx:after:swap' });
  assert.deepEqual(revealed, ['mine'], 'only the newly requested suggestion is brought into view');

  // Spread, because these objects were built in the page's realm.
  assert.deepEqual(saved.map(detail => ({ ...detail })), [{ artifactId: 'art-1' }],
    'the notices are scoped to this artifact');
  assert.deepEqual(requested.map(detail => ({ ...detail })), [{ artifactId: 'art-1' }]);
  assert.deepEqual(h.externalChanges, [], 'a save mid-turn does not reload the frame under the run');

  h.emit({ type: 'agent_settled' });
  await h.settle();

  assert.equal(h.externalChanges.length, 1, 'the saved change is caught up at the settle');
  assert.deepEqual(h.finished, [], 'an observed save is not a turn this page sent');
  h.dispose();
});

test('View saved conversation stops watching and names the session once', async () => {
  const h = await harness();
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket-live' }));
  await h.session.attachExisting('session-9');

  await h.savedButton().click();
  await h.settle();

  assert.deepEqual(h.observerEnds, ['session-9']);
  assert.equal(h.stream().closed, true, 'the watcher lets go of the stream');
  assert.equal(h.savedButton().hidden, true);
  assert.deepEqual(h.api.deletes(), []);
  h.dispose();
});

test('View saved conversation still reaches the shell after the stream already ended', async () => {
  const h = await harness();
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket-live' }));
  await h.session.attachExisting('session-9');
  h.api.set('ticket', () => json(404, { error: 'gone' }));
  h.stream().fail();
  await h.ticks.advance(1000);
  await h.settle();
  assert.deepEqual(h.observerEnds, ['session-9'], 'the end was reported once');

  // The button is the person's own instruction to read what was kept, so it is
  // a fresh answer to the shell even though the end was already announced.
  await h.savedButton().click();
  await h.settle();

  assert.deepEqual(h.observerEnds, ['session-9', 'session-9']);
  assert.deepEqual(h.api.deletes(), []);
  h.dispose();
});

// --- continuing a kept conversation (Exh-xj41) -----------------------------

function reviewStorage() {
  const values = new Map();
  return {
    getItem: key => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, value),
    removeItem: key => values.delete(key),
    saved: () => JSON.parse(values.get('exhibit:connection-return') ?? null)
  };
}

async function reviewConnection(h, text, confirm = () => true) {
  h.page.byId('modify-request').value = text;
  h.page.window.confirm = confirm;
  const row = { dataset: { provider: 'bearer', connectionRequest: 'request-events' } };
  const link = {
    href: 'https://app.test/connections?artifact=art-1&request=request-events&connection=events#connection-access',
    closest: selector => selector === 'a' ? link : row
  };
  let prevented = false;
  await h.page.byId('agent-connection-requests').dispatchEvent({
    type: 'click', target: link, preventDefault() { prevented = true; }
  });
  return { url: new URL(link.href), prevented };
}

async function enterReview(sessionStorage, historyState) {
  const h = await harness({ sessionStorage, historyState });
  h.page.window.location.href = 'https://app.test/artifacts/art-1';
  await h.session.resume({ conversationId: 'original', historyMessages: historyBox(['Earlier']) });
  const visit = await reviewConnection(h, 'Include the team');
  return { h, visit };
}

test('only the selected review can return to the conversation, even if another site uses the same sign-in method', async () => {
  const sessionStorage = reviewStorage();
  const { h, visit } = await enterReview(sessionStorage);
  const saved = sessionStorage.saved();
  assert.equal(visit.prevented, false);
  assert.match(saved.handoff, /^[0-9a-f-]{36}$/);
  assert.equal(visit.url.searchParams.get('handoff'), saved.handoff);
  assert.equal(visit.url.hash, '#connection-access');
  assert.equal(visit.url.searchParams.get('connection'), 'events');
  assert.doesNotMatch(visit.url.href, /Include|session-1/);
  const destination = loadPageScript([], { sessionStorage });
  const { connectionChatFor } = await destination.loadModule(fileURLToPath(new URL('./connection-return.js', import.meta.url)));
  assert.equal(connectionChatFor('art-1', 'bearer', saved.handoff), 'session-1');
  assert.equal(connectionChatFor('art-1', 'bearer', 'different-review'), null);
  assert.equal(connectionChatFor('art-1', 'bearer', ''), null);
  assert.equal(connectionChatFor('art-2', 'bearer', saved.handoff), null);
  assert.equal(connectionChatFor('art-1', 'github', saved.handoff), null);
  h.dispose();
});

test('leaving for review warns before losing an attached app, even when the question UI hides the pill', async () => {
  const sessionStorage = reviewStorage();
  const h = await harness({ sessionStorage, hasConnection: () => true });
  h.page.window.location.href = 'https://app.test/artifacts/art-1';
  await h.session.resume({ conversationId: 'original' });
  const declined = await reviewConnection(h, 'Include the team', message => {
    assert.match(message, /attachment/);
    assert.doesNotMatch(message, /queued|marks/);
    return false;
  });
  assert.ok(declined.prevented);
  assert.equal(sessionStorage.saved(), null);
  const accepted = await reviewConnection(h, 'Include the team');
  assert.equal(accepted.prevented, false);
  assert.equal(sessionStorage.saved().draft, 'Include the team');
  h.dispose();
});


test('leaving for review warns about explicit draft files, including a file-only draft', async () => {
  const sessionStorage = reviewStorage();
  const messages = [];
  const h = await harness({ sessionStorage, hasDraftAttachments: () => true });
  h.page.window.location.href = 'https://app.test/artifacts/art-1';
  await h.session.resume({ conversationId: 'original' });
  const declined = await reviewConnection(h, '', message => {
    messages.push(message);
    return false;
  });
  assert.ok(declined.prevented);
  assert.equal(messages.length, 1);
  assert.match(messages[0], /attached files/);
  assert.doesNotMatch(messages[0], /queued|marks/);
  assert.equal(sessionStorage.saved(), null);
  const accepted = await reviewConnection(h, '', () => true);
  assert.equal(accepted.prevented, false);
  h.dispose();

  const cleanStorage = reviewStorage();
  const calls = [];
  const g = await harness({ sessionStorage: cleanStorage, hasDraftAttachments: () => false });
  g.page.window.location.href = 'https://app.test/artifacts/art-1';
  await g.session.resume({ conversationId: 'original' });
  const clean = await reviewConnection(g, '', message => {
    calls.push(message);
    return true;
  });
  assert.equal(clean.prevented, false);
  assert.deepEqual(calls, [], 'automatic active follow-ups do not trigger a draft-file warning');
  assert.ok(cleanStorage.saved());
  g.dispose();
});

test('review cannot put an observed conversation’s draft into the previous one', async () => {
  const sessionStorage = reviewStorage();
  const h = await harness({ sessionStorage });
  h.page.window.location.href = 'https://app.test/artifacts/art-1';
  await h.session.resume({ conversationId: 'original' });
  assert.match(h.page.window.location.href, /saved_session=session-1/);
  h.api.set('create', () => json(200, { id: 'session-2', sse_ticket: 'ticket-new', running: true }));
  assert.equal((await h.session.resume({ conversationId: 'session-2' })).kind, 'observing');
  assert.doesNotMatch(h.page.window.location.href, /saved_session=session-1/);
  assert.ok((await reviewConnection(h, 'Reply to the second chat', () => false)).prevented);
  assert.equal(sessionStorage.saved(), null);
  h.dispose();
});

test('Back without a cached document restores the original reply once and preserves other history state', async () => {
  const sessionStorage = reviewStorage();
  const { h: original } = await enterReview(sessionStorage, { gallery: 'favorites' });
  const { href } = original.page.window.location;
  const { state } = original.page.window.history;
  assert.doesNotMatch(href, /handoff=|Include/);
  assert.equal(state.connectionReview, sessionStorage.saved().handoff);
  assert.equal(state.gallery, 'favorites');
  await original.page.dispatchOnWindow('pagehide', { persisted: false });

  const back = await harness({ sessionStorage, historyState: state });
  back.page.window.location.href = href;
  await back.session.attachExisting('session-1', { reloaded: true });
  assert.equal(back.restored[0]?.text, 'Include the team');
  assert.equal(back.page.window.history.state.gallery, 'favorites');
  assert.equal(back.page.window.history.state.connectionReview, undefined);
  assert.equal(back.page.window.location.href, href);
  assert.equal(sessionStorage.saved(), null);

  // Even the original entry's now-stale marker cannot replay a spent draft.
  const again = await harness({ sessionStorage, historyState: state });
  again.page.window.location.href = href;
  await again.session.attachExisting('session-1', { reloaded: true });
  assert.equal(again.restored.length, 0);
  assert.equal(again.page.window.history.state.connectionReview, undefined);
  original.dispose();
  back.dispose();
  again.dispose();
});

test('a cached review page keeps its own reply and consumes only its own saved copy', async () => {
  for (const superseded of [false, true]) {
    const sessionStorage = reviewStorage();
    const { h } = await enterReview(sessionStorage);
    const saved = sessionStorage.saved();
    assert.ok(saved.handoff);
    await h.page.dispatchOnWindow('pagehide', { persisted: true });
    if (superseded) sessionStorage.setItem('exhibit:connection-return', JSON.stringify({ ...saved, handoff: 'other' }));
    await h.page.dispatchOnWindow('pageshow', { persisted: true });
    assert.equal(h.page.byId('modify-request').value, saved.draft);
    assert.equal(h.page.window.history.state?.connectionReview, undefined);
    assert.equal(sessionStorage.saved()?.handoff, superseded ? 'other' : undefined);
    h.dispose();
  }
});

test('returning through History restores only the matching review and never sends the reply', async () => {
  for (const [handoff, id, restored] of [['other', 'session-1', false], ['match', 'other', false], ['match', 'session-1', true]]) {
    const sessionStorage = reviewStorage();
    const { h: original } = await enterReview(sessionStorage);
    const saved = sessionStorage.saved();
    original.dispose();
    const h = await harness({ sessionStorage });
    const token = handoff === 'match' ? saved.handoff : handoff;
    h.page.window.location.href = 'https://app.test/artifacts/art-1?conversation=session-1&handoff=' + token;
    const result = await h.session.resume({ conversationId: id, historyMessages: historyBox(['Earlier']) });
    assert.equal(result.kind, 'continued');
    assert.equal(h.restored[0]?.text, restored ? saved.draft : undefined);
    assert.equal(!sessionStorage.saved(), restored);
    if (restored) assert.doesNotMatch(h.page.window.location.href, /handoff=/);
    assert.equal(h.api.prompts().length, 0);
    h.dispose();
  }
});

test('a refused reply restore stays recoverable while the person finishes a newer draft', async () => {
  const sessionStorage = reviewStorage();
  const { h: original } = await enterReview(sessionStorage);
  const saved = sessionStorage.saved();
  original.dispose();
  let busy = true;
  const h = await harness({ sessionStorage, restore: () => !busy });
  h.page.window.location.href = 'https://app.test/artifacts/art-1?saved_session=session-1&handoff=' + saved.handoff;
  await h.session.attachExisting('session-1', { reloaded: true });
  const banner = h.page.byId('modify-return-draft');
  assert.equal(banner.hidden, false);
  assert.equal(sessionStorage.saved().draft, 'Include the team');
  await h.page.byId('modify-return-restore').click();
  assert.equal(banner.hidden, false, 'a second refusal keeps the earlier reply');
  const attempts = h.restored.length;
  // The original link expires, but the open session can still recover its text.
  sessionStorage.setItem('exhibit:connection-return', JSON.stringify({ ...saved, time: 0 }));
  busy = false;
  await h.page.byId('modify-return-restore').click();
  assert.equal(h.restored.length, attempts + 1);
  assert.equal(h.restored.at(-1).text, saved.draft);
  assert.equal(banner.hidden, true);
  assert.equal(sessionStorage.saved(), null);
  assert.doesNotMatch(h.page.window.location.href, /handoff=/);
  assert.equal(h.api.prompts().length, 0);
  h.dispose();
});

test('continuing creates the resumed session, seeds History’s transcript and sends no prompt', async () => {
  const h = await harness();
  const changes = [];
  h.page.document.addEventListener('jigsmith:agent-session-changed', event => changes.push(event.detail));
  h.api.set('create', () => json(201, { id: 'session-2', artifact_id: 'art-1', sse_ticket: 'ticket-2' }));

  const result = await h.session.resume({
    conversationId: 'session-1',
    historyMessages: historyBox(['Earlier words', 'An earlier reply'])
  });

  assert.equal(result.kind, 'continued');
  assert.deepEqual(JSON.parse(h.api.creates()[0].body),
    { artifact_id: 'art-1', resume_session_id: 'session-1' });
  assert.deepEqual(h.api.prompts(), [], 'continuing sends no prompt');
  assert.deepEqual(h.api.restores(), [], 'and no restore when there is no version to go back to');
  assert.deepEqual(h.messages().map(node => node.textContent), ['Earlier words', 'An earlier reply']);
  assert.equal(h.stream().path, '/api/agent/sessions/session-2/events');
  assert.deepEqual(changes.map(detail => ({ ...detail })),
    [{ sessionId: 'session-2', previousSessionId: null }]);
  assert.equal(h.lastRun().observing, false, 'a continued conversation is this page’s to write');

  const sent = await h.session.submit(draft('The next change'));
  assert.equal(sent.kind, 'accepted');
  assert.deepEqual(h.api.prompts().map(call => call.path), ['/api/agent/sessions/session-2/prompt']);
  h.dispose();
});

// History's "Continue this conversation" sends rollbackTo: 0, which means no
// version to go back to; a restore of version 0 was posted once (Exh-xj41).
test('continuing without a rollback never restores, even when History says 0', async () => {
  const h = await harness();
  h.api.set('create', () => json(201, { id: 'session-2', artifact_id: 'art-1', sse_ticket: 'ticket-2' }));
  const result = await h.session.resume({
    conversationId: 'session-1', rollbackTo: 0, expectedHead: 3,
    historyMessages: historyBox(['Earlier words'])
  });
  assert.equal(result.kind, 'continued');
  assert.deepEqual(h.api.restores(), [], 'no restore');
  h.dispose();
});

test('a conversation another tab is already running opens as an observer', async () => {
  const h = await harness({ responses: { create: () => json(200, { id: 'session-1', sse_ticket: 'ticket-1' }) } });

  const result = await h.session.resume({ conversationId: 'session-1' });

  assert.equal(result.kind, 'observing');
  assert.match(result.message, /running in another tab/);
  assert.equal(h.lastRun().observing, true);
  assert.equal(h.lastRun().sessionId, 'session-1');
  assert.deepEqual(h.api.prompts(), []);
  h.dispose();
});

// One conversation in place of another (Exh-xj41). The page used to close its own
// chat when it moved on, and the page's own session is still its to close: a
// session left behind would sit until the idle reaper took it. What the page was
// only watching belongs to whoever is running it, and the candidate being
// continued may already be another tab's — neither is ever deleted.
test('continuing another conversation closes the session this page owned', async () => {
  const h = await harness();
  await h.session.submit(draft('First change'));
  h.echo('First change');
  h.emit({ type: 'agent_settled' });
  await h.settle();
  h.api.set('create', () => json(201, { id: 'session-2', sse_ticket: 'ticket-2' }));

  const result = await h.session.resume({
    conversationId: 'kept-1', historyMessages: historyBox(['Earlier words'])
  });

  assert.equal(result.kind, 'continued');
  assert.deepEqual(h.api.deletes().map(call => call.path), ['/api/agent/sessions/session-1'],
    'the page’s own finished conversation is closed as the page moves on');
  assert.equal(h.lastRun().sessionId, 'session-2');
  h.dispose();
});

test('watching another conversation closes the session this page owned, not the watched one', async () => {
  const h = await harness();
  await h.session.submit(draft('First change'));
  h.echo('First change');
  h.emit({ type: 'agent_settled' });
  await h.settle();
  h.api.set('create', () => json(200, { id: 'someone-else', sse_ticket: 'ticket-2' }));

  const result = await h.session.resume({ conversationId: 'kept-1' });

  assert.equal(result.kind, 'observing');
  assert.deepEqual(h.api.deletes().map(call => call.path), ['/api/agent/sessions/session-1']);
  h.dispose();
});

test('continuing from a watched conversation never deletes what it was watching', async () => {
  const h = await harness();
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket-live' }));
  await h.session.attachExisting('session-9');
  h.api.set('create', () => json(201, { id: 'session-2', sse_ticket: 'ticket-2' }));

  const result = await h.session.resume({
    conversationId: 'kept-1', historyMessages: historyBox(['Earlier words'])
  });

  assert.equal(result.kind, 'continued');
  assert.deepEqual(h.api.deletes(), [], 'a watched session is somebody else’s to close');
  h.dispose();
});

// A startup this page began for a conversation nobody sent into is not needed
// once another conversation is in place.
test('adopting another conversation discards a startup nobody sent into', async () => {
  const h = await harness();
  await h.session.prepare();
  h.api.set('create', () => json(201, { id: 'session-2', sse_ticket: 'ticket-2' }));

  const result = await h.session.resume({
    conversationId: 'kept-1', historyMessages: historyBox(['Earlier words'])
  });

  assert.equal(result.kind, 'continued');
  assert.deepEqual(h.api.deletes().map(call => call.path), ['/api/agent/sessions/session-1'],
    'the unused startup is closed rather than left for the idle reaper');
  h.dispose();
});

// The conversation already on this page can still go back a version: the
// restore is about the artifact, not about which conversation is open.
test('a rollback inside the current conversation restores without a new session', async () => {
  const h = await harness();
  h.api.set('restore', () => json(200, {}));
  await h.session.submit(draft('Change the heading'));
  h.echo('Change the heading');
  h.emit({ type: 'agent_settled' });
  await h.settle();

  const result = await h.session.resume({ conversationId: 'session-1', rollbackTo: 6, expectedHead: 7 });

  assert.equal(result.kind, 'continued');
  assert.deepEqual(h.api.restores().map(call => call.path), ['/api/artifacts/art-1/versions/6/restore']);
  assert.equal(h.api.creates().length, 1, 'the session it already has is the one it continues');
  assert.equal(h.externalChanges.length, 1);
  h.dispose();
});

// A restore under somebody else's live run would fight the tab that is writing.
test('a rollback onto a conversation another tab is running is refused', async () => {
  const h = await harness({ responses: { create: () => json(200, { id: 'session-1', sse_ticket: 'ticket-1' }) } });

  const result = await h.session.resume({ conversationId: 'session-1', rollbackTo: 4, expectedHead: 7 });

  assert.equal(result.kind, 'rejected');
  assert.match(result.message, /still running|Stop it there/);
  assert.deepEqual(h.api.restores(), []);
  assert.equal(h.streams.sources.length, 0, 'and the page stays where it was');
  h.dispose();
});

// A handed-off live session is writable only once its stream proves the turn
// settled: until then the tab that started it is the one driving.
test('a watched session becomes this page’s only after it settles', async () => {
  const h = await harness({ responses: { create: () => json(200, { id: 'session-1', sse_ticket: 'ticket-1' }) } });
  await h.session.resume({ conversationId: 'session-1' });
  assert.equal(h.lastRun().observing, true);

  const early = await h.session.resume({ conversationId: 'session-1' });
  assert.equal(early.kind, 'rejected');
  assert.match(early.message, /still running/);

  h.emit({ type: 'agent_settled' });
  await h.settle();

  const settled = await h.session.resume({ conversationId: 'session-1' });
  assert.equal(settled.kind, 'continued');
  assert.equal(h.lastRun().observing, false);
  const sent = await h.session.submit(draft('Next change'));
  assert.equal(sent.kind, 'accepted');
  assert.equal(h.api.prompts().length, 1);
  // The stream it was watching is now its own: the next turn's events land.
  h.echo('Next change', 2);
  h.emit({ type: 'agent_settled' });
  await h.settle();
  assert.equal(h.finished.length, 1, 'the turn it sent settles on the stream it already had');
  h.dispose();
});

test('a rollback starts the candidate first, then restores the chosen version', async () => {
  const h = await harness({ responses: { create: () => json(201, { id: 'session-2', sse_ticket: 'ticket-2' }) } });

  const result = await h.session.resume({
    conversationId: 'session-1', rollbackTo: 7, expectedHead: 7,
    historyMessages: historyBox(['Words from before'])
  });

  assert.equal(result.kind, 'continued');
  const order = h.api.calls.map(call => call.method + ' ' + call.path);
  assert.deepEqual(order, [
    'POST /api/agent/sessions',
    'GET /api/artifacts/art-1',
    'POST /api/artifacts/art-1/versions/7/restore'
  ], 'the candidate exists before the artifact changes, so a failed startup cannot strand it');
  assert.equal(h.externalChanges.length, 1, 'the restored body is caught up by the outcome service');
  assert.deepEqual(h.messages().map(node => node.textContent), ['Words from before']);
  assert.deepEqual(h.api.prompts(), []);
  h.dispose();
});

// The head the person was looking at when they chose is the expectation; a head
// that moved since is a different artifact, and choosing again is the answer.
test('a head that moved since the choice is stale, and nothing is restored', async () => {
  const h = await harness({
    responses: {
      create: () => json(201, { id: 'session-2', sse_ticket: 'ticket-2' }),
      artifact: () => json(200, { version_seq: 9 })
    }
  });

  const result = await h.session.resume({ conversationId: 'session-1', rollbackTo: 5, expectedHead: 7 });

  assert.equal(result.kind, 'stale');
  assert.match(result.message, /changed since you chose/);
  // The choice is re-read in place, so the words say to choose again rather than
  // sending the person back to a panel they never left (Exh-xj41).
  assert.match(result.message, /Choose again/);
  assert.deepEqual(h.api.restores(), []);
  assert.equal(h.streams.sources.length, 0, 'the page stays on History');
  assert.deepEqual(h.api.deletes(), [], 'the resumable candidate another tab may hold is never deleted');
  h.dispose();
});

test('a version that is already current makes the choice a no-op instead of a failure', async () => {
  const h = await harness({
    responses: {
      create: () => json(201, { id: 'session-2', sse_ticket: 'ticket-2' }),
      restore: () => json(409, { code: 'already_current' })
    }
  });

  const result = await h.session.resume({ conversationId: 'session-1', rollbackTo: 7, expectedHead: 7 });

  assert.equal(result.kind, 'continued');
  assert.equal(h.externalChanges.length, 1);
  h.dispose();
});

test('a refused restore keeps the conversation where it was', async () => {
  const h = await harness({
    responses: {
      create: () => json(201, { id: 'session-2', sse_ticket: 'ticket-2' }),
      restore: () => json(409, { code: 'head_changed' })
    }
  });

  const result = await h.session.resume({ conversationId: 'session-1', rollbackTo: 5, expectedHead: 7 });

  assert.equal(result.kind, 'rejected');
  assert.match(result.message, /Could not restore v5/);
  assert.equal(h.streams.sources.length, 0);
  assert.equal(h.lastRun().sessionId, null);
  h.dispose();
});

test('a restore whose answer was lost is reported as uncertain and never retried', async () => {
  const h = await harness({
    responses: {
      create: () => json(201, { id: 'session-2', sse_ticket: 'ticket-2' }),
      restore: () => { throw new Error('network down'); }
    }
  });

  const result = await h.session.resume({ conversationId: 'session-1', rollbackTo: 5, expectedHead: 7 });

  assert.equal(result.kind, 'uncertain');
  assert.match(result.message, /may not have finished/);
  assert.equal(h.api.restores().length, 1, 'an unknown restore is never repeated automatically');
  // The head may have moved even though the answer did not come back, so the
  // frame is caught up from what the server actually has (Exh-xj41).
  assert.equal(h.externalChanges.length, 1, 'an uncertain restore still refreshes the frame');
  h.dispose();
});

test('a start whose answer was lost is uncertain rather than a new conversation', async () => {
  const h = await harness({ responses: { create: () => { throw new Error('offline'); } } });

  const result = await h.session.resume({ conversationId: 'session-1' });

  assert.equal(result.kind, 'uncertain');
  assert.equal(h.streams.sources.length, 0);
  h.dispose();
});

test('switching waits for everything this page has in flight', async () => {
  const h = await harness();
  await h.session.submit(draft('First change'));
  const running = await h.session.resume({ conversationId: 'session-1' });
  assert.equal(running.kind, 'rejected');
  assert.equal(running.message, 'Wait for the current change to finish or stop it before switching conversations.');

  await h.session.submit(draft('Second change'));
  const queued = await h.session.resume({ conversationId: 'session-1' });
  assert.equal(queued.kind, 'rejected');
  assert.match(queued.message, /Remove or restore/);

  h.dispose();

  // An observed run can be waiting on an answer with nothing of this page's in
  // flight, and that is still not a moment to switch.
  const asking = await harness();
  asking.api.set('ticket', () => json(201, { sse_ticket: 'ticket-live' }));
  await asking.session.attachExisting('session-1');
  asking.questionCards.set('agent-interaction-q1', { querySelector: () => ({}) });
  asking.emit({ type: 'jigsmith_interaction', kind: 'questions', blocking: true, requestId: 'q1', pending: true });
  await asking.settle();
  const answered = await asking.session.resume({ conversationId: 'session-1' });
  assert.equal(answered.kind, 'rejected');
  assert.match(answered.message, /question/);
  asking.dispose();
});

test('one switch at a time, and a late result does not take over a page that is leaving', async () => {
  const h = await harness();
  let release = () => {};
  h.api.set('create', () => new Promise(resolve => { release = resolve; }));

  const pending = h.session.resume({ conversationId: 'session-1' });
  const second = await h.session.resume({ conversationId: 'session-1' });
  assert.equal(second.kind, 'rejected');
  assert.match(second.message, /already switching conversations/);

  await h.page.dispatchOnWindow('pagehide');
  release(json(201, { id: 'session-2', sse_ticket: 'ticket-2' }));
  const late = await pending;

  assert.equal(late.kind, 'rejected');
  assert.equal(h.streams.sources.length, 0, 'a conversation started after the page left is not adopted');
  h.dispose();
});

// --- the marks' rasters travel with the request (Exh-xj41) ------------------

function markedDraft(images) {
  const marks = images.map((image, index) => ({
    id: 'm' + (index + 1), number: index + 1, generation: 1, versionSeq: 7, gesture: 'arrow',
    rect: { x: 0, y: 0, width: 10, height: 10 }, elements: [], detached: false, note: '',
    image
  }));
  return draft('Rename the heading', marks);
}

test('a mark’s raster travels beside the words, in the API’s image shape', async () => {
  const h = await harness();
  const data = imageData(3000);

  const result = await h.session.submit(markedDraft([{ data, mimeType: 'image/png' }]));

  assert.equal(result.kind, 'accepted');
  assert.deepEqual(h.api.promptBodies()[0].images, [{ data, mime_type: 'image/png' }]);
  h.dispose();
});

test('a raster over the size caps is dropped and the request still goes', async () => {
  const h = await harness();
  const oversize = imageData(5 * MIB + 1);   // one byte over the per-image cap
  const wrongType = { data: imageData(300), mimeType: 'image/jpeg' };

  await h.session.submit(markedDraft([{ data: oversize, mimeType: 'image/png' }, wrongType]));

  assert.deepEqual(h.api.promptBodies()[0].images, [],
    'an image the API would refuse is left out rather than failing the whole request');
  h.dispose();
});

test('at most eight rasters travel, and no more than sixteen mebibytes of them', async () => {
  const h = await harness();
  // Three images just under the per-image cap plus one that fills the rest of
  // the 16 MiB budget to a byte under it: a fourth byte could not fit.
  const almostFive = 5 * MIB - 2;
  const theRest = 1048581;

  await h.session.submit(markedDraft([
    { data: imageData(almostFive), mimeType: 'image/png' },
    { data: imageData(almostFive), mimeType: 'image/png' },
    { data: imageData(almostFive), mimeType: 'image/png' },
    { data: imageData(theRest), mimeType: 'image/png' },
    { data: imageData(3), mimeType: 'image/png' }
  ]));
  assert.equal(h.api.promptBodies()[0].images.length, 4,
    'the fifth would take the request past the total, so it is left out');
  h.dispose();

  const many = await harness();
  await many.session.submit(markedDraft(
    Array.from({ length: 9 }, () => ({ data: imageData(300), mimeType: 'image/png' }))));
  assert.equal(many.api.promptBodies()[0].images.length, 8);
  many.dispose();
});

test('a request with no rasters sends an empty image list', async () => {
  const h = await harness();

  await h.session.submit(draft('Make the headings match'));

  assert.deepEqual(h.api.promptBodies()[0].images, []);
  h.dispose();
});

test('a watched echo shows the person’s words without the notes the model was given', async () => {
  const { withoutHostNotes } = await import('./modify-conversation.js');
  const resume = '(This conversation is being continued. The artifact may have changed since you last read it. Use the freshly prepared get_artifact tool result for this prompt; if none is available, call get_artifact before changing anything.)';
  const notice = '(The user selected 2 elements in the artifact preview — read them with get_selection. The marks are numbered, so make small targeted edits.)';
  const earlierNotice = '(The user selected 2 elements in the artifact preview — read them with get_selection.)';
  const trimmed = '(Some marked context was trimmed to fit this request.)';
  const attached = '(The user attached the linked service "Google Calendar" to this message.)';
  assert.equal(withoutHostNotes('My day\n\n' + attached + '\n\n' + notice + '\n\n' + resume), 'My day');

  assert.equal(withoutHostNotes('Make it blue\n\n' + resume), 'Make it blue');
  assert.equal(withoutHostNotes('Make it blue\n\n' + notice + '\n\n' + resume), 'Make it blue');
  assert.equal(withoutHostNotes('Make it blue\n\n' + earlierNotice), 'Make it blue',
    'a conversation kept before the notice gained its second sentence reads the same');
  // The page’s own note sits in the message the person sent, ahead of the
  // server’s notice, and both come off.
  assert.equal(withoutHostNotes('Make it blue\n\n' + trimmed + '\n\n' + notice), 'Make it blue');
  assert.equal(withoutHostNotes('Make it blue\n\n' + trimmed), 'Make it blue');
  assert.equal(withoutHostNotes('Keep (this) as it is'), 'Keep (this) as it is');
});

// What the person sees is the request this page really sends, less the notes:
// built here rather than by hand, so a change to how the message is joined is
// caught (review round 2: a single newline left the trimmed note in place).
test('a trimmed request reads back as the person’s words alone', async () => {
  const { withoutHostNotes } = await import('./modify-conversation.js');
  const h = await harness();
  const big = 'x'.repeat(1990);
  const marks = Array.from({ length: 8 }, (_, i) => ({
    id: 'm' + i, number: i + 1, generation: 1, versionSeq: 7, gesture: 'circle',
    rect: { x: 0, y: 0, width: 10, height: 10 },
    elements: Array.from({ length: 4 }, (_, j) => ({ selector: '#e' + i + j, tag: 'div', id: 'e' + i + j, classes: [],
      text: big.slice(0, 190), outerHTML: '<div>' + big + '</div>', rect: { x: 0, y: 0, width: 10, height: 10 },
      coverage: 0.5, detached: false })),
    note: ''
  }));
  await h.session.submit(draft('Tidy these up', marks));
  const sent = h.api.promptBodies()[0].message;
  assert.match(sent, /trimmed/, 'the budget was exceeded, so the note is there for the model');
  const notice = '(The user selected 8 elements in the artifact preview — read them with get_selection. The marks are numbered, so make small targeted edits.)';
  assert.equal(withoutHostNotes(sent + '\n\n' + notice), 'Tidy these up');
  h.dispose();
});

// --- main's agent-panel fixes, carried into Modify (merge of origin/main) -----

test('an API connector approval is the asking phase, and the reply box cannot approve it', async () => {
  const h = await harness();
  await h.session.submit(draft('Connect my calendar'));
  h.echo('Connect my calendar');
  h.questionCards.set('agent-interaction-c1', { querySelector: selector => selector === 'form' ? {} : null });
  h.emit({ type: 'jigsmith_interaction', kind: 'api-connector', blocking: true, requestId: 'c1', pending: true });
  await h.settle();
  assert.equal(h.lastRun().phase, 'asking');
  assert.equal(h.ready.at(-1).focusTarget, '#agent-interaction-c1', 'a card with no legend is focused whole');

  const asked = [];
  h.page.document.addEventListener('jigsmith:question-message', event => asked.push(event.detail));
  const reply = await h.session.submit(draft('yes, approve it'));
  assert.equal(reply.kind, 'rejected', 'free text is never an approval');
  assert.equal(asked.length, 0);

  await h.page.document.dispatchEvent({ type: 'jigsmith:interaction-resolved',
    detail: { sessionId: 'session-1', requestId: 'c1' } });
  await h.settle();
  assert.equal(h.lastRun().phase, 'working');
  h.dispose();
});

test('a sent conversation is recorded in the address, and a reload leaves it running (Exh-f6ok)', async () => {
  const h = await harness();
  h.page.window.location.href = 'https://app.test/artifacts/art-1?modify=1';
  await h.session.submit(draft('Change the heading'));
  await h.settle();
  const url = new URL(h.page.window.location.href);
  assert.equal(url.searchParams.get('saved_session'), 'session-1');

  await h.page.dispatchOnWindow('pagehide', { persisted: false });
  assert.equal(h.api.deletes().length, 0, 'a reload must not close the turn it is about to reattach to');
  h.dispose();
});

test('a reloaded page watches its running turn, then takes the conversation back', async () => {
  const h = await harness();
  h.page.window.location.href = 'https://app.test/artifacts/art-1?saved_session=session-7';
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket-r', stream_id: 'stream-7', transcript_since: 3,
    transcript_html: '<div class="msg user">Change the heading</div>', running: true, stream_sequence: 4 }));
  assert.equal((await h.session.attachExisting('session-7', { reloaded: true })).kind, 'attached');
  const notices = () => h.messages().filter(node => node.classList?.contains('modify-message-notice')).map(node => node.textContent);
  assert.deepEqual(notices(), ['Reconnected to your conversation.']);
  assert.equal(h.lastRun().observing, true);

  h.stream().deliver({ type: 'agent_start' }, { id: 4 });
  await h.settle();
  assert.equal(h.lastRun().phase, 'working', 'the turn it left is still running');
  const early = await h.session.submit(draft('Another change'));
  assert.equal(early.kind, 'rejected', 'nothing is sent into a turn this page did not start');

  h.stream().deliver({ type: 'agent_settled' }, { id: 5 });
  await h.settle();
  assert.equal(h.lastRun().observing, false, 'once it settles the conversation is this page’s again');
  const next = await h.session.submit(draft('Another change'));
  assert.equal(next.kind, 'accepted');
  assert.deepEqual(h.api.prompts().map(call => call.path), ['/api/agent/sessions/session-7/prompt']);
  assert.deepEqual(h.api.creates(), [], 'and no second session is started');
  h.dispose();
});

test('the back-forward cache keeps the session and resumes after the cursor (Exh-yxlw)', async () => {
  const h = await harness();
  h.api.set('create', () => json(201, { id: 'session-1', sse_ticket: 'ticket-1', stream_id: 'stream-1' }));
  await h.session.submit(draft('Change the heading'));
  h.stream().deliver({ type: 'agent_start' }, { id: 2 });
  await h.settle();
  const first = h.stream();

  await h.page.dispatchOnWindow('pagehide', { persisted: true });
  assert.equal(first.closed, true, 'the stream closes while the page is cached');
  assert.equal(h.api.deletes().length, 0, 'the session is kept');

  await h.page.dispatchOnWindow('pageshow', { persisted: true });
  await h.ticks.advance(1000);
  await h.settle();
  const ticket = new URLSearchParams(h.api.tickets().at(-1).query);
  assert.equal(ticket.get('since'), '2');
  assert.equal(ticket.get('stream_id'), 'stream-1');
  assert.notEqual(h.stream(), first, 'and a new stream picks up where it left off');
  assert.ok(!h.messages().some(node => /Lost the connection/.test(node.textContent || '')),
    'a page coming back from the cache did not lose anything');
  h.dispose();
});

test('a composition-ending Enter in the reply never sends (Exh-k6c2)', async () => {
  const h = await harness();
  h.reply.input.value = 'こんにちは';
  let prevented = 0;
  await h.reply.input.dispatchEvent({ type: 'keydown', key: 'Enter', isComposing: false, keyCode: 229,
    preventDefault: () => { prevented++; } });
  await h.settle();
  assert.equal(prevented, 0, 'the key belongs to the input method');
  assert.equal(h.api.prompts().length, 0);
  await h.reply.input.dispatchEvent({ type: 'keydown', key: 'Enter', keyCode: 13, preventDefault: () => { prevented++; } });
  await h.settle();
  assert.equal(prevented, 1, 'a plain Enter still sends');
  h.dispose();
});

test('a reloaded page whose replay was trimmed takes an idle conversation back on its first send', async () => {
  // Once retention has trimmed the backlog the attachment is the settled
  // transcript and nothing replays after it: no settle ever arrives.
  const h = await harness();
  h.page.window.location.href = 'https://app.test/artifacts/art-1?saved_session=session-7';
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket-r', stream_id: 'stream-7', transcript_since: 40,
    transcript_html: '<div class="msg user">Earlier</div>', running: false, stream_sequence: 40 }));
  await h.session.attachExisting('session-7', { reloaded: true });
  await h.settle();
  assert.equal(h.lastRun().observing, true);

  const sent = await h.session.submit(draft('Another change'));
  assert.equal(sent.kind, 'accepted');
  assert.deepEqual(h.api.prompts().map(call => call.path), ['/api/agent/sessions/session-7/prompt']);
  assert.deepEqual(h.api.creates(), []);
  assert.equal(h.lastRun().observing, false);
  h.dispose();
});

test('a watched conversation from another tab is never taken over by a send', async () => {
  const h = await harness();
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket-live', stream_id: 's9', transcript_since: 0 }));
  await h.session.attachExisting('session-9');
  const sent = await h.session.submit(draft('Another change'));
  assert.equal(sent.kind, 'rejected');
  assert.equal(h.api.prompts().length, 0);
  h.dispose();
});

test('a reloaded page never sends into the turn it left running, before or after a gap', async () => {
  // The server says the turn is running; the replay has not arrived yet.
  const h = await harness();
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket-r', stream_id: 'stream-7', transcript_since: 40,
    transcript_html: '', running: true, stream_sequence: 40 }));
  await h.session.attachExisting('session-7', { reloaded: true });
  assert.equal(h.lastRun().phase, 'working', 'the running turn shows at once');
  const early = await h.session.submit(draft('Another change'));
  assert.equal(early.kind, 'rejected');
  assert.equal(h.api.prompts().length, 0, 'nothing is steered into the running turn');
  h.stream().deliver({ type: 'agent_settled' }, { id: 41 });
  await h.settle();
  assert.equal((await h.session.submit(draft('Another change'))).kind, 'accepted');
  h.dispose();

  // Idle at attach, but retention then drops events: a turn may have started.
  const g = await harness();
  g.api.set('ticket', () => json(201, { sse_ticket: 'ticket-r', stream_id: 'stream-7', transcript_since: 40,
    transcript_html: '', running: false, stream_sequence: 40 }));
  await g.session.attachExisting('session-7', { reloaded: true });
  g.stream().deliver({ type: 'jigsmith_stream_gap' }, { id: 60 });
  await g.settle();
  assert.equal((await g.session.submit(draft('Another change'))).kind, 'rejected');
  assert.equal(g.api.prompts().length, 0);
  g.stream().deliver({ type: 'agent_settled' }, { id: 61 });
  await g.settle();
  assert.equal((await g.session.submit(draft('Another change'))).kind, 'accepted');
  g.dispose();
});

test('a historical settle cannot reclaim an active later turn after reload', async () => {
  const h = await harness();
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket', stream_id: 'stream',
    transcript_since: 0, transcript_html: '', running: true, stream_sequence: 3 }));
  await h.session.attachExisting('session-7', { reloaded: true });
  h.stream().deliver({ type: 'agent_start' }, { id: 1 });
  h.stream().deliver({ type: 'agent_settled' }, { id: 2 });
  assert.equal(h.lastRun().observing, true);
  assert.equal(h.lastRun().phase, 'working');
  assert.equal((await h.session.resume({ conversationId: 'session-7' })).kind, 'rejected');
  h.stream().deliver({ type: 'agent_start' }, { id: 3 });
  assert.equal((await h.session.submit(draft('Unsafe follow-up'))).kind, 'rejected');
  assert.equal(h.api.prompts().length, 0);
  assert.deepEqual(h.externalChanges, []);

  h.stream().deliver({ type: 'agent_settled' }, { id: 4 });
  assert.equal((await h.session.submit(draft('Safe follow-up'))).kind, 'accepted');
  const query = new URLSearchParams(h.api.prompts()[0].query);
  assert.equal(query.get('idle_only'), '1');
  assert.equal(query.get('stream_id'), 'stream');
  assert.equal(h.externalChanges.length, 1);
  h.dispose();
});

test('a watched settle checks frame freshness when retention lost the save', async () => {
  const h = await harness();
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket', stream_id: 'stream',
    transcript_since: 0, transcript_html: '', running: true, stream_sequence: 41 }));
  await h.session.attachExisting('session-7');
  h.stream().deliver({ type: 'jigsmith_stream_gap' }, { id: 41 });
  h.stream().deliver({ type: 'agent_settled' }, { id: 42 });
  await h.settle();
  assert.equal(h.externalChanges.length, 1);
  assert.deepEqual(h.finished, []);
  h.dispose();
});

test('an idle reconnect snapshot covers a settle missed in the back-forward cache', async () => {
  const h = await harness();
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket', stream_id: 'stream',
    transcript_since: 0, transcript_html: '', running: true, stream_sequence: 1 }));
  await h.session.attachExisting('session-7', { reloaded: true });
  h.stream().deliver({ type: 'agent_start' }, { id: 1 });
  await h.page.dispatchOnWindow('pagehide', { persisted: true });
  await h.page.dispatchOnWindow('pageshow', { persisted: true });

  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket-2', stream_id: 'stream',
    running: false, stream_sequence: 42 }));
  await h.ticks.advance(1000);
  assert.equal((await h.session.submit(draft('Before replay'))).kind, 'rejected');
  h.stream().deliver({ type: 'jigsmith_stream_gap' }, { id: 41 });
  h.stream().deliver({ type: 'jigsmith_source_prepared' }, { id: 42 });
  assert.equal(h.externalChanges.length, 1);
  assert.equal((await h.session.submit(draft('After replay'))).kind, 'accepted');
  assert.equal(h.api.deletes().length, 0);
  h.dispose();
});

const preparedRetry = { id: 'session-7', stream_id: 'stream-7', sse_ticket: 'ticket-7',
  running: false, stream_sequence: 0, prepared: true };
const rollbackChoice = { conversationId: 'session-7', rollbackTo: 4, expectedHead: 6 };

test('stale rollback retry reuses the idle process started by this tab under its preparation lease', async () => {
  const h = await harness();
  h.api.set('create', () => json(h.api.creates().length === 1 ? 201 : 200, preparedRetry));
  h.api.set('ticket', () => json(201, preparedRetry));
  assert.equal((await h.session.resume(rollbackChoice)).kind, 'stale');
  const retry = await h.session.resume({ ...rollbackChoice, expectedHead: 7 });
  assert.equal(retry.kind, 'continued', retry.message);
  assert.equal(h.api.restores().length, 1);
  assert.equal(h.lastRun().sessionId, 'session-7');
  assert.deepEqual(h.api.deletes(), []);
  h.dispose();
});

test('a stale rollback retry refuses a replacement, running, or already claimed candidate', async () => {
  for (const change of [{ stream_id: 'replacement' }, { running: true, prepared: false }, { prepared: false }]) {
    const h = await harness();
    h.api.set('create', () => h.api.creates().length === 1
      ? json(201, preparedRetry)
      : json(200, { ...preparedRetry, ...change }));
    assert.equal((await h.session.resume(rollbackChoice)).kind, 'stale');
    const retried = await h.session.resume({ ...rollbackChoice, expectedHead: 7 });
    assert.equal(retried.kind, 'rejected');
    assert.deepEqual(h.api.restores(), []);
    assert.deepEqual(h.api.deletes(), []);
    assert.equal(h.lastRun().sessionId, null);
    h.dispose();
  }
});

test('a candidate claimed during the head check cannot be rolled back', async () => {
  const h = await harness();
  h.api.set('create', () => json(201, preparedRetry));
  h.api.set('ticket', () => json(201, { ...preparedRetry, prepared: false, running: true }));
  const result = await h.session.resume({ ...rollbackChoice, expectedHead: 7 });
  assert.equal(result.kind, 'rejected');
  assert.deepEqual(h.api.restores(), []);
  assert.deepEqual(h.api.deletes(), []);
  assert.equal(h.lastRun().sessionId, null);
  h.dispose();
});

test('a pending History continuation blocks sends through creation and restore', async () => {
  const candidate = deferred();
  const restoring = deferred();
  const h = await harness();
  h.api.set('create', call => JSON.parse(call.body).resume_session_id
    ? candidate.promise
    : json(201, { id: 'session-1', sse_ticket: 'ticket-1' }));
  h.api.set('restore', () => restoring.promise);
  const switching = h.session.resume({ conversationId: 'kept', rollbackTo: 4, expectedHead: 7 });
  const sending = await h.session.submit(draft('An unrelated change'));
  candidate.resolve(json(201, { id: 'kept', sse_ticket: 'ticket-2' }));
  await h.settle();
  assert.equal(h.api.restores().length, 1);
  assert.equal((await h.session.submit(draft('Another change'))).kind, 'rejected');
  assert.equal(await h.session.prepare(), false);
  restoring.resolve(json(200));
  assert.equal((await switching).kind, 'continued');
  assert.equal(sending.kind, 'rejected');
  assert.equal(h.api.prompts().length, 0);
  assert.equal(h.queueRow.hidden(), true);
  h.dispose();
});

test('a pending live or reload attachment blocks both sending and queueing', async () => {
  for (const reloaded of [false, true]) {
    const pending = deferred();
    const h = await harness();
    h.api.set('ticket', () => pending.promise);
    const attaching = h.session.attachExisting('session-7', { reloaded });
    const sending = await h.session.submit(draft('An unrelated change'));
    pending.resolve(json(201, { sse_ticket: 'ticket', stream_id: 'stream', running: true, stream_sequence: 1 }));
    assert.equal((await attaching).kind, 'attached');
    assert.equal(sending.kind, 'rejected');
    assert.equal(h.api.prompts().length, 0);
    assert.equal(h.api.creates().length, 0);
    assert.equal(h.queueRow.hidden(), true);
    h.dispose();
  }
});

test('a late resident response cannot attach after leaving the page', async () => {
  const h = await harness();
  const body = deferred();
  h.api.set('create', () => ({ ok: true, status: 200, json: () => body.promise }));
  const switching = h.session.resume({ conversationId: 'session-7' });
  await h.settle();
  await h.page.dispatchOnWindow('pagehide');
  body.resolve({ id: 'session-7', sse_ticket: 'ticket', running: true, stream_sequence: 1 });
  assert.equal((await switching).cancelled, true);
  assert.deepEqual(h.streams.sources, []);
  h.dispose();
});

test('leaving the selected History transcript cancels a pending restore before it writes', async () => {
  const head = deferred();
  const h = await harness({ responses: { artifact: () => head.promise,
    create: () => json(201, preparedRetry) } });
  const historyMessages = historyBox(['Earlier words']);
  historyMessages.isConnected = true;
  const switching = h.session.resume({ ...rollbackChoice, expectedHead: 7, historyMessages });
  await h.settle();
  historyMessages.isConnected = false;
  head.resolve(json(200, { version_seq: 7 }));
  assert.equal((await switching).cancelled, true);
  assert.deepEqual(h.api.restores(), []);
  assert.deepEqual(h.streams.sources, []);
  h.dispose();
});

test("a theme choice is saved without pretending the artifact version changed", async () => {
  const h = await harness();
  const events = [];
  h.page.document.body.addEventListener('jigsmith:library-look-changed', event => events.push(event.detail.artifactId));
  await h.session.submit(draft('Change the theme'));
  h.echo('Change the theme');
  h.emit({ type: 'agent_start' });
  h.emit({ type: 'jigsmith_interaction', kind: 'theme', blocking: true, requestId: 't1', pending: false, state: 'completed' });
  h.emit({ type: 'jigsmith_interaction', kind: 'theme', blocking: true, requestId: 't1', pending: false, state: 'completed' });
  h.emit({ type: 'agent_settled' });
  await h.settle();
  assert.deepEqual(events, ['art-1']);
  assert.equal(h.finished[0].themeSaved, true);
  assert.equal(h.finished[0].artifactSaved, false);
  assert.equal(h.finished[0].widgetSaved, false);
  assert.equal(h.finished[0].stateChanged, false);
  h.dispose();
});

test('a direct theme save notice suppresses its later SSE notice', async () => {
  const h = await harness();
  await h.session.submit(draft('Change the theme'));
  h.echo('Change the theme');
  h.emit({ type: 'agent_start' });
  const events = [];
  h.page.document.body.addEventListener('jigsmith:library-look-changed', event => events.push(event.detail));
  await h.page.document.body.dispatchEvent({
    type: 'jigsmith:library-look-changed', detail: { requestId: 't1' }
  });
  h.emit({ type: 'jigsmith_interaction', kind: 'theme', blocking: true, requestId: 't1', pending: false, state: 'completed' });
  assert.equal(events.length, 1);
  assert.equal(events[0].requestId, 't1');
  h.dispose();
});

test('only a saved theme summary in an attachment announces the library look change', async () => {
  for (const [outcome, expected] of [['saved', ['art-1']], ['unchanged', []], ['closed', []]]) {
    const h = await harness();
    h.api.set('ticket', () => json(201, { sse_ticket: 'ticket', stream_id: 'stream',
      transcript_html: `<section class="agent-questions agent-theme" data-theme-outcome="${outcome}"></section>`,
      running: false, stream_sequence: 0 }));
    const events = [];
    h.page.document.body.addEventListener('jigsmith:library-look-changed', event => events.push(event.detail.artifactId));
    await h.session.attachExisting('session-7', { reloaded: true });
    assert.deepEqual(events, expected);
    h.dispose();
  }
});

test('an expired committed theme still notifies the page', async () => {
  const h = await harness();
  await h.session.submit(draft('Change the theme'));
  h.echo('Change the theme');
  h.emit({ type: 'agent_start' });
  const events = [];
  h.page.document.body.addEventListener('jigsmith:library-look-changed', event => events.push(event.detail.artifactId));
  h.emit({ type: 'jigsmith_interaction', kind: 'theme', blocking: true, requestId: 't1', pending: false, state: 'expired', committed: true });
  assert.deepEqual(events, ['art-1']);
  h.dispose();
});

test('a theme change in a reconnect snapshot still notifies the page', async () => {
  const h = await harness();
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket', stream_id: 'stream',
    transcript_since: 0, transcript_html: '', running: true, stream_sequence: 5 }));
  await h.session.attachExisting('session-7', { reloaded: true });
  const events = [];
  h.page.document.body.addEventListener('jigsmith:library-look-changed', event => events.push(event.detail.artifactId));
  // Sequence 5 is inside the snapshot the observer already accounted for.
  h.stream().deliver({ type: 'jigsmith_interaction', kind: 'theme', blocking: true, requestId: 't1', pending: false, state: 'completed' }, { id: 5 });
  h.stream().deliver({ type: 'jigsmith_interaction', kind: 'theme', blocking: true, requestId: 't1', pending: false, state: 'completed' }, { id: 5 });
  assert.deepEqual(events, ['art-1']);
  h.dispose();
});

test('native widget saves notify this tool independently of the gallery card', async () => {
  const h = await harness();
  const events = [];
  h.page.document.body.addEventListener('jigsmith:home-widget-saved', event => events.push(event.detail.artifactId));
  await h.session.submit(draft('Add a Home Screen widget'));
  h.echo('Add a Home Screen widget');
  h.emit({ type: 'agent_start' });
  h.emit({ type: 'jigsmith_home_widget_saved', artifactId: 'other' });
  h.emit({ type: 'jigsmith_home_widget_saved', artifactId: 'art-1' });
  h.emit({ type: 'agent_settled' });
  await h.settle();
  assert.deepEqual(events, ['art-1']);
  assert.equal(h.finished[0].homeWidgetSaved, true);
  assert.equal(h.finished[0].widgetSaved, false);
  h.dispose();
});

test('ordinary JSON sends keep no submission header or abort query', async () => {
  const h = await harness({ responses: {
    create: () => json(201, { id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1' })
  } });
  const result = await h.session.submit(draft('Plain change'));
  assert.equal(result.kind, 'accepted');
  assert.deepEqual(h.api.promptHeaders()[0], {});
  await h.page.byId('modify-stop').click();
  await h.settle();
  assert.equal(h.api.posts('/abort')[0].query, '');
  h.dispose();
});

test('an attached draft names its send before HTTP and matches early SSE events', async () => {
  const promptGate = deferred();
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1',
      stream_id: 'stream-1', running: false, stream_sequence: 0
    }),
    prompt: () => promptGate.promise
  } });
  const pending = h.session.submit(attachedDraft('Make it blue'));
  await h.settle();
  assert.equal(h.api.prompts().length, 1, 'HTTP left only after the id was chosen');
  const headers = h.api.promptHeaders()[0];
  const id = headers['X-Jigsmith-Submission-ID'];
  assert.match(id, /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
  const query = new URLSearchParams(h.api.prompts()[0].query);
  assert.equal(query.get('idle_only'), '1');
  assert.equal(query.get('stream_id'), 'stream-1');
  assert.equal(query.get('submission_id'), null);
  const multipart = multipartOf(h.api.prompts()[0]);
  assert.equal(multipart.request.message, 'Make it blue');
  assert.equal(multipart.request.attachment_revision, 0);
  assert.deepEqual(JSON.parse(JSON.stringify(multipart.request.attachments)), [{ id: 'file-1' }]);
  assert.equal(multipart.files.length, 0);

  h.emit({ type: 'message_end', message: { role: 'user', content: 'Make it blue', timestamp: 11 }, submission_id: id });
  h.emit({ type: 'agent_settled', submission_id: id });
  await h.settle();
  assert.equal(h.finished.length, 1);
  assert.equal(h.finished[0].outcome, 'done');
  assert.equal(h.finished[0].complete, true);
  const bubbles = h.page.byId('messages').children.filter(node => node.classList?.contains('modify-message-user'));
  assert.equal(bubbles.length, 1);

  promptGate.resolve(acceptedSubmission());
  const result = await pending;
  await h.settle();
  assert.equal(result.kind, 'accepted');
  assert.equal(h.finished.length, 1, 'a late HTTP answer does not reopen a finished run');
  assert.equal(h.lastRun().phase, 'idle');
  assert.equal(h.api.prompts().length, 1);
  h.dispose();
});

test('a lost attached prompt answer refreshes through the ticket and holds the queue', async () => {
  const ticketGate = deferred();
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
    }),
    prompt: () => Promise.reject(new Error('network down')),
    ticket: call => {
      const query = new URLSearchParams(call.query);
      if (query.get('submission_id')) return ticketGate.promise;
      return json(201, { sse_ticket: 'ticket-2' });
    }
  } });
  const first = h.session.submit(attachedDraft('First attached change'));
  await h.settle();
  const id = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];
  assert.ok(id);
  const queued = await h.session.submit(attachedDraft('Second queued change'));
  assert.equal(queued.kind, 'queued');
  const ticketCall = h.api.tickets().find(call => new URLSearchParams(call.query).get('submission_id') === id);
  assert.ok(ticketCall, 'the lost answer asks the existing ticket');
  assert.equal(new URLSearchParams(ticketCall.query).get('stream_id'), 'stream-1');

  ticketGate.resolve(json(201, {
    sse_ticket: 'ticket-2', running: true, stream_sequence: 1,
    submission: { id, status: 'accepted', sequence: 1 }
  }));
  const result = await first;
  await h.settle();
  assert.equal(result.kind, 'accepted');
  assert.equal(h.lastRun().phase, 'working');
  assert.equal(h.queueRow.hidden(), false);
  assert.equal(h.queueRow.status(), 'Waiting for you to confirm sending this change.');

  h.emit({ type: 'message_end', message: { role: 'user', content: 'First attached change', timestamp: 1 }, submission_id: id });
  h.emit({ type: 'agent_settled', submission_id: id });
  await h.settle();
  assert.equal(h.finished.length, 1);
  assert.equal(h.finished[0].complete, false, 'a lost answer is not a complete stream');
  assert.equal(h.queueRow.hidden(), false);
  assert.equal(h.api.prompts().length, 1, 'the queued change never sends itself after uncertainty');
  h.dispose();
});

test('an uncertain attached draft reuses its exact id and frozen wire on retry', async () => {
  let promptCalls = 0;
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
    }),
    prompt: () => {
      promptCalls++;
      if (promptCalls === 1) return Promise.reject(new Error('network down'));
      return acceptedSubmission();
    },
    ticket: call => {
      const query = new URLSearchParams(call.query);
      if (query.get('submission_id')) return json(503, { error: 'unavailable' });
      return json(201, { sse_ticket: 'ticket-2' });
    }
  } });
  const first = await h.session.submit(attachedDraft('Retry me'));
  assert.equal(first.kind, 'held');
  assert.equal(h.finished[0].outcome, 'unknown');
  const firstCall = h.api.prompts()[0];
  const firstId = firstCall.headers['X-Jigsmith-Submission-ID'];

  const second = await h.session.submit(attachedDraft('Retry me'));
  assert.equal(second.kind, 'accepted');
  assert.equal(h.api.prompts().length, 2);
  const secondCall = h.api.prompts()[1];
  assert.equal(secondCall.headers['X-Jigsmith-Submission-ID'], firstId, 'unchanged retry keeps the id');
  assert.equal(secondCall.body.get('request'), firstCall.body.get('request'),
    'unchanged retry keeps the exact frozen request JSON');
  h.dispose();
});

test('an edited attached draft starts a new submission id', async () => {
  let promptCalls = 0;
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
    }),
    prompt: () => {
      promptCalls++;
      return promptCalls === 1 ? Promise.reject(new Error('lost')) : acceptedSubmission();
    },
    ticket: call => {
      const query = new URLSearchParams(call.query);
      if (query.get('submission_id')) return json(503, { error: 'unavailable' });
      return json(201, { sse_ticket: 'ticket-2' });
    }
  } });
  const first = await h.session.submit(attachedDraft('Original words'));
  assert.equal(first.kind, 'held');
  const firstId = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];
  const second = await h.session.submit(attachedDraft('Changed words'));
  assert.equal(second.kind, 'accepted');
  const secondId = h.api.promptHeaders()[1]['X-Jigsmith-Submission-ID'];
  assert.notEqual(secondId, firstId, 'a material edit is a new intent');
  h.dispose();
});

test('a queued attached draft keeps its own id and one bounded slot while admission waits', async () => {
  const firstGate = deferred();
  let promptCalls = 0;
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
    }),
    prompt: () => {
      promptCalls++;
      return promptCalls === 1 ? firstGate.promise : acceptedSubmission();
    }
  } });
  const first = h.session.submit(attachedDraft('First attached'));
  await h.settle();
  const firstId = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];
  const queued = await h.session.submit(attachedDraft('Second attached'));
  assert.equal(queued.kind, 'queued');
  const third = await h.session.submit(attachedDraft('Third attached'));
  assert.equal(third.kind, 'rejected', 'the one slot stays reserved through admission');
  assert.equal(h.api.prompts().length, 1);

  firstGate.resolve(acceptedSubmission());
  await first;
  h.emit({ type: 'message_end', message: { role: 'user', content: 'First attached', timestamp: 1 }, submission_id: firstId });
  h.emit({ type: 'agent_settled', submission_id: firstId });
  await h.settle();
  await h.settle();
  assert.equal(h.api.prompts().length, 2, 'a clean settle advances the queued attachment');
  const secondId = h.api.promptHeaders()[1]['X-Jigsmith-Submission-ID'];
  assert.ok(secondId);
  assert.notEqual(secondId, firstId, 'each queued intent has its own id');
  assert.equal(h.api.promptBodies()[1].message, 'Second attached');
  h.dispose();
});

test('a definitively refused attached send keeps its draft and the next send uses a new id', async () => {
  let promptCalls = 0;
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
    }),
    prompt: () => {
      promptCalls++;
      if (promptCalls === 1) return json(409, { error: 'Not accepted' }, { 'X-Jigsmith-Submission-Status': 'refused' });
      return acceptedSubmission();
    }
  } });
  const first = await h.session.submit(attachedDraft('Try once'));
  assert.equal(first.kind, 'rejected');
  assert.match(first.message, /Not accepted/);
  assert.equal(h.api.prompts().length, 1);
  const firstId = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];
  const second = await h.session.submit(attachedDraft('Try once'));
  assert.equal(second.kind, 'accepted');
  assert.notEqual(h.api.promptHeaders()[1]['X-Jigsmith-Submission-ID'], firstId,
    'a definitive refusal makes rotation safe');
  h.dispose();
});

test('a foreign turn or question is not attributed to an attached run', async () => {
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
    }),
    prompt: () => acceptedSubmission()
  } });
  const result = await h.session.submit(attachedDraft('Attached change'));
  assert.equal(result.kind, 'accepted');
  const id = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];

  h.emit({ type: 'message_end', message: { role: 'user', content: 'Attached change', timestamp: 1 }, submission_id: 'other-submission' });
  h.emit({ type: 'agent_settled', submission_id: 'other-submission' });
  h.emit({ type: 'jigsmith_interaction', kind: 'questions', blocking: true, requestId: 'q-foreign', pending: true, submission_id: 'other-submission' });
  await h.settle();
  assert.equal(h.finished.length, 0, 'a foreign turn does not close our run');
  assert.equal(h.lastRun().phase, 'working', 'a foreign question does not put our run in asking');
  assert.equal(h.lastRun().pending.includes('q-foreign'), true);

  h.emit({ type: 'message_end', message: { role: 'user', content: 'Attached change', timestamp: 2 }, submission_id: id });
  h.emit({ type: 'agent_settled', submission_id: id });
  await h.settle();
  assert.equal(h.finished.length, 1);
  assert.equal(h.finished[0].complete, false, 'the foreign echo made this run external');
  assert.equal(h.lastRun().phase, 'asking', 'our settlement does not clear a foreign question');
  assert.equal(h.lastRun().pending.includes('q-foreign'), true);
  h.dispose();
});

test('Stop names the attached run and settles as stopped', async () => {
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-9'
    }),
    prompt: () => acceptedSubmission()
  } });
  const result = await h.session.submit(attachedDraft('Stop me'));
  assert.equal(result.kind, 'accepted');
  const id = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];
  await h.page.byId('modify-stop').click();
  await h.settle();
  const abort = h.api.posts('/abort')[0];
  assert.ok(abort);
  const query = new URLSearchParams(abort.query);
  assert.equal(query.get('stream_id'), 'stream-9');
  assert.equal(query.get('submission_id'), id);

  h.emit({ type: 'agent_settled', submission_id: id });
  await h.settle();
  assert.equal(h.finished[0].outcome, 'stopped');
  h.dispose();
});

test('a trimmed reconnect resolves an attached run through the existing ticket and holds the queue', async () => {
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-7'
    }),
    prompt: () => acceptedSubmission(),
    ticket: call => {
      const query = new URLSearchParams(call.query);
      if (query.get('submission_id')) {
        return json(201, {
          sse_ticket: 'ticket-2', stream_id: 'stream-7', running: false, stream_sequence: 6,
          submission: { id: query.get('submission_id'), status: 'done', sequence: 6 }
        });
      }
      return json(201, { sse_ticket: 'ticket-2' });
    }
  } });
  await h.session.submit(attachedDraft('First attached'));
  const id = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];
  await h.session.submit(draft('Queued ordinary'));
  h.emit({ type: 'message_end', message: { role: 'user', content: 'First attached', timestamp: 1 }, submission_id: id });
  h.stream().fail();
  await h.ticks.advance(1000);
  await h.settle();
  const ticket = h.api.tickets().find(call => new URLSearchParams(call.query).get('submission_id'));
  assert.ok(ticket);
  assert.equal(new URLSearchParams(ticket.query).get('stream_id'), 'stream-7');
  assert.equal(h.finished.length, 1);
  assert.equal(h.finished[0].outcome, 'done');
  assert.equal(h.finished[0].complete, false, 'trimmed replay cannot prove a complete run');
  assert.equal(h.externalChanges.length > 0, true, 'the page refreshes the settled artifact');
  assert.equal(h.queueRow.hidden(), false);
  assert.equal(h.queueRow.sendHidden(), false, 'the held change waits for the person');
  assert.equal(h.api.prompts().length, 1, 'the queued change never advances automatically');
  h.dispose();
});


// --- bounded submission requests and late evidence (Exh-b81t) ---------------

test('an attached prompt whose headers never arrive times out and is held as uncertain', async () => {
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
    }),
    prompt: () => new Promise(() => {}),
    ticket: () => json(201, { sse_ticket: 'ticket-2' })
  } });
  let settled = null;
  const pending = h.session.submit(attachedDraft('Never answers')).then(result => { settled = result; return result; });
  await h.settle();
  const id = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];
  assert.ok(id);
  assert.equal(settled, null, 'no headers have arrived yet');

  await h.ticks.advance(60000);
  await h.settle();
  const result = await pending;
  assert.equal(result.kind, 'held');
  assert.match(result.message, /may not have reached/);
  assert.equal(h.finished[0].outcome, 'unknown');
  assert.equal(h.finished[0].complete, false);
  assert.equal(h.api.prompts().length, 1);
  const ticket = h.api.tickets().find(call => new URLSearchParams(call.query).get('submission_id') === id);
  assert.ok(ticket, 'the lost answer refreshes through the ticket');
  assert.equal(new URLSearchParams(ticket.query).get('stream_id'), 'stream-1');
  assert.ok(notices(h).some(text => /may not have reached/.test(text)));
  assert.equal(h.ticks.pending(), 0);
  h.dispose();
});

for (const loss of ['reject', 'timeout']) {
  for (const evidence of ['echo', 'settled']) {
    test(`a late prompt ${loss} after matching ${evidence} stays accepted`, async () => {
      const gate = deferred();
      const h = await harness({ responses: {
        create: () => json(201, {
          id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
        }),
        prompt: () => gate.promise,
        ticket: call => {
          const query = new URLSearchParams(call.query);
          if (query.get('submission_id')) return json(503, { error: 'unavailable' });
          return json(201, { sse_ticket: 'ticket-2' });
        }
      } });
      let settled = null;
      const pending = h.session.submit(attachedDraft('Change the heading')).then(result => { settled = result; return result; });
      await h.settle();
      const id = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];
      assert.ok(id);

      h.emit({ type: 'message_end', message: { role: 'user', content: 'Change the heading', timestamp: 11 }, submission_id: id });
      if (evidence === 'settled') h.emit({ type: 'agent_settled', submission_id: id });
      await h.settle();
      if (evidence === 'settled') {
        assert.equal(h.finished.length, 1);
        assert.equal(h.finished[0].outcome, 'done');
        assert.equal(h.finished[0].complete, true);
        assert.equal(h.lastRun().phase, 'idle');
      } else {
        assert.equal(h.finished.length, 0);
        assert.equal(h.lastRun().phase, 'sending');
      }

      if (loss === 'reject') gate.reject(new Error('network down'));
      else await h.ticks.advance(60000);
      await h.settle();
      const result = await pending;
      assert.equal(result.kind, 'accepted');
      assert.equal(settled.kind, 'accepted');
      assert.equal(h.api.prompts().length, 1);
      assert.equal(notices(h).some(text => /may not have reached/.test(text)), false,
        'positive matching SSE evidence is not downgraded by the late loss');
      assert.equal(h.api.tickets().some(call => new URLSearchParams(call.query).get('submission_id') === id), false,
        'matching evidence needs no ticket refresh');

      if (evidence === 'echo') {
        assert.equal(h.lastRun().phase, 'working');
        h.emit({ type: 'agent_settled', submission_id: id });
        await h.settle();
      }
      assert.equal(h.finished.length, 1);
      assert.equal(h.finished[0].outcome, 'done');
      assert.equal(h.finished[0].complete, true);
      assert.equal(h.ticks.pending(), 0);
      h.dispose();
    });
  }
}

test('matching SSE evidence arriving during a ticket wait is not downgraded by an unknown ticket', async () => {
  const ticketGate = deferred();
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
    }),
    prompt: () => Promise.reject(new Error('network down')),
    ticket: call => {
      const query = new URLSearchParams(call.query);
      if (query.get('submission_id')) return ticketGate.promise;
      return json(201, { sse_ticket: 'ticket-2' });
    }
  } });
  let settled = null;
  const pending = h.session.submit(attachedDraft('Second evidence')).then(result => { settled = result; return result; });
  await h.settle();
  const id = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];
  assert.ok(id);
  assert.equal(settled, null, 'the ticket refresh is still pending');

  h.emit({ type: 'message_end', message: { role: 'user', content: 'Second evidence', timestamp: 11 }, submission_id: id });
  h.emit({ type: 'agent_settled', submission_id: id });
  await h.settle();
  assert.equal(h.finished.length, 1);
  assert.equal(h.finished[0].outcome, 'done');
  assert.equal(h.finished[0].complete, true);

  ticketGate.resolve(json(503, { error: 'unavailable' }));
  await h.settle();
  const result = await pending;
  assert.equal(result.kind, 'accepted');
  assert.equal(notices(h).some(text => /may not have reached/.test(text)), false);
  assert.equal(h.finished.length, 1);
  assert.equal(h.finished[0].complete, true);
  h.dispose();
});

test('a refusal with a stalled body still refuses within the prompt deadline', async () => {
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
    }),
    prompt: () => ({
      ok: false,
      status: 409,
      headers: { get: name => String(name).toLowerCase() === 'x-jigsmith-submission-status' ? 'refused' : null },
      json: () => new Promise(() => {})
    })
  } });
  let settled = null;
  const pending = h.session.submit(attachedDraft('Refuse me')).then(result => { settled = result; return result; });
  await h.settle();
  const id = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];
  assert.ok(id);
  assert.equal(settled, null, 'the refusal body read is still pending');

  await h.ticks.advance(60000);
  await h.settle();
  const result = await pending;
  assert.equal(result.kind, 'rejected');
  assert.match(result.message, /could not accept/);
  assert.equal(h.lastRun().phase, 'idle');
  assert.equal(h.api.tickets().some(call => new URLSearchParams(call.query).get('submission_id') === id), false,
    'a definitive refusal does not ask the ticket');
  assert.equal(h.ticks.pending(), 0);

  h.api.set('prompt', () => acceptedSubmission());
  const next = await h.session.submit(attachedDraft('Refuse me'));
  assert.equal(next.kind, 'accepted');
  assert.notEqual(h.api.promptHeaders()[1]['X-Jigsmith-Submission-ID'], id,
    'a definitive refusal allows a new submission id');
  h.dispose();
});

test('a submission ticket body read is bounded by the ticket deadline', async () => {
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
    }),
    prompt: () => Promise.reject(new Error('network down')),
    ticket: call => {
      const query = new URLSearchParams(call.query);
      if (query.get('submission_id')) {
        return {
          ok: true,
          status: 201,
          headers: { get: () => null },
          json: () => new Promise(() => {})
        };
      }
      return json(201, { sse_ticket: 'ticket-2' });
    }
  } });
  let settled = null;
  const pending = h.session.submit(attachedDraft('Lost answer')).then(result => { settled = result; return result; });
  await h.settle();
  const id = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];
  assert.ok(id);
  const ticket = h.api.tickets().find(call => new URLSearchParams(call.query).get('submission_id') === id);
  assert.ok(ticket);
  assert.equal(settled, null, 'the ticket response body is still pending');

  await h.ticks.advance(10000);
  await h.settle();
  const result = await pending;
  assert.equal(result.kind, 'held');
  assert.equal(h.finished[0].outcome, 'unknown');
  assert.equal(h.finished[0].complete, false);
  assert.ok(notices(h).some(text => /may not have reached/.test(text)));
  assert.equal(h.ticks.pending(), 0);
  h.dispose();
});

for (const [kind, makeDraft] of [['ordinary', () => draft('Plain answer')], ['attached', () => attachedDraft('Attached answer')]]) {
  test(`a ${kind} prompt resolves on 202 headers without waiting for its body`, async () => {
    let bodyRead = false;
    const h = await harness({ responses: {
      create: () => json(201, {
        id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
      }),
      prompt: () => ({
        ok: true,
        status: 202,
        headers: { get: name => String(name).toLowerCase() === 'x-jigsmith-submission-status' ? 'accepted' : null },
        json: () => { bodyRead = true; return new Promise(() => {}); }
      })
    } });
    const result = await h.session.submit(makeDraft());
    assert.equal(result.kind, 'accepted');
    assert.equal(bodyRead, false, 'a success body is never read');
    assert.equal(h.ticks.pending(), 0, 'the prompt deadline is cleared when its headers arrive');
    h.dispose();
  });
}

test('a queued attached entry is not lost while its headers wait for a newer draft', async () => {
  const secondGate = deferred();
  let promptCalls = 0;
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
    }),
    prompt: () => {
      promptCalls++;
      if (promptCalls === 1) return json(202, { accepted: true });
      return secondGate.promise;
    },
    ticket: call => {
      const query = new URLSearchParams(call.query);
      if (query.get('submission_id')) return json(503, { error: 'unavailable' });
      return json(201, { sse_ticket: 'ticket-2' });
    }
  } });
  assert.equal((await h.session.submit(draft('First ordinary'))).kind, 'accepted');
  assert.equal((await h.session.submit(attachedDraft('Queued attached'))).kind, 'queued');
  h.echo('First ordinary');
  h.emit({ type: 'agent_settled' });
  await h.settle();
  await h.settle();
  assert.equal(h.api.prompts().length, 2, 'the queued attached send left');
  const secondId = h.api.promptHeaders()[1]['X-Jigsmith-Submission-ID'];
  assert.ok(secondId);
  assert.equal(h.queueRow.hidden(), false, 'the queued entry stays reserved while its headers wait');
  assert.equal(h.queueRow.prompt(), 'Queued attached — files: notes.txt');

  const newer = await h.session.submit(attachedDraft('Newer attached'));
  assert.equal(newer.kind, 'rejected');
  assert.match(newer.message, /already waiting/);
  assert.equal(h.api.prompts().length, 2, 'the newer draft cannot displace or send the queued entry');
  assert.equal(h.queueRow.prompt(), 'Queued attached — files: notes.txt');

  secondGate.reject(new Error('network down'));
  await h.settle();
  await h.settle();
  assert.equal(h.queueRow.hidden(), false);
  assert.equal(h.queueRow.prompt(), 'Queued attached — files: notes.txt');
  assert.equal(h.queueRow.status(), 'The request may not have reached the agent. Check the conversation before sending it again.');
  assert.equal(h.queueRow.restoreHidden(), false);
  await h.queueRow.restore();
  assert.equal(h.restored.at(-1).text, 'Queued attached');
  assert.equal(h.api.prompts().length, 2);
  h.dispose();
});

// --- smaller browser attachment transport (Exh-b81t) -----------------------

test('a mixed selection sends saved ids and new files in draft order as multipart', async () => {
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1',
      attachments: [{ id: 'saved-1', name: 'shot.png', mime_type: 'image/png', size: 10 }],
      attachment_revision: 4
    })
  } });
  const csv = new File(['a,b\n1,2\n'], 'rows.csv', { type: 'text/csv' });
  const notes = new File(['hello'], 'notes.txt', { type: 'text/plain' });
  const mark = { id: 'm1', number: 1, generation: 1, versionSeq: 7, gesture: 'point',
    rect: { x: 0, y: 0, width: 1, height: 1 }, elements: [], detached: false, note: 'Rename this' };
  const result = await h.session.submit({
    ...draft('Compare these', [mark]),
    id: 'mixed-draft', attachmentRevision: 4,
    attachments: [
      { id: 'saved-1', name: 'shot.png', mime_type: 'image/png', size: 10 },
      { file: csv, name: 'rows.csv', mime_type: 'text/csv', size: 8 },
      { file: notes, name: 'notes.txt', mime_type: 'text/plain', size: 5 }
    ]
  });
  assert.equal(result.kind, 'accepted');
  const call = h.api.prompts()[0];
  assert.ok(call.headers['X-Jigsmith-Submission-ID']);
  const { request, files } = multipartOf(call);
  assert.equal(request.message, 'Compare these\nMark 1: Rename this');
  assert.equal(request.attachment_revision, 4);
  assert.deepEqual(JSON.parse(JSON.stringify(request.attachments)),
    [{ id: 'saved-1' }, { file: 0 }, { file: 1 }]);
  assert.deepEqual(files.map(file => [file.name, file.type, file.size]), [
    ['rows.csv', 'text/csv', 8],
    ['notes.txt', 'text/plain', 5]
  ]);
  assert.equal(await files[0].text(), 'a,b\n1,2\n');
  assert.equal(await files[1].text(), 'hello');
  h.dispose();
});

test('an explicit empty selection clears active files through multipart, then stays JSON when none are active', async () => {
  const seen = [];
  const h = await harness({ onAttachments: state => seen.push(state), responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1',
      attachments: [{ id: 'att-1', name: 'one.txt', mime_type: 'text/plain', size: 3 }],
      attachment_revision: 2
    })
  } });
  const clear = await h.session.submit({
    ...draft('Use none'), attachmentRevision: 2, attachments: []
  });
  assert.equal(clear.kind, 'accepted');
  const id = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];
  assert.ok(id);
  const { request, files } = multipartOf(h.api.prompts()[0]);
  assert.deepEqual(JSON.parse(JSON.stringify(request.attachments)), []);
  assert.equal(request.attachment_revision, 2);
  assert.equal(files.length, 0);

  h.emit({ type: 'message_end', message: { role: 'user', content: 'Use none', timestamp: 1 },
    attachments: [], attachment_revision: 3, attachments_inherited: false, submission_id: id });
  h.emit({ type: 'agent_settled', submission_id: id });
  await h.settle();
  assert.deepEqual(JSON.parse(JSON.stringify(seen.at(-1))), { attachments: [], revision: 3 });

  const next = await h.session.submit({
    ...draft('After clearing'), attachmentRevision: 3, attachments: []
  });
  assert.equal(next.kind, 'accepted');
  assert.equal(typeof h.api.prompts()[1].body, 'string');
  const body = JSON.parse(h.api.prompts()[1].body);
  assert.equal(body.message, 'After clearing');
  assert.equal('attachments' in body, false);
  assert.equal('attachment_revision' in body, false);
  assert.deepEqual(h.api.promptHeaders()[1], {});
  h.dispose();
});

test('a changed File with the same name rotates the id, while an unchanged retry freezes its request including timezone', async () => {
  let zone = 'UTC';
  const intl = { DateTimeFormat: () => ({ resolvedOptions: () => ({ timeZone: zone }) }) };
  let promptCalls = 0;
  const h = await harness({ intl, responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
    }),
    prompt: () => {
      promptCalls++;
      if (promptCalls === 1) return Promise.reject(new Error('network down'));
      return acceptedSubmission();
    },
    ticket: call => {
      const query = new URLSearchParams(call.query);
      if (query.get('submission_id')) return json(503, { error: 'unavailable' });
      return json(201, { sse_ticket: 'ticket-2' });
    }
  } });
  const firstFile = new File(['same bytes'], 'rows.csv', { type: 'text/csv' });
  const hiddenMark = draft('Retry me');
  const snapshot = {
    ...hiddenMark, id: 'frozen-draft', attachmentRevision: 0,
    attachments: [{ file: firstFile, name: 'rows.csv', mime_type: 'text/csv', size: 10 }]
  };
  const first = await h.session.submit(snapshot);
  assert.equal(first.kind, 'held');
  const firstCall = h.api.prompts()[0];
  const firstId = firstCall.headers['X-Jigsmith-Submission-ID'];
  assert.equal(JSON.parse(firstCall.body.get('request')).time_zone, 'UTC');

  zone = 'Europe/Oslo';
  const retry = await h.session.submit(snapshot);
  assert.equal(retry.kind, 'accepted');
  const secondCall = h.api.prompts()[1];
  assert.equal(secondCall.headers['X-Jigsmith-Submission-ID'], firstId);
  assert.equal(secondCall.body.get('request'), firstCall.body.get('request'),
    'the retry keeps the original request JSON, including its timezone');
  assert.equal(await multipartOf(secondCall).files[0].text(), 'same bytes');

  const otherFile = new File(['same bytes'], 'rows.csv', { type: 'text/csv' });
  h.emit({ type: 'message_end', message: { role: 'user', content: 'Retry me', timestamp: 1 },
    submission_id: secondCall.headers['X-Jigsmith-Submission-ID'] });
  h.emit({ type: 'agent_settled', submission_id: secondCall.headers['X-Jigsmith-Submission-ID'] });
  await h.settle();

  const changed = await h.session.submit({
    ...snapshot, attachments: [{ file: otherFile, name: 'rows.csv', mime_type: 'text/csv', size: 10 }]
  });
  assert.equal(changed.kind, 'accepted');
  assert.notEqual(h.api.promptHeaders()[2]['X-Jigsmith-Submission-ID'], firstId,
    'another File with the same filename is a different intent');
  h.dispose();
});

test('a queued selection keeps its files and marks when held by a stale cross-tab revision', async () => {
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1',
      attachments: [{ id: 'att-1', name: 'shot.png', mime_type: 'image/png', size: 10 }],
      attachment_revision: 1
    })
  } });
  const first = await h.session.submit({
    ...draft('First change'), attachmentRevision: 1,
    attachments: [{ id: 'att-1', name: 'shot.png', mime_type: 'image/png', size: 10 }]
  });
  assert.equal(first.kind, 'accepted');
  const firstId = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];
  const mark = { id: 'm2', number: 2, generation: 1, versionSeq: 7, gesture: 'point',
    rect: { x: 0, y: 0, width: 1, height: 1 }, elements: [], detached: false, note: 'Keep this' };
  const queued = await h.session.submit({
    ...draft('Second queued', [mark]), id: 'queued-stale', attachmentRevision: 1,
    attachments: [{ id: 'att-1', name: 'shot.png', mime_type: 'image/png', size: 10 }]
  });
  assert.equal(queued.kind, 'queued');

  h.emit({ type: 'message_end', message: { role: 'user', content: 'Another change', timestamp: 5 },
    attachments: [{ id: 'att-2', name: 'other.csv', mime_type: 'text/csv', size: 12 }],
    attachment_revision: 2 });
  assert.equal(h.queueRow.status(), 'Waiting for you to confirm sending this change.');
  assert.equal(h.queueRow.sendHidden(), true);

  h.emit({ type: 'message_end', message: { role: 'user', content: 'First change', timestamp: 1 },
    submission_id: firstId });
  h.emit({ type: 'agent_settled', submission_id: firstId });
  await h.settle();
  assert.equal(h.api.prompts().length, 1, 'the stale queued change does not send itself');

  await h.queueRow.restore();
  assert.equal(h.restored.length, 1);
  assert.equal(h.restored[0].attachmentRevision, 1);
  assert.deepEqual(JSON.parse(JSON.stringify(h.restored[0].attachments)),
    [{ id: 'att-1', name: 'shot.png', mime_type: 'image/png', size: 10 }]);
  assert.equal(h.restored[0].marks.length, 1);
  assert.equal(h.restored[0].marks[0].note, 'Keep this');
  const held = await h.session.submit(h.restored[0]);
  assert.equal(held.kind, 'held');
  assert.equal(h.api.prompts().length, 1, 'a stale fresh selection is held before HTTP');

  const updated = await h.session.submit({
    ...h.restored[0], attachmentRevision: 2,
    attachments: [{ id: 'att-2', name: 'other.csv', mime_type: 'text/csv', size: 12 }]
  });
  assert.equal(updated.kind, 'accepted');
  const { request } = multipartOf(h.api.prompts()[1]);
  assert.equal(request.attachment_revision, 2);
  assert.deepEqual(JSON.parse(JSON.stringify(request.attachments)), [{ id: 'att-2' }]);
  h.dispose();
});

test('a queued change shows compact safe file names while keeping its text and restored names', async () => {
  const h = await harness();
  await h.session.submit(draft('First change'));
  const longBase = 'A'.repeat(40) + '.csv';
  const originalNames = ['folder/' + longBase, 'bad\nname.txt', 'shot.png'];
  const attachments = [
    { id: 'att-1', name: originalNames[0], mime_type: 'text/csv', size: 44 },
    { id: 'att-2', name: originalNames[1], mime_type: 'text/plain', size: 4 },
    { id: 'att-3', name: originalNames[2], mime_type: 'image/png', size: 10 }
  ];
  const queued = await h.session.submit({
    ...draft('Second change'), id: 'queued-files', attachmentRevision: 0, attachments
  });
  assert.equal(queued.kind, 'queued');

  const prompt = h.queueRow.prompt();
  assert.match(prompt, /^Second change/);
  assert.match(prompt, /A{27}…/);
  assert.match(prompt, /bad name\.txt/);
  assert.match(prompt, /1 more file/);
  assert.doesNotMatch(prompt, /folder\//);
  assert.doesNotMatch(prompt, new RegExp(longBase));

  h.echo('First change');
  h.emit({ type: 'agent_end', willRetry: false,
    messages: [{ role: 'assistant', stopReason: 'error', errorMessage: 'provider down' }] });
  h.emit({ type: 'agent_settled' });
  await h.settle();
  assert.equal(h.queueRow.restoreHidden(), false);

  await h.queueRow.restore();
  assert.equal(h.restored.length, 1);
  assert.equal(h.restored[0].text, 'Second change', 'normal text is unchanged');
  assert.deepEqual(h.restored[0].attachments.map(item => item.name), originalNames,
    'the draft keeps the original names for restore');
  assert.equal(h.queueRow.hidden(), true);
  h.dispose();
});

test('removing a queued file holds the change for review and keeps it visible as unavailable on restore', async () => {
  const active = { id: 'att-1', name: 'shot.png', mime_type: 'image/png', size: 10 };
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1',
      attachments: [active], attachment_revision: 1
    })
  } });
  const first = await h.session.submit({
    ...draft('First change'), attachmentRevision: 1, attachments: [active]
  });
  assert.equal(first.kind, 'accepted');
  const queued = await h.session.submit({
    ...draft('Second change'), id: 'queued-removed', attachmentRevision: 1, attachments: [active]
  });
  assert.equal(queued.kind, 'queued');
  const firstId = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];
  assert.ok(firstId);

  h.session.reportAttachmentRemoval('att-1');
  assert.equal(h.queueRow.status(), 'Waiting for you to confirm sending this change.');
  assert.equal(h.queueRow.sendHidden(), true);
  assert.match(h.queueRow.prompt(), /shot\.png/);

  h.emit({ type: 'message_end', message: { role: 'user', content: 'First change', timestamp: 1 },
    submission_id: firstId });
  h.emit({ type: 'agent_settled', submission_id: firstId });
  await h.settle();
  assert.equal(h.api.prompts().length, 1, 'the stale queued change does not send itself');

  await h.queueRow.restore();
  assert.equal(h.restored.length, 1);
  assert.equal(h.restored[0].attachments[0].name, 'shot.png');
  assert.equal(h.restored[0].attachments[0].unavailable, true,
    'the restored draft shows the removed file as unavailable');
  h.dispose();
});

test('the active set follows open, ticket and accepted echoes, ignoring stale revisions and reflecting removal', async () => {
  const seen = [];
  let reconnect = false;
  const h = await harness({ onAttachments: state => seen.push(state), responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1',
      attachments: [{ id: 'att-1', name: 'one.txt', mime_type: 'text/plain', size: 3 }],
      attachment_revision: 2
    }),
    ticket: () => {
      reconnect = true;
      return json(201, {
        sse_ticket: 'ticket-2', stream_id: 'stream-1', running: false, stream_sequence: 5,
        attachments: [{ id: 'att-5', name: 'five.txt', mime_type: 'text/plain', size: 5 }],
        attachment_revision: 5
      });
    }
  } });
  await h.session.prepare();
  assert.deepEqual(JSON.parse(JSON.stringify(seen.at(-1))), {
    attachments: [{ id: 'att-1', name: 'one.txt', mime_type: 'text/plain', size: 3 }],
    revision: 2
  });
  await h.session.submit(draft('Start'));
  const one = { id: 'att-1', name: 'one.txt', mime_type: 'text/plain', size: 3 };
  const three = { id: 'att-3', name: 'three.txt', mime_type: 'text/plain', size: 5 };
  h.emit({ type: 'message_end', message: { role: 'user', content: 'Start', timestamp: 1 },
    attachments: [one, three], attachment_revision: 3 });
  assert.deepEqual(JSON.parse(JSON.stringify(seen.at(-1))), {
    attachments: [one, three], revision: 3
  });
  h.emit({ type: 'message_end', message: { role: 'user', content: 'Older', timestamp: 2 },
    attachments: [one], attachment_revision: 2 });
  assert.equal(seen.at(-1).revision, 3, 'an older report cannot rewind the active set');
  h.emit({ type: 'message_end', message: { role: 'user', content: 'Conflict', timestamp: 3 },
    attachments: [one], attachment_revision: 3 });
  assert.equal(seen.at(-1).attachments.length, 2, 'one revision cannot name two sets');
  h.emit({ type: 'message_end', message: { role: 'user', content: 'Cleared', timestamp: 4 },
    attachments: [], attachment_revision: 4 });
  assert.deepEqual(JSON.parse(JSON.stringify(seen.at(-1))), { attachments: [], revision: 4 });

  h.stream().fail();
  await h.ticks.advance(1000);
  await h.settle();
  assert.equal(reconnect, true);
  assert.deepEqual(JSON.parse(JSON.stringify(seen.at(-1))), {
    attachments: [{ id: 'att-5', name: 'five.txt', mime_type: 'text/plain', size: 5 }],
    revision: 5
  });
  await h.session.reportAttachmentRemoval('att-5');
  assert.equal(seen.at(-1).attachments[0].unavailable, true);
  assert.equal(seen.at(-1).revision, 5);
  h.dispose();
});

test('a cold resume starts without the previous process files', async () => {
  let creates = 0;
  const h = await harness({ responses: {
    create: call => {
      creates++;
      if (JSON.parse(call.body).resume_session_id) {
        return json(201, { id: 'session-2', artifact_id: 'art-1', sse_ticket: 'ticket-2',
          attachments: [], attachment_revision: 0 });
      }
      return json(201, { id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1',
        attachments: [{ id: 'att-old', name: 'old.txt', mime_type: 'text/plain', size: 3 }],
        attachment_revision: 3 });
    }
  } });
  await h.session.prepare();
  assert.equal(h.attachmentStates.at(-1).revision, 3);
  const resumed = await h.session.resume({
    conversationId: 'session-1', historyMessages: historyBox(['Earlier words'])
  });
  assert.equal(resumed.kind, 'continued');
  assert.equal(creates, 2);
  assert.deepEqual(JSON.parse(JSON.stringify(h.attachmentStates.at(-1))),
    { attachments: [], revision: 0 });

  const result = await h.session.submit(draft('After resume'));
  assert.equal(result.kind, 'accepted');
  assert.equal(typeof h.api.prompts()[0].body, 'string');
  const body = JSON.parse(h.api.prompts()[0].body);
  assert.equal('attachments' in body, false);
  assert.equal('attachment_revision' in body, false);
  assert.deepEqual(h.api.promptHeaders()[0], {});
  h.dispose();
});
// --- review regressions for the smaller attachment lifecycle (Exh-b81t) ----

test('a foreign stamped turn or question cannot claim an ordinary send', async () => {
  const refused = deferred();
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
    }),
    prompt: () => refused.promise
  } });
  const pending = h.session.submit(draft('Make it blue'));
  await h.settle();
  h.emit({ type: 'message_end',
    message: { role: 'user', content: [{ type: 'text', text: 'Make it blue' }], timestamp: 1 },
    submission_id: 'other-submission' });
  h.emit({ type: 'jigsmith_artifact_saved', artifactId: 'art-1', action: 'updated',
    submission_id: 'other-submission' });
  h.emit({ type: 'agent_end', willRetry: false,
    messages: [{ role: 'assistant', stopReason: 'error', errorMessage: 'foreign' }],
    submission_id: 'other-submission' });
  h.emit({ type: 'extension_error', error: 'foreign', submission_id: 'other-submission' });
  h.emit({ type: 'agent_settled', submission_id: 'other-submission' });
  await h.settle();
  assert.equal(h.finished.length, 0, 'a foreign settlement never closes an ordinary run');
  assert.equal(h.lastRun().phase, 'sending');
  assert.ok(notices(h).some(text => /Another request reached/.test(text)),
    'the foreign turn still marks this ordinary run as externally worked on');

  h.questionCards.set('agent-interaction-q-foreign', {
    querySelector: selector => selector === 'form' ? {} : null
  });
  h.emit({ type: 'jigsmith_interaction', kind: 'questions', blocking: true,
    requestId: 'q-foreign', pending: true, submission_id: 'other-submission' });
  await h.settle();
  assert.equal(h.lastRun().phase, 'sending', 'a foreign question does not make this run ask');
  assert.ok(h.lastRun().pending.includes('q-foreign'), 'the foreign question stays visible');

  refused.resolve(json(409, { error: 'Not accepted' },
    { 'X-Jigsmith-Submission-Status': 'refused' }));
  const result = await pending;
  assert.equal(result.kind, 'rejected');
  assert.equal(h.finished.length, 0, 'the foreign turn never became a completed result');
  h.dispose();
});

for (const [label, failureResponse] of [
  ['a stalled body', () => ({ ok: true, status: 201, headers: { get: () => null },
    json: () => new Promise(() => {}) })],
  ['invalid JSON', () => ({ ok: true, status: 201, headers: { get: () => null },
    json: async () => { throw new Error('bad JSON'); } })]
]) {
  test(`a reconnect ticket with ${label} retries instead of stranding the run`, async () => {
    let ticketCalls = 0;
    const h = await harness({ responses: {
      create: () => json(201, {
        id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
      }),
      prompt: () => acceptedSubmission(),
      ticket: () => {
        ticketCalls++;
        if (ticketCalls === 1) return failureResponse();
        return json(201, { sse_ticket: 'ticket-2', stream_id: 'stream-1',
          running: true, stream_sequence: 1 });
      }
    } });
    const result = await h.session.submit(attachedDraft('Keep running'));
    assert.equal(result.kind, 'accepted');
    h.stream().fail();
    await h.ticks.advance(1000);
    if (label === 'a stalled body') await h.ticks.advance(10000);
    await h.settle();
    assert.equal(ticketCalls, 1);
    assert.equal(h.streams.sources.length, 1, 'no stream opens without a ticket');
    assert.ok(h.ticks.pending() > 0, 'another reconnect is scheduled');
    assert.equal(h.lastRun().phase, 'working', 'the run is not permanently stranded');

    await h.ticks.advance(2000);
    await h.settle();
    assert.equal(ticketCalls, 2);
    assert.equal(h.streams.sources.length, 2);
    assert.equal(h.streams.latest().ticket, 'ticket-2');
    h.dispose();
  });
}

test('a reconnect ticket restores and clears its pending interaction snapshot', async () => {
  let tickets = 0;
  let submissionId = '';
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
    }),
    prompt: () => acceptedSubmission(),
    ticket: call => {
      tickets++;
      const query = new URLSearchParams(call.query);
      assert.equal(query.get('submission_id'), submissionId);
      assert.equal(query.get('stream_id'), 'stream-1');
      assert.equal(query.get('artifact_id'), 'art-1');
      return json(201, {
        sse_ticket: 'ticket-' + (tickets + 1), stream_id: 'stream-1',
        running: true, stream_sequence: 1,
        submission: {
          id: submissionId, status: 'accepted', sequence: 1,
          pending_interactions: tickets === 1
            ? [{ type: 'jigsmith_interaction', kind: 'questions', blocking: true,
              requestId: 'q-snapshot', pending: true }]
            : []
        }
      });
    }
  } });
  const result = await h.session.submit(attachedDraft('Ask before continuing'));
  assert.equal(result.kind, 'accepted');
  submissionId = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];
  h.questionCards.set('agent-interaction-q-snapshot', {
    querySelector: selector => selector === 'form' ? {} : null
  });

  h.emit({ type: 'jigsmith_interaction', kind: 'questions', blocking: true,
    requestId: 'q-old', pending: true, submission_id: submissionId });
  await h.settle();
  assert.ok(h.lastRun().pending.includes('q-old'));

  h.stream().fail();
  await h.ticks.advance(1000);
  await h.settle();
  assert.deepEqual([...h.lastRun().pending], ['q-snapshot']);
  assert.equal(h.lastRun().phase, 'asking');

  h.stream().fail();
  await h.ticks.advance(2000);
  await h.settle();
  assert.deepEqual([...h.lastRun().pending], [], 'an empty snapshot clears the stale question');
  assert.equal(h.lastRun().phase, 'working');
  h.dispose();
});

for (const durable of [true, false]) {
  test(`a lost attached send on a replaced process recovers durable=${durable} from History`, async () => {
    const h = await harness({ responses: {
      create: () => json(201, {
        id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
      }),
      prompt: () => Promise.reject(new Error('network down')),
      ticket: call => {
        const query = new URLSearchParams(call.query);
        if (query.get('submission_id')) return json(409, { process_lost: true, durable });
        return json(201, { sse_ticket: 'ticket-2' });
      }
    } });
    const result = await h.session.submit(attachedDraft('Lost but maybe saved'));
    await h.settle();
    const id = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];
    const lookup = h.api.tickets().find(call => new URLSearchParams(call.query).get('submission_id') === id);
    assert.ok(lookup, 'the lost answer asked the ticket route by submission id');
    const query = new URLSearchParams(lookup.query);
    assert.equal(query.get('stream_id'), 'stream-1');
    assert.equal(query.get('artifact_id'), 'art-1');
    assert.equal(h.finished.length, 1);
    assert.equal(h.finished[0].outcome, durable ? 'done' : 'unknown');
    assert.equal(h.finished[0].complete, false, 'a lost process never promises Undo');
    assert.equal(h.lastRun().sessionId, null, 'the replaced process is dropped');

    if (durable) {
      assert.equal(result.kind, 'accepted');
      assert.equal(h.externalChanges.length > 0, true, 'the settled result refreshes the artifact');
      assert.equal(notices(h).some(text => /may not have reached/.test(text)), false);
    } else {
      assert.equal(result.kind, 'held');
      assert.match(result.message, /may not have reached/);
      assert.ok(notices(h).some(text => /may not have reached/.test(text)),
        'an uncertain lost process says the outcome is unknown');
    }
    h.dispose();
  });
}

test('a process lost after an accepted attached turn preserves its question and holds the queue', async () => {
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
    }),
    prompt: () => acceptedSubmission(),
    ticket: call => {
      const query = new URLSearchParams(call.query);
      if (query.get('submission_id')) return json(409, { process_lost: true, durable: false });
      return json(201, { sse_ticket: 'ticket-2' });
    }
  } });
  const active = [{ id: 'att-1', name: 'notes.txt', mime_type: 'text/plain', size: 5 }];
  const first = await h.session.submit({
    ...draft('First change'), attachmentRevision: 0, attachments: active
  });
  assert.equal(first.kind, 'accepted');
  const firstId = h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'];
  const queued = await h.session.submit({
    ...draft('Second change'), id: 'queued-second', attachmentRevision: 0, attachments: active
  });
  assert.equal(queued.kind, 'queued');
  h.questionCards.set('agent-interaction-q-keep', {
    querySelector: selector => selector === 'form' ? {} : null
  });
  h.emit({ type: 'jigsmith_interaction', kind: 'questions', blocking: true,
    requestId: 'q-keep', pending: true, submission_id: firstId });
  await h.settle();
  assert.equal(h.lastRun().phase, 'asking');

  h.emit({ type: 'jigsmith_session_closed' });
  await h.settle();
  const lookup = h.api.tickets().find(call => new URLSearchParams(call.query).get('submission_id') === firstId);
  assert.ok(lookup, 'process loss looks the submission up by id');
  const query = new URLSearchParams(lookup.query);
  assert.equal(query.get('stream_id'), 'stream-1');
  assert.equal(query.get('artifact_id'), 'art-1');
  assert.equal(h.finished[0].outcome, 'unknown');
  assert.equal(h.finished[0].complete, false);
  assert.equal(h.lastRun().sessionId, null);
  assert.equal(h.queueRow.hidden(), false);
  assert.equal(h.queueRow.sendHidden(), true, 'the queued change requires review before another send');
  assert.equal(h.queueRow.restoreHidden(), false);
  assert.ok(h.lastRun().pending.includes('q-keep'), 'the unresolved question stays in place');
  h.dispose();
});

test('a live attachment snapshot advances the active revision and holds a queued selection', async () => {
  const active = { id: 'att-1', name: 'shot.png', mime_type: 'image/png', size: 10 };
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1',
      attachments: [active], attachment_revision: 1
    })
  } });
  const first = await h.session.submit({
    ...draft('First change'), attachmentRevision: 1, attachments: [active]
  });
  assert.equal(first.kind, 'accepted');
  const queued = await h.session.submit({
    ...draft('Second change'), id: 'queued-removed', attachmentRevision: 1, attachments: [active]
  });
  assert.equal(queued.kind, 'queued');

  const removed = { ...active, unavailable: true };
  h.emit({ type: 'jigsmith_attachments', attachments: [removed], attachment_revision: 2 });
  assert.deepEqual(JSON.parse(JSON.stringify(h.attachmentStates.at(-1))),
    { attachments: [removed], revision: 2 });
  assert.equal(h.queueRow.status(), 'Waiting for you to confirm sending this change.');
  assert.equal(h.queueRow.sendHidden(), true);

  h.emit({ type: 'jigsmith_attachments', attachments: [], attachment_revision: 3 });
  assert.deepEqual(JSON.parse(JSON.stringify(h.attachmentStates.at(-1))),
    { attachments: [], revision: 3 }, 'an authoritative clear lands immediately');
  h.dispose();
});

test('an invalid attachment refusal keeps its actionable error and the draft editable', async () => {
  let promptCalls = 0;
  const h = await harness({ responses: {
    create: () => json(201, {
      id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1', stream_id: 'stream-1'
    }),
    prompt: () => {
      promptCalls++;
      if (promptCalls === 1) {
        return json(400, { error: 'The file is not valid UTF-8.', code: 'invalid_attachment' });
      }
      return acceptedSubmission();
    }
  } });
  const first = await h.session.submit(attachedDraft('Use this file'));
  assert.equal(first.kind, 'rejected');
  assert.equal(first.message, 'The file is not valid UTF-8.');
  assert.equal(h.lastRun().phase, 'idle');
  assert.equal(notices(h).some(text => /may not have reached/.test(text)), false,
    'a definite validation refusal is not hidden behind uncertainty');
  assert.equal(h.api.tickets().some(call => new URLSearchParams(call.query).get('submission_id')), false,
    'a validation refusal does not ask the ticket route');

  const second = await h.session.submit(attachedDraft('Use this file'));
  assert.equal(second.kind, 'accepted');
  assert.notEqual(h.api.promptHeaders()[1]['X-Jigsmith-Submission-ID'],
    h.api.promptHeaders()[0]['X-Jigsmith-Submission-ID'],
    'the preserved draft can be sent again as a new request');
  h.dispose();
});
