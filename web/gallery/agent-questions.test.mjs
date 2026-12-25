import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const script = fileURLToPath(new URL('../../internal/api/assets/gallery/agent-questions-controller.js', import.meta.url));
const json = (status, body = {}) => ({ ok: status < 400, status, json: async () => body });

async function fixture({ responses = [json(204)], count = 1, multiSelect = false, getResponse = () => json(200), beforeSwap = async () => {} } = {}) {
  const calls = [], swaps = [], cards = new Map(), fields = [];
  let activeElement = null;
  const status = { textContent: '' }, retry = { hidden: true }, progress = { textContent: '', scrollIntoView() {} };
  const back = { hidden: true }, next = { hidden: count === 1 }, send = { hidden: count > 1 };
  const skipTrigger = { hidden: false, focus() { this.focused = true; activeElement = this; } };
  const confirmation = { hidden: true, querySelector: () => skipTrigger };
  const card = { dataset: { sessionId: 'session-1', interactionId: 'request-1', interactionKind: 'questions', pending: 'true', revision: '1' },
    setAttribute() {}, removeAttribute() {}, scrollIntoView() {}, contains: element => element === card || fields.includes(element), focus() { this.focused = true; activeElement = this; },
    querySelector: selector => selector === '.interaction-status' ? status : retry,
    querySelectorAll: selector => selector === '[data-question-id]' ? questions : fields };
  const form = { dataset: {}, setAttribute() {}, scrollIntoView() {}, closest: selector => selector === '[data-question-form]' ? form : card,
    querySelector: () => status, querySelectorAll: selector => selector === 'input, textarea, button' ? fields : questions };
  const questions = Array.from({ length: count }, (_, index) => {
    const question = { hidden: index > 0, dataset: { questionId: 'q' + index, multiSelect: String(multiSelect) }, closest: () => form };
    const legend = { textContent: 'Question ' + index, focus() { activeElement = this; } };
    const text = { value: '', tagName: 'TEXTAREA', focus() { this.focused = true; activeElement = this; },
      closest: selector => selector === '[data-question-form]' ? form : question };
    const details = { open: false };
    const choices = ['Weekly', 'List'].map(value => ({ value, pressed: 'false',
      setAttribute(name, value) { this.pressed = value; }, getAttribute() { return this.pressed; },
      focus() { this.focused = true; activeElement = this; },
      closest: selector => selector === '[data-question-choice]' ? choices.find(c => c.value === value) : selector === '[data-question-id]' ? question : null }));
    question.setAttribute = (name, value) => { question[name] = value; };
    question.removeAttribute = name => { delete question[name]; };
    question.querySelector = selector => ({ textarea: text, details, legend })[selector] || choices[0];
    question.querySelectorAll = selector => selector.includes('aria-pressed') ? choices.filter(choice => choice.pressed === 'true') : choices;
    Object.assign(question, { text, details, choices, legend });
    fields.push(text, ...choices);
    return question;
  });
  fields.push(retry, back, next, send, skipTrigger);
  const apiFetch = async (path, options = {}) => {
    calls.push({ path, ...options });
    if (options.method === 'GET') return getResponse();
    const next = responses.shift();
    if (next instanceof Error) throw next;
    return typeof next === 'function' ? next() : next || json(204);
  };
  const page = loadPageScript([], { apiFetch, AbortController,
    CustomEvent: class { constructor(type, options) { this.type = type; Object.assign(this, options); } },
    htmx: { async ajax(verb, path, options) {
      swaps.push({ verb, path, ...options });
      await options.fetch(path, { method: verb });
      await beforeSwap();
      let cancelled = false;
      await page.context.document.dispatchEvent({ type: 'htmx:before:swap', detail: { ctx: options }, preventDefault() { cancelled = true; } });
      if (!cancelled) cards.set('agent-interaction-request-1', card);
    } }
  });
  cards.set('agent-interaction-request-1', card);
  Object.defineProperty(page.context.document, 'activeElement', { get: () => activeElement });
  const byId = page.context.document.getElementById;
  page.context.document.getElementById = id => id.startsWith('agent-interaction-') ? cards.get(id) || null : byId(id);
  page.byId('messages').querySelectorAll = () => [card];
  const { default: QuestionsController } = await page.loadModule(script);
  const controller = new QuestionsController({ scope: { element: form } });
  Object.assign(controller, { questionTargets: questions, statusTarget: status, progressTarget: progress, backTarget: back, nextTarget: next, sendTarget: send, skipConfirmationTarget: confirmation, skipTriggerTarget: skipTrigger });
  await page.context.document.dispatchEvent({ type: 'jigsmith:agent-session-changed', detail: { sessionId: 'session-1' } });
  const event = (type, extra = {}) => page.context.document.dispatchEvent({
    type: 'jigsmith:agent-event', detail: { sessionId: 'session-1', event: { type, requestId: 'request-1', ...extra } }
  });
  const click = target => controller.choose({ currentTarget: target });
  const choose = (index = 0, option = 0) => click(questions[index].choices[option]);
  const enter = (index = 0, extra = {}) => controller.keyDown({ target: questions[index].text, key: 'Enter', preventDefault() {}, ...extra });
  const submit = () => controller.advance({ preventDefault() {} });
  const type = async (value, index = 0) => {
    questions[index].text.value = value;
    controller.edit({ target: questions[index].text });
  };
  const reply = async (message, attachments = {}) => {
    const detail = { sessionId: 'session-1', requestId: 'request-1', message, ...attachments };
    await page.context.document.dispatchEvent({ type: 'jigsmith:question-message', detail });
    return detail.response;
  };
  const skip = () => controller.skip();
  return { ...page, calls, swaps, cards, fields, status, retry, questions, form, event, click, choose, enter, type, reply, skip, submit, controller, progress, back, next, send, confirmation, card, setFocus: element => { activeElement = element; } };
}

test('one question shows at a time and only the last one sends the set', async () => {
  const p = await fixture({ count: 3 });
  const shown = () => p.questions.flatMap((question, index) => question.hidden ? [] : [index]);
  await p.choose(0);
  await p.submit();
  assert.deepEqual(shown(), [1]);
  assert.equal(p.document.activeElement, p.questions[1].legend);
  assert.equal(p.progress.textContent, 'Question 2 of 3');
  assert.deepEqual([p.back.hidden, p.next.hidden, p.send.hidden], [false, false, true]);
  await p.type('Plan meals', 1);
  await p.submit();
  assert.deepEqual(shown(), [2]);
  assert.deepEqual([p.back.hidden, p.next.hidden, p.send.hidden], [false, true, false]);
  await p.type('For four', 2);

  p.controller.back();
  p.controller.back();
  assert.deepEqual(shown(), [0]);
  assert.deepEqual([p.back.hidden, p.next.hidden, p.send.hidden], [true, false, true]);
  await p.choose(0, 1);
  await p.submit();
  await p.submit();
  assert.equal(p.calls.length, 0);
  await p.submit();
  assert.deepEqual(JSON.parse(p.calls[0].body), { revision: 1, action: 'answer', answers: [
    { id: 'q0', selected: ['List'], text: '' }, { id: 'q1', selected: [], text: 'Plan meals' },
    { id: 'q2', selected: [], text: 'For four' }
  ] });
  assert.equal(p.fields.every(field => field.disabled), true);
  assert.equal(p.swaps[0].swap, 'outerHTML');
});

test('plain Enter and IME never send; Ctrl+Enter is the primary button', async () => {
  const p = await fixture();
  await p.type('  A monthly calendar  ');
  await p.enter();
  await p.enter(0, { shiftKey: true });
  await p.enter(0, { ctrlKey: true, isComposing: true });
  await p.enter(0, { metaKey: true, keyCode: 229 });
  assert.equal(p.calls.length, 0);
  await p.enter(0, { ctrlKey: true });
  assert.equal(JSON.parse(p.calls[0].body).answers[0].text, 'A monthly calendar');
});

test('holding the shortcut moves one question and never sends', async () => {
  const p = await fixture({ count: 2 });
  await p.type('First', 0);
  await p.type('Second', 1);
  await p.enter(0, { ctrlKey: true });
  let prevented = false;
  await p.enter(1, { ctrlKey: true, repeat: true, preventDefault() { prevented = true; } });
  assert.equal(p.questions[1].hidden, false);
  assert.equal(p.calls.length, 0);
  assert.equal(prevented, true);
  await p.enter(1, { ctrlKey: true });
  assert.equal(p.calls.filter(call => call.method === 'POST').length, 1);
});

test('selecting an option replaces a custom single answer, and typing replaces the option', async () => {
  const p = await fixture();
  await p.type('A monthly calendar');
  p.questions[0].details.open = true;
  await p.choose();
  assert.equal(p.questions[0].text.value, '');
  assert.equal(p.questions[0].details.open, false);
  await p.type('A daily plan');
  assert.equal(p.questions[0].choices[0].pressed, 'false');
  assert.equal(p.calls.length, 0);
});

test('multiple selections and optional details are sent together', async () => {
  const p = await fixture({ multiSelect: true });
  await p.choose(0, 0);
  await p.choose(0, 1);
  await p.type('Show both together');
  assert.equal(p.calls.length, 0);
  await p.submit();
  assert.deepEqual(JSON.parse(p.calls[0].body).answers[0], { id: 'q0', selected: ['Weekly', 'List'], text: 'Show both together' });
});

test('a question without an answer keeps the person on it', async () => {
  const p = await fixture({ count: 2 });
  await p.submit();
  assert.equal(p.calls.length, 0);
  assert.equal(p.questions[0].hidden, false);
  assert.equal(p.questions[0]['aria-invalid'], 'true');
  assert.equal(p.questions[0].choices[0].focused, true);
  assert.equal(p.status.textContent, 'Add an answer to continue.');
  await p.choose(0);
  assert.equal(p.questions[0]['aria-invalid'], undefined);
  assert.equal(p.status.textContent, '');
});

test('skip protects drafted answers and Keep answering preserves the draft', async () => {
  const p = await fixture();
  await p.choose();
  await p.skip();
  assert.equal(p.calls.length, 0);
  assert.equal(p.confirmation.hidden, false);
  p.controller.keepAnswering();
  assert.equal(p.confirmation.hidden, true);
  assert.equal(p.questions[0].choices[0].pressed, 'true');
  await p.skip();
  await p.controller.confirmSkip();
  assert.deepEqual(JSON.parse(p.calls[0].body), { action: 'skip', revision: 1 });
});

test('chat can redirect a whole batch without inventing answers', async () => {
  const p = await fixture({ count: 2 });
  assert.equal(await p.reply('Make a shopping list instead.'), true);
  assert.deepEqual(JSON.parse(p.calls[0].body), { action: 'message', revision: 1, message: 'Make a shopping list instead.' });
});

test('chat forwards captured images and selections with the reply', async () => {
  const p = await fixture();
  const attachments = { images: [{ data: 'base64', mime_type: 'image/png' }], snippets: ['<button>Selected</button>'] };
  assert.equal(await p.reply('Make this larger', attachments), true);
  assert.deepEqual(JSON.parse(p.calls[0].body), { action: 'message', revision: 1, message: 'Make this larger', ...attachments });
});

test('closing or replacing a session aborts loads and ignores late failures', async () => {
  for (const close of [true, false]) {
    let reject;
    const p = await fixture({ getResponse: () => new Promise((_, no) => { reject = no; }) });
    p.cards.clear();
    const loading = p.event('jigsmith_interaction', { pending: true, revision: 1 });
    await Promise.resolve();
    if (close) await p.event('jigsmith_session_closed');
    else await p.context.document.dispatchEvent({ type: 'jigsmith:agent-session-changed', detail: { sessionId: 'session-2' } });
    assert.equal(p.calls[0].signal.aborted, true);
    reject(new Error('connection closed'));
    await loading;
    assert.equal(p.byId('interaction-load-error').hidden, true);
    const requests = p.calls.length;
    await p.byId('interaction-retry').click();
    assert.equal(p.calls.length, requests, 'no retry may target the retired session');
  }
});

test('a retired session cannot swap in a late successful response', async () => {
  let resume, reached;
  const paused = new Promise(resolve => { reached = resolve; });
  const p = await fixture({ beforeSwap: async () => {
    reached();
    await new Promise(resolve => { resume = resolve; });
  } });
  p.cards.clear();
  const loading = p.event('jigsmith_interaction', { pending: true, revision: 1 });
  await paused;
  await p.event('jigsmith_session_closed');
  resume();
  await loading;
  assert.equal(p.cards.size, 0);
  assert.equal(p.byId('interaction-load-error').hidden, true);
});

test('a delayed answer error cannot update a retired question form', async () => {
  let finish, reached;
  const reading = new Promise(resolve => { reached = resolve; });
  const p = await fixture({ responses: [{ ok: false, status: 409, json: async () => {
    reached();
    return new Promise(resolve => { finish = resolve; });
  } }] });
  const sending = p.reply('Make a shopping list instead');
  await reading;
  await p.event('jigsmith_session_closed');
  finish({ error: 'Already answered' });
  assert.equal(await sending, false);
  assert.equal(p.status.textContent, 'This conversation has ended.');
  assert.equal(p.calls.length, 1);
});

test('a failed send keeps the draft and can be retried using Send answers', async () => {
  const p = await fixture({ responses: [new TypeError('fetch failed ECONNRESET'), json(204)] });
  await p.choose();
  await p.submit();
  assert.equal(p.fields.every(field => !field.disabled), true);
  assert.equal(p.questions[0].choices[0].pressed, 'true');

  assert.equal(p.status.textContent, 'Could not send. Try again.');
  await p.submit();
  assert.equal(p.calls.filter(call => call.method === 'POST').length, 2);
});

test('a racing chat reply and choice cannot send the tool two responses', async () => {
  let finish;
  const p = await fixture({ responses: [() => new Promise(resolve => { finish = resolve; })] });
  await p.choose();
  const choice = p.submit();
  assert.equal(await p.reply('A different direction'), false);
  finish(json(204));
  await choice;
  assert.equal(p.calls.filter(call => call.method === 'POST').length, 1);
});

test('reconnect preserves drafts until a completed response is fetched', async () => {
  const p = await fixture();
  p.cards.clear();
  await p.event('jigsmith_interaction', { pending: true, revision: 1 });
  assert.equal(p.swaps[0].swap, 'beforeend');
  await p.type('Unfinished');
  await p.event('jigsmith_interaction', { pending: true, revision: 1 });
  assert.equal(p.swaps.length, 1);
  assert.equal(p.questions[0].text.value, 'Unfinished');
  await p.event('jigsmith_interaction', { pending: false, revision: 2 });
  assert.equal(p.swaps[1].swap, 'outerHTML');
});

test('skip reports cancellation without requiring an answer', async () => {
  const p = await fixture();
  await p.skip();
  assert.deepEqual(JSON.parse(p.calls[0].body), { action: 'skip', revision: 1 });
});

test('another tab answering retires this form without submitting again', async () => {
  const p = await fixture({ responses: [json(409, { code: 'interaction_stale' })] });
  await p.choose();
  await p.submit();
  assert.equal(p.fields.every(field => field.disabled), true);
  assert.match(p.status.textContent, /no longer waiting/);
  assert.equal(p.swaps.length, 1);
});

test('a correctable conflict preserves the question draft and permits a retry', async () => {
  for (const code of [undefined, 'invalid_interaction_action', 'interaction_busy']) {
    const p = await fixture({ responses: [json(409, { code, error: 'Please correct this answer.' }), json(204)] });
    await p.type('An editable answer');
    await p.submit();
    assert.equal(p.card.dataset.pending, 'true');
    assert.equal(p.questions[0].text.value, 'An editable answer');
    assert.equal(p.fields.every(field => !field.disabled), true);
    assert.equal(p.swaps.length, 0);
    assert.equal(p.status.textContent, 'Please correct this answer.');
    await p.submit();
    assert.equal(p.calls.filter(call => call.method === 'POST').length, 2);
  }
});

test('a saved decision awaiting delivery refreshes instead of re-enabling inputs', async () => {
  const p = await fixture({ responses: [json(502, { code: 'interaction_delivery_pending' })] });
  await p.choose();
  await p.submit();
  assert.equal(p.fields.every(field => field.disabled), true);
  assert.match(p.status.textContent, /choice was saved/);
  assert.equal(p.swaps.length, 1);
});

test('a recovery refresh keeps focus on a pending card without stealing chat focus', async () => {
  for (const movedToChat of [false, true]) {
    let p;
    p = await fixture({ beforeSwap: async () => {
      if (movedToChat) p.setFocus(p.byId('input'));
    } });
    p.questions[0].text.focus();
    await p.event('jigsmith_interaction', { pending: true, revision: 2 });
    assert.equal(p.card.focused === true, !movedToChat);
  }
});

test('a saved theme choice announces the library look change without SSE', async () => {
  const p = await fixture();
  p.card.dataset.interactionKind = 'theme';
  const events = [];
  p.document.body.addEventListener('jigsmith:library-look-changed', event => events.push(event.detail));
  await p.controller.respond({ action: 'choose', look: 'studio' });
  assert.equal(events.length, 1);
  assert.equal(events[0].requestId, p.card.dataset.interactionId);
});

test('a failed send cannot re-enable a form after the session ends', async () => {
  let reject;
  const p = await fixture({ responses: [() => new Promise((_, no) => { reject = no; })] });
  await p.choose();
  const sending = p.submit();
  await p.event('jigsmith_session_closed');
  reject(new Error('connection closed'));
  await sending;
  assert.equal(p.fields.every(field => field.disabled), true);
});


test('terminal replacement retains focus for a reply submitted from the form', async () => {
  const p = await fixture();
  await p.type('A monthly calendar');
  p.questions[0].text.focus();
  await p.submit();
  assert.equal(p.card.focused, true);
});

test('a terminal response does not steal focus when the person moves to chat', async () => {
  let p;
  p = await fixture({ beforeSwap: async () => { p.setFocus(p.byId('input')); } });
  await p.type('A monthly calendar');
  p.questions[0].text.focus();
  await p.submit();
  assert.notEqual(p.card.focused, true);
});


test('a failed response does not steal focus after the person moves to chat', async () => {
  let reject;
  const p = await fixture({ responses: [() => new Promise((_, fail) => { reject = fail; })] });
  await p.type('A monthly calendar');
  const field = p.questions[0].text;
  field.isConnected = true;
  field.focus();
  const sending = p.submit();
  const composer = p.byId('input');
  p.setFocus(composer);
  reject(new Error('Network unavailable'));
  await sending;
  assert.equal(p.document.activeElement, composer);
  assert.equal(field.disabled, false);
});

test('a paused question sends the complete draft to Modify on submission', async () => {
  const p = await fixture({ count: 2, responses: [json(404, {
    code: 'question_paused', request_id: 'request-1', stream_id: 'old'
  })] });
  let reply;
  p.document.addEventListener('jigsmith:resume-question', event => {
    reply = event.detail;
    reply.response = Promise.resolve({ ok: true });
  });
  await p.choose(0, 1);
  await p.event('jigsmith_question_paused');
  assert.equal(p.status.textContent, '');
  assert.ok(!p.next.disabled);
  await p.submit();
  await p.type('My family', 1);
  assert.equal(p.calls.length, 0);
  await p.submit();
  assert.equal(reply.streamId, 'old');
  assert.equal(reply.questions[0].question, 'Question 0');
  assert.equal(reply.responseBody.answers[0].selected[0], 'List');
  assert.equal(reply.responseBody.answers[1].text, 'My family');
  assert.equal(p.card.dataset.pending, 'false');
});
