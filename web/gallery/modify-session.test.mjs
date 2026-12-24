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
const outcomePath = fileURLToPath(new URL('./modify-outcome.js', import.meta.url));

const json = (status, body = {}, headers = {}) => ({
  ok: status < 400,
  status,
  headers: {
    get: name => {
      const key = Object.keys(headers).find(item => item.toLowerCase() === String(name).toLowerCase());
      return key === undefined ? null : headers[key];
    }
  },
  json: async () => body
});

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
    const call = { path, query, method: options.method || 'GET', body: options.body, signal: options.signal, headers: options.headers || {} };
    calls.push(call);
    if (call.method === 'POST' && path === '/api/agent/sessions') {
      return (overrides.create || (() => json(201, { id: 'session-1', artifact_id: 'art-1', sse_ticket: 'ticket-1' })))(call);
    }
    if (call.method === 'POST' && path.endsWith('/ticket')) {
      return (overrides.ticket || (() => json(201, { sse_ticket: 'ticket-2' })))(call);
    }
    if (call.method === 'POST' && path.endsWith('/prompt')) {
      return overrides.prompt ? overrides.prompt(call) : json(202, { accepted: true, turn_id: 'turn-1' });
    }
    if (call.method === 'POST' && path.endsWith('/abort')) return answer('abort', call);
    if (call.method === 'PUT' && path.endsWith('/privacy')) return answer('privacy', call);
    if (call.method === 'GET' && path.endsWith('/privacy')) return answer('privacyReport', call);
    if (call.method === 'POST' && path.includes('/versions/') && path.endsWith('/restore')) {
      return answer('restore', call);
    }
    if (call.method === 'GET' && path === '/api/artifacts/art-1') {
      return (overrides.artifact || (() => json(200, { version_seq: 7 })))(call);
    }
    if (call.method === 'GET' && path === '/api/artifacts/art-1/versions') {
      return (overrides.versions || (() => json(200, { versions: [] })))(call);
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
      .map(call => JSON.parse(call.body)),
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
  const previewRequests = [];
  let finishedGate = null;

  const initial = {
    'interaction-load-error': { hidden: true },
    'modify-notes': { hidden: true },
    'modify-return-draft': { hidden: true },
    'modify-queue': { hidden: true },
    'modify-workspace': { hidden: true },
    'modify-view-saved-conversation': { hidden: true }
  };
  if (options.withOutcome) {
    Object.assign(initial, {
      'modify-notice': { hidden: true },
      'modify-view-changes': { hidden: true },
      'modify-load-update': { hidden: true },
      'modify-undo': { hidden: true },
      'modify-dismiss': { hidden: true },
      'modify-versions-link': { hidden: true },
      'modify-undo-dialog': { open: false }
    });
  }

  const page = loadPageScript([], {
    sessionStorage: options.sessionStorage,
    crypto: { getRandomValues: bytes => webcrypto.getRandomValues(bytes) },
    apiFetch: api.apiFetch,
    apiEventSource: streams.apiEventSource,
    AbortController,
    FormData: globalThis.FormData,
    File: globalThis.File,
    setTimeout: ticks.setTimeout,
    clearTimeout: ticks.clearTimeout,
    htmx: { swap(args) { swaps.push(args); } }
  }, initial);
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

  const root = page.byId('modify-mode');
  Object.assign(root.dataset, options.rootDataset || {});
  let outcome = null;
  if (options.withOutcome) {
    page.document.addEventListener('exhibit:modify-preview-request', event => {
      previewRequests.push({ kind: event.detail.kind, artifactId: event.detail.artifactId });
      event.detail.response = Promise.resolve(options.adapter ? options.adapter(event.detail.kind) : 'requested');
    });
    const outcomeModule = await page.loadModule(outcomePath);
    outcome = outcomeModule.connectModifyOutcome({
      root, frame: page.frame, artifactId: 'art-1',
      marks: options.marks || { getState: () => ({ generation: 1, versionSeq: 7, marks: [] }) },
      openConversation: options.openConversation
    });
  }
  const module = await page.loadModule(modulePath);
  const session = module.connectModifySession({
    root,
    artifactId: 'art-1',
    beforeSend: options.beforeSend || (outcome ? draft => outcome.beforeSend(draft)
      : async () => ({ headSeq: 7, frameCurrent: true })),
    onRun: run => {
      runs.push(run);
      outcome?.setRun(run);
    },
    onFinished: result => {
      finished.push(result);
      const shown = outcome ? outcome.showResult(result) : undefined;
      return finishedGate ? Promise.resolve(shown).then(() => finishedGate.promise) : shown;
    },
    onRestoreDraft: draft => { restored.push(draft); return options.restore?.(draft) ?? true; },
    hasConnection: options.hasConnection,
    privacy: options.privacy,
    readDiagnostics: options.readDiagnostics,
    onQuestionReady: question => ready.push(question),
    onAdmitted: draft => admitted.push(draft),
    onObserverEnded: id => observerEnds.push(id),
    onExternalChange: () => {
      externalChanges.push(true);
      outcome?.refreshExternalChange();
    },
    onAttachments: options.onAttachments,
    onReuseAttachments: options.onReuseAttachments,
    hasDraftAttachments: options.hasDraftAttachments
  });

  const settle = async () => { for (let i = 0; i < 5; i++) await ticks.advance(0); };
  const stream = () => {
    const source = streams.latest();
    assert.ok(source, 'the session must be connected to a stream');
    return source;
  };
  const emit = event => stream().deliver(event);
  const coverTo = sequence => {
    for (let id = 1; id <= sequence; id++) {
      stream().deliver({ type: 'exhibit_source_prepared' }, { id });
    }
  };
  const echo = (text, timestamp = 1, turnId = 'turn-1') => emit({
    type: 'message_end',
    message: {
      role: 'user', content: [{ type: 'text', text }], timestamp,
      ...(turnId ? { turn_id: turnId } : {})
    }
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
    observerEnds, externalChanges, previewRequests, outcome, savedButton, messages,
    session, settle, coverTo,
    reply, questionCards, queueRow, stopHidden, emit, echo, stream,
    setFinishedGate(gate) { finishedGate = gate; },
    lastRun: () => runs[runs.length - 1],
    dispose: () => session.dispose()
  };
}

function draft(text, marks = []) {
  return { id: 'draft-1', text, marks, frameGeneration: 1, frameVersionSeq: 7 };
}

function deferred() {
  let resolve;
  const promise = new Promise(yes => { resolve = yes; });
  return { promise, resolve };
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
    h.emit({ type: 'exhibit_privacy', private_state: false, privacy_revision: 0 });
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
  h.emit({ type: 'exhibit_interaction', kind: 'questions', blocking: true, requestId: 'q1', pending: true });
  await h.settle();
  assert.equal(h.lastRun().phase, 'asking');
  assert.deepEqual([...h.lastRun().pending], ['q1']);
  assert.equal(h.ready.length, 1);
  assert.deepEqual({ ...h.ready[0] }, { sessionId: 'session-1', requestId: 'q1',
    focusTarget: '#agent-interaction-q1 legend' });

  // agent-questions-controller.js owns the answer endpoint: it answers the event with a
  // promise for its own POST.
  const asked = [];
  h.page.document.addEventListener('exhibit:question-message', event => {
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

  h.emit({ type: 'exhibit_interaction', kind: 'questions', blocking: true, requestId: 'q1', pending: false });
  await h.settle();
  assert.equal(h.lastRun().phase, 'working');
  h.dispose();
});

test('a resolved question returns the run to work even before its event arrives', async () => {
  const h = await harness();
  await h.session.submit(draft('Change the heading'));
  h.questionCards.set('agent-interaction-q1', { querySelector: () => ({}) });
  h.emit({ type: 'exhibit_interaction', kind: 'questions', blocking: true, requestId: 'q1', pending: true });
  await h.settle();
  assert.equal(h.lastRun().phase, 'asking');
  await h.page.document.dispatchEvent({ type: 'exhibit:interaction-resolved',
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
  h.emit({ type: 'exhibit_interaction', kind: 'questions', blocking: true, requestId: 'q1', pending: true });
  await h.settle();

  const asked = [];
  h.page.document.addEventListener('exhibit:question-message', event => {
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
    exhibitMessageHTML: '<div><p>Editing</p></div>' });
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
    result: { details: { exhibit: 'diagnostics_unavailable' } } });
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
      result: { details: { exhibit: outcome } } });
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
  const request = id => h.emit({ type: 'exhibit_diagnostics_requested', request_id: id, privacy_revision: 0 });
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
  h.emit({ type: 'exhibit_privacy', private_state: true, privacy_revision: 1 });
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
  h.emit({ type: 'exhibit_diagnostics_requested', request_id: 'other-tab', privacy_revision: 0 });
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
    'Exhibit couldn’t confirm whether private mode changed, so the agent may be able to use saved data. Press Private to turn it on.'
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
  assert.match(notices(h).at(-1), /^Exhibit couldn’t confirm whether private mode changed/);
  assert.equal(privacy.doubted, true, 'a refusal says nothing about the earlier change');

  // The report left before the change landed; asked now, the server says off.
  h.api.set('privacyReport', () => json(200, { private_state: false, privacy_revision: 2 }));
  h.emit({ type: 'exhibit_privacy', private_state: true, privacy_revision: 1 });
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

  h.emit({ type: 'exhibit_privacy', private_state: true, privacy_revision: 1 });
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

  h.emit({ type: 'exhibit_privacy', private_state: false, privacy_revision: 4 });
  assert.deepEqual(privacy.calls.at(-1), ['show', false, 4], 'a change from another tab reaches this one');

  await h.session.setPrivate(true);
  assert.deepEqual(privacyPuts(h).map(call => call.path), ['/api/agent/sessions/session-9/privacy'],
    'privacy only ever protects, so any page watching may change it');
  assert.deepEqual(privacy.calls.at(-1), ['show', true, 5]);

  h.emit({ type: 'exhibit_session_closed' });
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
  h.emit({ type: 'exhibit_privacy', private_state: true, privacy_revision: 2 });
  assert.deepEqual(privacy.calls.at(-1), ['show', true, 2]);
  h.stream().deliver({ type: 'exhibit_privacy', private_state: false, privacy_revision: 3 }, { id: 4 });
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
    details: { exhibit: 'state_private' }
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
  exhibitMessageHTML: '<div><p>Editing</p></div>'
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
  h.stream().deliver({ type: 'exhibit_artifact_saved', artifactId: 'art-1', action: 'updated' }, { id: 7 });
  await h.settle();

  const of = kind => h.page.byId('messages').children.filter(node => node.classList?.contains('modify-message-' + kind));
  const notices = () => of('notice').map(node => node.textContent);
  assert.equal(of('user').length, 1);
  assert.equal(of('assistant').length, 1);
  assert.deepEqual(notices(), [
    'This conversation is running in another tab. You can answer Exhibit’s questions here.',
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
  h.stream().deliver({ type: 'exhibit_artifact_saved', artifactId: 'art-1', action: 'updated' }, { id: 7 });
  h.stream().deliver({ type: 'exhibit_widget_saved', artifactId: 'art-1' }, { id: 8 });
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
  h.stream().deliver(JSON.stringify('<div>settled</div>'), { id: 12, type: 'exhibit_attachment' });
  await h.settle();
  assert.equal(h.swaps.length, installed + 1);
  assert.equal(h.swaps.at(-1).text, '<div>settled</div>');
  assert.equal(h.swaps.at(-1).swap, 'afterbegin settle:0');
  // Once replaced the prefix is spoken for: a second attachment is ignored.
  h.stream().deliver(JSON.stringify('<div>again</div>'), { id: 13, type: 'exhibit_attachment' });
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
  h.stream().deliver({ type: 'exhibit_stream_gap' }, { id: 20 });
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
  h.emit({ type: 'exhibit_interaction', kind: 'questions', blocking: true, requestId: 'q1', pending: true });
  await h.settle();

  assert.equal(h.lastRun().phase, 'asking', 'the panel says an answer is needed');
  assert.equal(h.lastRun().observing, true);
  assert.equal(h.ready.length, 1, 'and the question is mounted and focused like any other');

  const asked = [];
  h.page.document.addEventListener('exhibit:question-message', event => {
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
  h.emit({ type: 'exhibit_interaction', kind: 'questions', blocking: true, requestId: 'q2', pending: true });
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
  h.page.document.body.addEventListener('exhibit:artifact-saved', event => saved.push(event.detail));
  h.page.document.body.addEventListener('exhibit:connection-requested', event => requested.push(event.detail));
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket-live' }));
  await h.session.attachExisting('session-9');

  h.emit({ type: 'agent_start' });
  h.emit({ type: 'exhibit_artifact_saved', artifactId: 'art-1', action: 'updated' });
  h.emit({ type: 'exhibit_connection_requested', artifactId: 'other', requestId: 'foreign' });
  h.emit({ type: 'exhibit_connection_requested', artifactId: 'art-1', provider: 'basic', requestId: 'mine' });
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
  h.page.document.addEventListener('exhibit:agent-session-changed', event => changes.push(event.detail));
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
  asking.emit({ type: 'exhibit_interaction', kind: 'questions', blocking: true, requestId: 'q1', pending: true });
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
  h.emit({ type: 'exhibit_interaction', kind: 'api-connector', blocking: true, requestId: 'c1', pending: true });
  await h.settle();
  assert.equal(h.lastRun().phase, 'asking');
  assert.equal(h.ready.at(-1).focusTarget, '#agent-interaction-c1', 'a card with no legend is focused whole');

  const asked = [];
  h.page.document.addEventListener('exhibit:question-message', event => asked.push(event.detail));
  const reply = await h.session.submit(draft('yes, approve it'));
  assert.equal(reply.kind, 'rejected', 'free text is never an approval');
  assert.equal(asked.length, 0);

  await h.page.document.dispatchEvent({ type: 'exhibit:interaction-resolved',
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
  g.stream().deliver({ type: 'exhibit_stream_gap' }, { id: 60 });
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
  h.stream().deliver({ type: 'exhibit_stream_gap' }, { id: 41 });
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
  h.stream().deliver({ type: 'exhibit_stream_gap' }, { id: 41 });
  h.stream().deliver({ type: 'exhibit_source_prepared' }, { id: 42 });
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
  h.page.document.body.addEventListener('exhibit:library-look-changed', event => events.push(event.detail.artifactId));
  await h.session.submit(draft('Change the theme'));
  h.echo('Change the theme');
  h.emit({ type: 'agent_start' });
  h.emit({ type: 'exhibit_interaction', kind: 'theme', blocking: true, requestId: 't1', pending: false, state: 'completed' });
  h.emit({ type: 'exhibit_interaction', kind: 'theme', blocking: true, requestId: 't1', pending: false, state: 'completed' });
  h.emit({ type: 'agent_settled' });
  await h.settle();
  assert.deepEqual(events, ['art-1']);
  assert.equal(h.finished[0].themeSaved, true);
  assert.equal(h.finished[0].artifactSaved, false);
  assert.equal(h.finished[0].widgetSaved, false);
  assert.equal(h.finished[0].stateChanged, false);
  h.dispose();
});

test('a theme choice saved by an attachment-aware run counts only for its own turn', async () => {
  const h = await harness({
    responses: {
      create: () => json(201, { id: 'session-1', sse_ticket: 'ticket-1', attachments: [], attachment_revision: 0 })
    }
  });
  const file = new File(["hello"], "notes.txt", { type: "text/plain" });
  const result = await h.session.submit(fileDraft("Make it warmer", [{ name: "notes.txt", mimeType: "text/plain", file }]));
  assert.equal(result.kind, "accepted");
  h.echo("Make it warmer");
  h.emit({ type: "agent_start" });
  h.emit({ type: "exhibit_interaction", kind: "theme", blocking: true, requestId: "t1",
    pending: false, state: "completed", turn_id: "other-turn" });
  h.emit({ type: "exhibit_interaction", kind: "theme", blocking: true, requestId: "t1",
    pending: false, state: "completed", turn_id: "turn-1" });
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();
  assert.equal(h.finished[0].themeSaved, true);
  assert.equal(h.finished[0].artifactSaved, false);
  h.dispose();
});

test('a direct theme save notice suppresses its later SSE notice', async () => {
  const h = await harness();
  await h.session.submit(draft('Change the theme'));
  h.echo('Change the theme');
  h.emit({ type: 'agent_start' });
  const events = [];
  h.page.document.body.addEventListener('exhibit:library-look-changed', event => events.push(event.detail));
  await h.page.document.body.dispatchEvent({
    type: 'exhibit:library-look-changed', detail: { requestId: 't1' }
  });
  h.emit({ type: 'exhibit_interaction', kind: 'theme', blocking: true, requestId: 't1', pending: false, state: 'completed' });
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
    h.page.document.body.addEventListener('exhibit:library-look-changed', event => events.push(event.detail.artifactId));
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
  h.page.document.body.addEventListener('exhibit:library-look-changed', event => events.push(event.detail.artifactId));
  h.emit({ type: 'exhibit_interaction', kind: 'theme', blocking: true, requestId: 't1', pending: false, state: 'expired', committed: true });
  assert.deepEqual(events, ['art-1']);
  h.dispose();
});

test('a theme change in a reconnect snapshot still notifies the page', async () => {
  const h = await harness();
  h.api.set('ticket', () => json(201, { sse_ticket: 'ticket', stream_id: 'stream',
    transcript_since: 0, transcript_html: '', running: true, stream_sequence: 5 }));
  await h.session.attachExisting('session-7', { reloaded: true });
  const events = [];
  h.page.document.body.addEventListener('exhibit:library-look-changed', event => events.push(event.detail.artifactId));
  // Sequence 5 is inside the snapshot the observer already accounted for.
  h.stream().deliver({ type: 'exhibit_interaction', kind: 'theme', blocking: true, requestId: 't1', pending: false, state: 'completed' }, { id: 5 });
  h.stream().deliver({ type: 'exhibit_interaction', kind: 'theme', blocking: true, requestId: 't1', pending: false, state: 'completed' }, { id: 5 });
  assert.deepEqual(events, ['art-1']);
  h.dispose();
});

test('native widget saves notify this tool independently of the gallery card', async () => {
  const h = await harness();
  const events = [];
  h.page.document.body.addEventListener('exhibit:home-widget-saved', event => events.push(event.detail.artifactId));
  await h.session.submit(draft('Add a Home Screen widget'));
  h.echo('Add a Home Screen widget');
  h.emit({ type: 'agent_start' });
  h.emit({ type: 'exhibit_home_widget_saved', artifactId: 'other' });
  h.emit({ type: 'exhibit_home_widget_saved', artifactId: 'art-1' });
  h.emit({ type: 'agent_settled' });
  await h.settle();
  assert.deepEqual(events, ['art-1']);
  assert.equal(h.finished[0].homeWidgetSaved, true);
  assert.equal(h.finished[0].widgetSaved, false);
  h.dispose();
});

// --- private attachments (Exh-b81t) ---------------------------------------

function fileDraft(text, files = [], extra = {}) {
  const entries = files.map((item, index) => ({
    id: item.id || "file-" + (index + 1),
    name: item.name,
    mimeType: item.mimeType,
    size: item.size ?? item.file?.size ?? 0,
    kind: item.mimeType.startsWith("image/") ? "image" : "text",
    file: item.file,
    previewUrl: ""
  }));
  return {
    id: extra.id || "draft-files",
    text,
    marks: [],
    frameGeneration: 1,
    frameVersionSeq: 7,
    ...(entries.length ? { files: entries } : {}),
    ...(extra.attachmentIds !== undefined
      ? { attachmentIds: extra.attachmentIds, attachmentSummaries: extra.attachmentSummaries || [] }
      : entries.length ? { attachmentIds: [], attachmentSummaries: [] } : {})
  };
}

function multipartBody(call) {
  assert.equal(call.body instanceof FormData, true, "a request with attachments is multipart");
  const request = JSON.parse(call.body.get("request"));
  const files = call.body.getAll("files");
  return { request, files };
}

function hasClass(node, name) {
  return Boolean(node?.className?.split?.("\s+").includes(name) || node?.classList?.contains?.(name));
}

function nodesWithClass(node, name, out = []) {
  if (hasClass(node, name)) out.push(node);
  for (const child of node?.children || []) nodesWithClass(child, name, out);
  return out;
}

test("files and explicit selections travel as multipart with stable request metadata", async () => {
  const h = await harness({
    responses: {
      create: () => json(201, { id: "session-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 })
    }
  });
  const file = new File(["hello,world"], "notes.csv", { type: "text/csv" });
  const result = await h.session.submit(fileDraft("Summarize this", [{ name: "notes.csv", mimeType: "text/csv", file }]));
  assert.equal(result.kind, "accepted");
  const call = h.api.prompts()[0];
  assert.equal(call.query, "idle_only=1");
  const { request, files } = multipartBody(call);
  assert.equal(request.message, "Summarize this");
  assert.match(request.submission_id, /^[0-9a-f-]{36}$/);
  assert.equal(request.attachment_revision, 0);
  assert.deepEqual(Array.from(request.attachment_ids), []);
  assert.equal(files.length, 1);
  assert.equal(files[0].name, "notes.csv");
  assert.equal(await files[0].text(), "hello,world");
  h.echo("Summarize this");
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();

  const reuse = await h.session.submit(fileDraft("Use both", [], {
    id: "draft-reuse",
    attachmentIds: ["att-1", "att-2"],
    attachmentSummaries: [
      { id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 },
      { id: "att-2", name: "data.csv", mime_type: "text/csv", size: 20 }
    ]
  }));
  assert.equal(reuse.kind, "accepted");
  const second = multipartBody(h.api.prompts()[1]);
  assert.deepEqual(Array.from(second.request.attachment_ids), ["att-1", "att-2"]);
  assert.equal(second.files.length, 0);
  h.echo("Use both");
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();

  const clear = await h.session.submit(fileDraft("Use nothing", [], { id: "draft-clear", attachmentIds: [] }));
  assert.equal(clear.kind, "accepted");
  const third = multipartBody(h.api.prompts()[2]);
  assert.deepEqual(Array.from(third.request.attachment_ids), []);
  assert.equal(third.files.length, 0);
  h.dispose();
});

test("plain follow-ups with active files inherit through multipart without attachment_ids", async () => {
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", sse_ticket: "ticket-1",
        attachments: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }],
        attachment_revision: 2
      })
    }
  });
  await h.session.prepare();
  const result = await h.session.submit(draft("Use the same screenshot"));
  assert.equal(result.kind, "accepted");
  const { request, files } = multipartBody(h.api.prompts()[0]);
  assert.equal(request.message, "Use the same screenshot");
  assert.match(request.submission_id, /^[0-9a-f-]{36}$/);
  assert.equal(request.attachment_revision, 2);
  assert.equal("attachment_ids" in request, false, "omitting the selection inherits the active set");
  assert.equal(files.length, 0);
  h.dispose();
});

test("plain text stays JSON only when no files are active and the revision is zero", async () => {
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0
      })
    }
  });
  await h.session.prepare();
  assert.equal((await h.session.submit(draft("A plain text change"))).kind, "accepted");
  const call = h.api.prompts()[0];
  assert.equal(typeof call.body, "string");
  const body = JSON.parse(call.body);
  assert.equal(body.message, "A plain text change");
  assert.equal("submission_id" in body, false);
  assert.equal("attachment_ids" in body, false);
  assert.equal("attachment_revision" in body, false);
  h.dispose();
});

test("clearing active files leaves a nonzero revision that later follow-ups inherit", async () => {
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", sse_ticket: "ticket-1",
        attachments: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }],
        attachment_revision: 1
      })
    }
  });
  await h.session.prepare();
  const clear = await h.session.submit({
    ...draft("Use none"),
    attachmentIds: [],
    attachmentSummaries: []
  });
  assert.equal(clear.kind, "accepted");
  const first = multipartBody(h.api.prompts()[0]).request;
  assert.equal(first.attachment_revision, 1);
  assert.deepEqual(Array.from(first.attachment_ids), []);

  h.echo("Use none");
  h.emit({ type: "exhibit_attachments", attachment_revision: 2, attachments: [] });
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();

  const next = await h.session.submit(draft("After clearing"));
  assert.equal(next.kind, "accepted");
  const second = multipartBody(h.api.prompts()[1]).request;
  assert.equal(second.attachment_revision, 2);
  assert.equal("attachment_ids" in second, false, "the follow-up inherits the cleared active set");
  assert.notEqual(second.submission_id, first.submission_id);
  h.dispose();
});

test("a queued plain follow-up keeps its inherited revision and omits attachment_ids when admitted", async () => {
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", sse_ticket: "ticket-1",
        attachments: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }],
        attachment_revision: 1
      })
    }
  });
  await h.session.prepare();
  assert.equal((await h.session.submit(draft("First change"))).kind, "accepted");
  const queued = await h.session.submit({ ...draft("Second change"), id: "draft-2" });
  assert.equal(queued.kind, "queued");
  assert.equal(h.api.prompts().length, 1);

  h.echo("First change");
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();

  assert.equal(h.api.prompts().length, 2);
  const second = multipartBody(h.api.prompts()[1]).request;
  assert.equal(second.message, "Second change");
  assert.equal(second.attachment_revision, 1);
  assert.equal("attachment_ids" in second, false);
  assert.match(second.submission_id, /^[0-9a-f-]{36}$/);
  h.dispose();
});

test("a queued plain follow-up is held when files change and restores its own frozen set explicitly", async () => {
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", sse_ticket: "ticket-1",
        attachments: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }],
        attachment_revision: 1
      })
    }
  });
  await h.session.prepare();
  assert.equal((await h.session.submit(draft("First change"))).kind, "accepted");
  assert.equal((await h.session.submit({ ...draft("Second change"), id: "draft-2" })).kind, "queued");

  h.emit({
    type: "exhibit_attachments", attachment_revision: 2,
    attachments: [{ id: "att-2", name: "newer.csv", mime_type: "text/csv", size: 20 }]
  });
  assert.equal(h.queueRow.status(), "The attached files changed. Check them and send again.");
  assert.equal(h.queueRow.sendHidden(), true);

  h.echo("First change");
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();
  assert.equal(h.api.prompts().length, 1, "the held follow-up is not sent into files it did not review");

  await h.queueRow.restore();
  assert.equal(h.restored.length, 1);
  assert.deepEqual(Array.from(h.restored[0].attachmentIds), ["att-1"],
    "restoring keeps the selection the queued draft was written against");
  assert.deepEqual(Array.from(h.restored[0].attachmentSummaries, summary => summary.name), ["shot.png"]);

  const sent = await h.session.submit(h.restored[0]);
  assert.equal(sent.kind, "accepted");
  const second = multipartBody(h.api.prompts()[1]).request;
  assert.equal(second.attachment_revision, 2);
  assert.deepEqual(Array.from(second.attachment_ids), ["att-1"]);
  assert.notEqual(second.submission_id, multipartBody(h.api.prompts()[0]).request.submission_id);
  h.dispose();
});

test("a stale attachment revision conflict updates the set and retries with a new submission id", async () => {
  const seen = [];
  let prompts = 0;
  const h = await harness({
    onAttachments: state => seen.push(state),
    responses: {
      create: () => json(201, {
        id: "session-1", sse_ticket: "ticket-1",
        attachments: [{ id: "att-1", name: "old.png", mime_type: "image/png", size: 10 }],
        attachment_revision: 1
      }),
      prompt: () => {
        prompts++;
        if (prompts === 1) {
          return json(409, {
            code: "attachment_changed", error: "Attachments changed elsewhere.",
            attachments: [{ id: "att-2", name: "new.png", mime_type: "image/png", size: 11 }],
            attachment_revision: 5
          });
        }
        return json(202, { accepted: true, turn_id: "turn-1" });
      }
    }
  });
  await h.session.prepare();
  const draftSnapshot = draft("Use the files");
  const held = await h.session.submit(draftSnapshot);
  assert.equal(held.kind, "held");
  assert.equal(held.review, true);
  assert.equal(held.message, "Attachments changed elsewhere.");
  assert.equal(seen.at(-1).attachment_revision, 5);
  assert.equal(seen.at(-1).attachments[0].name, "new.png");

  const retried = await h.session.submit(draftSnapshot);
  assert.equal(retried.kind, "accepted");
  const first = multipartBody(h.api.prompts()[0]).request;
  const second = multipartBody(h.api.prompts()[1]).request;
  assert.equal(first.attachment_revision, 1);
  assert.equal(second.attachment_revision, 5);
  assert.equal("attachment_ids" in first, false);
  assert.equal("attachment_ids" in second, false);
  assert.notEqual(first.submission_id, second.submission_id,
    "a reviewed revision change is a new submission, not the old retry");
  h.dispose();
});

test("a pending question holds a plain follow-up that would inherit active files", async () => {
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", sse_ticket: "ticket-1",
        attachments: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }],
        attachment_revision: 1
      })
    }
  });
  await h.session.prepare();
  assert.equal((await h.session.submit(draft("First change"))).kind, "accepted");
  h.echo("First change");
  h.questionCards.set("agent-interaction-q1", { querySelector: () => ({}) });
  h.emit({ type: "exhibit_interaction", kind: "questions", blocking: true, requestId: "q1", pending: true });
  await h.settle();

  const asked = [];
  h.page.document.addEventListener("exhibit:question-message", event => {
    asked.push(event.detail);
    event.detail.response = Promise.resolve(true);
  });
  const held = await h.session.submit(draft("Also change this"));
  assert.equal(held.kind, "held");
  assert.match(held.message, /waiting for your answer/);
  assert.equal(asked.length, 0, "the change request is not posted as an answer");
  assert.equal(h.api.prompts().length, 1);
  h.dispose();
});

test("cold resume starts without unseen files, while explicit reuse sends a selection", async () => {
  let creates = 0;
  const h = await harness({
    responses: {
      create: call => {
        creates++;
        if (JSON.parse(call.body).resume_session_id) {
          return json(201, { id: "session-2", sse_ticket: "ticket-2", attachments: [], attachment_revision: 0 });
        }
        return json(201, {
          id: "session-1", sse_ticket: "ticket-1",
          attachments: [{ id: "att-old", name: "old.png", mime_type: "image/png", size: 10 }],
          attachment_revision: 3
        });
      }
    }
  });
  await h.session.prepare();
  assert.equal((await h.session.submit(draft("Start"))).kind, "accepted");
  h.echo("Start");
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();
  assert.equal(h.api.prompts().length, 1);

  const resumed = await h.session.resume({
    conversationId: "kept-1", historyMessages: historyBox(["Earlier words"])
  });
  assert.equal(resumed.kind, "continued");
  assert.equal(creates, 2);

  const plain = await h.session.submit(draft("After resume"));
  assert.equal(plain.kind, "accepted");
  const plainCall = h.api.prompts().at(-1);
  assert.equal(typeof plainCall.body, "string", "a resumed session with no active files uses JSON");
  const plainBody = JSON.parse(plainCall.body);
  assert.equal("attachment_ids" in plainBody, false);
  assert.equal("attachment_revision" in plainBody, false);
  assert.equal("submission_id" in plainBody, false);

  h.echo("After resume");
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();

  const reuse = await h.session.submit({
    ...draft("Use the saved CSV again"),
    id: "draft-reuse",
    attachmentIds: ["att-old"],
    attachmentSummaries: [{ id: "att-old", name: "old.png", mime_type: "image/png", size: 10 }]
  });
  assert.equal(reuse.kind, "accepted");
  const reuseRequest = multipartBody(h.api.prompts().at(-1));
  assert.equal(reuseRequest.request.attachment_revision, 0);
  assert.deepEqual(Array.from(reuseRequest.request.attachment_ids), ["att-old"]);
  assert.match(reuseRequest.request.submission_id, /^[0-9a-f-]{36}$/);
  h.dispose();
});

test("changing privacy, selection or session on review does not reuse a stale submission id", async () => {
  // Privacy change after a refused send.
  const privacy = privacyStub(false);
  const privacyRequests = [];
  let privacyFirst = true;
  const privacyHarness = await harness({
    privacy,
    responses: {
      create: () => json(201, {
        id: "session-1", sse_ticket: "ticket-1",
        attachments: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }],
        attachment_revision: 1
      }),
      prompt: call => {
        privacyRequests.push(JSON.parse(call.body.get("request")));
        if (privacyFirst) {
          privacyFirst = false;
          return json(409, { code: "privacy_changed", error: "Privacy changed.", private_state: false, privacy_revision: 0 });
        }
        return json(202, { accepted: true, turn_id: "turn-1" });
      }
    }
  });
  await privacyHarness.session.prepare();
  const heldPrivacy = await privacyHarness.session.submit(draft("Private change"));
  assert.equal(heldPrivacy.kind, "rejected");
  privacy.intended = true;
  assert.equal((await privacyHarness.session.submit(draft("Private change"))).kind, "accepted");
  assert.notEqual(privacyRequests[0].submission_id, privacyRequests[1].submission_id);
  assert.equal(privacyRequests[0].expect_private_state, false);
  assert.equal(privacyRequests[1].expect_private_state, true);
  privacyHarness.dispose();

  // Selection change after an uncertain send.
  const selectionRequests = [];
  let selectionFail = true;
  const selectionHarness = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", sse_ticket: "ticket-1",
        attachments: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }],
        attachment_revision: 1
      }),
      prompt: call => {
        selectionRequests.push(JSON.parse(call.body.get("request")));
        if (selectionFail) { selectionFail = false; throw new TypeError("network down"); }
        return json(202, { accepted: true, turn_id: "turn-1" });
      }
    }
  });
  await selectionHarness.session.prepare();
  const selectionDraft = draft("Pick files");
  assert.equal((await selectionHarness.session.submit(selectionDraft)).kind, "held");
  const changedSelection = {
    ...selectionDraft,
    attachmentIds: ["att-2"],
    attachmentSummaries: [{ id: "att-2", name: "other.csv", mime_type: "text/csv", size: 12 }]
  };
  assert.equal((await selectionHarness.session.submit(changedSelection)).kind, "accepted");
  assert.notEqual(selectionRequests[0].submission_id, selectionRequests[1].submission_id);
  assert.equal("attachment_ids" in selectionRequests[0], false);
  assert.deepEqual(Array.from(selectionRequests[1].attachment_ids), ["att-2"]);
  selectionHarness.dispose();

  // Session replacement after an uncertain file send.
  const sessionRequests = [];
  let sessionCreates = 0;
  let sessionFail = true;
  const sessionHarness = await harness({
    responses: {
      create: () => {
        sessionCreates++;
        return json(201, { id: "session-" + sessionCreates, sse_ticket: "ticket-" + sessionCreates, attachment_revision: 0 });
      },
      prompt: call => {
        if (call.body instanceof FormData) sessionRequests.push(JSON.parse(call.body.get("request")));
        if (sessionFail) { sessionFail = false; throw new TypeError("network down"); }
        return json(202, { accepted: true, turn_id: "turn-1" });
      }
    }
  });
  const sessionDraft = fileDraft("Send a file", [{
    name: "data.csv", mimeType: "text/csv", file: new File(["x"], "data.csv", { type: "text/csv" })
  }], { id: "draft-session" });
  assert.equal((await sessionHarness.session.submit(sessionDraft)).kind, "held");
  sessionHarness.emit({ type: "exhibit_session_closed" });
  await sessionHarness.settle();
  assert.equal((await sessionHarness.session.submit(sessionDraft)).kind, "accepted");
  assert.equal(sessionRequests.length, 2);
  assert.notEqual(sessionRequests[0].submission_id, sessionRequests[1].submission_id);
  assert.deepEqual(sessionHarness.api.prompts().map(call => call.path), [
    "/api/agent/sessions/session-1/prompt",
    "/api/agent/sessions/session-2/prompt"
  ]);
  sessionHarness.dispose();
});

test("transcript save and attachment projection failures show catalogued owner notices", async () => {
  const h = await harness();
  await h.session.submit(draft("Change it"));
  h.echo("Change it");
  h.emit({ type: "exhibit_transcript_unsaved" });
  h.emit({ type: "extension_error", error: "attachment projection failed" });
  h.emit({ type: "extension_error", error: "provider failed" });
  await h.settle();
  const errors = h.messages()
    .filter(node => node.classList?.contains("modify-message-error"))
    .map(node => node.textContent);
  assert.ok(errors.includes("This conversation could not be saved to History. Newer work is unsaved."));
  assert.ok(errors.includes("The attached files could not be added to the agent’s request. This change did not run. Check the files and try again."));
  assert.ok(errors.includes("The agent encountered an error. Try again."));
  h.dispose();
});

test("a queued attachment refusal keeps its reason and review in the queue row", async () => {
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, { id: "session-1", sse_ticket: "ticket-1", attachment_revision: 0 }),
      prompt: () => {
        prompts++;
        if (prompts === 1) return json(202, { accepted: true, turn_id: "turn-1" });
        return json(409, {
          code: "attachment_changed", error: "Files changed while waiting.",
          attachments: [{ id: "att-2", name: "new.png", mime_type: "image/png", size: 10 }],
          attachment_revision: 2
        });
      }
    }
  });
  await h.session.submit(draft("First change"));
  const queued = await h.session.submit(fileDraft("Second change", [{
    name: "data.csv", mimeType: "text/csv", file: new File(["x"], "data.csv", { type: "text/csv" })
  }], { id: "draft-queued-refusal" }));
  assert.equal(queued.kind, "queued");
  h.echo("First change");
  h.emit({ type: "agent_settled" });
  await h.settle();
  assert.equal(h.api.prompts().length, 2);
  assert.equal(h.queueRow.status(), "Files changed while waiting.");
  assert.equal(h.queueRow.sendHidden(), true, "the refused queued request must be reviewed");
  assert.equal(h.queueRow.restoreHidden(), false);
  h.dispose();
});

test("every server attachment refusal surfaces the server's actionable message", async () => {
  const cases = [
    [{ code: "attachment_changed", error: "Files changed elsewhere.", attachments: [], attachment_revision: 4 }, "Files changed elsewhere.", "held"],
    [{ code: "attachment_missing", error: "gone" }, "An attached file is no longer available. Replace or remove it before sending.", "held"],
    [{ code: "attachment_unavailable", error: "gone" }, "An attached file is no longer available. Replace or remove it before sending.", "held"],
    [{ code: "attachment_corrupt", error: "An attachment could not be read. Choose the file again." }, "An attachment could not be read. Choose the file again.", "held"],
    [{ code: "invalid_attachment", error: "file 1 is too large" }, "file 1 is too large", "held"],
    [{ code: "upload_too_large", error: "This request is too large." }, "This request is too large.", "held"],
    [{ error: "This request is too large.", limit_bytes: 24 * 1024 * 1024 }, "This request is too large.", "held"],
    [{ code: "attachment_changed", attachments: [], attachment_revision: 4 }, "The attached files changed. Check them and send again.", "held"],
    [{ error: "Unsupported file." }, "Unsupported file.", "rejected"]
  ];
  for (const [body, expected, kind] of cases) {
    const h = await harness({
      responses: {
        create: () => json(201, { id: "session-1", sse_ticket: "ticket-1" }),
        prompt: () => json(409, body)
      }
    });
    const result = await h.session.submit(draft("Try the change"));
    assert.equal(result.kind, kind, JSON.stringify(body));
    assert.equal(result.message, expected, JSON.stringify(body));
    if (kind === "held") assert.equal(result.review, true);
    h.dispose();
  }
});

test("active attachments arrive from start and SSE, and stale revisions are ignored", async () => {
  const seen = [];
  const h = await harness({
    onAttachments: state => seen.push(state),
    responses: {
      create: () => json(201, {
        id: "session-1", sse_ticket: "ticket-1",
        attachments: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }],
        attachment_revision: 2
      })
    }
  });
  await h.session.prepare();
  assert.deepEqual(JSON.parse(JSON.stringify(seen.at(-1))), {
    attachments: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }],
    attachment_revision: 2
  });
  assert.equal((await h.session.submit(draft("Start"))).kind, "accepted");

  h.emit({
    type: "exhibit_attachments", attachment_revision: 3,
    attachments: [
      { id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 },
      { id: "att-2", name: "data.csv", mime_type: "text/csv", size: 20, unavailable: true }
    ]
  });
  assert.equal(seen.at(-1).attachment_revision, 3);
  assert.equal(seen.at(-1).attachments.length, 2);
  assert.equal(seen.at(-1).attachments[1].unavailable, true);

  h.emit({ type: "exhibit_attachments", attachment_revision: 2, attachments: [] });
  assert.equal(seen.at(-1).attachment_revision, 3, "an older ticket-like report cannot rewind the set");
  h.emit({ type: "exhibit_attachments", attachment_revision: 3, attachments: [] });
  assert.equal(seen.at(-1).attachments.length, 2, "a conflicting report for the same revision cannot replace the set");
  h.dispose();
});

test("a live echo draws its accepted attachment metadata once, even when repeated", async () => {
  const h = await harness();
  await h.session.submit(draft("Compare these"));
  const message = {
    role: "user",
    content: [{ type: "text", text: "Compare these" }],
    timestamp: 4,
    turn_id: "turn-1",
    inherited: false,
    attachments: [
      { id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 },
      { id: "att-2", name: "data.csv", mime_type: "text/csv", size: 20 }
    ]
  };
  h.emit({ type: "message_end", message });
  h.emit({ type: "message_end", message: { ...message, inherited: true } });
  await h.settle();

  const bubbles = h.messages().filter(node => node?.classList?.contains("modify-message-user"));
  assert.equal(bubbles.length, 1, "the replay updates its one bubble");
  const groups = nodesWithClass(bubbles[0], "modify-attachments");
  assert.equal(groups.length, 1);
  assert.equal(hasClass(groups[0], "is-inherited"), true);
  const items = nodesWithClass(groups[0], "modify-attachment");
  assert.equal(items.length, 2);
  assert.deepEqual(items.map(item => item.dataset.attachmentId), ["att-1", "att-2"]);
  h.dispose();
});

test("a queued change freezes its files and is held for review when active files change elsewhere", async () => {
  const h = await harness({
    responses: {
      create: () => json(201, { id: "session-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 })
    }
  });
  await h.session.submit(draft("First change"));
  h.emit({
    type: "exhibit_attachments", attachment_revision: 1,
    attachments: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }]
  });
  const file = new File(["x"], "new.csv", { type: "text/csv" });
  const queued = await h.session.submit(fileDraft("Second change", [{ name: "new.csv", mimeType: "text/csv", file }], {
    id: "queued-file-draft"
  }));
  assert.equal(queued.kind, "queued");
  assert.match(h.queueRow.prompt(), /Second change/);
  assert.match(h.page.byId("modify-queue-files").textContent, /new\.csv/);
  assert.equal(h.queueRow.status(), "Sends if the current change succeeds.");

  h.emit({
    type: "exhibit_attachments", attachment_revision: 2,
    attachments: [{ id: "att-2", name: "other.png", mime_type: "image/png", size: 12 }]
  });
  assert.equal(h.queueRow.status(), "The attached files changed. Check them and send again.");
  assert.equal(h.queueRow.sendHidden(), true, "the queued change must be restored and reviewed");
  assert.equal(h.queueRow.restoreHidden(), false);

  h.echo("First change");
  h.emit({ type: "agent_settled" });
  await h.settle();
  assert.equal(h.api.prompts().length, 1, "a held file change does not auto-send");

  await h.queueRow.restore();
  assert.equal(h.restored.length, 1);
  assert.equal(h.restored[0].files.length, 1);
  assert.equal(h.restored[0].files[0].name, "new.csv");
  assert.equal(h.queueRow.hidden(), true);
  assert.deepEqual(h.admitted, [], "restoring gives the files back to the composer");
  h.dispose();
});

test("a queued request with new files sends multipart after a clean settle", async () => {
  const h = await harness();
  await h.session.submit(draft("First change"));
  const file = new File(["x"], "new.csv", { type: "text/csv" });
  const queued = await h.session.submit(fileDraft("Second change", [{ name: "new.csv", mimeType: "text/csv", file }], {
    id: "queued-file-draft"
  }));
  assert.equal(queued.kind, "queued");
  h.echo("First change");
  h.emit({ type: "agent_settled" });
  await h.settle();

  assert.equal(h.api.prompts().length, 2);
  const { request, files } = multipartBody(h.api.prompts()[1]);
  assert.equal(request.message, "Second change");
  assert.equal(request.attachment_revision, 0);
  assert.equal(files.length, 1);
  assert.equal(files[0].name, "new.csv");
  assert.equal(h.admitted.length, 1, "the slot releases its files to the accepted send");
  assert.equal(h.admitted[0].files[0].name, "new.csv");
  h.dispose();
});

test("an attachment conflict updates the active set and holds the request for review", async () => {
  const seen = [];
  const h = await harness({
    onAttachments: state => seen.push(state),
    responses: {
      prompt: () => json(409, {
        code: "attachments_changed", error: "Attachments changed elsewhere.",
        attachments: [{ id: "att-9", name: "latest.png", mime_type: "image/png", size: 11 }],
        attachment_revision: 7
      })
    }
  });
  const file = new File(["x"], "new.csv", { type: "text/csv" });
  const result = await h.session.submit(fileDraft("Send this", [{ name: "new.csv", mimeType: "text/csv", file }]));
  assert.equal(result.kind, "held");
  assert.equal(result.review, true);
  assert.equal(result.message, "Attachments changed elsewhere.");
  assert.equal(seen.at(-1).attachment_revision, 7);
  assert.equal(seen.at(-1).attachments[0].name, "latest.png");
  h.dispose();
});

test("a missing accepted file refuses with the missing-file message", async () => {
  const h = await harness({
    responses: { prompt: () => json(409, { code: "attachment_unavailable", error: "gone" }) }
  });
  const result = await h.session.submit(fileDraft("Send this", [{
    name: "new.csv", mimeType: "text/csv", file: new File(["x"], "new.csv", { type: "text/csv" })
  }]));
  assert.equal(result.kind, "held");
  assert.equal(result.review, true);
  assert.equal(result.message, "An attached file is no longer available. Replace or remove it before sending.");
  h.dispose();
});

test("an uncertain multipart send reuses its submission id on an exact retry, and changes it after edits", async () => {
  const requests = [];
  let fail = true;
  const h = await harness({
    responses: {
      create: () => json(201, { id: "session-1", sse_ticket: "ticket-1", attachment_revision: 0 }),
      prompt: call => {
        const body = call.body;
        requests.push(JSON.parse(body.get("request")));
        if (fail) { fail = false; throw new TypeError("network down"); }
        return json(202, { accepted: true, turn_id: "turn-1" });
      }
    }
  });
  const draftFile = { id: "draft-1", idField: "draft-1" };
  const file = new File(["x"], "new.csv", { type: "text/csv" });
  const snapshot = fileDraft("Retry me", [{ name: "new.csv", mimeType: "text/csv", file }], { id: "draft-1" });
  const first = await h.session.submit(snapshot);
  assert.equal(first.kind, "held");
  const retry = await h.session.submit(snapshot);
  assert.equal(retry.kind, "accepted");
  assert.equal(requests.length, 2);
  assert.equal(requests[0].submission_id, requests[1].submission_id, "the same draft submission is one client request id");
  h.echo("Retry me");
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();

  const edited = await h.session.submit({ ...snapshot, text: "Retry me differently" });
  assert.equal(edited.kind, "accepted");
  assert.equal(requests.length, 3);
  assert.notEqual(requests[2].submission_id, requests[0].submission_id, "editing the draft is a new submission");
  h.dispose();
});

test("an exact retry after an accepted-but-lost send replays its original revision when the active set moved", async () => {
  const requests = [];
  let fail = true;
  const h = await harness({
    responses: {
      create: () => json(201, { id: "session-1", sse_ticket: "ticket-1", attachment_revision: 0 }),
      prompt: call => {
        requests.push(JSON.parse(call.body.get("request")));
        if (fail) { fail = false; throw new TypeError("network down after server accepted"); }
        return json(202, { accepted: true, turn_id: "turn-1" });
      }
    }
  });
  const file = new File(["x"], "new.csv", { type: "text/csv" });
  const snapshot = fileDraft("Retry me", [{ name: "new.csv", mimeType: "text/csv", file }], { id: "draft-1" });
  const first = await h.session.submit(snapshot);
  assert.equal(first.kind, "held");
  // The accepted request won the race on the server: its active set was
  // activated and bumped the revision even though this page lost the response.
  h.emit({
    type: "exhibit_attachments", attachment_revision: 1,
    attachments: [{ id: "att-new", name: "new.csv", mime_type: "text/csv", size: 1 }]
  });
  await h.settle();
  const retry = await h.session.submit(snapshot);
  assert.equal(retry.kind, "accepted");
  assert.equal(requests.length, 2);
  assert.equal(requests[0].submission_id, requests[1].submission_id,
    "the exact retry of an unknown response keeps its client request id");
  assert.equal(requests[0].attachment_revision, 0);
  assert.equal(requests[1].attachment_revision, 0,
    "the retry carries the original revision so the server can replay the recorded outcome");
  assert.deepEqual(Array.from(requests[1].attachment_ids), []);
  h.dispose();
});

test("an attached change waits while the agent is asking instead of answering the question", async () => {
  const h = await harness();
  await h.session.submit(draft("Change the heading"));
  h.echo("Change the heading");
  h.questionCards.set("agent-interaction-q1", { querySelector: () => ({}) });
  h.emit({ type: "exhibit_interaction", kind: "questions", blocking: true, requestId: "q1", pending: true });
  await h.settle();

  const asked = [];
  h.page.document.addEventListener("exhibit:question-message", event => {
    asked.push(event.detail);
    event.detail.response = Promise.resolve(true);
  });
  const result = await h.session.submit(fileDraft("Also add this file", [{
    name: "new.csv", mimeType: "text/csv", file: new File(["x"], "new.csv", { type: "text/csv" })
  }]));
  assert.equal(result.kind, "held");
  assert.match(result.message, /waiting for your answer/);
  assert.equal(asked.length, 0);
  assert.equal(h.api.prompts().length, 1);

  const answer = await h.session.submit(draft("Use option two"));
  assert.equal(answer.kind, "accepted");
  assert.equal(asked.length, 1);
  assert.equal(h.api.prompts().length, 1);
  h.dispose();
});

test("removing a file marks it unavailable in the active set without a new server revision", async () => {
  const seen = [];
  const h = await harness({
    onAttachments: state => seen.push(state),
    responses: {
      create: () => json(201, {
        id: "session-1", sse_ticket: "ticket-1",
        attachments: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }],
        attachment_revision: 1
      })
    }
  });
  await h.session.prepare();
  assert.equal((await h.session.submit(draft("Start"))).kind, "accepted");
  await h.page.document.dispatchEvent({
    type: "exhibit:attachment-removed",
    detail: { artifactId: "art-1", sessionId: "session-1", attachmentId: "att-1", state: {} }
  });
  await h.settle();
  assert.equal(seen.at(-1).attachments[0].unavailable, true);
  assert.equal(seen.at(-1).attachment_revision, 1);
  h.dispose();
});

test("a reply-form answer goes through the question endpoint even while files are active", async () => {
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", sse_ticket: "ticket-1",
        attachments: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }],
        attachment_revision: 1
      })
    }
  });
  await h.session.prepare();
  assert.equal((await h.session.submit(draft("First change"))).kind, "accepted");
  h.echo("First change");
  h.questionCards.set("agent-interaction-q1", { querySelector: () => ({}) });
  h.emit({ type: "exhibit_interaction", kind: "questions", blocking: true, requestId: "q1", pending: true });
  await h.settle();

  const asked = [];
  h.page.document.addEventListener("exhibit:question-message", event => {
    asked.push(event.detail);
    event.detail.response = Promise.resolve(true);
  });
  h.reply.input.value = "Use option two";
  await h.reply.form.dispatchEvent({ type: "submit" });
  await h.settle();
  assert.equal(asked.length, 1, "the fallback reply field answers the question");
  assert.equal(asked[0].message, "Use option two");
  assert.equal(h.reply.input.value, "", "only the answered text leaves the reply field");
  assert.equal(h.api.prompts().length, 1, "no second prompt was sent");
  assert.deepEqual([...h.session.attachmentsState().attachments.map(item => item.id)], ["att-1"],
    "the attachment draft stays for the next change");
  h.dispose();
});

test("a guard refusal is a distinct outcome, keeps the draft and retires its submission id", async () => {
  const requests = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, { id: "session-1", sse_ticket: "ticket-1", attachment_revision: 0 }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        if (prompts === 1) {
          return json(422, {
            code: "attachment_guard_refused",
            error: "The safety screen refused this file.",
            submission_id: request.submission_id
          });
        }
        return json(202, { accepted: true, turn_id: "turn-1" });
      }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "refused.csv", { type: "text/csv" });
  const snapshot = fileDraft("Use the refused file", [{
    name: "refused.csv", mimeType: "text/csv", file
  }]);
  const refused = await h.session.submit(snapshot);
  assert.equal(refused.kind, "refused");
  assert.equal(refused.code, "attachment_guard_refused");
  assert.equal(refused.message, "The safety screen refused this file.");
  assert.equal(refused.submissionId, requests[0].submission_id);
  assert.equal(h.lastRun().phase, "idle", "no Pi settlement is awaited for a refused prompt");
  assert.equal(h.stopHidden(), true, "Stop has no phantom turn to stop");
  assert.equal(h.finished.length, 0, "the refused send does not report a finished turn");

  const retried = await h.session.submit(snapshot);
  assert.equal(retried.kind, "accepted");
  assert.equal(requests.length, 2);
  assert.notEqual(requests[1].submission_id, requests[0].submission_id,
    "a definitive refusal does not poison a later intentional retry");
  h.dispose();
});

test("a busy refusal retires the submission id so a later retry can send", async () => {
  const requests = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, { id: "session-1", sse_ticket: "ticket-1", attachment_revision: 0 }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        if (prompts === 1) return json(409, { error: "Wait for the current change to finish." });
        return json(202, { accepted: true, turn_id: "turn-1" });
      }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "busy.csv", { type: "text/csv" });
  const snapshot = fileDraft("Try this change", [{ name: "busy.csv", mimeType: "text/csv", file }]);
  const busy = await h.session.submit(snapshot);
  assert.equal(busy.kind, "rejected");
  assert.equal(busy.message, "Wait for the current change to finish.");
  const retried = await h.session.submit(snapshot);
  assert.equal(retried.kind, "accepted");
  assert.equal(requests.length, 2);
  assert.notEqual(requests[1].submission_id, requests[0].submission_id);
  h.dispose();
});

test("a server failure preserves the submission id for an exact retry", async () => {
  const requests = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, { id: "session-1", sse_ticket: "ticket-1", attachment_revision: 0 }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        if (prompts === 1) return json(502, { error: "The agent could not accept this." });
        return json(202, { accepted: true, turn_id: "turn-1" });
      }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "retry.csv", { type: "text/csv" });
  const snapshot = fileDraft("Try this", [{ name: "retry.csv", mimeType: "text/csv", file }]);
  assert.equal((await h.session.submit(snapshot)).kind, "rejected");
  assert.equal((await h.session.submit(snapshot)).kind, "accepted");
  assert.equal(requests.length, 2);
  assert.equal(requests[1].submission_id, requests[0].submission_id,
    "a 5xx may have left the outcome uncertain, so the exact id is preserved");
  h.dispose();
});

test("an accepted replay reconciles with the session ticket instead of waiting for a settle", async () => {
  const requests = [];
  const tickets = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        if (prompts === 1) throw new TypeError("network down after server accepted");
        if (prompts === 2) {
          return json(202, { accepted: true, turn_id: "turn-1", turn_outcome: "done" }, { "X-Exhibit-Submission-Replayed": "true" });
        }
        return json(202, { accepted: true, turn_id: "turn-2" });
      },
      ticket: call => {
        tickets.push(call);
        return json(201, {
          sse_ticket: "ticket-replay", stream_id: "stream-1",
          running: false, stream_sequence: 2,
          turn_outcome: "done", running_turn_id: "",
          attachments: [], attachment_revision: 0
        });
      }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "replayed.csv", { type: "text/csv" });
  const snapshot = fileDraft("Retry me", [{ name: "replayed.csv", mimeType: "text/csv", file }]);
  assert.equal((await h.session.submit(snapshot)).kind, "held");

  // The original accepted turn already echoed and settled while the response
  // was lost, so no new event will come for the retry.
  h.stream().deliver({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Retry me" }], timestamp: 1 }
  }, { id: 1 });
  h.stream().deliver({ type: "agent_settled" }, { id: 2 });
  await h.settle();

  const replay = await h.session.submit(snapshot);
  assert.equal(replay.kind, "accepted");
  assert.equal(replay.replayed, true);
  assert.equal(requests[1].submission_id, requests[0].submission_id);
  assert.equal(tickets.length, 1, "reconciliation asks for a fresh ticket at the current cursor");
  assert.equal(h.lastRun().phase, "idle", "an already-settled replay finishes instead of working forever");
  assert.equal(h.messages().filter(node => node.classList?.contains("modify-message-user")).length, 1,
    "reconciliation draws no duplicate user bubble");
  assert.equal(h.streams.latest().ticket, "ticket-replay");

  const nextFile = new File(["y"], "next.csv", { type: "text/csv" });
  const nextDraft = fileDraft("Next change", [{ name: "next.csv", mimeType: "text/csv", file: nextFile }], { id: "draft-next" });
  const next = await h.session.submit(nextDraft);
  assert.equal(next.kind, "accepted", "a new change sends after the replay");
  assert.equal(requests.length, 3);
  assert.notEqual(requests[2].submission_id, requests[0].submission_id);
  assert.equal(h.lastRun().phase, "working");
  h.dispose();
});

test("a replay whose turn is still running waits for its settle without a new echo", async () => {
  const requests = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        if (prompts === 1) throw new TypeError("network down after server accepted");
        return json(202, { accepted: true, turn_id: "turn-1", turn_outcome: "running", running_turn_id: "turn-1" }, { "X-Exhibit-Submission-Replayed": "true" });
      },
      ticket: () => json(201, {
        sse_ticket: "ticket-running", stream_id: "stream-1",
        running: true, stream_sequence: 1,
        turn_outcome: "running", running_turn_id: "turn-1",
        attachments: [], attachment_revision: 0
      })
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "still-running.csv", { type: "text/csv" });
  const snapshot = fileDraft("Still running", [{ name: "still-running.csv", mimeType: "text/csv", file }]);
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  h.stream().deliver({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Still running" }], timestamp: 1, turn_id: "turn-1" }
  }, { id: 1 });
  await h.settle();

  const replay = await h.session.submit(snapshot);
  assert.equal(replay.kind, "accepted");
  assert.equal(h.lastRun().phase, "working");
  assert.equal(h.streams.latest().ticket, "ticket-running");
  h.stream().deliver({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" }, { id: 2 });
  await h.settle();
  assert.equal(h.lastRun().phase, "idle");
  assert.equal(h.finished.at(-1)?.complete, true, "the replayed accepted turn finishes on its settle");
  assert.equal(h.messages().filter(node => node.classList?.contains("modify-message-user")).length, 1);
  h.dispose();
});

test("Stop while attachment screening ends the run and keeps the draft for retry", async () => {
  const answer = deferred();
  const requests = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachment_revision: 0 }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        if (prompts === 1) return answer.promise;
        return json(202, { accepted: true, turn_id: "turn-1" });
      },
      abort: () => json(202, { stopped: true })
    }
  });
  await h.session.prepare();
  const file = new File(["screened"], "guard.csv", { type: "text/csv" });
  const snapshot = fileDraft("Screened request", [{ name: "guard.csv", mimeType: "text/csv", file }]);
  const sending = h.session.submit(snapshot);
  await h.settle();
  assert.equal(h.lastRun().phase, "sending");
  assert.equal(h.stopHidden(), false, "Stop is available while the screen is running");
  const promptCall = h.api.prompts()[0];
  assert.equal(promptCall.headers["X-Exhibit-Submission-ID"], requests[0].submission_id,
    "the multipart prompt identifies its submission in header and body");
  await h.page.byId("modify-stop").click();
  await h.settle();
  assert.equal(h.lastRun().phase, "sending", "Stop waits for the prompt response, never aborting the fetch and losing its outcome");
  const abortCall = h.api.posts("/abort")[0];
  assert.equal(abortCall.query, "stream_id=stream-1", "an attachment run stops only its matching stream");
  assert.equal(abortCall.headers["X-Exhibit-Submission-ID"], requests[0].submission_id,
    "the scoped abort names the exact submission");
  answer.resolve(json(409, {
    code: "attachment_stopped",
    error: "Sending was stopped before the agent accepted the files. Your draft is still here."
  }));
  const result = await sending;
  await h.settle();
  assert.equal(result.kind, "refused");
  assert.equal(result.code, "attachment_stopped");
  assert.equal(h.lastRun().phase, "idle", "the browser does not wait for a settle that cannot arrive");
  assert.equal(h.stopHidden(), true, "no phantom turn remains to stop");
  assert.equal(h.finished.at(-1)?.outcome, "stopped");
  assert.equal(h.finished.at(-1)?.complete, false);
  assert.equal(h.api.posts("/abort").length, 1);

  // An intentional fresh send after Stop is a new submission, never a replay
  // of the stopped one.
  assert.equal((await h.session.submit(snapshot)).kind, "accepted");
  assert.equal(requests.length, 2);
  assert.notEqual(requests[1].submission_id, requests[0].submission_id,
    "a fresh send after Stop uses a new submission id");
  h.dispose();
});

test("a retry with a delayed response hides Stop and ignores a foreign identical echo and settle", async () => {
  const answer = deferred();
  const requests = [];
  const tickets = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        if (prompts === 1) throw new TypeError("network down after server accepted");
        if (prompts === 2) return answer.promise;
        return json(202, { accepted: true, turn_id: "turn-1" });
      },
      ticket: call => {
        tickets.push(call);
        return json(201, {
          sse_ticket: "ticket-failed", stream_id: "stream-1",
          running: false, stream_sequence: 3,
          turn_outcome: "failed", running_turn_id: "",
          attachments: [], attachment_revision: 0
        });
      }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "retry.csv", { type: "text/csv" });
  const snapshot = fileDraft("Retry me", [{ name: "retry.csv", mimeType: "text/csv", file }]);
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  const finishedBefore = h.finished.length;
  const retrying = h.session.submit(snapshot);
  await h.settle();
  assert.equal(h.lastRun().phase, "sending");
  assert.equal(h.stopHidden(), true, "a retry awaiting its replay response has no Stop");
  const queued = await h.session.submit(draft("After the retry"));
  assert.equal(queued.kind, "queued");

  await h.page.byId("modify-stop").click();
  await h.settle();
  assert.equal(h.api.posts("/abort").length, 0, "a reconciliation run never aborts another turn");

  // A different turn echoes the identical words and settles while the retry's
  // response is still pending. It must not be attributed to this submission.
  h.emit({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Retry me" }], timestamp: 2, turn_id: "turn-other" }
  });
  h.emit({ type: "agent_settled", turn_id: "turn-other" });
  await h.settle();
  assert.equal(h.finished.length, finishedBefore, "the foreign settle cannot complete the retry");
  assert.equal(h.lastRun().phase, "sending");
  assert.equal(h.stopHidden(), true);

  answer.resolve(json(202, {
    accepted: true, turn_id: "turn-ours", turn_outcome: "failed"
  }, { "X-Exhibit-Submission-Replayed": "true" }));
  const replay = await retrying;
  await h.settle();
  h.coverTo(3);
  await h.settle();
  assert.equal(replay.kind, "accepted");
  assert.equal(replay.replayed, true);
  assert.equal(tickets.length, 1);
  assert.match(tickets[0].query, /turn_id=turn-ours/);
  assert.equal(h.finished.at(-1)?.outcome, "failed");
  assert.equal(h.finished.at(-1)?.complete, false);
  assert.equal(h.lastRun().phase, "idle");
  assert.equal(h.stopHidden(), true);
  assert.equal(h.api.prompts().length, 2, "failed replay holds the queued change");
  assert.equal(h.queueRow.hidden(), false);
  assert.match(h.queueRow.status(), /Another request reached/);
  assert.equal(h.api.posts("/abort").length, 0);
  h.dispose();
});

test("a delayed replay ticket waits for its exact turn snapshot and queued work does not advance early", async () => {
  const ticketAnswer = deferred();
  const requests = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      prompt: call => {
        prompts++;
        if (prompts <= 2) {
          const { request } = multipartBody(call);
          requests.push(request);
          if (prompts === 1) throw new TypeError("network down after server accepted");
          return json(202, {
            accepted: true, turn_id: "turn-1", turn_outcome: "done", running_turn_id: ""
          }, { "X-Exhibit-Submission-Replayed": "true" });
        }
        return json(202, { accepted: true, turn_id: "turn-1" });
      },
      ticket: () => ticketAnswer.promise
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "delayed.csv", { type: "text/csv" });
  const snapshot = fileDraft("Retry me", [{ name: "delayed.csv", mimeType: "text/csv", file }]);
  assert.equal((await h.session.submit(snapshot)).kind, "held");

  const finishedBefore = h.finished.length;
  const retrying = h.session.submit(snapshot);
  await h.settle();
  const queued = await h.session.submit(draft("After the retry"));
  assert.equal(queued.kind, "queued");
  assert.equal(h.finished.length, finishedBefore, "a replay response alone cannot finish while its ticket is pending");
  assert.equal(h.stopHidden(), true);
  assert.equal(h.api.prompts().length, 2, "queued work does not advance while the ticket is delayed");

  ticketAnswer.resolve(json(201, {
    sse_ticket: "ticket-done", stream_id: "stream-1",
    running: false, stream_sequence: 3,
    turn_outcome: "done", running_turn_id: "",
    attachments: [], attachment_revision: 0
  }));
  const replay = await retrying;
  await h.settle();
  h.coverTo(3);
  await h.settle();
  assert.equal(replay.kind, "accepted");
  assert.equal(h.finished.at(-1)?.outcome, "done");
  assert.equal(h.finished.at(-1)?.complete, true);
  assert.equal(h.api.prompts().length, 3, "the clean replay releases the queued change after the ticket arrives");
  h.dispose();
});

test("a matching settle during a delayed replay ticket finishes the run without waiting, but holds the queue", async () => {
  const ticketAnswer = deferred();
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      prompt: call => {
        prompts++;
        if (prompts === 1) throw new TypeError("network down after server accepted");
        if (prompts === 2) {
          return json(202, {
            accepted: true, turn_id: "turn-1", turn_outcome: "running", running_turn_id: "turn-1"
          }, { "X-Exhibit-Submission-Replayed": "true" });
        }
        return json(202, { accepted: true, turn_id: "turn-1" });
      },
      ticket: () => ticketAnswer.promise
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "settled.csv", { type: "text/csv" });
  const snapshot = fileDraft("Retry me", [{ name: "settled.csv", mimeType: "text/csv", file }]);
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  const finishedBefore = h.finished.length;
  const retrying = h.session.submit(snapshot);
  await h.settle();
  assert.equal((await h.session.submit(draft("After the retry"))).kind, "queued");
  assert.equal(h.lastRun().phase, "working");

  h.emit({ type: "agent_settled", turn_id: "turn-other" });
  await h.settle();
  assert.equal(h.finished.length, finishedBefore, "another turn's settle cannot finish the replay");
  assert.equal(h.api.prompts().length, 2);

  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();
  assert.equal(h.lastRun().phase, "idle", "the matching settle finishes without waiting for the delayed ticket");
  assert.equal(h.finished.at(-1)?.outcome, "done");
  assert.equal(h.finished.at(-1)?.complete, false,
    "a foreign turn in the same window invalidates the baseline even though this turn settled");
  assert.equal(h.api.prompts().length, 2, "queued work stays held while the ticket remains delayed");
  assert.equal(h.queueRow.hidden(), false);
  assert.equal(h.stopHidden(), true);

  ticketAnswer.resolve(json(201, {
    sse_ticket: "ticket-late", stream_id: "stream-1",
    running: false, stream_sequence: 3,
    turn_outcome: "done", running_turn_id: "",
    attachments: [], attachment_revision: 0
  }));
  const replay = await retrying;
  await h.settle();
  assert.equal(replay.kind, "accepted");
  assert.equal(h.api.prompts().length, 2, "no queued change advances from the late ticket either");
  h.dispose();
});

test("a matching settle already received before a delayed replay response is consumed", async () => {
  const answer = deferred();
  const ticketAnswer = deferred();
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      prompt: call => {
        prompts++;
        if (prompts === 1) throw new TypeError("network down after server accepted");
        if (prompts === 2) return answer.promise;
        return json(202, { accepted: true, turn_id: "turn-1" });
      },
      ticket: () => ticketAnswer.promise
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "early-settle.csv", { type: "text/csv" });
  const snapshot = fileDraft("Retry me", [{ name: "early-settle.csv", mimeType: "text/csv", file }]);
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  const finishedBefore = h.finished.length;
  const retrying = h.session.submit(snapshot);
  await h.settle();

  h.emit({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Retry me" }], timestamp: 3, turn_id: "turn-1" }
  });
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();
  assert.equal(h.finished.length, finishedBefore, "before the replay response names its turn the settle is only buffered");

  answer.resolve(json(202, {
    accepted: true, turn_id: "turn-1", turn_outcome: "running", running_turn_id: "turn-1"
  }, { "X-Exhibit-Submission-Replayed": "true" }));
  await h.settle();
  assert.equal(h.lastRun().phase, "idle", "the buffered matching settle finishes the run while the ticket is still pending");
  assert.equal(h.finished.at(-1)?.outcome, "done");
  assert.equal(h.finished.at(-1)?.complete, true);

  ticketAnswer.resolve(json(201, {
    sse_ticket: "ticket-late", stream_id: "stream-1",
    running: false, stream_sequence: 3,
    turn_outcome: "done", running_turn_id: "",
    attachments: [], attachment_revision: 0
  }));
  const replay = await retrying;
  await h.settle();
  assert.equal(replay.kind, "accepted");
  h.dispose();
});

test("a replay with an unrelated running turn exposes no Stop and cannot abort it", async () => {
  const requests = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        if (prompts === 1) throw new TypeError("network down after server accepted");
        return json(202, {
          accepted: true, turn_id: "turn-ours", turn_outcome: "done"
        }, { "X-Exhibit-Submission-Replayed": "true" });
      },
      ticket: () => json(201, {
        sse_ticket: "ticket-replay", stream_id: "stream-1",
        running: true, stream_sequence: 0,
        turn_outcome: "done", running_turn_id: "turn-other",
        attachments: [], attachment_revision: 0
      })
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "replayed.csv", { type: "text/csv" });
  const snapshot = fileDraft("Retry me", [{ name: "replayed.csv", mimeType: "text/csv", file }]);
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  const replay = await h.session.submit(snapshot);
  assert.equal(replay.kind, "accepted");
  assert.equal(replay.replayed, true);
  assert.equal(h.lastRun().phase, "idle", "our exact turn is done even while another turn runs");
  assert.equal(h.stopHidden(), true, "another tab's running turn has no Stop on this page");
  await h.page.byId("modify-stop").click();
  await h.settle();
  assert.equal(h.api.posts("/abort").length, 0, "the unrelated running turn is never aborted");
  assert.equal(h.finished.at(-1)?.outcome, "done");
  assert.equal(h.finished.at(-1)?.complete, true);
  h.dispose();
});

test("an unverifiable replay outcome stays incomplete and holds queued work", async () => {
  const requests = [];
  let prompts = 0;
  const answer = deferred();
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        if (prompts === 1) throw new TypeError("network down after server accepted");
        if (prompts === 2) return answer.promise;
        return json(202, { accepted: true, turn_id: "turn-1" });
      },
      ticket: () => json(201, {
        sse_ticket: "ticket-fresh", stream_id: "stream-1",
        running: false, stream_sequence: 2,
        turn_outcome: "unknown", running_turn_id: "",
        attachments: [], attachment_revision: 0
      })
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "unknown.csv", { type: "text/csv" });
  const snapshot = fileDraft("Retry me", [{ name: "unknown.csv", mimeType: "text/csv", file }]);
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  const replaying = h.session.submit(snapshot);
  await h.settle();
  const queued = await h.session.submit(draft("After the replay"));
  assert.equal(queued.kind, "queued");
  answer.resolve(json(202, {
    accepted: true, turn_id: "turn-1", turn_outcome: "unknown"
  }, { "X-Exhibit-Submission-Replayed": "true" }));
  const replay = await replaying;
  await h.settle();
  assert.equal(replay.kind, "accepted");
  assert.equal(h.lastRun().phase, "idle");
  assert.equal(h.stopHidden(), true);
  assert.equal(h.finished.at(-1)?.outcome, "unknown");
  assert.equal(h.finished.at(-1)?.complete, false, "fresh ticket state alone never proves completion");
  assert.equal(h.queueRow.hidden(), false);
  assert.match(h.queueRow.status(), /may be incomplete|Could not be confirmed/);
  assert.equal(h.api.prompts().length, 2, "queued work is not sent automatically on an unknown outcome");
  h.dispose();
});

test("a fresh multipart upload buffers foreign echoes and settlements until its exact turn is accepted", async () => {
  const answer = deferred();
  const requests = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        if (prompts === 1) return answer.promise;
        return json(202, { accepted: true, turn_id: "turn-2" });
      }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "fresh.csv", { type: "text/csv" });
  const snapshot = fileDraft("Fresh request", [{ name: "fresh.csv", mimeType: "text/csv", file }]);
  const sending = h.session.submit(snapshot);
  await h.settle();
  assert.equal(h.lastRun().phase, "sending");
  assert.equal(h.stopHidden(), false, "Stop is live during the upload");

  // A different turn echoes both different and identical words and settles
  // while the upload response is still pending. None of it may finish this run.
  h.emit({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Other words" }], timestamp: 1, turn_id: "turn-other" }
  });
  h.emit({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Fresh request" }], timestamp: 2, turn_id: "turn-other" }
  });
  h.emit({ type: "agent_start" });
  h.emit({ type: "agent_settled", turn_id: "turn-other", turn_outcome: "done" });
  await h.settle();
  assert.equal(h.finished.length, 0, "a foreign settlement cannot finish the fresh upload");
  assert.equal(h.lastRun().phase, "sending");
  assert.equal(h.stopHidden(), false);

  answer.resolve(json(202, { accepted: true, turn_id: "turn-1" }));
  const result = await sending;
  await h.settle();
  assert.equal(result.kind, "accepted");
  assert.equal(h.lastRun().phase, "working");
  assert.equal(h.stopHidden(), false, "a fresh accepted turn still exposes Stop");

  h.echo("Fresh request", 3, "turn-1");
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();
  assert.equal(h.finished.length, 1);
  assert.equal(h.finished[0].outcome, "done");
  assert.equal(h.finished[0].complete, false,
    "foreign work invalidates the baseline even though only the exact accepted turn finishes the run");
  h.dispose();
});

test("fresh multipart Stop stays scoped to its submission while foreign settlements are buffered", async () => {
  const answer = deferred();
  const requests = [];
  const h = await harness({
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      prompt: call => {
        const { request } = multipartBody(call);
        requests.push(request);
        return answer.promise;
      },
      abort: () => json(202, { stopped: true })
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "stop.csv", { type: "text/csv" });
  const snapshot = fileDraft("Stop fresh upload", [{ name: "stop.csv", mimeType: "text/csv", file }]);
  const sending = h.session.submit(snapshot);
  await h.settle();
  h.emit({ type: "agent_settled", turn_id: "turn-foreign", turn_outcome: "done" });
  await h.settle();
  assert.equal(h.finished.length, 0);
  assert.equal(h.stopHidden(), false);
  await h.page.byId("modify-stop").click();
  await h.settle();
  const abort = h.api.posts("/abort")[0];
  assert.ok(abort, "Stop reached the server during the upload");
  assert.equal(abort.query, "stream_id=stream-1");
  assert.equal(abort.headers["X-Exhibit-Submission-ID"], requests[0].submission_id);
  assert.equal(h.lastRun().phase, "sending");

  answer.resolve(json(202, { accepted: true, turn_id: "turn-1" }));
  const result = await sending;
  await h.settle();
  assert.equal(result.kind, "accepted");
  assert.equal(h.lastRun().phase, "working");
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "stopped" });
  await h.settle();
  assert.equal(h.finished.at(-1)?.outcome, "stopped");
  assert.equal(h.finished.at(-1)?.complete, false);
  assert.equal(h.api.posts("/abort").length, 1);
  h.dispose();
});

for (const outcome of ["failed", "stopped"]) {
  test(`a buffered ${outcome} settlement before a delayed replay response is never reported done`, async () => {
    const answer = deferred();
    const requests = [];
    let prompts = 0;
    const h = await harness({
      responses: {
        create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
        prompt: call => {
          prompts++;
          const { request } = multipartBody(call);
          requests.push(request);
          if (prompts === 1) throw new TypeError("network down after server accepted");
          return answer.promise;
        },
        ticket: () => json(201, {
          sse_ticket: "ticket-proof", stream_id: "stream-1", running: false, stream_sequence: 3,
          turn_outcome: outcome, running_turn_id: "", attachments: [], attachment_revision: 0
        })
      }
    });
    await h.session.prepare();
    const file = new File(["x"], "delayed.csv", { type: "text/csv" });
    const snapshot = fileDraft("Retry delayed", [{ name: "delayed.csv", mimeType: "text/csv", file }]);
    assert.equal((await h.session.submit(snapshot)).kind, "held");
    const finishedBefore = h.finished.length;
    const retrying = h.session.submit(snapshot);
    await h.settle();
    assert.equal((await h.session.submit(draft("After the retry"))).kind, "queued");

    h.emit({
      type: "message_end",
      message: { role: "user", content: [{ type: "text", text: "Retry delayed" }], timestamp: 1, turn_id: "turn-1" }
    });
    h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: outcome });
    await h.settle();
    assert.equal(h.finished.length, finishedBefore, "the settlement is buffered until the replay names its turn");

    answer.resolve(json(202, {
      accepted: true, turn_id: "turn-1", turn_outcome: "running", running_turn_id: "turn-1"
    }, { "X-Exhibit-Submission-Replayed": "true" }));
    const replay = await retrying;
    await h.settle();
    assert.equal(replay.kind, "accepted");
    assert.equal(replay.replayed, true);
    assert.equal(h.finished.at(-1)?.outcome, outcome);
    assert.equal(h.finished.at(-1)?.complete, false);
    assert.equal(h.lastRun().phase, "idle");
    assert.equal(h.queueRow.hidden(), false);
    assert.equal(h.api.prompts().length, 2, "a failed or stopped replay holds the queued change");
    h.dispose();
  });

  test(`a delayed replay ticket reporting ${outcome} corrects a running snapshot and unlabelled settlement`, async () => {
    const answer = deferred();
    const ticketAnswer = deferred();
    const requests = [];
    let prompts = 0;
    const h = await harness({
      responses: {
        create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
        prompt: call => {
          prompts++;
          const { request } = multipartBody(call);
          requests.push(request);
          if (prompts === 1) throw new TypeError("network down after server accepted");
          return answer.promise;
        },
        ticket: () => ticketAnswer.promise
      }
    });
    await h.session.prepare();
    const file = new File(["x"], "corrected.csv", { type: "text/csv" });
    const snapshot = fileDraft("Retry corrected", [{ name: "corrected.csv", mimeType: "text/csv", file }]);
    assert.equal((await h.session.submit(snapshot)).kind, "held");
    const finishedBefore = h.finished.length;
    const retrying = h.session.submit(snapshot);
    await h.settle();
    assert.equal((await h.session.submit(draft("After the retry"))).kind, "queued");

    // The provider failure and settlement arrive before the replay response
    // proves which exact turn this page sent.
    h.emit({
      type: "agent_end", willRetry: false,
      messages: [{ role: "assistant", stopReason: "error", errorMessage: "provider exploded" }]
    });
    h.emit({ type: "agent_settled", turn_id: "turn-1" });
    await h.settle();
    assert.equal(h.finished.length, finishedBefore);

    // The delayed response still describes the earlier running snapshot.
    answer.resolve(json(202, {
      accepted: true, turn_id: "turn-1", turn_outcome: "running", running_turn_id: "turn-1"
    }, { "X-Exhibit-Submission-Replayed": "true" }));
    await h.settle();
    assert.equal(h.lastRun().phase, "working");
    assert.equal(h.stopHidden(), true);
    assert.equal(h.finished.length, finishedBefore,
      "a settlement without a terminal outcome never guesses success");

    ticketAnswer.resolve(json(201, {
      sse_ticket: "ticket-proof", stream_id: "stream-1", running: false, stream_sequence: 4,
      turn_outcome: outcome, running_turn_id: "", attachments: [], attachment_revision: 0
    }));
    const replay = await retrying;
    await h.settle();
    h.coverTo(4);
    await h.settle();
    assert.equal(replay.kind, "accepted");
    assert.equal(h.finished.at(-1)?.outcome, outcome, "the exact ticket corrects the earlier running snapshot");
    assert.equal(h.finished.at(-1)?.complete, false);
    assert.equal(h.queueRow.hidden(), false);
    assert.equal(h.api.prompts().length, 2);
    h.dispose();
  });

  test(`a ${outcome} settlement during a delayed replay ticket finishes ${outcome} and holds the queue`, async () => {
    const answer = deferred();
    const ticketAnswer = deferred();
    let prompts = 0;
    const h = await harness({
      responses: {
        create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
        prompt: call => {
          prompts++;
          multipartBody(call);
          if (prompts === 1) throw new TypeError("network down after server accepted");
          return answer.promise;
        },
        ticket: () => ticketAnswer.promise
      }
    });
    await h.session.prepare();
    const file = new File(["x"], "settled.csv", { type: "text/csv" });
    const snapshot = fileDraft("Retry settled", [{ name: "settled.csv", mimeType: "text/csv", file }]);
    assert.equal((await h.session.submit(snapshot)).kind, "held");
    const finishedBefore = h.finished.length;
    const retrying = h.session.submit(snapshot);
    await h.settle();
    assert.equal((await h.session.submit(draft("After the retry"))).kind, "queued");
    answer.resolve(json(202, {
      accepted: true, turn_id: "turn-1", turn_outcome: "running", running_turn_id: "turn-1"
    }, { "X-Exhibit-Submission-Replayed": "true" }));
    await h.settle();
    assert.equal(h.lastRun().phase, "working");

    h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: outcome });
    await h.settle();
    assert.equal(h.finished.length, finishedBefore + 1);
    assert.equal(h.finished.at(-1)?.outcome, outcome);
    assert.equal(h.finished.at(-1)?.complete, false);
    assert.equal(h.lastRun().phase, "idle");
    assert.equal(h.queueRow.hidden(), false);
    assert.equal(h.api.prompts().length, 2);

    ticketAnswer.resolve(json(201, {
      sse_ticket: "ticket-late", stream_id: "stream-1", running: false, stream_sequence: 3,
      turn_outcome: outcome, running_turn_id: "", attachments: [], attachment_revision: 0
    }));
    const replay = await retrying;
    await h.settle();
    assert.equal(replay.kind, "accepted");
    assert.equal(h.api.prompts().length, 2, "the held queue did not advance on the late ticket");
    h.dispose();
  });

  test(`a fresh upload's buffered ${outcome} settlement is not guessed done after its delayed response`, async () => {
    const answer = deferred();
    const h = await harness({
      responses: {
        create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
        prompt: () => answer.promise
      }
    });
    await h.session.prepare();
    const file = new File(["x"], "fresh-stop.csv", { type: "text/csv" });
    const snapshot = fileDraft("Fresh terminal", [{ name: "fresh-stop.csv", mimeType: "text/csv", file }]);
    const sending = h.session.submit(snapshot);
    await h.settle();
    h.emit({
      type: "message_end",
      message: { role: "user", content: [{ type: "text", text: "Fresh terminal" }], timestamp: 1, turn_id: "turn-1" }
    });
    h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: outcome });
    await h.settle();
    assert.equal(h.finished.length, 0, "the fresh upload buffers the settlement until acceptance");
    answer.resolve(json(202, { accepted: true, turn_id: "turn-1" }));
    const result = await sending;
    await h.settle();
    assert.equal(result.kind, "accepted");
    assert.equal(h.finished.length, 1);
    assert.equal(h.finished[0].outcome, outcome);
    assert.equal(h.finished[0].complete, false);
    assert.equal(h.lastRun().phase, "idle");
    h.dispose();
  });
}

for (const outcome of ["failed", "stopped"]) {
  test(`a ${outcome} replay ticket proof arrives before a later settlement and is never overwritten`, async () => {
    const answer = deferred();
    const ticketAnswer = deferred();
    let prompts = 0;
    const h = await harness({
      responses: {
        create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
        prompt: call => {
          prompts++;
          multipartBody(call);
          if (prompts === 1) throw new TypeError("network down after server accepted");
          return answer.promise;
        },
        ticket: () => ticketAnswer.promise
      }
    });
    await h.session.prepare();
    const file = new File(["x"], "proof.csv", { type: "text/csv" });
    const snapshot = fileDraft("Retry proof", [{ name: "proof.csv", mimeType: "text/csv", file }]);
    assert.equal((await h.session.submit(snapshot)).kind, "held");
    const retrying = h.session.submit(snapshot);
    await h.settle();
    assert.equal((await h.session.submit(draft("After the retry"))).kind, "queued");
    answer.resolve(json(202, {
      accepted: true, turn_id: "turn-1", turn_outcome: "running", running_turn_id: "turn-1"
    }, { "X-Exhibit-Submission-Replayed": "true" }));
    await h.settle();
    assert.equal(h.lastRun().phase, "working");

    ticketAnswer.resolve(json(201, {
      sse_ticket: "ticket-proof", stream_id: "stream-1", running: false, stream_sequence: 4,
      turn_outcome: outcome, running_turn_id: "", attachments: [], attachment_revision: 0
    }));
    const replay = await retrying;
    await h.settle();
    h.coverTo(4);
    await h.settle();
    assert.equal(replay.kind, "accepted");
    assert.equal(h.finished.at(-1)?.outcome, outcome);
    assert.equal(h.finished.at(-1)?.complete, false);
    assert.equal(h.queueRow.hidden(), false);
    assert.equal(h.api.prompts().length, 2);

    h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
    await h.settle();
    assert.equal(h.finished.at(-1)?.outcome, outcome, "the exact ticket outcome is not overwritten by a later settlement");
    assert.equal(h.api.prompts().length, 2, "the held queue did not advance");
    h.dispose();
  });

  test(`a fresh accepted upload finishes as ${outcome} on a later matching settlement`, async () => {
    const h = await harness({
      responses: {
        create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
        prompt: () => json(202, { accepted: true, turn_id: "turn-1" })
      }
    });
    await h.session.prepare();
    const file = new File(["x"], "late.csv", { type: "text/csv" });
    const snapshot = fileDraft("Late terminal", [{ name: "late.csv", mimeType: "text/csv", file }]);
    assert.equal((await h.session.submit(snapshot)).kind, "accepted");
    assert.equal(h.lastRun().phase, "working");
    h.echo("Late terminal", 1, "turn-1");
    h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: outcome });
    await h.settle();
    assert.equal(h.finished.at(-1)?.outcome, outcome);
    assert.equal(h.finished.at(-1)?.complete, false);
    h.dispose();
  });
}

test("a settlement without a terminal outcome waits for exact ticket proof instead of guessing done", async () => {
  const h = await harness({
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      prompt: () => json(202, { accepted: true, turn_id: "turn-1" }),
      ticket: () => json(201, {
        sse_ticket: "ticket-proof", stream_id: "stream-1", running: false, stream_sequence: 3,
        turn_outcome: "failed", running_turn_id: "", attachments: [], attachment_revision: 0
      })
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "proof.csv", { type: "text/csv" });
  const snapshot = fileDraft("Needs proof", [{ name: "proof.csv", mimeType: "text/csv", file }]);
  assert.equal((await h.session.submit(snapshot)).kind, "accepted");
  h.echo("Needs proof", 1, "turn-1");
  h.emit({ type: "agent_settled", turn_id: "turn-1" });
  await h.settle();
  assert.equal(h.api.tickets().length, 1, "the page asked for this exact turn's outcome");
  h.coverTo(3);
  await h.settle();
  assert.equal(h.finished.at(-1)?.outcome, "failed");
  assert.equal(h.finished.at(-1)?.complete, false);
  h.dispose();
});

test("an unverifiable attachment terminal outcome stays incomplete and never completes", async () => {
  const h = await harness({
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      prompt: () => json(202, { accepted: true, turn_id: "turn-1" }),
      ticket: () => json(201, {
        sse_ticket: "ticket-proof", stream_id: "stream-1", running: true, stream_sequence: 2,
        turn_outcome: "unknown", running_turn_id: "turn-1", attachments: [], attachment_revision: 0
      })
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "unknown-proof.csv", { type: "text/csv" });
  const snapshot = fileDraft("Unknown proof", [{ name: "unknown-proof.csv", mimeType: "text/csv", file }]);
  assert.equal((await h.session.submit(snapshot)).kind, "accepted");
  h.echo("Unknown proof", 1, "turn-1");
  h.emit({ type: "agent_settled", turn_id: "turn-1" });
  await h.settle();
  assert.equal(h.finished.at(-1)?.outcome, "unknown");
  assert.equal(h.finished.at(-1)?.complete, false);
  h.dispose();
});

test("an unaccepted uncertain replay keeps the draft identity and reports the uncertain status", async () => {
  const requests = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        if (prompts === 1) throw new TypeError("network down after the server may have received it");
        return json(202, {
          accepted: false, turn_id: "turn-unproven", turn_outcome: "unknown", running_turn_id: ""
        }, { "X-Exhibit-Submission-Replayed": "true" });
      }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "uncertain.csv", { type: "text/csv" });
  const snapshot = fileDraft("Uncertain files", [{ name: "uncertain.csv", mimeType: "text/csv", file }]);
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  const replay = await h.session.submit(snapshot);
  await h.settle();
  assert.equal(replay.kind, "held", "accepted:false is an unproven delivery, not an accepted send");
  assert.equal(requests.length, 2);
  assert.equal(requests[1].submission_id, requests[0].submission_id,
    "the unproven delivery preserves its submission identity for an exact retry");
  assert.equal(h.lastRun().phase, "idle");
  assert.equal(h.stopHidden(), true);
  assert.equal(h.finished.at(-1)?.outcome, "unknown");
  assert.equal(h.finished.at(-1)?.complete, false);
  assert.ok(notices(h).includes("The request may not have reached the agent. Check the conversation before sending it again."),
    "the person sees a clear uncertain-status notice");
  h.dispose();
});

test("a live attachment removal tombstones active and queued files", async () => {
  const seen = [];
  const h = await harness({
    onAttachments: state => seen.push(state),
    responses: {
      create: () => json(201, {
        id: "session-1", sse_ticket: "ticket-1",
        attachments: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }],
        attachment_revision: 1
      })
    }
  });
  await h.session.prepare();
  assert.equal((await h.session.submit(draft("First"))).kind, "accepted");
  assert.equal((await h.session.submit(draft("Queued second"))).kind, "queued");
  h.emit({ type: "exhibit_attachment_removed", attachment_id: "att-1" });
  await h.settle();
  assert.equal(seen.at(-1).attachments[0].unavailable, true);
  assert.equal(h.queueRow.status(), "The attached files changed. Check them and send again.");
  assert.equal(h.queueRow.sendHidden(), true, "queued work using the removed file needs review");
  assert.equal(h.queueRow.restoreHidden(), false);
  h.dispose();
});

test("attachment failure categories render their own live notices", async () => {
  const h = await harness();
  await h.session.submit(draft("Show this image"));
  h.echo("Show this image");
  h.emit({ type: "extension_error", error: "attachment projection failed", attachment_failure: "image", turn_id: "turn-1" });
  h.emit({ type: "extension_error", error: "attachment projection failed", attachment_failure: "context", turn_id: "turn-1" });
  h.emit({ type: "extension_error", error: "attachment projection failed", attachment_failure: "projection", turn_id: "turn-1" });
  await h.settle();
  const errors = h.messages()
    .filter(node => node.classList?.contains("modify-message-error"))
    .map(node => node.textContent);
  assert.equal(errors.length, 3);
  assert.match(errors[0], /does not support attached images/);
  assert.match(errors[1], /too large for the model’s context/);
  assert.match(errors[2], /could not be added to the agent’s request/);
  h.dispose();
});

// --- attachment recovery across acceptance, retries and foreign work ------

test("a delayed 202 still attributes saves and settlement that arrived before acceptance", async () => {
  const answer = deferred();
  let head = 7;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 8, origin: "agent", session_id: "session-1", current: true },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      }),
      prompt: call => { multipartBody(call); return answer.promise; }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "delayed.csv", { type: "text/csv" });
  const sending = h.session.submit(fileDraft("Delayed saves", [{
    name: "delayed.csv", mimeType: "text/csv", file
  }], { id: "draft-delayed" }));
  await h.settle();

  // The turn echoes, saves and settles while its HTTP 202 is still delayed.
  h.echo("Delayed saves", 1, "turn-1");
  h.emit({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated", turn_id: "turn-1" });
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();
  assert.equal(h.finished.length, 0, "nothing finishes until the exact turn is accepted");

  head = 8;
  answer.resolve(json(202, { accepted: true, turn_id: "turn-1" }));
  const result = await sending;
  await h.settle();
  await h.settle();
  assert.equal(result.kind, "accepted");
  assert.equal(h.finished.length, 1);
  assert.equal(h.finished[0].draftId, "draft-delayed");
  assert.equal(h.finished[0].outcome, "done");
  assert.equal(h.finished[0].artifactSaved, true, "the save arrived before acceptance was not lost");
  assert.equal(h.finished[0].complete, true);
  assert.ok(h.previewRequests.some(request => request.kind === "source"),
    "the saved document refreshes the preview");
  assert.equal(h.page.byId("modify-status").textContent, "Change saved");
  assert.equal(h.page.byId("modify-undo").hidden, false,
    "a complete own save still offers its baseline Undo");
  h.dispose();
});

test("a lost response followed by an exact retry keeps the baseline and buffered saves", async () => {
  const requests = [];
  let prompts = 0;
  let head = 7;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 8, origin: "agent", session_id: "session-1", current: true },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      }),
      prompt: call => {
        const { request } = multipartBody(call);
        requests.push(request);
        prompts++;
        if (prompts === 1) throw new TypeError("network down after the server accepted it");
        return json(202, { accepted: true, turn_id: "turn-1", turn_outcome: "done" },
          { "X-Exhibit-Submission-Replayed": "true" });
      }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "retry-save.csv", { type: "text/csv" });
  const snapshot = fileDraft("Retry saved", [{
    name: "retry-save.csv", mimeType: "text/csv", file
  }], { id: "draft-retry-saved" });
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  await h.settle();

  // The save and settlement arrive while the lost attempt has no admitted run,
  // between the lost response and the exact retry.
  h.echo("Retry saved", 1, "turn-1");
  h.emit({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated", turn_id: "turn-1" });
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();
  head = 8;

  const retry = await h.session.submit(snapshot);
  await h.settle();
  await h.settle();
  assert.equal(retry.kind, "accepted");
  assert.equal(retry.replayed, true);
  assert.equal(requests.length, 2);
  assert.equal(requests[0].submission_id, requests[1].submission_id);
  const result = h.finished.at(-1);
  assert.equal(result.outcome, "done");
  assert.equal(result.artifactSaved, true, "the buffered save belongs to the replayed turn");
  assert.equal(result.complete, true);
  assert.equal(result.startSeq, 7, "the original baseline survives the retry");
  assert.equal(h.page.byId("modify-undo").hidden, false,
    "Undo restores the original baseline, not the retry's later head");
  h.dispose();
});

test("rejecting an intervening draft never changes a queued uncertain retry identity", async () => {
  const seenSubmissions = new Set();
  const bRequests = [];
  let providerDeliveries = 0;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }],
        attachment_revision: 1
      }),
      prompt: call => {
        const { request } = multipartBody(call);
        if (request.message === "A change") {
          seenSubmissions.add(request.submission_id);
          providerDeliveries++;
          return json(202, { accepted: true, turn_id: "turn-1" });
        }
        if (request.message === "B change") {
          bRequests.push(request);
          if (seenSubmissions.has(request.submission_id)) {
            return json(202, { accepted: true, turn_id: "turn-2", turn_outcome: "done" },
              { "X-Exhibit-Submission-Replayed": "true" });
          }
          seenSubmissions.add(request.submission_id);
          providerDeliveries++;
          throw new TypeError("response lost after the server accepted B");
        }
        return json(202, { accepted: true, turn_id: "turn-c" });
      }
    }
  });
  await h.session.prepare();
  assert.equal((await h.session.submit({ ...draft("A change"), id: "draft-a" })).kind, "accepted");
  assert.equal((await h.session.submit({ ...draft("B change"), id: "draft-b" })).kind, "queued");

  h.echo("A change", 1, "turn-1");
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();
  await h.settle();
  assert.equal(bRequests.length, 1, "B auto-sent once after A settled");
  assert.equal(h.queueRow.hidden(), false, "the lost response holds B in the queue");
  assert.equal(h.queueRow.sendHidden(), false);

  // B's own turn settled while the response was lost and the active set stayed
  // unchanged. Then the person tries another draft while B is still held.
  h.echo("B change", 2, "turn-2");
  h.emit({ type: "agent_settled", turn_id: "turn-2", turn_outcome: "done" });
  await h.settle();
  const file = new File(["x"], "c.csv", { type: "text/csv" });
  const rejected = await h.session.submit(fileDraft("C change", [{
    name: "c.csv", mimeType: "text/csv", file
  }], { id: "draft-c" }));
  assert.equal(rejected.kind, "rejected");
  assert.equal(rejected.message, "A change is waiting. Send or remove it first.");
  assert.equal(bRequests.length, 1, "the rejected draft never reached the server");

  await h.queueRow.send();
  await h.settle();
  await h.settle();
  assert.equal(bRequests.length, 2);
  assert.equal(bRequests[1].submission_id, bRequests[0].submission_id,
    "retrying B keeps its original submission id");
  assert.equal(bRequests[1].attachment_revision, bRequests[0].attachment_revision,
    "retrying B keeps its original attachment revision");
  assert.equal(providerDeliveries, 2, "one provider delivery each for A and B");
  assert.equal([...seenSubmissions].length, 2, "B was dispatched only once");
  const bFinished = h.finished.filter(result => result.draftId === "draft-b");
  assert.equal(bFinished.at(-1)?.outcome, "done");
  assert.equal(bFinished.at(-1)?.complete, true);
  h.dispose();
});

test("a foreign identical prompt and save during upload suppress Undo and queue advancement", async () => {
  const answer = deferred();
  let head = 7;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 9, origin: "agent", session_id: "session-1", current: true },
          { seq: 8, origin: "agent", session_id: "session-1", current: false },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      }),
      prompt: call => { multipartBody(call); return answer.promise; }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "same.csv", { type: "text/csv" });
  const sending = h.session.submit(fileDraft("Same words", [{
    name: "same.csv", mimeType: "text/csv", file
  }], { id: "draft-same" }));
  await h.settle();
  assert.equal((await h.session.submit(draft("After the interfering change"))).kind, "queued");

  // Another tab submits the identical words and saves while this upload is
  // still in flight.
  h.echo("Same words", 2, "turn-other");
  h.emit({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated", turn_id: "turn-other" });
  h.emit({ type: "agent_settled", turn_id: "turn-other", turn_outcome: "done" });
  head = 8;
  await h.settle();

  // This tab's own turn is accepted and saves version 9.
  h.echo("Same words", 3, "turn-1");
  h.emit({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated", turn_id: "turn-1" });
  head = 9;
  answer.resolve(json(202, { accepted: true, turn_id: "turn-1" }));
  assert.equal((await sending).kind, "accepted");
  await h.settle();
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();
  await h.settle();

  const local = h.finished.find(result => result.draftId === "draft-same");
  assert.equal(local.outcome, "done");
  assert.equal(local.artifactSaved, true);
  assert.equal(local.complete, false, "intervening foreign work invalidates the baseline");
  assert.equal(local.startSeq, 7);
  assert.equal(h.api.prompts().length, 1, "the queued follow-up did not advance");
  assert.equal(h.queueRow.hidden(), false);
  assert.equal(h.page.byId("modify-undo").hidden, true,
    "Undo must not revert the other tab's identical-prompt save");
  assert.ok(h.previewRequests.some(request => request.kind === "source"),
    "the authoritative saved document still refreshes the preview");
  assert.equal(h.api.calls.some(call => call.path.endsWith("/versions")), false,
    "an unsafe baseline never even asks for Undo versions");
  h.dispose();
});

test("a stream interruption stays incomplete through a successful settlement and hides Undo", async () => {
  let head = 7;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }],
        attachment_revision: 1
      }),
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 8, origin: "agent", session_id: "session-1", current: true },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      }),
      prompt: () => json(202, { accepted: true, turn_id: "turn-1" })
    }
  });
  await h.session.prepare();
  assert.equal((await h.session.submit({ ...draft("Survive a gap"), id: "draft-gap" })).kind, "accepted");
  assert.equal((await h.session.submit({ ...draft("After the gap"), id: "draft-after-gap" })).kind, "queued");
  h.echo("Survive a gap", 1, "turn-1");
  await h.settle();

  h.stream().fail();
  await h.settle();
  assert.equal(h.queueRow.hidden(), false, "the gap holds the waiting change");
  await h.ticks.advance(1000);
  await h.settle();
  h.emit({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated", turn_id: "turn-1" });
  head = 8;
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();
  await h.settle();

  const finished = h.finished.at(-1);
  assert.equal(finished.outcome, "done");
  assert.equal(finished.artifactSaved, true);
  assert.equal(finished.complete, false, "a reconnect gap is not promoted back to complete");
  assert.equal(h.api.prompts().length, 1, "the queued change never advances after a gap");
  assert.equal(h.page.byId("modify-undo").hidden, true, "no Undo for a baseline a gap could not prove");
  assert.ok(h.previewRequests.some(request => request.kind === "source"),
    "an incomplete outcome refreshes the authoritative saved state");
  h.dispose();
});

test("legacy untagged saves are attributed only inside an unambiguous matching echo boundary", async () => {
  const accepted = () => harness({
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      prompt: () => json(202, { accepted: true, turn_id: "turn-1" })
    }
  });
  const file = () => new File(["x"], "legacy.csv", { type: "text/csv" });

  const inside = await accepted();
  await inside.session.prepare();
  assert.equal((await inside.session.submit(fileDraft("Legacy save", [{
    name: "legacy.csv", mimeType: "text/csv", file: file()
  }]))).kind, "accepted");
  inside.echo("Legacy save", 1, "turn-1");
  inside.emit({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated" });
  inside.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await inside.settle();
  assert.equal(inside.finished.at(-1)?.artifactSaved, true);
  assert.equal(inside.finished.at(-1)?.complete, true);
  inside.dispose();

  const before = await accepted();
  await before.session.prepare();
  assert.equal((await before.session.submit(fileDraft("Unordered save", [{
    name: "legacy.csv", mimeType: "text/csv", file: file()
  }]))).kind, "accepted");
  // The legacy effect arrives before this turn's exact echo, so it has no
  // unambiguous boundary and must not be asserted as this turn's save.
  before.emit({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated" });
  before.echo("Unordered save", 2, "turn-1");
  before.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await before.settle();
  assert.equal(before.finished.at(-1)?.artifactSaved, false);
  assert.equal(before.finished.at(-1)?.complete, false);
  before.dispose();
});

test("an unavailable attachment manifest keeps the draft and retires its submission id", async () => {
  for (const [body, expected] of [
    [{ code: "attachment_input_unavailable", error: "The manifest could not be read." }, "The manifest could not be read."],
    [{ code: "attachment_input_unavailable" }, "The attached files could not be read, so nothing was sent. Your draft and files are still here."]
  ]) {
    const requests = [];
    let prompts = 0;
    const h = await harness({
      responses: {
        create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachment_revision: 0 }),
        prompt: call => {
          prompts++;
          const { request } = multipartBody(call);
          requests.push(request);
          if (prompts === 1) return json(422, { ...body, submission_id: request.submission_id });
          return json(202, { accepted: true, turn_id: "turn-1" });
        }
      }
    });
    await h.session.prepare();
    const file = new File(["x"], "manifest.csv", { type: "text/csv" });
    const snapshot = fileDraft("Use the manifest", [{
      name: "manifest.csv", mimeType: "text/csv", file
    }]);
    const refused = await h.session.submit(snapshot);
    assert.equal(refused.kind, "refused");
    assert.equal(refused.code, "attachment_input_unavailable");
    assert.equal(refused.message, expected);
    assert.equal(refused.submissionId, requests[0].submission_id);
    assert.equal(h.lastRun().phase, "idle");
    assert.equal(h.stopHidden(), true);
    assert.equal(h.finished.length, 0, "no Pi turn is awaited for a handled input");

    const retried = await h.session.submit(snapshot);
    assert.equal(retried.kind, "accepted");
    assert.equal(requests.length, 2);
    assert.notEqual(requests[1].submission_id, requests[0].submission_id,
      "a handled input before acceptance retires its submission id");
    h.dispose();
  }
});

// --- delayed/reordered outcomes, frozen retries and replay coverage --------

test("a foreign same-session save after the matching settlement suppresses delayed completion and Undo", async () => {
  const answer = deferred();
  let head = 7;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 9, origin: "agent", session_id: "session-1", current: true },
          { seq: 8, origin: "agent", session_id: "session-1", current: false },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      }),
      prompt: call => { multipartBody(call); return answer.promise; }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "same.csv", { type: "text/csv" });
  const sending = h.session.submit(fileDraft("Save version eight", [{
    name: "same.csv", mimeType: "text/csv", file
  }], { id: "draft-delayed-foreign" }));
  await h.settle();
  assert.equal((await h.session.submit({ ...draft("Queued after"), id: "draft-queued-after" })).kind, "queued");

  // This turn saves v8 and settles. Another tab in the same conversation
  // saves v9 and settles after that matching settlement, while the HTTP 202
  // is still delayed.
  h.stream().deliver({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Save version eight" }], timestamp: 1, turn_id: "turn-1" }
  }, { id: 1 });
  h.stream().deliver({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated", turn_id: "turn-1" }, { id: 2 });
  h.stream().deliver({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" }, { id: 3 });
  head = 8;
  h.stream().deliver({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Other tab" }], timestamp: 2, turn_id: "turn-other" }
  }, { id: 4 });
  h.stream().deliver({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated", turn_id: "turn-other" }, { id: 5 });
  h.stream().deliver({ type: "agent_settled", turn_id: "turn-other", turn_outcome: "done" }, { id: 6 });
  head = 9;
  await h.settle();

  answer.resolve(json(202, { accepted: true, turn_id: "turn-1" }));
  assert.equal((await sending).kind, "accepted");
  await h.settle();
  await h.settle();

  const local = h.finished.find(result => result.draftId === "draft-delayed-foreign");
  assert.equal(local.outcome, "done");
  assert.equal(local.artifactSaved, true);
  assert.equal(local.artifactSaveCount, 1);
  assert.equal(local.startSeq, 7);
  assert.equal(local.complete, false, "foreign work after the matching settlement is still in the interval");
  assert.equal(h.api.prompts().length, 1, "the queued change did not advance");
  assert.equal(h.queueRow.hidden(), false);
  assert.equal(h.page.byId("modify-undo").hidden, true, "Undo cannot revert the same-session foreign save");
  assert.equal(h.api.calls.some(call => call.path.endsWith("/versions")), false,
    "an unsafe baseline never asks for Undo versions");
  assert.ok(h.previewRequests.some(request => request.kind === "source"));
  h.dispose();
});

test("a foreign same-session save after the matching settlement suppresses replay completion and Undo", async () => {
  const requests = [];
  let prompts = 0;
  let head = 7;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 9, origin: "agent", session_id: "session-1", current: true },
          { seq: 8, origin: "agent", session_id: "session-1", current: false },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        if (prompts === 1) throw new TypeError("network down after server accepted");
        return json(202, { accepted: true, turn_id: "turn-1", turn_outcome: "done", running_turn_id: "" },
          { "X-Exhibit-Submission-Replayed": "true" });
      },
      ticket: () => json(201, {
        sse_ticket: "ticket-replay", stream_id: "stream-1", running: false, stream_sequence: 3,
        turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
      })
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "replay.csv", { type: "text/csv" });
  const snapshot = fileDraft("Replay with later foreign save", [{
    name: "replay.csv", mimeType: "text/csv", file
  }], { id: "draft-replay-foreign" });
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  await h.settle();

  h.stream().deliver({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Replay with later foreign save" }], timestamp: 1, turn_id: "turn-1" }
  }, { id: 1 });
  h.stream().deliver({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated", turn_id: "turn-1" }, { id: 2 });
  h.stream().deliver({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" }, { id: 3 });
  head = 8;
  h.stream().deliver({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Other tab" }], timestamp: 2, turn_id: "turn-other" }
  }, { id: 4 });
  h.stream().deliver({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated", turn_id: "turn-other" }, { id: 5 });
  h.stream().deliver({ type: "agent_settled", turn_id: "turn-other", turn_outcome: "done" }, { id: 6 });
  head = 9;
  await h.settle();

  const retry = await h.session.submit(snapshot);
  await h.settle();
  await h.settle();
  assert.equal(retry.kind, "accepted");
  assert.equal(retry.replayed, true);
  assert.equal(requests[0].submission_id, requests[1].submission_id);
  const result = h.finished.at(-1);
  assert.equal(result.outcome, "done");
  assert.equal(result.artifactSaved, true);
  assert.equal(result.complete, false, "the foreign save after the matching settlement invalidates completion");
  assert.equal(h.page.byId("modify-undo").hidden, true);
  assert.equal(h.api.calls.some(call => call.path.endsWith("/versions")), false);
  assert.ok(h.previewRequests.some(request => request.kind === "source"));
  h.dispose();
});

for (const status of [401, 408, 429]) {
  test(`a ${status} reconciliation refusal preserves the original submission identity and wire`, async () => {
    const requests = [];
    const bodies = [];
    let prompts = 0;
    const h = await harness({
      withOutcome: true,
      rootDataset: { intent: "modify", surface: "artifact" },
      responses: {
        create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
        prompt: call => {
          prompts++;
          const { request } = multipartBody(call);
          requests.push(request);
          bodies.push(call.body.get("request"));
          if (prompts === 1) throw new TypeError("network down after server accepted");
          if (prompts === 2) return json(status, { error: "Refused before the original disposition is known." });
          return json(202, {
            accepted: true, turn_id: "turn-1", turn_outcome: "done", running_turn_id: ""
          }, { "X-Exhibit-Submission-Replayed": "true" });
        },
        ticket: () => json(201, {
          sse_ticket: "ticket-replay", stream_id: "stream-1", running: false, stream_sequence: 0,
          turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
        })
      }
    });
    await h.session.prepare();
    const file = new File(["payload"], "retry.csv", { type: "text/csv" });
    const snapshot = fileDraft("Keep my identity", [{
      name: "retry.csv", mimeType: "text/csv", file
    }], { id: "draft-status" });
    assert.equal((await h.session.submit(snapshot)).kind, "held");
    await h.settle();
    const refused = await h.session.submit(snapshot);
    await h.settle();
    assert.equal(refused.kind, "rejected");
    const retry = await h.session.submit(snapshot);
    await h.settle();
    await h.settle();
    assert.equal(retry.kind, "accepted");
    assert.equal(retry.replayed, true);
    assert.equal(requests.length, 3);
    assert.equal(new Set(requests.map(request => request.submission_id)).size, 1,
      "authentication, timeout and rate-limit refusals never rotate a pending submission id");
    assert.equal(new Set(bodies).size, 1, "the complete wire request stays frozen across refusals");
    assert.equal(h.finished.at(-1)?.outcome, "done");
    h.dispose();
  });
}

test("a submission conflict preserves the frozen identity for the next exact retry", async () => {
  const requests = [];
  const bodies = [];
  let prompts = 0;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        bodies.push(call.body.get("request"));
        if (prompts === 1) throw new TypeError("network down after server accepted");
        if (prompts === 2) return json(409, { code: "submission_conflict", error: "The submission body did not match." });
        return json(202, {
          accepted: true, turn_id: "turn-1", turn_outcome: "done", running_turn_id: ""
        }, { "X-Exhibit-Submission-Replayed": "true" });
      },
      ticket: () => json(201, {
        sse_ticket: "ticket-replay", stream_id: "stream-1", running: false, stream_sequence: 0,
        turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
      })
    }
  });
  await h.session.prepare();
  const file = new File(["payload"], "conflict.csv", { type: "text/csv" });
  const snapshot = fileDraft("Conflict then retry", [{
    name: "conflict.csv", mimeType: "text/csv", file
  }], { id: "draft-conflict" });
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  await h.settle();
  assert.equal((await h.session.submit(snapshot)).kind, "rejected");
  await h.settle();
  const retry = await h.session.submit(snapshot);
  await h.settle();
  await h.settle();
  assert.equal(retry.kind, "accepted");
  assert.equal(retry.replayed, true);
  assert.equal(requests.length, 3);
  assert.equal(new Set(requests.map(request => request.submission_id)).size, 1);
  assert.equal(new Set(bodies).size, 1, "the retry after conflict sends the original complete payload");
  h.dispose();
});

test("an uncertain retry freezes its original time zone, privacy, images and file bytes", async () => {
  const requests = [];
  const privacy = privacyStub(false);
  let prompts = 0;
  const h = await harness({
    privacy,
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    marks: { getState: () => ({ generation: 1, versionSeq: 7, marks: [{ id: "m1", generation: 1, versionSeq: 7 }] }) },
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      prompt: call => {
        prompts++;
        const { request, files } = multipartBody(call);
        requests.push({ request, files, body: call.body.get("request") });
        if (prompts === 1) throw new TypeError("network down after server accepted");
        return json(202, {
          accepted: true, turn_id: "turn-1", turn_outcome: "done", running_turn_id: ""
        }, { "X-Exhibit-Submission-Replayed": "true" });
      },
      ticket: () => json(201, {
        sse_ticket: "ticket-replay", stream_id: "stream-1", running: false, stream_sequence: 0,
        turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
      })
    }
  });
  const setTimeZone = zone => {
    h.page.context.Intl = {
      DateTimeFormat: () => ({ resolvedOptions: () => ({ timeZone: zone }) })
    };
  };
  setTimeZone("Europe/Oslo");
  await h.session.prepare();
  const image = "A".repeat(96);
  const file = new File(["frozen bytes"], "frozen.csv", { type: "text/csv" });
  const snapshot = fileDraft("Freeze the wire", [{
    name: "frozen.csv", mimeType: "text/csv", file
  }], { id: "draft-frozen" });
  snapshot.marks = [{
    id: "m1", number: 1, generation: 1, versionSeq: 7, gesture: "point",
    rect: { x: 0, y: 0, width: 10, height: 10 }, elements: [], detached: false, note: "",
    image: { data: image, mimeType: "image/png" }
  }];
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  await h.settle();

  setTimeZone("Europe/London");
  const retry = await h.session.submit(snapshot);
  await h.settle();
  await h.settle();
  assert.equal(retry.kind, "accepted");
  assert.equal(retry.replayed, true);
  assert.equal(requests.length, 2);
  assert.equal(requests[0].request.submission_id, requests[1].request.submission_id);
  assert.equal(requests[0].request.time_zone, "Europe/Oslo");
  assert.equal(requests[1].request.time_zone, "Europe/Oslo",
    "a changed environment time zone cannot mutate the original wire request");
  assert.equal(requests[0].request.expect_private_state, false);
  assert.equal(requests[1].request.expect_private_state, false);
  assert.equal(requests[0].request.images[0].data, image);
  assert.equal(requests[1].request.images[0].data, image);
  assert.equal(requests[0].body, requests[1].body);
  assert.equal(await requests[0].files[0].text(), "frozen bytes");
  assert.equal(await requests[1].files[0].text(), "frozen bytes");
  h.dispose();
});

test("changing file contents or image bytes under the same metadata starts a new submission", async () => {
  // File bytes with identical name, type, size and draft identity.
  const fileRequests = [];
  let filePrompts = 0;
  const filesHarness = await harness({
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      prompt: call => {
        filePrompts++;
        const { request, files } = multipartBody(call);
        fileRequests.push({ request, files });
        if (filePrompts === 1) throw new TypeError("network down after server accepted");
        return json(202, { accepted: true, turn_id: "turn-2" });
      }
    }
  });
  await filesHarness.session.prepare();
  const firstFile = new File(["aaaa"], "same.csv", { type: "text/csv" });
  const baseDraft = fileDraft("Same metadata", [{
    name: "same.csv", mimeType: "text/csv", file: firstFile
  }], { id: "draft-contents" });
  assert.equal((await filesHarness.session.submit(baseDraft)).kind, "held");
  await filesHarness.settle();
  const secondFile = new File(["bbbb"], "same.csv", { type: "text/csv" });
  const changed = { ...baseDraft, files: [{ ...baseDraft.files[0], file: secondFile }] };
  assert.equal((await filesHarness.session.submit(changed)).kind, "accepted");
  assert.equal(fileRequests.length, 2);
  assert.notEqual(fileRequests[1].request.submission_id, fileRequests[0].request.submission_id,
    "changed file bytes are not the original frozen request");
  assert.equal(await fileRequests[0].files[0].text(), "aaaa");
  assert.equal(await fileRequests[1].files[0].text(), "bbbb");
  filesHarness.dispose();

  // Image data with the same length and leading bytes but different content.
  const imageRequests = [];
  let imagePrompts = 0;
  const imageHarness = await harness({
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      prompt: call => {
        imagePrompts++;
        const { request } = multipartBody(call);
        imageRequests.push(request);
        if (imagePrompts === 1) throw new TypeError("network down after server accepted");
        return json(202, { accepted: true, turn_id: "turn-3" });
      }
    }
  });
  await imageHarness.session.prepare();
  const firstImage = markedDraft([{ data: "A".repeat(96), mimeType: "image/png" }]);
  firstImage.id = "draft-image-contents";
  firstImage.attachmentIds = [];
  firstImage.attachmentSummaries = [];
  assert.equal((await imageHarness.session.submit(firstImage)).kind, "held");
  await imageHarness.settle();
  const changedImage = {
    ...firstImage,
    marks: firstImage.marks.map(mark => ({
      ...mark, image: { data: "A".repeat(80) + "B".repeat(16), mimeType: "image/png" }
    }))
  };
  assert.equal((await imageHarness.session.submit(changedImage)).kind, "accepted");
  assert.equal(imageRequests.length, 2);
  assert.notEqual(imageRequests[1].submission_id, imageRequests[0].submission_id);
  assert.equal(imageRequests[1].images[0].data, "A".repeat(80) + "B".repeat(16));
  imageHarness.dispose();
});

test("changing privacy after an uncertain send does not reuse the old submission or expectation", async () => {
  const requests = [];
  const privacy = privacyStub(false);
  let prompts = 0;
  const h = await harness({
    privacy,
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        if (prompts === 1) throw new TypeError("network down after server accepted");
        return json(202, { accepted: true, turn_id: "turn-2" });
      }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "privacy.csv", { type: "text/csv" });
  const snapshot = fileDraft("Privacy switch", [{
    name: "privacy.csv", mimeType: "text/csv", file
  }], { id: "draft-privacy-retry" });
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  await h.settle();
  privacy.intended = true;
  assert.equal((await h.session.submit(snapshot)).kind, "accepted");
  assert.equal(requests.length, 2);
  assert.notEqual(requests[1].submission_id, requests[0].submission_id);
  assert.equal(requests[0].expect_private_state, false);
  assert.equal(requests[1].expect_private_state, true);
  h.dispose();
});

test("a replay ticket ahead of SSE waits for its authoritative stream sequence and keeps save effects", async () => {
  let head = 7;
  const requests = [];
  let prompts = 0;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 8, origin: "agent", session_id: "session-1", current: true },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        if (prompts === 1) throw new TypeError("network down after server accepted");
        return json(202, {
          accepted: true, turn_id: "turn-1", turn_outcome: "done", running_turn_id: ""
        }, { "X-Exhibit-Submission-Replayed": "true" });
      },
      ticket: () => json(201, {
        sse_ticket: "ticket-replay", stream_id: "stream-1", running: false, stream_sequence: 4,
        turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
      })
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "replay-save.csv", { type: "text/csv" });
  const snapshot = fileDraft("Replay save", [{
    name: "replay-save.csv", mimeType: "text/csv", file
  }], { id: "draft-replay-save" });
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  await h.settle();

  // The browser already consumed the matching user echo at SSE sequence 1.
  h.stream().deliver({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Replay save" }], timestamp: 1, turn_id: "turn-1" }
  }, { id: 1 });
  await h.settle();
  head = 8;
  const finishedBefore = h.finished.length;

  const replay = await h.session.submit(snapshot);
  await h.settle();
  assert.equal(replay.kind, "accepted");
  assert.equal(replay.replayed, true);
  assert.equal(requests[0].submission_id, requests[1].submission_id);
  assert.equal(h.finished.length, finishedBefore,
    "a terminal ticket cannot finish before replay reaches its stream_sequence");

  // Sequences 2-4 carry the save, agent end and settlement. They arrive after
  // the ticket and must still be attributed to this exact replayed turn.
  h.stream().deliver({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated", turn_id: "turn-1" }, { id: 2 });
  h.stream().deliver({ type: "agent_end", willRetry: false, messages: [] }, { id: 3 });
  h.stream().deliver({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" }, { id: 4 });
  await h.settle();
  await h.settle();

  const result = h.finished.at(-1);
  assert.equal(result.outcome, "done");
  assert.equal(result.complete, true);
  assert.equal(result.artifactSaved, true, "the save replayed after the ticket was not lost");
  assert.equal(result.artifactSaveCount, 1);
  assert.equal(h.page.byId("modify-status").textContent, "Change saved");
  assert.ok(h.previewRequests.some(request => request.kind === "source"));
  assert.equal(h.page.byId("modify-undo").hidden, false, "the proven own save still offers Undo");
  h.dispose();
});

test("a stalled replay stream times out to an incomplete authoritative refresh", async () => {
  let head = 7;
  let prompts = 0;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 8, origin: "agent", session_id: "session-1", current: true },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      }),
      prompt: call => {
        prompts++;
        multipartBody(call);
        if (prompts === 1) throw new TypeError("network down after server accepted");
        return json(202, {
          accepted: true, turn_id: "turn-1", turn_outcome: "done", running_turn_id: ""
        }, { "X-Exhibit-Submission-Replayed": "true" });
      },
      ticket: () => json(201, {
        sse_ticket: "ticket-replay", stream_id: "stream-1", running: false, stream_sequence: 4,
        turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
      })
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "stalled.csv", { type: "text/csv" });
  const snapshot = fileDraft("Stalled replay", [{
    name: "stalled.csv", mimeType: "text/csv", file
  }], { id: "draft-stalled" });
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  await h.settle();
  h.stream().deliver({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Stalled replay" }], timestamp: 1, turn_id: "turn-1" }
  }, { id: 1 });
  await h.settle();

  const replay = await h.session.submit(snapshot);
  await h.settle();
  assert.equal(replay.kind, "accepted");
  assert.equal((await h.session.submit({ ...draft("Queued after stalled"), id: "draft-after-stalled" })).kind, "queued");
  await h.settle();
  assert.equal(h.finished.length, 1, "only the original uncertain attempt has finished so far");

  await h.ticks.advance(10_000);
  await h.settle();
  await h.settle();

  const result = h.finished.at(-1);
  assert.equal(result.outcome, "done");
  assert.equal(result.complete, false, "unproven replay coverage stays incomplete");
  assert.equal(result.artifactSaved, false);
  assert.equal(result.authoritativeRefresh, true);
  assert.notEqual(h.page.byId("modify-status").textContent, "Finished. Nothing was saved.");
  assert.ok(h.previewRequests.some(request => request.kind === "source"),
    "an incomplete replay refreshes the artifact authoritatively even when its head read is stale");
  assert.equal(h.page.byId("modify-undo").hidden, true);
  assert.equal(h.api.prompts().length, 2, "the queued change did not advance on unproven coverage");
  assert.equal(h.queueRow.hidden(), false);
  h.dispose();
});

test("a reconnecting replay stream falls back to incomplete coverage and refresh", async () => {
  let head = 7;
  let prompts = 0;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, { versions: [] }),
      prompt: call => {
        prompts++;
        multipartBody(call);
        if (prompts === 1) throw new TypeError("network down after server accepted");
        return json(202, {
          accepted: true, turn_id: "turn-1", turn_outcome: "done", running_turn_id: ""
        }, { "X-Exhibit-Submission-Replayed": "true" });
      },
      ticket: () => json(201, {
        sse_ticket: "ticket-replay", stream_id: "stream-1", running: false, stream_sequence: 4,
        turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
      })
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "reconnect.csv", { type: "text/csv" });
  const snapshot = fileDraft("Reconnect replay", [{
    name: "reconnect.csv", mimeType: "text/csv", file
  }], { id: "draft-reconnect" });
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  await h.settle();
  h.stream().deliver({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Reconnect replay" }], timestamp: 1, turn_id: "turn-1" }
  }, { id: 1 });
  await h.settle();

  const replay = await h.session.submit(snapshot);
  await h.settle();
  assert.equal(replay.kind, "accepted");
  h.stream().fail();
  await h.settle();
  await h.settle();

  const result = h.finished.at(-1);
  assert.equal(result.complete, false);
  assert.equal(result.authoritativeRefresh, true);
  assert.ok(h.previewRequests.some(request => request.kind === "source"));
  assert.equal(h.page.byId("modify-undo").hidden, true);
  h.dispose();
});

test("a missed SSE sequence during replay stays incomplete and does not claim nothing was saved", async () => {
  let head = 7;
  let prompts = 0;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, { id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1", attachments: [], attachment_revision: 0 }),
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 8, origin: "agent", session_id: "session-1", current: true },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      }),
      prompt: call => {
        prompts++;
        multipartBody(call);
        if (prompts === 1) throw new TypeError("network down after server accepted");
        return json(202, {
          accepted: true, turn_id: "turn-1", turn_outcome: "done", running_turn_id: ""
        }, { "X-Exhibit-Submission-Replayed": "true" });
      },
      ticket: () => json(201, {
        sse_ticket: "ticket-replay", stream_id: "stream-1", running: false, stream_sequence: 4,
        turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
      })
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "missed.csv", { type: "text/csv" });
  const snapshot = fileDraft("Missed sequence", [{
    name: "missed.csv", mimeType: "text/csv", file
  }], { id: "draft-missed" });
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  await h.settle();
  h.stream().deliver({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Missed sequence" }], timestamp: 1, turn_id: "turn-1" }
  }, { id: 1 });
  await h.settle();
  head = 8;
  const replay = await h.session.submit(snapshot);
  await h.settle();
  assert.equal(replay.kind, "accepted");

  h.stream().deliver({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated", turn_id: "turn-1" }, { id: 2 });
  await h.settle();
  // Sequence 3 is missing, so sequence 4 cannot prove complete coverage.
  h.stream().deliver({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" }, { id: 4 });
  await h.settle();
  await h.settle();

  const result = h.finished.at(-1);
  assert.equal(result.complete, false);
  assert.equal(result.artifactSaved, true, "the save that did arrive is still kept");
  assert.equal(result.authoritativeRefresh, true);
  assert.equal(h.page.byId("modify-status").textContent, "Some changes were saved");
  assert.ok(h.previewRequests.some(request => request.kind === "source"));
  assert.equal(h.page.byId("modify-undo").hidden, true);
  h.dispose();
});

// --- round-eight regressions -------------------------------------------------

for (const [status, failure] of [
  [400, { code: "invalid_attachment", error: "The attachment upload request is invalid." }],
  [413, { error: "This request is too large.", limit_bytes: 24 * 1024 * 1024 }]
]) {
  test(`a pre-admission ${status} preserves an uncertain submission id and frozen wire`, async () => {
    const requests = [];
    const bodies = [];
    let prompts = 0;
    const h = await harness({
      withOutcome: true,
      rootDataset: { intent: "modify", surface: "artifact" },
      responses: {
        create: () => json(201, {
          id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
          attachments: [], attachment_revision: 0
        }),
        prompt: call => {
          prompts++;
          const { request } = multipartBody(call);
          requests.push(request);
          bodies.push(call.body.get("request"));
          if (prompts === 1) throw new TypeError("network down after server accepted");
          if (prompts === 2) return json(status, failure);
          return json(202, {
            accepted: true, turn_id: "turn-1", turn_outcome: "done", running_turn_id: ""
          }, { "X-Exhibit-Submission-Replayed": "true" });
        },
        ticket: () => json(201, {
          sse_ticket: "ticket-replay", stream_id: "stream-1", running: false, stream_sequence: 0,
          turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
        })
      }
    });
    await h.session.prepare();
    const file = new File(["payload"], "pre-admission.csv", { type: "text/csv" });
    const snapshot = fileDraft("Keep my identity through parsing", [{
      name: "pre-admission.csv", mimeType: "text/csv", file
    }], { id: "draft-pre-admission" });
    assert.equal((await h.session.submit(snapshot)).kind, "held");
    await h.settle();
    const refused = await h.session.submit(snapshot);
    assert.equal(refused.kind, "held");
    await h.settle();
    const retry = await h.session.submit(snapshot);
    await h.settle();
    await h.settle();
    assert.equal(retry.kind, "accepted");
    assert.equal(retry.replayed, true);
    assert.equal(requests.length, 3);
    assert.equal(new Set(requests.map(request => request.submission_id)).size, 1,
      "a parser refusal before reconciliation never rotates a pending submission id");
    assert.equal(new Set(bodies).size, 1, "the complete wire request stays frozen");
    assert.equal(h.finished.at(-1)?.outcome, "done");
    h.dispose();
  });
}

for (const status of [409, 422]) {
  test(`a generic ${status} after an uncertain send preserves the submission id and frozen wire`, async () => {
    const requests = [];
    const bodies = [];
    let prompts = 0;
    const h = await harness({
      withOutcome: true,
      rootDataset: { intent: "modify", surface: "artifact" },
      responses: {
        create: () => json(201, {
          id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
          attachments: [], attachment_revision: 0
        }),
        prompt: call => {
          prompts++;
          const { request } = multipartBody(call);
          requests.push(request);
          bodies.push(call.body.get("request"));
          if (prompts === 1) throw new TypeError("network down after server accepted");
          if (prompts === 2) return json(status, { error: "Wait for the current change to finish." });
          return json(202, {
            accepted: true, turn_id: "turn-1", turn_outcome: "done", running_turn_id: ""
          }, { "X-Exhibit-Submission-Replayed": "true" });
        },
        ticket: () => json(201, {
          sse_ticket: "ticket-replay", stream_id: "stream-1", running: false, stream_sequence: 0,
          turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
        })
      }
    });
    await h.session.prepare();
    const file = new File(["payload"], "retry-status.csv", { type: "text/csv" });
    const snapshot = fileDraft("Keep my identity through a generic status", [{
      name: "retry-status.csv", mimeType: "text/csv", file
    }], { id: "draft-generic-status" });
    assert.equal((await h.session.submit(snapshot)).kind, "held");
    await h.settle();
    const refused = await h.session.submit(snapshot);
    await h.settle();
    assert.equal(refused.kind, "rejected");
    const retry = await h.session.submit(snapshot);
    await h.settle();
    await h.settle();
    assert.equal(retry.kind, "accepted");
    assert.equal(retry.replayed, true);
    assert.equal(requests.length, 3);
    assert.equal(new Set(requests.map(request => request.submission_id)).size, 1,
      `a generic ${status} after an uncertain send never rotates the pending submission id`);
    assert.equal(new Set(bodies).size, 1, "the complete wire request stays frozen across the refusal");
    assert.equal(h.finished.at(-1)?.outcome, "done");
    h.dispose();
  });
}

test("a state-only attachment turn never offers version Undo against another tab's save", async () => {
  const answer = deferred();
  let head = 7;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 8, origin: "agent", session_id: "session-1", current: true },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      }),
      prompt: call => { multipartBody(call); return answer.promise; }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "state.csv", { type: "text/csv" });
  const sending = h.session.submit(fileDraft("State only", [{
    name: "state.csv", mimeType: "text/csv", file
  }], { id: "draft-state-only" }));
  await h.settle();

  h.echo("State only", 1, "turn-1");
  h.emit({ type: "exhibit_state_changed", artifactId: "art-1", action: "set", turn_id: "turn-1" });
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  head = 8;
  answer.resolve(json(202, { accepted: true, turn_id: "turn-1" }));
  assert.equal((await sending).kind, "accepted");
  await h.settle();
  await h.settle();

  const result = h.finished.at(-1);
  assert.equal(result.outcome, "done");
  assert.equal(result.complete, true);
  assert.equal(result.stateChanged, true);
  assert.equal(result.artifactSaved, false);
  assert.equal(result.artifactSaveCount, 0, "state does not create a version");
  assert.equal(h.page.byId("modify-undo").hidden, true);
  assert.equal(h.api.restores().length, 0);
  assert.equal(h.api.calls.some(call => call.path.endsWith("/versions")), false,
    "zero version saves never asks for Undo versions");
  h.dispose();
});

test("ordinary multi-save turns count body, widget and Home Screen versions for Undo", async () => {
  let head = 7;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 10, origin: "agent", session_id: "session-1", current: true },
          { seq: 9, origin: "agent", session_id: "session-1", current: false },
          { seq: 8, origin: "agent", session_id: "session-1", current: false },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      })
    }
  });
  await h.session.submit(draft("Change body, glance and Home Screen"));
  h.echo("Change body, glance and Home Screen");
  h.emit({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated" });
  h.emit({ type: "exhibit_widget_saved", artifactId: "art-1" });
  h.emit({ type: "exhibit_home_widget_saved", artifactId: "art-1" });
  h.emit({ type: "exhibit_state_changed", artifactId: "art-1", action: "set" });
  head = 10;
  h.emit({ type: "agent_settled" });
  await h.settle();
  await h.settle();

  const result = h.finished.at(-1);
  assert.equal(result.outcome, "done");
  assert.equal(result.complete, true);
  assert.equal(result.artifactSaved, true);
  assert.equal(result.widgetSaved, true);
  assert.equal(result.homeWidgetSaved, true);
  assert.equal(result.stateChanged, true);
  assert.equal(result.artifactSaveCount, 3,
    "body, widget and Home Screen saves each create one version; state does not");
  assert.equal(h.page.byId("modify-undo").hidden, false,
    "all three version saves belong to this turn");
  assert.ok(h.api.calls.some(call => call.path === "/api/artifacts/art-1/versions"));
  h.dispose();
});

test("ordinary two body saves keep Undo over both versions", async () => {
  let head = 7;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 9, origin: "agent", session_id: "session-1", current: true },
          { seq: 8, origin: "agent", session_id: "session-1", current: false },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      })
    }
  });
  await h.session.submit(draft("Save twice"));
  h.echo("Save twice");
  h.emit({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated" });
  h.emit({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated" });
  head = 9;
  h.emit({ type: "agent_settled" });
  await h.settle();
  await h.settle();

  assert.equal(h.finished.at(-1)?.artifactSaveCount, 2);
  assert.equal(h.page.byId("modify-undo").hidden, false);
  h.dispose();
});

test("attachment multi-save turns count body, widget and Home Screen versions too", async () => {
  const answer = deferred();
  let head = 7;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 10, origin: "agent", session_id: "session-1", current: true },
          { seq: 9, origin: "agent", session_id: "session-1", current: false },
          { seq: 8, origin: "agent", session_id: "session-1", current: false },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      }),
      prompt: call => { multipartBody(call); return answer.promise; }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "multi.csv", { type: "text/csv" });
  const sending = h.session.submit(fileDraft("Mixed attachment saves", [{
    name: "multi.csv", mimeType: "text/csv", file
  }], { id: "draft-attachment-multi" }));
  await h.settle();
  h.echo("Mixed attachment saves", 1, "turn-1");
  h.emit({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated", turn_id: "turn-1" });
  h.emit({ type: "exhibit_widget_saved", artifactId: "art-1", turn_id: "turn-1" });
  h.emit({ type: "exhibit_home_widget_saved", artifactId: "art-1", turn_id: "turn-1" });
  h.emit({ type: "exhibit_state_changed", artifactId: "art-1", action: "set", turn_id: "turn-1" });
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  head = 10;
  answer.resolve(json(202, { accepted: true, turn_id: "turn-1" }));
  assert.equal((await sending).kind, "accepted");
  await h.settle();
  await h.settle();

  const result = h.finished.at(-1);
  assert.equal(result.artifactSaveCount, 3);
  assert.equal(result.complete, true);
  assert.equal(h.page.byId("modify-undo").hidden, false);
  h.dispose();
});

test("ordinary no-op saves do not count a later foreign version toward Undo", async () => {
  let head = 7;
  const preview = deferred();
  let previewAsked = false;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    adapter: () => { previewAsked = true; return preview.promise; },
    responses: {
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 8, origin: "agent", session_id: "session-1", current: true },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      })
    }
  });
  await h.session.submit(draft("Save without changing anything"));
  h.echo("Save without changing anything");
  h.emit({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated", versionCreated: false });
  h.emit({ type: "agent_settled" });
  await h.settle();
  await h.settle();

  const result = h.finished.at(-1);
  assert.equal(result.outcome, "done");
  assert.equal(result.complete, true);
  assert.equal(result.artifactSaved, true, "a no-op save event still reports a save");
  assert.equal(result.artifactSaveCount, 0, "a save that created no version does not count toward Undo");
  assert.equal(previewAsked, true, "the preview still refreshes for the save event");

  // Another tab records version 8 after this turn settled.
  head = 8;
  h.emit({
    type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated",
    turn_id: "turn-other", versionCreated: true
  });
  await h.settle();
  preview.resolve("requested");
  await h.settle();
  await h.settle();

  assert.equal(h.page.byId("modify-undo").hidden, true,
    "the foreign version after settlement cannot be attributed to this no-op turn");
  assert.equal(h.api.calls.some(call => call.path.endsWith("/versions")), false,
    "zero version saves never asks for Undo versions");
  h.dispose();
});

test("buffered attachment no-op saves do not count a later foreign version toward Undo", async () => {
  const answer = deferred();
  const preview = deferred();
  let head = 7;
  let previewAsked = false;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    adapter: () => { previewAsked = true; return preview.promise; },
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 8, origin: "agent", session_id: "session-1", current: true },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      }),
      prompt: call => { multipartBody(call); return answer.promise; }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "noop.csv", { type: "text/csv" });
  const sending = h.session.submit(fileDraft("No-op attachment save", [{
    name: "noop.csv", mimeType: "text/csv", file
  }], { id: "draft-noop-buffered" }));
  await h.settle();

  h.echo("No-op attachment save", 1, "turn-1");
  h.emit({
    type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated",
    turn_id: "turn-1", versionCreated: false
  });
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();
  answer.resolve(json(202, { accepted: true, turn_id: "turn-1" }));
  assert.equal((await sending).kind, "accepted");
  await h.settle();
  await h.settle();

  const result = h.finished.at(-1);
  assert.equal(result.outcome, "done");
  assert.equal(result.complete, true);
  assert.equal(result.artifactSaved, true);
  assert.equal(result.artifactSaveCount, 0, "the buffered no-op save creates no version");
  assert.equal(previewAsked, true, "the buffered save still refreshes the preview");

  // Another tab records version 8 after this turn settled.
  head = 8;
  h.emit({
    type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated",
    turn_id: "turn-other", versionCreated: true
  });
  await h.settle();
  preview.resolve("requested");
  await h.settle();
  await h.settle();

  assert.equal(h.page.byId("modify-undo").hidden, true,
    "the later foreign version cannot be attributed to the buffered no-op turn");
  assert.equal(h.api.calls.some(call => call.path.endsWith("/versions")), false,
    "zero version saves never asks for Undo versions");
  h.dispose();
});

test("ordinary mixed actual and no-op saves count only versions that were created", async () => {
  let head = 7;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 8, origin: "agent", session_id: "session-1", current: true },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      })
    }
  });
  await h.session.submit(draft("Save the body but not the widget"));
  h.echo("Save the body but not the widget");
  h.emit({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated", versionCreated: true });
  h.emit({ type: "exhibit_widget_saved", artifactId: "art-1", versionCreated: false });
  h.emit({ type: "exhibit_home_widget_saved", artifactId: "art-1", versionCreated: false });
  head = 8;
  h.emit({ type: "agent_settled" });
  await h.settle();
  await h.settle();

  const result = h.finished.at(-1);
  assert.equal(result.outcome, "done");
  assert.equal(result.complete, true);
  assert.equal(result.artifactSaved, true);
  assert.equal(result.widgetSaved, true);
  assert.equal(result.homeWidgetSaved, true);
  assert.equal(result.artifactSaveCount, 1,
    "only the body save created a version; no-op widget and Home Screen saves do not count");
  assert.equal(h.page.byId("modify-undo").hidden, false);
  assert.ok(h.previewRequests.some(request => request.kind === "source"));
  h.dispose();
});

test("buffered attachment mixed actual and no-op saves count only versions that were created", async () => {
  const answer = deferred();
  let head = 7;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 8, origin: "agent", session_id: "session-1", current: true },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      }),
      prompt: call => { multipartBody(call); return answer.promise; }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "mixed.csv", { type: "text/csv" });
  const sending = h.session.submit(fileDraft("Mixed attachment versions", [{
    name: "mixed.csv", mimeType: "text/csv", file
  }], { id: "draft-mixed-buffered" }));
  await h.settle();

  h.echo("Mixed attachment versions", 1, "turn-1");
  h.emit({
    type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated",
    turn_id: "turn-1", versionCreated: false
  });
  h.emit({
    type: "exhibit_widget_saved", artifactId: "art-1",
    turn_id: "turn-1", versionCreated: true
  });
  h.emit({
    type: "exhibit_home_widget_saved", artifactId: "art-1",
    turn_id: "turn-1", versionCreated: false
  });
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  head = 8;
  answer.resolve(json(202, { accepted: true, turn_id: "turn-1" }));
  assert.equal((await sending).kind, "accepted");
  await h.settle();
  await h.settle();

  const result = h.finished.at(-1);
  assert.equal(result.outcome, "done");
  assert.equal(result.complete, true);
  assert.equal(result.artifactSaved, true);
  assert.equal(result.widgetSaved, true);
  assert.equal(result.homeWidgetSaved, true);
  assert.equal(result.artifactSaveCount, 1,
    "only the widget save created a version; buffered no-op saves do not count");
  assert.equal(h.page.byId("modify-undo").hidden, false);
  assert.ok(h.previewRequests.some(request => request.kind === "source"));
  h.dispose();
});

test("an accepted attachment reconnect asks exact-turn proof and finishes incomplete when idle", async () => {
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      artifact: () => json(200, { version_seq: 7 }),
      ticket: call => {
        const query = new URLSearchParams(call.query || "");
        if (query.get("turn_id") === "turn-1") {
          return json(201, {
            sse_ticket: "ticket-proof", stream_id: "stream-1", running: false, stream_sequence: 4,
            turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
          });
        }
        return json(201, {
          sse_ticket: "ticket-idle", stream_id: "stream-1", running: false, stream_sequence: 2,
          attachments: [], attachment_revision: 0
        });
      },
      prompt: () => json(202, { accepted: true, turn_id: "turn-1" })
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "idle.csv", { type: "text/csv" });
  const snapshot = fileDraft("Idle reconnect", [{
    name: "idle.csv", mimeType: "text/csv", file
  }], { id: "draft-idle-reconnect" });
  assert.equal((await h.session.submit(snapshot)).kind, "accepted");
  assert.equal((await h.session.submit({ ...draft("Queued after idle"), id: "draft-after-idle" })).kind, "queued");
  h.stream().deliver({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Idle reconnect" }], timestamp: 1, turn_id: "turn-1" }
  }, { id: 1 });
  await h.settle();

  h.stream().fail();
  await h.settle();
  await h.ticks.advance(1000);
  await h.settle();
  const proofTicket = h.api.tickets().find(call => new URLSearchParams(call.query).get("turn_id") === "turn-1");
  assert.ok(proofTicket, "the reconnect ticket asks for this exact accepted turn");
  await h.ticks.advance(60000);
  await h.settle();
  await h.settle();

  const result = h.finished.at(-1);
  assert.equal(result.outcome, "done");
  assert.equal(result.complete, false, "a reconnect cannot vouch for missed coverage");
  assert.equal(result.authoritativeRefresh, true);
  assert.ok(h.previewRequests.some(request => request.kind === "source"));
  assert.equal(h.page.byId("modify-undo").hidden, true);
  assert.equal(h.api.prompts().length, 1, "queued work stays held on incomplete coverage");
  assert.equal(h.queueRow.hidden(), false);
  h.dispose();
});

test("a retention gap asks exact-turn proof, finishes incomplete and ignores stale proof", async () => {
  const proof = deferred();
  const tickets = [];
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      artifact: () => json(200, { version_seq: 7 }),
      ticket: call => {
        tickets.push(call);
        if (new URLSearchParams(call.query || "").get("turn_id") === "turn-1") {
          return proof.promise;
        }
        return json(201, {
          sse_ticket: "ticket-idle", stream_id: "stream-1", running: false, stream_sequence: 2,
          attachments: [], attachment_revision: 0
        });
      },
      prompt: () => json(202, { accepted: true, turn_id: "turn-1" })
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "gap.csv", { type: "text/csv" });
  const snapshot = fileDraft("Gap proof", [{
    name: "gap.csv", mimeType: "text/csv", file
  }], { id: "draft-gap-proof" });
  assert.equal((await h.session.submit(snapshot)).kind, "accepted");
  assert.equal((await h.session.submit({ ...draft("Queued after gap"), id: "draft-after-gap-proof" })).kind, "queued");
  h.stream().deliver({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Gap proof" }], timestamp: 1, turn_id: "turn-1" }
  }, { id: 1 });
  await h.settle();

  h.stream().deliver({ type: "exhibit_stream_gap" }, { id: 3 });
  await h.settle();
  assert.ok(tickets.some(call => new URLSearchParams(call.query).get("turn_id") === "turn-1"),
    "a retention gap asks for this exact accepted turn");

  // A foreign settlement cannot complete this run, and the exact turn's own
  // settlement finishes it before the delayed proof response arrives.
  h.stream().deliver({ type: "agent_settled", turn_id: "turn-other", turn_outcome: "done" }, { id: 4 });
  h.stream().deliver({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" }, { id: 5 });
  await h.settle();
  assert.equal(h.finished.length, 1);
  assert.equal(h.finished[0].outcome, "done");
  assert.equal(h.finished[0].complete, false);

  proof.resolve(json(201, {
    sse_ticket: "ticket-stale", stream_id: "stream-1", running: false, stream_sequence: 9,
    turn_outcome: "failed", running_turn_id: "", attachments: [], attachment_revision: 0
  }));
  await h.settle();
  await h.settle();
  assert.equal(h.finished.length, 1, "a stale proof response cannot finish the run twice");
  assert.equal(h.finished[0].outcome, "done", "a stale proof cannot overwrite the exact settlement");
  assert.equal(h.finished[0].complete, false);
  assert.equal(h.api.prompts().length, 1, "queued work stays held on incomplete coverage");
  h.dispose();
});

// --- round-nine regressions -------------------------------------------------

const bodyReadFails = (status = 202, headers = {}) => ({
  ok: status < 400,
  status,
  headers: {
    get: name => {
      const key = Object.keys(headers).find(item => item.toLowerCase() === String(name).toLowerCase());
      return key === undefined ? null : headers[key];
    }
  },
  json: async () => { throw new SyntaxError("Unexpected end of JSON input"); }
});

test("a retention gap before acceptance asks exact-turn proof after the delayed 202", async () => {
  const answer = deferred();
  let head = 7;
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      artifact: () => json(200, { version_seq: head }),
      versions: () => json(200, {
        versions: [
          { seq: 8, origin: "agent", session_id: "session-1", current: true },
          { seq: 7, origin: "user", session_id: "", current: false }
        ]
      }),
      prompt: call => { multipartBody(call); return answer.promise; },
      ticket: call => {
        const query = new URLSearchParams(call.query || "");
        if (query.get("turn_id") === "turn-1") {
          return json(201, {
            sse_ticket: "ticket-proof", stream_id: "stream-1", running: false, stream_sequence: 4,
            turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
          });
        }
        return json(201, {
          sse_ticket: "ticket-idle", stream_id: "stream-1", running: false, stream_sequence: 1,
          attachments: [], attachment_revision: 0
        });
      }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "pre-gap.csv", { type: "text/csv" });
  const snapshot = fileDraft("Gap before acceptance", [{
    name: "pre-gap.csv", mimeType: "text/csv", file
  }], { id: "draft-pre-gap" });
  const sending = h.session.submit(snapshot);
  await h.settle();
  h.echo("Gap before acceptance", 1, "turn-1");
  await h.settle();
  assert.equal((await h.session.submit({ ...draft("Queued behind the gap"), id: "draft-after-pre-gap" })).kind, "queued");

  h.stream().fail();
  await h.settle();
  await h.ticks.advance(1000);
  await h.settle();
  assert.equal(h.api.tickets().length, 1, "the reconnect could not ask for a turn it did not know yet");

  // Retention dropped the matching settlement; another turn then settled.
  h.stream().deliver({ type: "exhibit_stream_gap" }, { id: 2 });
  h.stream().deliver({ type: "agent_settled", turn_id: "turn-other", turn_outcome: "done" }, { id: 3 });
  await h.settle();
  assert.equal(h.finished.length, 0);

  head = 8;
  answer.resolve(json(202, { accepted: true, turn_id: "turn-1" }));
  assert.equal((await sending).kind, "accepted");
  await h.settle();
  assert.ok(h.api.tickets().some(call => new URLSearchParams(call.query).get("turn_id") === "turn-1"),
    "acceptance immediately asks for proof of the newly known exact turn");
  await h.ticks.advance(60000);
  await h.settle();
  await h.settle();
  assert.equal(h.finished.length, 1);
  const result = h.finished[0];
  assert.equal(result.outcome, "done");
  assert.equal(result.complete, false, "the retention gap still makes the baseline incomplete");
  assert.equal(result.authoritativeRefresh, true);
  assert.equal(h.lastRun().phase, "idle");
  assert.ok(h.previewRequests.some(request => request.kind === "source"));
  assert.equal(h.page.byId("modify-undo").hidden, true);
  assert.equal(h.api.prompts().length, 1, "queued work stays held after the incomplete turn");
  assert.equal(h.queueRow.hidden(), false);
  h.dispose();
});

test("an older running proof cannot supersede a newer reconnect ticket's terminal outcome", async () => {
  const olderProof = deferred();
  const proofTickets = [];
  const h = await harness({
    withOutcome: true,
    rootDataset: { intent: "modify", surface: "artifact" },
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      artifact: () => json(200, { version_seq: 7 }),
      versions: () => json(200, { versions: [] }),
      prompt: () => json(202, { accepted: true, turn_id: "turn-1" }),
      ticket: call => {
        const query = new URLSearchParams(call.query || "");
        if (query.get("turn_id") === "turn-1") {
          proofTickets.push(call);
          if (proofTickets.length === 1) return olderProof.promise;
          return json(201, {
            sse_ticket: "ticket-reconnect-done", stream_id: "stream-1",
            running: false, stream_sequence: 2,
            turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
          });
        }
        return json(201, {
          sse_ticket: "ticket-idle", stream_id: "stream-1",
          running: false, stream_sequence: 0, attachments: [], attachment_revision: 0
        });
      }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "overlap.csv", { type: "text/csv" });
  const snapshot = fileDraft("Overlapping proof", [{
    name: "overlap.csv", mimeType: "text/csv", file
  }], { id: "draft-overlap-proof" });
  assert.equal((await h.session.submit(snapshot)).kind, "accepted");
  h.echo("Overlapping proof", 1, "turn-1");
  await h.settle();

  h.stream().deliver({ type: "exhibit_stream_gap" }, { id: 2 });
  await h.settle();
  assert.equal(proofTickets.length, 1, "the gap started the first exact-turn proof");

  h.stream().fail();
  await h.settle();
  await h.ticks.advance(1000);
  await h.settle();
  assert.equal(proofTickets.length, 2, "the reconnect asked again while the older proof was pending");
  assert.equal(h.finished.length, 1, "the newer terminal reconnect proof finishes the run");
  assert.equal(h.finished[0].outcome, "done");
  assert.equal(h.finished[0].complete, false);
  assert.equal(h.finished[0].authoritativeRefresh, true);

  olderProof.resolve(json(201, {
    sse_ticket: "ticket-older-running", stream_id: "stream-1",
    running: true, stream_sequence: 1,
    turn_outcome: "running", running_turn_id: "turn-1", attachments: [], attachment_revision: 0
  }));
  await h.settle();
  await h.settle();
  assert.equal(h.finished.length, 1, "the stale running proof finishes nothing new");
  assert.equal(h.finished[0].outcome, "done", "the stale running snapshot cannot replace the terminal outcome");
  assert.equal(h.lastRun().phase, "idle");
  h.dispose();
});

test("a delayed acceptance settlement preserves a later turn's question, timer and answer", async () => {
  const answer = deferred();
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      prompt: call => { multipartBody(call); return answer.promise; }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "delayed-question.csv", { type: "text/csv" });
  const snapshot = fileDraft("Turn A", [{ name: "delayed-question.csv", mimeType: "text/csv", file }], {
    id: "draft-delayed-question"
  });
  const sending = h.session.submit(snapshot);
  await h.settle();

  // Turn A settles while its response is still on the way.
  h.stream().deliver({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Turn A" }], timestamp: 1, turn_id: "turn-1" }
  }, { id: 1 });
  h.stream().deliver({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" }, { id: 2 });

  // Another tab starts turn B, whose question is for turn B alone.
  h.stream().deliver({
    type: "exhibit_interaction", kind: "questions", blocking: true,
    requestId: "q-b", pending: true, turn_id: "turn-b"
  }, { id: 3 });
  await h.settle();
  assert.equal(h.lastRun().phase, "asking");
  assert.deepEqual([...h.lastRun().pending], ["q-b"]);

  answer.resolve(json(202, { accepted: true, turn_id: "turn-1" }));
  assert.equal((await sending).kind, "accepted");
  await h.settle();
  await h.settle();
  assert.equal(h.finished.at(-1)?.outcome, "done");
  assert.equal(h.lastRun().phase, "asking", "turn B's question keeps the page asking");
  assert.deepEqual([...h.lastRun().pending], ["q-b"], "turn A's completion does not clear turn B's question");

  // The question's mount polling timer survived A's completion.
  const asked = [];
  h.page.document.addEventListener("exhibit:question-message", event => {
    asked.push(event.detail);
    event.detail.response = Promise.resolve(true);
  });
  h.questionCards.set("agent-interaction-q-b", { querySelector: selector => selector === "form" || selector === "legend" ? {} : null });
  await h.ticks.advance(100);
  await h.settle();
  assert.ok(h.ready.some(item => item.requestId === "q-b"), "the pending question still mounts and focuses");

  const reply = await h.session.submit(draft("Answer for turn B"));
  assert.equal(reply.kind, "accepted");
  assert.equal(asked.length, 1, "the answer goes through the question endpoint");
  assert.equal(asked[0].requestId, "q-b");
  assert.equal(h.api.prompts().length, 1, "answering does not send another prompt");
  h.dispose();
});

test("an ordinary settlement also preserves a later turn's question and answer", async () => {
  const h = await harness();
  await h.session.submit(draft("Ordinary turn A"));
  h.echo("Ordinary turn A", 1, "turn-a");
  await h.settle();

  h.emit({
    type: "exhibit_interaction", kind: "questions", blocking: true,
    requestId: "q-later", pending: true, turn_id: "turn-b"
  });
  await h.settle();
  assert.equal(h.lastRun().phase, "asking");

  h.emit({ type: "agent_settled", turn_id: "turn-a", turn_outcome: "done" });
  await h.settle();
  assert.equal(h.finished.at(-1)?.outcome, "done");
  assert.equal(h.lastRun().phase, "asking");
  assert.deepEqual([...h.lastRun().pending], ["q-later"]);

  const asked = [];
  h.page.document.addEventListener("exhibit:question-message", event => {
    asked.push(event.detail);
    event.detail.response = Promise.resolve(true);
  });
  const reply = await h.session.submit(draft("Answer the later question"));
  assert.equal(reply.kind, "accepted");
  assert.equal(asked.length, 1);
  assert.equal(asked[0].requestId, "q-later");
  assert.equal(h.api.prompts().length, 1);
  h.dispose();
});

for (const [name, response] of [
  ["an interrupted body", () => bodyReadFails(202, { "X-Exhibit-Submission-Replayed": "true" })],
  ["an incomplete body", () => json(202, { accepted: true }, { "X-Exhibit-Submission-Replayed": "true" })],
  ["a body missing acceptance", () => json(202, { turn_id: "turn-1" }, { "X-Exhibit-Submission-Replayed": "true" })]
]) {
  test(`a replay with ${name} preserves the draft identity and reports uncertain`, async () => {
    const requests = [];
    const bodies = [];
    let prompts = 0;
    const h = await harness({
      responses: {
        create: () => json(201, {
          id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
          attachments: [], attachment_revision: 0
        }),
        prompt: call => {
          prompts++;
          const { request } = multipartBody(call);
          requests.push(request);
          bodies.push(call.body.get("request"));
          if (prompts === 1) throw new TypeError("network down after the server may have received it");
          if (prompts === 2) return response();
          return json(202, {
            accepted: true, turn_id: "turn-1", turn_outcome: "done", running_turn_id: ""
          }, { "X-Exhibit-Submission-Replayed": "true" });
        },
        ticket: () => json(201, {
          sse_ticket: "ticket-replay", stream_id: "stream-1", running: false, stream_sequence: 0,
          turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
        })
      }
    });
    await h.session.prepare();
    const file = new File(["x"], "uncertain-replay.csv", { type: "text/csv" });
    const snapshot = fileDraft("Uncertain replay", [{
      name: "uncertain-replay.csv", mimeType: "text/csv", file
    }], { id: "draft-uncertain-replay" });
    assert.equal((await h.session.submit(snapshot)).kind, "held");

    const replay = await h.session.submit(snapshot);
    await h.settle();
    assert.equal(replay.kind, "held", "an unreadable or incomplete replay is not established acceptance");
    assert.equal(h.lastRun().phase, "idle");
    assert.equal(h.finished.at(-1)?.outcome, "unknown");
    assert.equal(h.finished.at(-1)?.complete, false);
    assert.ok(notices(h).includes("The request may not have reached the agent. Check the conversation before sending it again."));

    const retried = await h.session.submit(snapshot);
    await h.settle();
    await h.settle();
    assert.equal(retried.kind, "accepted");
    assert.equal(retried.replayed, true);
    assert.equal(requests.length, 3);
    assert.equal(new Set(requests.map(request => request.submission_id)).size, 1,
      "the unproven replay keeps its original submission identity");
    assert.equal(new Set(bodies).size, 1, "the retry keeps the original frozen wire request");
    h.dispose();
  });
}

for (const [name, response] of [
  ["an interrupted body", () => bodyReadFails(202)],
  ["no turn proof", () => json(202, { accepted: true })],
  ["no acceptance", () => json(202, { turn_id: "turn-1" })]
]) {
  test(`a fresh attachment acknowledgement with ${name} preserves the draft identity and reports uncertain`, async () => {
    const requests = [];
    const bodies = [];
    let prompts = 0;
    const h = await harness({
      responses: {
        create: () => json(201, {
          id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
          attachments: [], attachment_revision: 0
        }),
        prompt: call => {
          prompts++;
          const { request } = multipartBody(call);
          requests.push(request);
          bodies.push(call.body.get("request"));
          if (prompts === 1) return response();
          return json(202, { accepted: true, turn_id: "turn-1", turn_outcome: "done" });
        }
      }
    });
    await h.session.prepare();
    const file = new File(["x"], "missing-proof.csv", { type: "text/csv" });
    const snapshot = fileDraft("Missing proof", [{
      name: "missing-proof.csv", mimeType: "text/csv", file
    }], { id: "draft-missing-proof" });
    const first = await h.session.submit(snapshot);
    await h.settle();
    assert.equal(first.kind, "held", "acceptance without an exact turn identity is not established");
    assert.equal(h.lastRun().phase, "idle");
    assert.equal(h.finished.at(-1)?.outcome, "unknown");
    assert.equal(h.finished.at(-1)?.complete, false);

    const retried = await h.session.submit(snapshot);
    await h.settle();
    await h.settle();
    assert.equal(retried.kind, "accepted");
    assert.equal(requests.length, 2);
    assert.equal(requests[1].submission_id, requests[0].submission_id,
      "the unproven acknowledgement keeps its submission identity");
    assert.equal(bodies[1], bodies[0], "the retry keeps the original frozen wire request");
    h.dispose();
  });
}

// --- round-ten regressions -------------------------------------------------

test("a delayed acknowledgement body keeps a queued attachment draft reserved from a newer send", async () => {
  let rejectAck;
  const ack = new Promise((_, reject) => { rejectAck = reject; });
  const requests = [];
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      prompt: call => {
        const body = call.body instanceof FormData ? multipartBody(call) : null;
        const message = body ? body.request.message : JSON.parse(call.body).message;
        if (body) requests.push(body);
        if (message === "A change") {
          return json(202, { accepted: true, turn_id: "turn-a", turn_outcome: "done" });
        }
        if (message === "B change") {
          // Headers arrive at once; the acknowledgement body is delayed.
          const response = json(202, { accepted: true, turn_id: "turn-b", turn_outcome: "done" });
          return { ...response, json: () => ack };
        }
        return json(202, { accepted: true, turn_id: "turn-c" });
      }
    }
  });
  await h.session.prepare();
  assert.equal((await h.session.submit({ ...draft("A change"), id: "draft-a" })).kind, "accepted");

  const fileB = new File(["name,value\n1,2"], "b.csv", { type: "text/csv" });
  const markB = {
    id: "mb", number: 1, generation: 1, versionSeq: 7, gesture: "point",
    rect: { x: 0, y: 0, width: 4, height: 4 }, elements: [], detached: false, note: ""
  };
  const snapshotB = {
    ...fileDraft("B change", [{ name: "b.csv", mimeType: "text/csv", file: fileB }], { id: "draft-b" }),
    marks: [markB]
  };
  assert.equal((await h.session.submit(snapshotB)).kind, "queued");

  h.echo("A change", 1, "turn-a");
  h.emit({ type: "agent_settled", turn_id: "turn-a", turn_outcome: "done" });
  await h.settle();
  await h.settle();
  assert.equal(requests.length, 1, "B auto-sent once A settled");
  assert.equal(h.api.prompts().length, 2);
  assert.equal(h.lastRun().phase, "working");
  assert.equal(h.queueRow.hidden(), false, "B remains reserved while its acknowledgement body is pending");
  assert.equal(h.queueRow.prompt(), "B change");
  assert.match(h.page.byId("modify-queue-files").textContent, /b\.csv/);

  // C cannot displace the only recoverable copy of B while B's acknowledgement
  // is still unknown; C stays in the composer for the person to send later.
  const cFile = new File(["c"], "c.csv", { type: "text/csv" });
  const snapshotC = fileDraft("C change", [{ name: "c.csv", mimeType: "text/csv", file: cFile }], { id: "draft-c" });
  const refused = await h.session.submit(snapshotC);
  assert.equal(refused.kind, "rejected");
  assert.equal(requests.length, 1, "the rejected draft never reached the server");
  assert.equal(h.queueRow.prompt(), "B change");
  assert.equal(await snapshotC.files[0].file.text(), "c", "C's draft file remains in the composer");

  rejectAck(new SyntaxError("acknowledgement body interrupted"));
  await h.settle();
  await h.settle();
  assert.equal(requests.length, 1);
  assert.equal(h.finished.length, 2);
  assert.equal(h.finished[0].draftId, "draft-a");
  assert.equal(h.finished[0].outcome, "done");
  assert.equal(h.finished[1].draftId, "draft-b");
  assert.equal(h.finished[1].outcome, "unknown");
  assert.equal(h.lastRun().phase, "idle");
  assert.equal(h.queueRow.hidden(), false, "B comes back held rather than lost");
  assert.equal(h.queueRow.prompt(), "B change");
  assert.match(h.page.byId("modify-queue-files").textContent, /b\.csv/);

  await h.queueRow.restore();
  await h.settle();
  assert.equal(h.restored.length, 1);
  assert.equal(h.restored[0].text, "B change");
  assert.deepEqual(h.restored[0].marks.map(mark => mark.id), ["mb"], "the queued mark is preserved");
  assert.equal(h.restored[0].files.length, 1);
  assert.equal(h.restored[0].files[0].name, "b.csv");
  assert.equal(await h.restored[0].files[0].file.text(), "name,value\n1,2",
    "the queued file bytes are preserved");
  assert.equal(h.queueRow.hidden(), true);
  h.dispose();
});

for (const [name, stalled] of [
  ["fetch", () => new Promise(() => {})],
  ["body", () => {
    const response = json(201, {
      sse_ticket: "ticket-proof", stream_id: "stream-1", running: false, stream_sequence: 3,
      turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
    });
    return { ...response, json: () => new Promise(() => {}) };
  }]
]) {
  test(`a stalled exact-turn proof ${name} times out and retries through the reconnect backoff`, async () => {
    let proofCalls = 0;
    const h = await harness({
      responses: {
        create: () => json(201, {
          id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
          attachments: [], attachment_revision: 0
        }),
        prompt: () => json(202, { accepted: true, turn_id: "turn-1" }),
        ticket: call => {
          const query = new URLSearchParams(call.query || "");
          if (query.get("turn_id") === "turn-1") {
            proofCalls++;
            if (proofCalls === 1) return stalled();
            return json(201, {
              sse_ticket: "ticket-done", stream_id: "stream-1", running: false, stream_sequence: 3,
              turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
            });
          }
          return json(201, {
            sse_ticket: "ticket-idle", stream_id: "stream-1", running: false, stream_sequence: 0,
            attachments: [], attachment_revision: 0
          });
        }
      }
    });
    await h.session.prepare();
    const file = new File(["x"], "stalled.csv", { type: "text/csv" });
    const snapshot = fileDraft("Stalled proof", [{
      name: "stalled.csv", mimeType: "text/csv", file
    }], { id: "draft-stalled-proof" });
    assert.equal((await h.session.submit(snapshot)).kind, "accepted");
    h.echo("Stalled proof", 1, "turn-1");
    await h.settle();

    h.stream().deliver({ type: "exhibit_stream_gap" }, { id: 3 });
    await h.settle();
    assert.equal(proofCalls, 1, "the gap asked for this exact turn's proof");
    assert.equal(h.finished.length, 0);
    assert.equal(h.lastRun().phase, "working");

    await h.ticks.advance(10_000);
    await h.settle();
    assert.equal(proofCalls, 1, "the bounded proof did not fire a synchronous retry loop");
    assert.equal(h.finished.length, 0);
    assert.equal(h.lastRun().phase, "working");

    await h.ticks.advance(999);
    await h.settle();
    assert.equal(proofCalls, 1, "the retry waits for the existing reconnect backoff");
    await h.ticks.advance(1);
    await h.settle();
    await h.settle();
    assert.equal(proofCalls, 2, "the backoff retried exact-turn proof once");
    assert.equal(h.finished.length, 1);
    assert.equal(h.finished[0].outcome, "done");
    assert.equal(h.finished[0].complete, false, "the retention gap still makes the run incomplete");
    assert.equal(h.finished[0].authoritativeRefresh, true);
    assert.equal(h.lastRun().phase, "idle");
    h.dispose();
  });
}

test("matching terminal evidence releases an uncertain retry waiter while its proof body stalls", async () => {
  const proofBody = deferred();
  const requests = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        if (prompts === 1) throw new TypeError("network down after server accepted");
        if (prompts === 2) {
          return json(202, {
            accepted: true, turn_id: "turn-1", turn_outcome: "running", running_turn_id: "turn-1"
          }, { "X-Exhibit-Submission-Replayed": "true" });
        }
        return json(202, { accepted: true, turn_id: "turn-2" });
      },
      ticket: call => {
        const query = new URLSearchParams(call.query || "");
        if (query.get("turn_id") === "turn-1") {
          const response = json(201, {
            sse_ticket: "ticket-proof", stream_id: "stream-1", running: false, stream_sequence: 3,
            turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
          });
          return { ...response, json: () => proofBody.promise };
        }
        return json(201, {
          sse_ticket: "ticket-idle", stream_id: "stream-1", running: false, stream_sequence: 0,
          attachments: [], attachment_revision: 0
        });
      }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "uncertain-waiter.csv", { type: "text/csv" });
  const snapshot = fileDraft("Uncertain retry", [{
    name: "uncertain-waiter.csv", mimeType: "text/csv", file
  }], { id: "draft-uncertain-waiter" });
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  await h.settle();
  const finishedBefore = h.finished.length;

  const retrying = h.session.submit(snapshot);
  let settled = null;
  retrying.then(result => { settled = result; });
  await h.settle();
  await h.settle();
  assert.equal(requests.length, 2);
  assert.equal(h.lastRun().phase, "working");
  assert.equal(settled, null, "the exact retry still awaits its reconciliation proof");

  h.echo("Uncertain retry", 1, "turn-1");
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();
  await h.settle();
  await h.settle();
  assert.equal(h.finished.at(-1)?.outcome, "done");
  assert.equal(h.lastRun().phase, "idle");
  assert.ok(settled, "matching terminal evidence released the submission waiter");
  assert.equal(settled.kind, "accepted");
  assert.equal(settled.replayed, true);
  const finishedAfter = h.finished.length;

  proofBody.resolve({
    sse_ticket: "ticket-stale", stream_id: "stream-1", running: false, stream_sequence: 9,
    turn_outcome: "failed", running_turn_id: "", attachments: [], attachment_revision: 0
  });
  await h.settle();
  await h.ticks.advance(60_000);
  await h.settle();
  assert.equal(h.finished.length, finishedAfter, "a late proof body cannot finish the run twice");
  assert.equal(h.finished.at(-1)?.outcome, "done", "a stale proof outcome cannot overwrite the terminal evidence");
  assert.equal(h.api.prompts().length, 2, "the held queue never advanced after completion");
  h.dispose();
});

// --- round-eleven regressions: bounded attachment prompt acknowledgements --

test("a fresh attachment acknowledgement body times out, ignores a late body and preserves its frozen retry", async () => {
  const ack = deferred();
  const requests = [];
  const bodies = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        bodies.push(call.body.get("request"));
        if (prompts === 1) {
          const response = json(202, { accepted: true, turn_id: "turn-1" });
          return { ...response, json: () => ack.promise };
        }
        return json(202, { accepted: true, turn_id: "turn-1" });
      }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "fresh-timeout.csv", { type: "text/csv" });
  const snapshot = fileDraft("Fresh timeout", [{
    name: "fresh-timeout.csv", mimeType: "text/csv", file
  }], { id: "draft-fresh-timeout" });
  let settled = null;
  const sending = h.session.submit(snapshot).then(result => { settled = result; return result; });
  await h.settle();
  assert.equal(h.lastRun().phase, "working");
  assert.equal(settled, null);
  assert.ok(h.ticks.pending() > 0, "the acknowledgement read is timed");

  await h.ticks.advance(59_999);
  await h.settle();
  assert.equal(settled, null, "the acknowledgement deadline has not elapsed yet");
  await h.ticks.advance(1);
  await h.settle();
  await h.settle();

  const result = await sending;
  assert.equal(result.kind, "held");
  assert.equal(h.lastRun().phase, "idle");
  assert.equal(h.stopHidden(), true);
  assert.equal(h.finished.at(-1)?.outcome, "unknown");
  assert.equal(h.finished.at(-1)?.complete, false);
  assert.ok(notices(h).includes("The request may not have reached the agent. Check the conversation before sending it again."));
  assert.equal(h.api.prompts()[0].signal.aborted, true, "the timed request is aborted too");
  assert.equal(h.ticks.pending(), 0, "the deadline timer is gone");

  const finishedBefore = h.finished.length;
  ack.resolve({ accepted: true, turn_id: "turn-1" });
  await h.settle();
  await h.settle();
  assert.equal(h.finished.length, finishedBefore, "a late acknowledgement body cannot finish the run twice");
  assert.equal(h.lastRun().phase, "idle");

  const retried = await h.session.submit(snapshot);
  await h.settle();
  assert.equal(retried.kind, "accepted");
  assert.equal(requests.length, 2);
  assert.equal(requests[1].submission_id, requests[0].submission_id,
    "the timed-out submission keeps its frozen identity");
  assert.equal(bodies[1], bodies[0], "the exact retry keeps its frozen wire request");
  h.dispose();
});

test("a delayed acknowledgement body after SSE settlement and Stop still times out and keeps the draft", async () => {
  const ack = deferred();
  const requests = [];
  const bodies = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        bodies.push(call.body.get("request"));
        if (prompts === 1) {
          const response = json(202, { accepted: true, turn_id: "turn-1" });
          return { ...response, json: () => ack.promise };
        }
        return json(202, { accepted: true, turn_id: "turn-1" });
      },
      abort: () => json(202, { stopped: true })
    }
  });
  await h.session.prepare();
  const file = new File(["data"], "stop-timeout.csv", { type: "text/csv" });
  const snapshot = fileDraft("Stop after settlement", [{
    name: "stop-timeout.csv", mimeType: "text/csv", file
  }], { id: "draft-stop-timeout" });
  let settled = null;
  const sending = h.session.submit(snapshot).then(result => { settled = result; return result; });
  await h.settle();

  h.echo("Stop after settlement", 1, "turn-1");
  h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
  await h.settle();
  assert.equal(h.finished.length, 0, "the settlement buffers until the acknowledgement names its turn");
  assert.equal(h.lastRun().phase, "working");
  assert.equal(h.stopHidden(), false);

  await h.page.byId("modify-stop").click();
  await h.settle();
  const abort = h.api.posts("/abort")[0];
  assert.ok(abort, "Stop reached the server");
  assert.equal(abort.query, "stream_id=stream-1");
  assert.equal(abort.headers["X-Exhibit-Submission-ID"], requests[0].submission_id);
  assert.equal(h.api.prompts()[0].signal.aborted, false, "Stop does not abort the in-flight prompt request");
  assert.equal(settled, null);
  assert.equal(h.lastRun().phase, "working");

  await h.ticks.advance(180_000);
  await h.settle();
  await h.settle();
  const result = await sending;
  assert.equal(result.kind, "held");
  assert.equal(h.lastRun().phase, "idle", "Stopping does not remain stranded");
  assert.equal(h.stopHidden(), true);
  assert.equal(h.finished.length, 1);
  assert.equal(h.finished[0].outcome, "unknown");
  assert.equal(h.finished[0].complete, false);
  assert.ok(notices(h).includes("The request may not have reached the agent. Check the conversation before sending it again."));
  assert.equal(h.ticks.pending(), 0);
  assert.equal(h.api.posts("/abort").length, 1);

  ack.resolve({ accepted: true, turn_id: "turn-1" });
  await h.settle();
  await h.settle();
  assert.equal(h.finished.length, 1, "the late body is ignored after the timeout");

  const retried = await h.session.submit(snapshot);
  await h.settle();
  assert.equal(retried.kind, "accepted");
  assert.equal(requests.length, 2);
  assert.equal(requests[1].submission_id, requests[0].submission_id,
    "retry keeps the frozen submission identity");
  assert.equal(bodies[1], bodies[0], "retry keeps the frozen wire request");
  h.dispose();
});

test("a stalled replay acknowledgement body times out as an unconfirmed replay and preserves its identity", async () => {
  const ack = deferred();
  const requests = [];
  const bodies = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        bodies.push(call.body.get("request"));
        if (prompts === 1) throw new TypeError("network down after server accepted");
        if (prompts === 2) {
          const response = json(202, {
            accepted: true, turn_id: "turn-1", turn_outcome: "running", running_turn_id: "turn-1"
          }, { "X-Exhibit-Submission-Replayed": "true" });
          return { ...response, json: () => ack.promise };
        }
        return json(202, {
          accepted: true, turn_id: "turn-1", turn_outcome: "done", running_turn_id: ""
        }, { "X-Exhibit-Submission-Replayed": "true" });
      },
      ticket: () => json(201, {
        sse_ticket: "ticket-replay", stream_id: "stream-1", running: false, stream_sequence: 0,
        turn_outcome: "done", running_turn_id: "", attachments: [], attachment_revision: 0
      })
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "replay-timeout.csv", { type: "text/csv" });
  const snapshot = fileDraft("Replay timeout", [{
    name: "replay-timeout.csv", mimeType: "text/csv", file
  }], { id: "draft-replay-timeout" });
  assert.equal((await h.session.submit(snapshot)).kind, "held");
  await h.settle();

  let settled = null;
  const retrying = h.session.submit(snapshot).then(result => { settled = result; return result; });
  await h.settle();
  await h.settle();
  assert.equal(settled, null);
  assert.equal(h.lastRun().phase, "working");
  assert.equal(h.stopHidden(), true, "a replay awaiting its acknowledgement exposes no Stop");
  await h.ticks.advance(60_000);
  await h.settle();
  await h.settle();

  const replay = await retrying;
  assert.equal(replay.kind, "held");
  assert.equal(replay.replayed, true);
  assert.equal(h.lastRun().phase, "idle");
  assert.equal(h.finished.at(-1)?.outcome, "unknown");
  assert.equal(h.finished.at(-1)?.complete, false);
  const finishedBefore = h.finished.length;
  ack.resolve({ accepted: true, turn_id: "turn-1", turn_outcome: "failed" });
  await h.settle();
  await h.settle();
  assert.equal(h.finished.length, finishedBefore, "a late replay body cannot finish the run twice");

  const third = await h.session.submit(snapshot);
  await h.settle();
  await h.settle();
  assert.equal(third.kind, "accepted");
  assert.equal(third.replayed, true);
  assert.equal(requests.length, 3);
  assert.equal(new Set(requests.map(request => request.submission_id)).size, 1,
    "the unconfirmed replay keeps its original submission identity");
  assert.equal(new Set(bodies).size, 1, "the exact retry keeps the frozen wire request");
  h.dispose();
});

test("a queued attachment acknowledgement body times out to held with Restore and removal available", async () => {
  const ack = deferred();
  const requests = [];
  const bodies = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      prompt: call => {
        const body = call.body instanceof FormData ? multipartBody(call) : null;
        if (!body) return json(202, { accepted: true, turn_id: "turn-a", turn_outcome: "done" });
        prompts++;
        requests.push(body.request);
        bodies.push(call.body.get("request"));
        if (prompts === 1) {
          const response = json(202, { accepted: true, turn_id: "turn-b", turn_outcome: "done" });
          return { ...response, json: () => ack.promise };
        }
        return json(202, { accepted: true, turn_id: "turn-b" });
      }
    }
  });
  await h.session.prepare();
  assert.equal((await h.session.submit({ ...draft("A change"), id: "draft-a" })).kind, "accepted");
  const fileB = new File(["name,value\n1,2"], "b.csv", { type: "text/csv" });
  const markB = {
    id: "mb", number: 1, generation: 1, versionSeq: 7, gesture: "point",
    rect: { x: 0, y: 0, width: 4, height: 4 }, elements: [], detached: false, note: ""
  };
  const snapshotB = {
    ...fileDraft("B change", [{ name: "b.csv", mimeType: "text/csv", file: fileB }], { id: "draft-b" }),
    marks: [markB]
  };
  assert.equal((await h.session.submit(snapshotB)).kind, "queued");

  h.echo("A change", 1, "turn-a");
  h.emit({ type: "agent_settled", turn_id: "turn-a", turn_outcome: "done" });
  await h.settle();
  await h.settle();
  assert.equal(requests.length, 1);
  assert.equal(h.lastRun().phase, "working");
  assert.equal(h.queueRow.hidden(), false, "B stays reserved while its acknowledgement body is pending");
  assert.equal(h.queueRow.prompt(), "B change");
  assert.match(h.page.byId("modify-queue-files").textContent, /b\.csv/);
  assert.equal(h.queueRow.restoreHidden(), true);
  assert.equal(h.page.byId("modify-queue-remove").disabled, true);

  await h.ticks.advance(60_000);
  await h.settle();
  await h.settle();
  assert.equal(h.lastRun().phase, "idle");
  assert.equal(h.finished.at(-1)?.draftId, "draft-b");
  assert.equal(h.finished.at(-1)?.outcome, "unknown");
  assert.equal(h.finished.at(-1)?.complete, false);
  assert.equal(h.queueRow.hidden(), false, "B remains in the queue for review");
  assert.equal(h.queueRow.prompt(), "B change");
  assert.equal(h.queueRow.restoreHidden(), false, "Restore is available again after the timeout");
  assert.equal(h.queueRow.sendHidden(), false, "Send is available for an intentional retry");
  assert.equal(h.page.byId("modify-queue-remove").disabled, false, "the queued entry can be removed again");
  assert.match(h.queueRow.status(), /may not have reached/);
  assert.equal(h.ticks.pending(), 0);

  await h.queueRow.send();
  await h.settle();
  await h.settle();
  assert.equal(requests.length, 2);
  assert.equal(requests[1].submission_id, requests[0].submission_id,
    "the queued retry keeps its frozen submission identity");
  assert.equal(bodies[1], bodies[0], "the queued retry keeps its frozen wire request");
  assert.equal(h.queueRow.hidden(), true, "the accepted retry releases the queue");
  h.dispose();
});

for (const status of [409, 422, 502]) {
  test(`a ${status} attachment error with a stalled body times out through uncertain recovery and preserves its identity`, async () => {
    const pending = new Promise(() => {});
    const requests = [];
    const bodies = [];
    let prompts = 0;
    const h = await harness({
      responses: {
        create: () => json(201, {
          id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
          attachments: [], attachment_revision: 0
        }),
        prompt: call => {
          prompts++;
          const { request } = multipartBody(call);
          requests.push(request);
          bodies.push(call.body.get("request"));
          if (prompts === 1) {
            const response = json(status, { error: "The error body never settles." });
            return { ...response, json: () => pending };
          }
          return json(202, { accepted: true, turn_id: "turn-1" });
        }
      }
    });
    await h.session.prepare();
    const file = new File(["x"], "error-timeout.csv", { type: "text/csv" });
    const snapshot = fileDraft("Error timeout", [{
      name: "error-timeout.csv", mimeType: "text/csv", file
    }], { id: "draft-error-timeout" });
    let settled = null;
    const sending = h.session.submit(snapshot).then(result => { settled = result; return result; });
    await h.settle();
    assert.equal(settled, null);
    await h.ticks.advance(60_000);
    await h.settle();
    await h.settle();

    const result = await sending;
    assert.equal(result.kind, "held");
    assert.equal(h.lastRun().phase, "idle");
    assert.equal(h.finished.at(-1)?.outcome, "unknown");
    assert.equal(h.finished.at(-1)?.complete, false);
    assert.ok(notices(h).includes("The request may not have reached the agent. Check the conversation before sending it again."));
    assert.equal(h.ticks.pending(), 0);

    const retried = await h.session.submit(snapshot);
    await h.settle();
    assert.equal(retried.kind, "accepted");
    assert.equal(requests.length, 2);
    assert.equal(requests[1].submission_id, requests[0].submission_id,
      "a timed-out error body cannot retire the frozen submission identity");
    assert.equal(bodies[1], bodies[0], "the retry keeps the frozen wire request");
    h.dispose();
  });
}

test("a stalled attachment prompt fetch times out even when fetch ignores abort", async () => {
  const requests = [];
  const bodies = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      prompt: call => {
        prompts++;
        const { request } = multipartBody(call);
        requests.push(request);
        bodies.push(call.body.get("request"));
        if (prompts === 1) return new Promise(() => {});
        return json(202, { accepted: true, turn_id: "turn-1" });
      }
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "headers-timeout.csv", { type: "text/csv" });
  const snapshot = fileDraft("Headers timeout", [{
    name: "headers-timeout.csv", mimeType: "text/csv", file
  }], { id: "draft-headers-timeout" });
  let settled = null;
  const sending = h.session.submit(snapshot).then(result => { settled = result; return result; });
  await h.settle();
  assert.equal(h.lastRun().phase, "sending");
  assert.equal(h.stopHidden(), false);
  assert.equal(settled, null);
  await h.ticks.advance(59_999);
  await h.settle();
  assert.equal(settled, null);
  await h.ticks.advance(1);
  await h.settle();
  await h.settle();

  const result = await sending;
  assert.equal(result.kind, "held");
  assert.equal(h.lastRun().phase, "idle");
  assert.equal(h.stopHidden(), true);
  assert.equal(h.finished.at(-1)?.outcome, "unknown");
  assert.equal(h.finished.at(-1)?.complete, false);
  assert.equal(h.api.prompts()[0].signal.aborted, true);
  assert.equal(h.ticks.pending(), 0);

  const retried = await h.session.submit(snapshot);
  await h.settle();
  assert.equal(retried.kind, "accepted");
  assert.equal(requests.length, 2);
  assert.equal(requests[1].submission_id, requests[0].submission_id);
  assert.equal(bodies[1], bodies[0]);
  h.dispose();
});

test("disposing with a pending attachment prompt clears its deadline without finishing the run", async () => {
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [], attachment_revision: 0
      }),
      prompt: () => new Promise(() => {})
    }
  });
  await h.session.prepare();
  const file = new File(["x"], "dispose-timeout.csv", { type: "text/csv" });
  const snapshot = fileDraft("Dispose timeout", [{
    name: "dispose-timeout.csv", mimeType: "text/csv", file
  }], { id: "draft-dispose-timeout" });
  const sending = h.session.submit(snapshot);
  await h.settle();
  assert.equal(h.lastRun().phase, "sending");
  const finishedBefore = h.finished.length;
  h.dispose();
  const result = await sending;
  assert.equal(result.kind, "rejected");
  assert.equal(h.finished.length, finishedBefore, "teardown does not finish a run after disposal");
  assert.equal(h.ticks.pending(), 0, "teardown clears the pending prompt deadline");
});

// --- ordinary JSON prompt headers: no acknowledgement-body deadline --------

for (const timing of ["before", "after"]) {
  test(`a fresh ordinary JSON prompt completes on headers with a stalled body and settles ${timing} the deadline`, async () => {
    const ack = deferred();
    let bodyRead = false;
    let prompts = 0;
    const h = await harness({
      responses: {
        create: () => json(201, {
          id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
          attachments: [], attachment_revision: 0
        }),
        prompt: () => {
          prompts++;
          const response = json(202, { accepted: true, turn_id: "turn-1" });
          return { ...response, json: () => { bodyRead = true; return ack.promise; } };
        }
      }
    });
    await h.session.prepare();
    let settled = null;
    const sending = h.session.submit(draft("Ordinary fresh")).then(result => { settled = result; return result; });
    await h.settle();
    assert.equal(prompts, 1);
    assert.ok(settled, "an ordinary successful JSON prompt completes on response headers");
    assert.equal(settled.kind, "accepted");
    assert.equal((await sending).kind, "accepted");
    assert.equal(bodyRead, false, "the ordinary acknowledgement body is not read");
    assert.equal(h.lastRun().phase, "working");
    assert.equal(h.stopHidden(), false, "Stop is live while the accepted turn runs");
    assert.equal(h.ticks.pending(), 0, "no acknowledgement deadline remains after headers");

    if (timing === "before") {
      await h.ticks.advance(30_000);
      await h.settle();
    } else {
      await h.ticks.advance(60_000);
      await h.settle();
      assert.equal(h.lastRun().phase, "working", "the former deadline does not make the turn idle");
      assert.equal(h.stopHidden(), false, "Stop stays available after the former deadline");
      assert.equal(h.finished.length, 0);
      assert.equal(settled.kind, "accepted");
      assert.equal(h.ticks.pending(), 0);
    }

    h.echo("Ordinary fresh", 1, "turn-1");
    h.emit({ type: "agent_settled", turn_id: "turn-1", turn_outcome: "done" });
    await h.settle();
    assert.equal(h.finished.length, 1);
    assert.equal(h.finished[0].outcome, "done");
    assert.equal(h.finished[0].complete, true);
    assert.equal(h.lastRun().phase, "idle");
    assert.equal(h.stopHidden(), true);
    assert.equal(h.ticks.pending(), 0);

    if (timing === "before") {
      await h.ticks.advance(60_000);
      await h.settle();
      assert.equal(h.finished.length, 1, "the cleared deadline cannot report the settled turn again");
      assert.equal(h.finished[0].outcome, "done");
      assert.equal(h.finished[0].complete, true);
      assert.equal(h.lastRun().phase, "idle");
    }
    ack.resolve({ accepted: true, turn_id: "turn-1" });
    await h.settle();
    assert.equal(h.finished.length, 1, "a late acknowledgement body is ignored");
    assert.equal(bodyRead, false);
    h.dispose();
  });

  test(`a queued ordinary JSON prompt completes on headers with a stalled body and settles ${timing} the deadline`, async () => {
    const ack = deferred();
    let bodyRead = false;
    let prompts = 0;
    const promptCalls = [];
    const h = await harness({
      responses: {
        create: () => json(201, {
          id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
          attachments: [], attachment_revision: 0
        }),
        prompt: call => {
          prompts++;
          promptCalls.push(call);
          if (prompts === 1) return json(202, { accepted: true, turn_id: "turn-a" });
          const response = json(202, { accepted: true, turn_id: "turn-b" });
          return { ...response, json: () => { bodyRead = true; return ack.promise; } };
        }
      }
    });
    await h.session.prepare();
    assert.equal((await h.session.submit({ ...draft("First ordinary"), id: "draft-a" })).kind, "accepted");
    assert.equal((await h.session.submit({ ...draft("Second ordinary"), id: "draft-b" })).kind, "queued");
    assert.equal(h.queueRow.hidden(), false);
    assert.equal(h.queueRow.prompt(), "Second ordinary");
    assert.equal(h.queueRow.sendHidden(), true, "the queued change waits while the first turn runs");

    h.echo("First ordinary", 1, "turn-a");
    h.emit({ type: "agent_settled", turn_id: "turn-a", turn_outcome: "done" });
    await h.settle();
    await h.settle();
    assert.equal(prompts, 2, "the queued change auto-sends after the first settles");
    assert.equal(typeof promptCalls[1].body, "string", "the queued text-only send is ordinary JSON");
    const secondBody = JSON.parse(promptCalls[1].body);
    assert.equal(secondBody.message, "Second ordinary");
    assert.equal("attachment_ids" in secondBody, false);
    assert.equal("submission_id" in secondBody, false);
    assert.equal(h.queueRow.hidden(), true, "response headers release the queue without waiting for the body");
    assert.equal(bodyRead, false, "the queued ordinary acknowledgement body is not read");
    assert.equal(h.lastRun().phase, "working");
    assert.equal(h.stopHidden(), false);
    assert.equal(h.ticks.pending(), 0, "no acknowledgement deadline remains for the queued send");
    assert.equal(h.finished.length, 1);
    assert.equal(h.finished[0].draftId, "draft-a");

    if (timing === "before") {
      await h.ticks.advance(30_000);
      await h.settle();
    } else {
      await h.ticks.advance(60_000);
      await h.settle();
      assert.equal(h.lastRun().phase, "working", "the former deadline does not make the queued turn idle");
      assert.equal(h.stopHidden(), false, "Stop stays available after the former deadline");
      assert.equal(h.queueRow.hidden(), true, "the admitted queued change does not return to the queue");
      assert.equal(h.queueRow.sendHidden(), true);
      assert.equal(h.finished.length, 1);
      assert.equal(h.ticks.pending(), 0);
    }

    h.echo("Second ordinary", 2, "turn-b");
    h.emit({ type: "agent_settled", turn_id: "turn-b", turn_outcome: "done" });
    await h.settle();
    assert.equal(h.finished.length, 2);
    assert.equal(h.finished[1].draftId, "draft-b");
    assert.equal(h.finished[1].outcome, "done");
    assert.equal(h.finished[1].complete, true);
    assert.equal(h.lastRun().phase, "idle");
    assert.equal(h.stopHidden(), true);
    assert.equal(h.api.prompts().length, 2, "no duplicate prompt is sent");

    if (timing === "before") {
      await h.ticks.advance(60_000);
      await h.settle();
      assert.equal(h.finished.length, 2, "the cleared deadline cannot return the settled queued change");
      assert.equal(h.finished[1].outcome, "done");
      assert.equal(h.finished[1].complete, true);
      assert.equal(h.queueRow.hidden(), true);
      assert.equal(h.lastRun().phase, "idle");
    }
    ack.resolve({ accepted: true, turn_id: "turn-b" });
    await h.settle();
    assert.equal(h.finished.length, 2, "a late queued acknowledgement body is ignored");
    assert.equal(h.api.prompts().length, 2);
    assert.equal(bodyRead, false);
    h.dispose();
  });
}

test("an inherited active-set follow-up keeps its bounded attachment acknowledgement", async () => {
  const ack = deferred();
  const requests = [];
  let prompts = 0;
  const h = await harness({
    responses: {
      create: () => json(201, {
        id: "session-1", stream_id: "stream-1", sse_ticket: "ticket-1",
        attachments: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }],
        attachment_revision: 2
      }),
      prompt: call => {
        prompts++;
        const { request, files } = multipartBody(call);
        requests.push(request);
        assert.equal(files.length, 0);
        if (prompts === 1) {
          const response = json(202, { accepted: true, turn_id: "turn-1" });
          return { ...response, json: () => ack.promise };
        }
        return json(202, { accepted: true, turn_id: "turn-1" });
      }
    }
  });
  await h.session.prepare();
  let settled = null;
  const sending = h.session.submit(draft("Inherit the screenshot")).then(result => { settled = result; return result; });
  await h.settle();
  assert.equal(settled, null, "an active-set inheritance send still waits for its acknowledgement body");
  assert.equal(requests.length, 1);
  assert.equal(requests[0].attachment_revision, 2);
  assert.equal("attachment_ids" in requests[0], false, "the follow-up inherits the active set");
  assert.equal(h.lastRun().phase, "working");
  assert.equal(h.stopHidden(), false);
  assert.ok(h.ticks.pending() > 0, "the acknowledgement deadline still bounds the inherited send");

  await h.ticks.advance(60_000);
  await h.settle();
  await h.settle();
  const result = await sending;
  assert.equal(result.kind, "held");
  assert.equal(h.lastRun().phase, "idle");
  assert.equal(h.stopHidden(), true);
  assert.equal(h.finished.at(-1)?.outcome, "unknown");
  assert.equal(h.finished.at(-1)?.complete, false);
  assert.equal(h.ticks.pending(), 0);

  const retried = await h.session.submit(draft("Inherit the screenshot"));
  await h.settle();
  assert.equal(retried.kind, "accepted");
  assert.equal(requests.length, 2);
  assert.equal(requests[1].submission_id, requests[0].submission_id,
    "the timed-out inherited send keeps its frozen identity");
  assert.equal(requests[1].attachment_revision, 2);
  assert.equal("attachment_ids" in requests[1], false, "the retry still inherits the active set");
  h.dispose();
});
