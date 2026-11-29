/* Drives Modify's shipped shell (Exh-64uv) through the states design §1 names:
 * intent, surface, run, the phone pull and the pen. The four feature modules are
 * fakes recording what they were handed, because this package owns the shell and
 * nothing inside them; the frame is a stub whose identity the tests assert, since
 * "the iframe is never moved, re-parented or reloaded" is the one promise every
 * transition has to keep.
 */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const SHELL_JS = path.join(path.dirname(fileURLToPath(import.meta.url)), 'modify-shell.js');

// The page's elements, built on demand. Only the ids and the four methods the
// shell actually uses are modelled: querySelector by id, classList, dataset,
// attributes, listeners and the shape of a rect.
function buildPage({ width = 390, height = 700, search = '', finePointer = false } = {}) {
  const elements = new Map();
  const documentListeners = {};
  const recorded = { enabled: [], visible: [], layout: [], marks: [], run: [], prepares: 0, removed: [], cleared: 0 };
  let activeElement = null;

  function element(id) {
    const listeners = {};
    const attrs = {};
    const el = {
      id,
      hidden: false,
      textContent: '',
      classList: {
        set: new Set(),
        add(...names) { names.forEach((name) => this.set.add(name)); },
        remove(...names) { names.forEach((name) => this.set.delete(name)); },
        contains(name) { return this.set.has(name); },
        toggle(name, on) { if (on === undefined ? !this.set.has(name) : on) this.add(name); else this.remove(name); }
      },
      dataset: {},
      style: {
        values: {},
        setProperty(key, value) { this.values[key] = value; },
        removeProperty(key) { delete this.values[key]; }
      },
      offsetWidth: width,
      offsetHeight: height - 70,
      children: [],
      getBoundingClientRect: () => ({ left: width - 192, top: 8, width: 192, height: 144, right: width - 8, bottom: 152 }),
      addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
      removeEventListener(type, fn) { listeners[type] = (listeners[type] || []).filter((other) => other !== fn); },
      fire(type, event = {}) {
        for (const fn of listeners[type] || []) fn({ type, preventDefault() {}, stopPropagation() {}, ...event });
      },
      listenerCount(type) { return (listeners[type] || []).length; },
      setAttribute(name, value) { attrs[name] = String(value); },
      removeAttribute(name) { delete attrs[name]; },
      getAttribute(name) { return attrs[name] ?? null; },
      setPointerCapture(pointerId) { el.captured = pointerId; },
      releasePointerCapture() { el.captured = null; },
      contains(other) { return other === el; },
      querySelector(selector) {
        if (selector.startsWith('.')) return null;        // no canvases: the static glow
        return page.byId(selector.slice(1));
      },
      querySelectorAll() { return []; },
      focus() { activeElement = el; },
      blur() { el.blurred = true; if (activeElement === el) activeElement = null; },
      scrollIntoView(options) { el.scrolledTo = options?.block ?? 'start'; },
      click() { el.fire('click'); }
    };
    elements.set(id, el);
    return el;
  }

  const page = { byId: (id) => elements.get(id) || element(id) };
  const order = ['modify-stage', 'modify-preview-shelf', 'modify-conversation', 'modify-conversation-heading',
    'modify-conversation-open', 'modify-conversation-close', 'modify-shelf-return', 'modify-grabber',
    'modify-done', 'modify-pen-toggle', 'modify-compose', 'modify-request', 'modify-send'];
  for (const id of order) page.byId(id);

  const frame = { id: 'artifact-frame', src: 'https://render.example/a/one?t=abc', contentWindow: {} };
  page.byId('modify-stage').children.push(frame);

  const root = {
    dataset: {},
    style: {
      values: {},
      setProperty(key, value) { this.values[key] = value; },
      removeProperty(key) { delete this.values[key]; }
    },
    querySelector: (selector) => page.byId(selector.slice(1)),
    querySelectorAll: (selector) => selector === '[data-modify-enter]'
      ? [page.byId('modify-enter'), page.byId('modify-enter-menu')]
      : []
  };
  page.byId('modify-grabber');
  page.byId('modify-enter');
  page.byId('modify-enter-menu');

  const windowListeners = {};
  const harness = loadPageScript([], {
    innerWidth: width,
    innerHeight: height,
    // Only the pointer query has an answer a test can change; the glow's
    // reduced-motion query stays false, so the glow draws nothing here either way.
    matchMedia: (query) => ({ matches: query.includes('pointer: fine') ? finePointer : false }),
    requestAnimationFrame: () => 1,
    cancelAnimationFrame: () => {},
    visualViewport: null,
    addEventListener(type, fn) { (windowListeners[type] ||= []).push(fn); },
    removeEventListener(type, fn) { windowListeners[type] = (windowListeners[type] || []).filter((other) => other !== fn); }
  });
  // The page's own location, which the entry query reads.
  harness.window.location.search = search;
  harness.window.location.pathname = '/artifacts/abc123';
  // A recording document: the shell dispatches the bar lock on it and listens
  // for keys and visibility there.
  harness.document.addEventListener = (type, fn) => { (documentListeners[type] ||= []).push(fn); };
  harness.document.removeEventListener = (type, fn) => { documentListeners[type] = (documentListeners[type] || []).filter((other) => other !== fn); };
  harness.document.dispatchEvent = async (event) => {
    for (const fn of documentListeners[event.type] || []) await fn(event);
    return true;
  };
  Object.defineProperty(harness.document, 'activeElement', { get: () => activeElement, configurable: true });

  const marks = {
    setEnabled(enabled) { recorded.enabled.push(enabled); },
    setVisible(visible) { recorded.visible.push(visible); },
    getState: () => ({ generation: 1, versionSeq: 3, resolving: false, marks: [{ id: 'm1' }, { id: 'm2' }] }),
    remove(id) { recorded.removed.push(id); },
    clear() { recorded.cleared += 1; }
  };
  const composer = {
    setLayout(layout) { recorded.layout.push(layout); },
    setMarks(snapshot) { recorded.marks.push(snapshot); },
    setRun(run) { recorded.run.push(run); }
  };
  const session = { prepare() { recorded.prepares += 1; }, submit: () => Promise.resolve({ kind: 'accepted' }) };
  const outcome = { setRun() {} };

  page.root = root;
  page.frame = frame;
  page.harness = harness;
  page.documentListeners = documentListeners;
  page.windowListeners = windowListeners;
  page.recorded = recorded;
  page.services = { marks, composer, session, outcome };
  page.active = () => activeElement;
  page.barLocks = () => (page.locks || []);
  page.locks = [];
  documentListeners['exhibit:modify-bar-lock'] ||= [];
  documentListeners['exhibit:modify-bar-lock'].push((event) => page.locks.push(event.detail.locked));
  page.press = (key, init = {}) => {
    for (const fn of documentListeners.keydown || []) fn({ key, preventDefault() {}, defaultPrevented: false, ...init });
  };
  return page;
}

async function loadShell(options = {}, { attachLater = false } = {}) {
  const page = buildPage(options);
  const module = await page.harness.loadModule(SHELL_JS);
  const shell = module.connectModifyShell({ root: page.root, services: attachLater ? null : page.services });
  if (attachLater) shell.attachServices(page.services);
  page.shell = shell;
  return page;
}

// A pointer gesture on the grabber, in the order a finger delivers it.
function pull(grabber, { down, moves, up }) {
  grabber.fire('pointerdown', { pointerId: 1, button: 0, clientX: 20, clientY: down.y, timeStamp: down.t });
  for (const move of moves) grabber.fire('pointermove', { pointerId: 1, clientX: move.x, clientY: move.y, timeStamp: move.t });
  grabber.fire('pointerup', { pointerId: 1, clientX: (moves.at(-1) || down).x, clientY: up.y, timeStamp: up.t });
}

test('Modify enters from the bar, from the menu and from ?modify=1', async () => {
  const page = await loadShell();
  assert.equal(page.root.dataset.intent, 'use');
  assert.deepEqual(page.locks, [], 'Use dispatches nothing: the bar was never held');

  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  assert.equal(page.root.dataset.intent, 'modify');
  assert.equal(page.recorded.prepares, 1, 'entering prepares one session');
  assert.deepEqual(page.locks, [true], 'Modify owns the bar');
  assert.equal(JSON.stringify(page.recorded.layout.at(-1)), JSON.stringify({ intent: 'modify', surface: 'artifact', pen: 'off' }));
  assert.equal(page.active(), page.byId('modify-pen-toggle'), 'focus lands on the pen, the first thing Modify is for');

  const query = await loadShell({ search: '?modify=1' });
  assert.equal(query.root.dataset.intent, 'modify', 'the query enters on load');
  assert.equal(query.harness.window.location.search, '?modify=1', 'a page without a history keeps its URL');

  const repeat = await loadShell({ search: '?foo=1' });
  assert.equal(repeat.root.dataset.intent, 'use', 'only ?modify=1 enters');
});

test('Done and Escape leave Modify and give focus back to the trigger', async () => {
  const page = await loadShell();
  const trigger = page.root.querySelectorAll('[data-modify-enter]')[0];
  await trigger.fire('click');
  await page.byId('modify-done').fire('click');
  assert.equal(page.root.dataset.intent, 'use');
  assert.deepEqual(page.locks, [true, false], 'the bar takes over again');
  assert.equal(JSON.stringify(page.recorded.layout.at(-1)), JSON.stringify({ intent: 'use', surface: 'artifact', pen: 'off' }));

  await trigger.fire('click');
  page.press('Escape');
  assert.equal(page.root.dataset.intent, 'use', 'Escape is the mode\'s second way out');
});

test('Escape in the field keeps the words and blurs it; an empty field leaves Modify', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  const request = page.byId('modify-request');
  request.focus();
  request.value = 'Rename the heading';

  page.press('Escape', { target: request });
  assert.equal(request.blurred, true, 'the keyboard goes and the words stay');
  assert.equal(page.root.dataset.intent, 'modify');

  request.value = '';
  page.press('Escape', { target: request });
  assert.equal(page.root.dataset.intent, 'use', 'nothing to keep, so Escape is the way out');
});

test('the queue row is told where the top of the bar and its floating lines are', async () => {
  const page = await loadShell();
  let barHeight = 56;
  let aboveHeight = 0;
  page.byId('pip').getBoundingClientRect = () => ({ height: barHeight, width: 300, top: 0, left: 0, right: 300, bottom: barHeight });
  page.byId('modify-draft').getBoundingClientRect = () => ({ height: aboveHeight, width: 300, top: 0, left: 0, right: 300, bottom: aboveHeight });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  assert.equal(page.root.style.values['--modify-bar-height'], '56px', 'measured, not guessed');
  assert.equal(page.root.style.values['--modify-above-height'], undefined, 'nothing floats over the bar yet');

  barHeight = 104;
  aboveHeight = 30;              // a status line appeared over the bar
  page.byId('modify-request').value = 'a longer change that makes the field grow';
  page.byId('modify-request').fire('input');
  assert.equal(page.root.style.values['--modify-bar-height'], '104px', 'typing re-measures, so the row rises with the field');
  assert.equal(page.root.style.values['--modify-above-height'], '38px',
    'and the queue card clears the line over the bar, with a gap');
});

test('the field is pointed at on a fine pointer and left alone on touch', async () => {
  const touch = await loadShell({ finePointer: false });
  await touch.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  touch.shell.openComposer();
  assert.notEqual(touch.active(), touch.byId('modify-request'),
    'focusing the field on touch would raise the keyboard over the mark');

  const mouse = await loadShell({ finePointer: true });
  await mouse.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  mouse.shell.openComposer();
  assert.equal(mouse.active(), mouse.byId('modify-request'), 'a mouse has no keyboard to raise');
});

test('the whole bar lifts by the keyboard while the field has focus', async () => {
  const page = await loadShell({ height: 700 });
  const request = page.byId('modify-request');
  page.harness.window.visualViewport = { height: 400, offsetTop: 0 };
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');

  request.dataset.focused = 'yes';
  request.focus();
  request.fire('focus');
  assert.equal(page.root.style.values['--modify-keyboard'], '300px');
  assert.equal(page.root.style.values['--modify-keyboard-lift'], '300px', 'the pill moves up with the keyboard');

  request.blur();
  request.fire('blur');
  assert.equal(page.root.style.values['--modify-keyboard-lift'], '0px', 'a bar with no keyboard under it stays put');
});

test('the pen is a toggle that starts off and arms capture only in Modify', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  assert.equal(page.root.dataset.pen, 'off');
  assert.equal(page.byId('modify-pen-toggle').getAttribute('aria-pressed'), 'false');
  assert.equal(page.recorded.enabled.at(-1), false, 'a tap must stay a tap');

  await page.byId('modify-pen-toggle').fire('click');
  assert.equal(page.root.dataset.pen, 'on');
  assert.equal(page.byId('modify-pen-toggle').getAttribute('aria-pressed'), 'true');
  assert.equal(page.recorded.enabled.at(-1), true);

  await page.byId('modify-pen-toggle').fire('click');
  assert.equal(page.recorded.enabled.at(-1), false);
});

test('a tap on the grabber opens the conversation, and closing returns to the artifact', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-grabber').fire('click');
  assert.equal(page.root.dataset.surface, 'conversation');
  assert.equal(page.byId('modify-grabber').getAttribute('aria-expanded'), 'true');
  assert.equal(page.recorded.visible.at(-1), false, 'marks are not visible over the transcript');

  await page.byId('modify-conversation-close').fire('click');
  assert.equal(page.root.dataset.surface, 'artifact');
  assert.equal(page.byId('modify-grabber').getAttribute('aria-expanded'), 'false');
  assert.equal(page.active(), page.byId('modify-grabber'), 'focus comes back to the handle');
});

test('a pull past 96px opens the conversation, with the frame never moved', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  const grabber = page.byId('modify-grabber');
  const stage = page.byId('modify-stage');
  const children = stage.children;
  const frame = page.frame;

  pull(grabber, { down: { y: 700, t: 1000 }, moves: [{ x: 20, y: 680, t: 1030 }, { x: 20, y: 560, t: 1100 }], up: { y: 560, t: 1140 } });

  assert.equal(page.root.dataset.surface, 'conversation');
  assert.equal(stage.children, children, 'the stage is never rebuilt');
  assert.equal(stage.children[0], frame, 'nor the frame re-parented');
  assert.equal(frame.src, 'https://render.example/a/one?t=abc', 'nor reloaded');
  assert.equal(grabber.captured, null, 'the pointer is released');
});

test('an under-threshold pull springs back and leaves the artifact', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  const grabber = page.byId('modify-grabber');
  pull(grabber, { down: { y: 700, t: 1000 }, moves: [{ x: 20, y: 660, t: 1100 }], up: { y: 660, t: 1600 } });
  assert.equal(page.root.dataset.surface, 'artifact', 'a slow 40px pull is not enough');
  assert.equal(page.byId('modify-stage').style.transform, '', 'the stage springs back to where it was');
});

test('a fast flick of 36px is enough', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  const grabber = page.byId('modify-grabber');
  pull(grabber, {
    down: { y: 700, t: 1000 },
    moves: [{ x: 20, y: 680, t: 1005 }, { x: 20, y: 660, t: 1010 }],
    up: { y: 660, t: 1015 }
  });
  assert.equal(page.root.dataset.surface, 'conversation');
});

test('a sideways press is not a pull and does not take the artifact', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  const grabber = page.byId('modify-grabber');
  pull(grabber, {
    down: { y: 700, t: 1000 },
    moves: [{ x: 90, y: 690, t: 1010 }, { x: 90, y: 520, t: 1060 }],
    up: { y: 520, t: 1100 }
  });
  assert.equal(page.root.dataset.surface, 'artifact', 'lateral travel cancels the gesture');
  assert.equal(page.byId('modify-stage').style.transform, '', 'and the stage never left its place');

  // A downward drag is scrolling, not the conversation.
  pull(grabber, {
    down: { y: 500, t: 2000 },
    moves: [{ x: 20, y: 540, t: 2010 }, { x: 20, y: 700, t: 2060 }],
    up: { y: 700, t: 2100 }
  });
  assert.equal(page.root.dataset.surface, 'artifact');
});

test('a drag is not also a click: the synthetic click after a pull is swallowed', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  const grabber = page.byId('modify-grabber');
  let prevented = false;
  pull(grabber, { down: { y: 700, t: 1000 }, moves: [{ x: 20, y: 660, t: 1100 }], up: { y: 660, t: 1600 } });
  assert.equal(page.root.dataset.surface, 'artifact', 'under threshold');
  grabber.fire('click', { preventDefault() { prevented = true; } });
  assert.equal(prevented, true, 'the click that follows a drag does nothing');
});

test('a pending question forces the conversation, and the agent\'s surface closes itself', async () => {
  const page = await loadShell();
  assert.equal(page.root.dataset.intent, 'use');
  page.shell.setRun({ phase: 'working' });
  assert.equal(page.root.dataset.run, 'working');
  page.shell.setRun({ phase: 'asking', pending: ['q1'] });
  assert.equal(page.root.dataset.run, 'asking');
  assert.equal(page.root.dataset.surface, 'conversation', 'the question opens the surface it is in');
  assert.equal(page.root.dataset.intent, 'use', 'without changing the intent the person chose');
  assert.equal(page.active(), page.byId('modify-conversation-heading'), 'and the question area takes focus');

  page.shell.setRun({ phase: 'idle' });
  assert.equal(page.root.dataset.surface, 'artifact', 'the answer returns to the artifact');
  assert.equal(page.recorded.run.at(-1).phase, 'idle', 'C and E see the run D reported');
});

test('a forced question takes focus from, and gives it back to, the host control', async () => {
  const page = await loadShell();
  const trigger = page.root.querySelectorAll('[data-modify-enter]')[0];
  trigger.focus();

  page.shell.setRun({ phase: 'asking' });
  assert.equal(page.root.dataset.surface, 'conversation');
  page.shell.setRun({ phase: 'idle' });

  assert.equal(page.active(), trigger, 'the person is put back where they were');
});

test('a conversation the person opened survives the run settling', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  page.shell.setRun({ phase: 'asking' });
  page.shell.setRun({ phase: 'idle' });
  assert.equal(page.root.dataset.surface, 'conversation', 'theirs to keep');
});

test('Escape during Asking preserves the question', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  page.shell.setRun({ phase: 'asking' });
  page.press('Escape');
  assert.equal(page.root.dataset.surface, 'conversation');
  assert.equal(page.root.dataset.intent, 'modify');
});

test('questionReady focuses the question once the form has mounted', async () => {
  const page = await loadShell();
  page.shell.setRun({ phase: 'asking' });
  const heading = page.byId('question-heading');
  page.shell.questionReady({ focusTarget: heading });
  assert.equal(page.active(), heading);
  assert.equal(heading.getAttribute('tabindex'), '-1',
    'a legend is a caption, and a caption has to be made focusable to take focus');
});

test('a question heading found by selector is made focusable before it is focused', async () => {
  const page = await loadShell();
  page.shell.setRun({ phase: 'asking' });
  // This is what D passes: a legend inside the question card, by selector.
  const legend = page.byId('question-legend');
  legend.tagName = 'LEGEND';
  const query = page.root.querySelector;
  page.root.querySelector = selector => selector === '#agent-question-q1 legend' ? legend : query(selector);
  const byId = page.harness.document.getElementById;
  page.harness.document.getElementById = id => id.includes(' ') ? null : byId(id);

  page.shell.questionReady({ focusTarget: '#agent-question-q1 legend' });

  assert.equal(page.active(), legend, 'the question\'s own heading takes focus');
  assert.equal(legend.getAttribute('tabindex'), '-1');
});

test('opening the conversation at a turn scrolls it into view', async () => {
  const page = await loadShell();
  const bubble = page.byId('modify-message-4');
  // The turn's bubble is in the page's own transcript, which the shell finds
  // through the document rather than through its root.
  const byId = page.harness.document.getElementById;
  page.harness.document.getElementById = id => id === 'modify-message-4' ? bubble : byId(id);

  page.shell.openConversation({ anchor: 'modify-message-4' });

  assert.equal(page.root.dataset.surface, 'conversation');
  assert.equal(bubble.scrolledTo, 'start', 'the conversation opens at the change it is about');
});

test('a manual open without an anchor scrolls nothing and focuses the heading', async () => {
  const page = await loadShell();
  const bubble = page.byId('modify-message-4');
  page.shell.openConversation();
  assert.equal(bubble.scrolledTo, undefined);
  assert.equal(page.active(), page.byId('modify-conversation-heading'));
});

test('the frame keeps its node, parent and src through every surface', async () => {
  const page = await loadShell({ width: 1280, height: 800 });
  const stage = page.byId('modify-stage');
  const children = stage.children;
  const frame = page.frame;
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  assert.match(page.byId('modify-stage').style.transform, /scale\(0\.9\d+\)/, 'a wide window backs the artifact off into a bench of light');
  await page.byId('modify-conversation-open').fire('click');
  await page.byId('modify-shelf-return').fire('click');
  await page.byId('modify-done').fire('click');
  assert.equal(stage.children, children);
  assert.equal(stage.children[0], frame);
  assert.equal(frame.src, 'https://render.example/a/one?t=abc');
});

test('a phone draws the conversation as PiP and makes the thumbnail inert', async () => {
  const page = await loadShell({ width: 390, height: 700 });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const stage = page.byId('modify-stage');
  assert.match(stage.style.transform, /^translate\([\d.]+px, [\d.]+px\) scale\(0\.\d+\)$/);
  assert.equal(stage.getAttribute('inert'), '', 'a picture of the artifact is not interactive');
  assert.equal(stage.classList.contains('modify-thumbnail'), true);

  await page.shell.closeConversation();
  assert.equal(stage.getAttribute('inert'), null);
  assert.equal(stage.classList.contains('modify-thumbnail'), false);
});

test('a wide window docks the conversation and leaves the artifact interactive', async () => {
  const page = await loadShell({ width: 1280, height: 800 });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const stage = page.byId('modify-stage');
  assert.equal(stage.getAttribute('inert'), null, 'the dock leaves the tool usable');
  assert.equal(stage.style.transform, '', 'reflowed beside the dock at full size, never scaled into a letterbox');
});

test('the shell connects before its services and picks them up when they arrive', async () => {
  // This is the controller's order: the four modules need a callback that points
  // back at the shell, so the shell exists first and modify-services.js wires
  // them afterwards.
  const page = await loadShell({}, { attachLater: true });
  assert.equal(page.recorded.layout.length, 1, 'the layout is applied when they arrive');
  assert.equal(JSON.stringify(page.recorded.layout.at(-1)), JSON.stringify({ intent: 'use', surface: 'artifact', pen: 'off' }));
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  assert.equal(page.recorded.prepares, 1, 'and prepare is called through the attached module');
});

test('?modify=1 prepares its one session when the modules attach', async () => {
  // The query enters before any module exists, so entering could not prepare: it
  // happens when they arrive rather than on the first mark.
  const page = await loadShell({ search: '?modify=1' }, { attachLater: true });
  assert.equal(page.root.dataset.intent, 'modify');
  assert.equal(page.recorded.prepares, 1, 'the entry the query asked for is prepared, once');
});

test('the shell forwards mark snapshots to the composer as the layout changes', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  const last = page.recorded.marks.at(-1);
  assert.equal(last.marks.length, 2, 'the composer sees B\'s state');
  page.shell.setMarks({ generation: 2, versionSeq: 4, resolving: false, marks: [] });
  assert.deepEqual(page.recorded.marks.at(-1), { generation: 2, versionSeq: 4, resolving: false, marks: [] });
});

test('disposing removes every listener and releases the bar', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  const grabber = page.byId('modify-grabber');
  assert.ok(grabber.listenerCount('pointerdown') > 0);
  assert.ok((page.documentListeners.keydown || []).length > 0);

  page.shell.dispose();
  assert.equal(grabber.listenerCount('pointerdown'), 0);
  assert.equal((page.documentListeners.keydown || []).length, 0);
  assert.equal(page.locks.at(-1), false, 'the bar is handed back');
  assert.equal(page.root.dataset.intent, undefined);
});
