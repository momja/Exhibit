/* Drive the shipped Modify History panel (Exh-xj41) over the small DOM in
 * testdom.mjs.
 *
 * The module under test is the source file, not a built asset: History is a
 * native ES module and imports the shared modal by relative path, so what runs
 * here is exactly the file the page loads.
 *
 * Two things can go quietly wrong in a panel like this, and both are cheap to
 * assert at this boundary and expensive to notice by hand: reading can start or
 * restore something it should only ever look at, and an answer that arrives
 * after the person moved on can change what they are looking at. So the fake
 * session records every call, the fake htmx is the only thing that produces
 * fragments, and several tests hold a request open on purpose.
 */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { loadPageScript, nativeDialog } from './testdom.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
const MODULE = path.join(here, 'modify-history.js');
const ARTIFACT = 'art-1';

// The two fragments this panel can show, and what the live page calls them.
const LIST_URL = '/partials/agent-history?artifact=' + ARTIFACT;
const transcriptUrl = sessionId => '/partials/agent-transcript?artifact=' + ARTIFACT + '&session=' + sessionId;

async function htmxEvent(target, type, detail) {
  const event = { type, detail, preventDefault() { this.defaultPrevented = true; } };
  await target.dispatchEvent(event);
  return !event.defaultPrevented;
}

// Hold responses independently of abort so tests can deliver them out of order
// and verify whether the before-swap guard allows the actual DOM replacement.
function fakeHtmx(page, { fail = false, hold = false } = {}) {
  const calls = [];
  const pending = [];
  const state = { fail, failuresLeft: 0 };
  let displayedView = null;
  const lookup = page.document.getElementById;
  page.document.getElementById = id => id === 'history-view' ? displayedView : lookup(id);
  const htmx = {
    calls,
    fail(value = true) { state.fail = value; },
    // The next `times` answers are 404s, as a conversation that has not been
    // persisted yet answers.
    failNext(times) { state.failuresLeft = times; },
    artifact(value) { state.artifact = value; },
    finish(index = 0) { pending.splice(index, 1)[0]?.(); },
    async ajax(method, url, options = {}) {
      const call = { method, url, target: options.target.id, swap: options.swap, aborted: false };
      calls.push(call);
      const ctx = { ...options, request: { abort() { call.aborted = true; } } };
      if (!await htmxEvent(page.document, 'htmx:before:request', { ctx })) return;
      if (hold) await new Promise(resolve => pending.push(resolve));
      const failed = state.fail || state.failuresLeft > 0;
      if (state.failuresLeft > 0) state.failuresLeft--;
      ctx.response = { status: failed ? 404 : 200 };
      if (!await htmxEvent(page.document, 'htmx:after:request', { ctx })) return;
      const view = page.document.createElement('div');
      const transcript = url.includes('/agent-transcript?');
      view.dataset.historyView = transcript ? 'transcript' : 'list';
      view.dataset.historyArtifact = state.artifact || ARTIFACT;
      if (transcript) view.dataset.historySession = new URL(url, 'http://exhibit.test').searchParams.get('session');
      const tasks = [{ type: 'main', target: options.target, fragment: { querySelector: () => view } }];
      if (await htmxEvent(page.document, 'htmx:before:swap', { ctx, tasks })) displayedView = view;
    }
  };
  return htmx;
}

// The session is C's module; here it is a recorder, so "reading sent nothing"
// is a fact a test can state rather than a promise.
function fakeSession(result = { kind: 'continued' }) {
  const calls = { resume: [], prepare: 0, submit: 0 };
  return {
    calls,
    async resume(request) {
      calls.resume.push(request);
      return typeof result === 'function' ? result(request) : result;
    },
    prepare() { calls.prepare++; },
    async submit() { calls.submit++; return { kind: 'accepted' }; }
  };
}

function fakeShell() {
  const calls = [];
  return { calls, openConversation(options) { calls.push(options || {}); } };
}

async function fixture({ htmx = {}, session = fakeSession(), shell = fakeShell() } = {}) {
  const timers = [];
  const page = loadPageScript([], {
    setTimeout: fn => { timers.push(fn); return timers.length; },
    clearTimeout: () => {},
    navigator: {},
    htmx: null
  });
  const root = page.byId('modify-mode');
  const history = page.byId('history');
  const dialog = nativeDialog(page, page.byId('modify-version-dialog'));
  const slot = page.byId('modify-version-viewer-slot');
  slot.children = [];
  slot.replaceChildren = (...children) => { slot.children = children; };

  const records = fakeHtmx(page, htmx);
  page.context.htmx = records;
  page.window.htmx = records;

  const module = await page.loadModule(MODULE);
  const handle = module.connectModifyHistory({
    root,
    artifactId: ARTIFACT,
    shell,
    session
  });

  // A transcript that has not been written down yet is asked for again after a
  // wait, and the test supplies the clock: every round runs whatever timer the
  // panel has asked for, so the retries elapse at once instead of being waited
  // on. Bounded, because a panel that retried forever would otherwise hang the
  // test rather than fail it.
  const settle = async () => { for (let i = 0; i < 8; i++) await Promise.resolve(); };
  const runClock = async promise => {
    let settled = false;
    Promise.resolve(promise).then(() => { settled = true; }, () => { settled = true; });
    for (let round = 0; round < 20 && !settled; round++) {
      if (timers.length) {
        timers.shift()();
        await settle();
        continue;
      }
      await settle();
      if (!settled && !timers.length) await new Promise(resolve => setImmediate(resolve));
    }
    return promise;
  };

  return { ...page, root, history, dialog, slot, records, handle, session, shell, timers, runClock };
}

const reading = page => page.root.dataset.modifyReadingHistory === 'true';

// --- reading the list --------------------------------------------------------

test('History reads the conversations kept with the artifact and nothing else', async () => {
  const page = await fixture();
  const attributes = new Map();
  page.byId('modify-history-open').setAttribute = (name, value) => attributes.set(name, value);

  await page.byId('modify-history-open').click();

  assert.deepEqual(page.records.calls.map(call => [call.method, call.url, call.target, call.swap]), [
    ['GET', LIST_URL, 'history', 'innerHTML']
  ]);
  // The panel is open on the fragment, and the transcript's own view says so.
  assert.equal(page.root.dataset.modifyHistoryView, 'list');
  assert.equal(reading(page), true);
  assert.equal(attributes.get('aria-expanded'), 'true', 'the control says the panel it owns is open');
  // Opening the surface is a layout move, never preparation: reading a saved
  // conversation starts no session, sends no prompt and restores nothing.
  // The call came from another realm, so compare what it says rather than its
  // prototype.
  assert.deepEqual(JSON.parse(JSON.stringify(page.shell.calls)), [{ source: 'history' }]);
  assert.deepEqual(page.session.calls, { resume: [], prepare: 0, submit: 0 });
  // Focus lands where the new view begins.
  assert.equal(page.document.getElementById('history-view').focused, true);
});

test('a saved conversation is fetched by artifact and session, read-only', async () => {
  const page = await fixture();

  await page.handle.showTranscript('sess-1');

  assert.equal(page.records.calls.length, 1);
  assert.equal(page.records.calls[0].url, transcriptUrl('sess-1'));
  assert.equal(page.root.dataset.modifyHistoryView, 'transcript');
  assert.equal(reading(page), true);
  assert.equal(page.document.getElementById('history-view').dataset.historySession, 'sess-1');
  assert.deepEqual(page.session.calls, { resume: [], prepare: 0, submit: 0 }, 'looking is not continuing');
  assert.equal(page.document.getElementById('history-view').focused, true);
});

test('History without a session or an htmx never pretends to have read anything', async () => {
  const page = await fixture();
  assert.equal(await page.handle.showTranscript(''), false);
  assert.equal(page.records.calls.length, 0);
});

test('the list hands back the conversation that was chosen, and the transcript hands back the list', async () => {
  const page = await fixture();
  await page.byId('modify-history-open').click();

  // What a history item carries: the conversation it would open.
  const item = { dataset: { historyTranscript: 'sess-7' } };
  await page.history.click({ closest: selector => (selector === '[data-history-transcript]' ? item : null) });
  assert.equal(page.records.calls.at(-1).url, transcriptUrl('sess-7'));
  assert.equal(page.document.getElementById('history-view').dataset.historySession, 'sess-7');

  // And what the transcript's own way back carries.
  await page.history.click({ closest: selector => (selector === '[data-history-list]' ? {} : null) });
  assert.equal(page.records.calls.at(-1).url, LIST_URL);
  assert.equal(page.root.dataset.modifyHistoryView, 'list');
});

test('a fragment rendered for another artifact is not shown as this one', async () => {
  const page = await fixture();
  page.records.artifact('some-other-artifact');

  await page.byId('modify-history-open').click();

  assert.equal(page.byId('modify-history-feedback').hidden, false);
  assert.equal(page.document.getElementById('history-view'), null);
  assert.equal(reading(page), true, 'the panel says what it is waiting for rather than showing another artifact');
});

// --- coming back -------------------------------------------------------------

test('closing History hands the live conversation back exactly as it was left', async () => {
  const page = await fixture();
  page.byId('modify-request').value = 'rename the heading';
  page.byId('messages').children = ['a bubble'];
  page.byId('modify-draft').textContent = 'Waiting for you to confirm.';

  await page.byId('modify-history-open').click();
  assert.equal(reading(page), true);
  // Held, not cleared: a draft, a queued request and the transcript are still
  // there and simply take no input while a saved one is being read.
  assert.equal(page.byId('modify-current-conversation').inert, true);
  assert.equal(page.byId('modify-draft').inert, true);
  assert.equal(page.byId('modify-send').inert, true);

  await page.byId('modify-history-close').click();

  assert.equal(page.root.dataset.modifyHistoryView, 'current');
  assert.equal(reading(page), false);
  assert.equal(page.byId('modify-current-conversation').inert, false);
  assert.equal(page.byId('modify-draft').inert, false);
  assert.equal(page.byId('modify-send').inert, false);
  assert.equal(page.byId('modify-request').value, 'rename the heading');
  assert.deepEqual(page.byId('messages').children, ['a bubble']);
  assert.equal(page.byId('modify-draft').textContent, 'Waiting for you to confirm.');
  // Focus goes back to the control that came back.
  assert.equal(page.byId('modify-history-open').focused, true);
  // No second request: the list is already in memory for the next look.
  assert.equal(page.records.calls.length, 1);
});

test('a pending question brings the current conversation forward without losing the draft', async () => {
  const page = await fixture();
  page.byId('modify-request').value = 'make it blue';

  await page.byId('modify-history-open').click();
  assert.equal(reading(page), true);

  // What the session does when a question arrives (Exh-xj41, package C).
  page.handle.showCurrent();

  assert.equal(reading(page), false);
  assert.equal(page.byId('modify-request').value, 'make it blue');
  assert.equal(page.byId('modify-current-conversation').inert, false);
});

// --- a fragment that does not arrive -----------------------------------------

test('a fragment that does not arrive says so, and the retry asks for the same one again', async () => {
  const page = await fixture({ htmx: { fail: true } });

  await page.byId('modify-history-open').click();

  assert.equal(page.byId('modify-history-feedback').hidden, false);
  assert.equal(page.byId('modify-history-message').textContent, 'Could not load your earlier conversations.');
  assert.equal(page.byId('modify-history-retry').hidden, false);
  assert.equal(reading(page), true, 'the panel stays where it was asked to go');

  await page.byId('modify-history-retry').click();

  assert.equal(page.records.calls.length, 2);
  assert.equal(page.records.calls[1].url, LIST_URL);
});

test('a saved conversation that does not arrive is retried as that conversation', async () => {
  const page = await fixture();
  await page.handle.showTranscript('sess-1');
  // The next answers are fragment errors rather than a view, until the panel
  // gives up.
  page.records.fail();
  await page.runClock(page.handle.showTranscript('sess-1'));

  assert.equal(page.byId('modify-history-feedback').hidden, false);
  assert.equal(page.byId('modify-history-message').textContent, 'Could not load that conversation.');
  assert.equal(page.history.inert, true, 'the old card never becomes usable after a failed refresh');
  assert.equal(page.records.calls.length, 4, 'a matching old fragment still needs three fresh attempts');

  await page.runClock(page.byId('modify-history-retry').click());

  assert.equal(page.records.calls.at(-1).url, transcriptUrl('sess-1'));
});

// A conversation is written down just after its run settles, so the transcript a
// person asks for in that moment can answer 404 for a second or two. Asking again
// is the fix; giving up at once was the bug (Exh-xj41).
test('a transcript that is not written down yet is asked for again instead of being given up on', async () => {
  const page = await fixture();
  // Twice 404, then the row is there.
  page.records.failNext(2);

  const arrived = await page.runClock(page.handle.showTranscript('sess-1'));

  assert.equal(arrived, true);
  assert.equal(page.records.calls.length, 3, 'three tries: the first, then two more');
  assert.equal(page.records.calls.every(call => call.url === transcriptUrl('sess-1')), true);
  assert.equal(page.byId('modify-history-feedback').hidden, true, 'and nothing is said about a failure that did not happen');
  assert.equal(page.root.dataset.modifyHistoryView, 'transcript', 'the conversation is on screen');
  assert.equal(reading(page), true);
});

test('a transcript that never arrives is given up on after three tries', async () => {
  const page = await fixture();
  page.records.fail();

  const arrived = await page.runClock(page.handle.showTranscript('sess-1'));

  assert.equal(arrived, false);
  assert.equal(page.records.calls.length, 3, 'bounded: three tries over about three seconds');
  assert.equal(page.byId('modify-history-message').textContent, 'Could not load that conversation.');
  assert.equal(page.byId('modify-history-retry').hidden, false, 'with the one action that can ask again');
});

// A newer request ends the older one's retries: an answer nobody is waiting for
// must not decide what the panel shows.
test('a newer view stops a transcript that was still being asked for', async () => {
  const page = await fixture();
  page.records.failNext(1);

  const retrying = page.handle.showTranscript('sess-1');
  await page.runClock(page.handle.showList());
  assert.equal(await page.runClock(retrying), false);

  assert.equal(page.records.calls.at(-1).url, LIST_URL, 'the list was the last thing asked for');
  assert.equal(page.root.dataset.modifyHistoryView, 'list', 'and the list is what is showing');
});

// --- continuing a saved conversation -----------------------------------------

// The card as the server renders it: the head it was drawn against, and the two
// decisions it offers. A test builds it because testdom creates elements on
// demand and cannot parse the fragment.
function resumeCard(page, { session = 'sess-1', head = '2', rollback = '2' } = {}) {
  const card = page.byId('resume-card');
  card.dataset.headSeq = head;
  const button = page.byId('resume-continue');
  button.dataset.resume = session;
  button.dataset.rollback = rollback;
  button.disabled = false;
  const messages = page.byId('history-messages');
  const target = { closest: selector => (selector === '[data-resume]' ? button : null) };
  button.closest = selector => (selector === '#resume-card' ? card : null);
  // What a browser's document knows about the card, so "the buttons are locked"
  // is a fact rather than something the harness cannot see.
  page.document.querySelectorAll = selector => (selector === '#resume-card [data-resume]' ? [button] : []);
  return { card, button, messages, target };
}

test('Continue delegates to the session with the head the card was shown and the messages on screen', async () => {
  const page = await fixture();
  const { card, button, messages, target } = resumeCard(page);
  await page.handle.showTranscript('sess-1');

  await page.history.click(target);

  assert.equal(page.session.calls.resume.length, 1);
  const request = page.session.calls.resume[0];
  assert.equal(request.conversationId, 'sess-1');
  assert.equal(request.rollbackTo, 2);
  assert.equal(request.expectedHead, 2, 'the restore is decided against the head the person was shown');
  assert.equal(request.historyMessages, messages, 'the server-rendered nodes are adopted, not re-fetched');
  // A continued conversation is the current one again.
  assert.equal(reading(page), false);
  assert.equal(page.root.dataset.modifyHistoryView, 'current');
  assert.equal(button.disabled, false);
  assert.equal(card.dataset.headSeq, '2');
});

test('Continue with current version rolls nothing back', async () => {
  const page = await fixture();
  const { target } = resumeCard(page, { rollback: '0' });
  await page.handle.showTranscript('sess-1');

  await page.history.click(target);

  assert.equal(page.session.calls.resume.length, 1);
  assert.equal(page.session.calls.resume[0].rollbackTo, 0);
  assert.equal(reading(page), false);
});

test('a second decision cannot be pressed while the first is unanswered', async () => {
  let finish;
  const session = fakeSession(() => new Promise(resolve => { finish = resolve; }));
  const page = await fixture({ session });
  const { button, target } = resumeCard(page);
  await page.handle.showTranscript('sess-1');

  const first = page.history.click(target);
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.equal(button.disabled, true, 'nothing else can be pressed until this answer is known');
  await page.history.click(target);
  assert.equal(session.calls.resume.length, 1);

  finish({ kind: 'continued' });
  await first;
  assert.equal(button.disabled, false);
});

test('a stale head re-reads the choice against the new one before another restore', async () => {
  const page = await fixture({ session: fakeSession({ kind: 'stale', message: 'The artifact changed while you were deciding.' }) });
  const { target } = resumeCard(page);
  await page.handle.showTranscript('sess-1');

  await page.history.click(target);

  // The same conversation, fetched again: the card must be decided against the
  // head that is there now.
  assert.equal(page.records.calls.length, 2);
  assert.equal(page.records.calls[1].url, transcriptUrl('sess-1'));
  assert.equal(page.byId('resume-status').textContent, 'The artifact changed while you were deciding.');
  assert.equal(reading(page), true, 'History stays open on the choice');
});

test('an uncertain restore checks the artifact again and is never retried', async () => {
  const page = await fixture({ session: fakeSession({ kind: 'uncertain' }) });
  const { target } = resumeCard(page);
  await page.handle.showTranscript('sess-1');

  await page.history.click(target);

  assert.equal(page.session.calls.resume.length, 1, 'no automatic second restore');
  assert.equal(page.records.calls.length, 2, 'the head is read again before anything else is offered');
  assert.equal(page.records.calls[1].url, transcriptUrl('sess-1'));
  assert.match(page.byId('resume-status').textContent, /may not have completed/);
});

test('a refusal keeps History open and says why, with the choice still usable', async () => {
  const page = await fixture({ session: fakeSession({ kind: 'rejected', message: 'Set up your API key in Settings first.' }) });
  const { button, target } = resumeCard(page);
  await page.handle.showTranscript('sess-1');

  await page.history.click(target);

  assert.equal(page.byId('resume-status').textContent, 'Set up your API key in Settings first.');
  assert.equal(reading(page), true);
  assert.equal(button.disabled, false);
  assert.equal(page.records.calls.length, 1, 'a refusal changes nothing, so nothing is re-read');
});

test('a session that throws is treated as an answer that was lost', async () => {
  const page = await fixture({
    session: { calls: { resume: [], prepare: 0, submit: 0 }, async resume() { throw new Error('connection lost'); } }
  });
  const { target } = resumeCard(page);
  await page.handle.showTranscript('sess-1');

  await page.history.click(target);

  assert.equal(page.records.calls.length, 2, 'where the artifact is gets checked again');
  assert.match(page.byId('resume-status').textContent, /may not have completed/);
});

test('a conversation this page cannot continue says so instead of guessing', async () => {
  const page = await fixture({ session: { calls: {} } });
  const { target } = resumeCard(page);
  await page.handle.showTranscript('sess-1');

  await page.history.click(target);

  assert.equal(page.byId('resume-status').textContent, 'This conversation cannot be continued on this page.');
  assert.equal(reading(page), true);
});

// --- late answers ------------------------------------------------------------

test('an answer that lands after History closed changes nothing', async () => {
  const page = await fixture({ htmx: { hold: true } });
  const opened = page.byId('modify-history-open').click();
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.equal(reading(page), true);

  page.handle.showCurrent();
  assert.equal(reading(page), false);

  page.records.finish();
  await opened;

  assert.equal(reading(page), false, 'a late swap cannot reopen the panel');
  assert.equal(page.root.dataset.modifyHistoryView, 'current');
  assert.equal(page.document.getElementById('history-view'), null);
  assert.equal(page.records.calls[0].aborted, true);
});

test('a slow answer for an abandoned view cannot replace the one being read', async () => {
  const page = await fixture({ htmx: { hold: true } });
  const original = page.handle.showTranscript('sess-original');
  await new Promise(resolve => setTimeout(resolve, 0));
  page.records.finish();
  await original;
  const { target } = resumeCard(page, { session: 'sess-original' });

  const abandoned = page.handle.showTranscript('sess-old');
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.equal(page.history.inert, true);
  await page.history.click(target);
  assert.equal(page.session.calls.resume.length, 0);

  // The person moved on before the first answer landed.
  const current = page.handle.showTranscript('sess-new');
  await new Promise(resolve => setTimeout(resolve, 0));
  page.records.finish(1);
  await current;
  page.records.finish();
  await abandoned;

  assert.equal(page.records.calls[1].aborted, true);
  assert.equal(page.document.getElementById('history-view').dataset.historySession, 'sess-new');
  assert.equal(page.root.dataset.modifyHistoryView, 'transcript');
  assert.equal(page.history.inert, false);
});

// --- looking at an earlier version -------------------------------------------

function previewContext(page) {
  const sourceElement = page.byId('resume-preview');
  sourceElement.matches = selector => selector === '[data-history-preview]';
  const request = { aborted: false, abort() { this.aborted = true; } };
  return { sourceElement, target: page.slot, request };
}

test('Preview vN opens the page modal, and closing it goes back to Preview', async () => {
  const page = await fixture();
  await page.handle.showTranscript('sess-1');
  const ctx = previewContext(page);
  await htmxEvent(page.history, 'htmx:before:request', { ctx });

  assert.equal(page.dialog.open, true);
  assert.equal(reading(page), true, 'looking at a version does not leave the conversation being read');

  page.slot.children = ['a version frame'];
  const close = { closest: selector => (selector === '[data-action="close-version-viewer"]' ? {} : null) };
  await page.slot.dispatchEvent({ type: 'click', target: close });
  page.dialog.dispatchEvent({ type: 'modal:closed' });

  assert.equal(page.dialog.open, false, 'closing discards the preview');
  assert.deepEqual(page.slot.children, [], 'and its frame with it');
  assert.equal(ctx.request.aborted, true);
});

test('a late version response is blocked even after the modal is reopened', async () => {
  const page = await fixture();
  await page.handle.showTranscript('sess-1');
  const previous = previewContext(page);
  await htmxEvent(page.history, 'htmx:before:request', { ctx: previous });
  const close = { closest: selector => selector === '[data-action="close-version-viewer"]' ? {} : null };
  await page.slot.click(close);

  assert.equal(await htmxEvent(page.document, 'htmx:before:swap', { ctx: previous }), false);
  assert.equal(page.dialog.open, false);
  const current = previewContext(page);
  await htmxEvent(page.history, 'htmx:before:request', { ctx: current });
  assert.equal(page.dialog.open, true);
  assert.equal(await htmxEvent(page.document, 'htmx:before:swap', { ctx: previous }), false);
  assert.equal(await htmxEvent(page.document, 'htmx:before:swap', { ctx: current }), true);
});

// --- disposal ----------------------------------------------------------------

test('dispose takes the panel apart and leaves the conversation usable', async () => {
  const page = await fixture();
  await page.byId('modify-history-open').click();
  assert.equal(reading(page), true);

  page.handle.dispose();

  assert.equal(reading(page), false);
  assert.equal(page.root.dataset.modifyHistoryView, undefined);
  assert.equal(page.byId('modify-current-conversation').inert, false);
  assert.equal(page.byId('history').listenerCount('click'), 0);
  assert.equal(page.byId('modify-history-open').listenerCount('click'), 0);
  // A disposed panel does not open a modal for a stale click either.
  assert.equal(await page.handle.showTranscript('sess-1'), false);
});

// History and the live conversation share one scroll area, so where each is
// read from is the panel's to keep.
test('History reads from its start, and the live conversation comes back where it was left', async () => {
  const page = await fixture();
  const area = { scrollTop: 640, scrollHeight: 2000 };
  page.history.closest = selector => (selector === '.modify-transcript' ? area : null);

  await page.byId('modify-history-open').click();
  assert.equal(area.scrollTop, 0, 'the list starts at the top');
  area.scrollTop = 300;
  await page.handle.showTranscript('sess-1');
  assert.equal(area.scrollTop, 0, 'so does a saved conversation');

  await page.byId('modify-history-close').click();
  assert.equal(area.scrollTop, 640, 'the live conversation is where it was left');
});

test('a choice re-read against a new head keeps its place at the card', async () => {
  const page = await fixture({ session: fakeSession({ kind: 'stale', message: 'The artifact changed while you were deciding.' }) });
  const area = { scrollTop: 0, scrollHeight: 2000 };
  page.history.closest = selector => (selector === '.modify-transcript' ? area : null);
  const { target } = resumeCard(page);
  await page.handle.showTranscript('sess-1');
  area.scrollTop = 1500;

  await page.history.click(target);
  assert.equal(page.records.calls.length, 2);
  assert.equal(area.scrollTop, 1500, 'the same conversation again does not jump to its start');
});

test('a continued conversation is read from its newest turn', async () => {
  const page = await fixture();
  const area = { scrollTop: 640, scrollHeight: 2000 };
  page.history.closest = selector => (selector === '.modify-transcript' ? area : null);
  const { target } = resumeCard(page);
  await page.handle.showTranscript('sess-1');

  await page.history.click(target);
  assert.equal(reading(page), false);
  assert.equal(area.scrollTop, 2000);
});
