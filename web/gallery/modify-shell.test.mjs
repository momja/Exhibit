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
const SERVICES_JS = path.join(path.dirname(fileURLToPath(import.meta.url)), 'modify-services.js');

// The page's elements, built on demand. Only the ids and the four methods the
// shell actually uses are modelled: querySelector by id, classList, dataset,
// attributes, listeners and the shape of a rect.
function buildPage({ width = 390, height = 700, search = '', finePointer = false, storage = {}, observers = null, timers = null, frames = null, mutations = null, colours = null, motion = { matches: false } } = {}) {
  storage ??= null;
  const elements = new Map();
  const documentListeners = {};
  const recorded = { sent: [], enabled: [], visible: [], layout: [], marks: [], run: [], prepares: 0, removed: [], cleared: 0 };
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
      // A test that cares where something is gives it a rect of its own.
      rect: null,
      getBoundingClientRect: () => el.rect || ({ left: width - 192, top: 8, width: 192, height: 144, right: width - 8, bottom: 152 }),
      addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
      removeEventListener(type, fn) { listeners[type] = (listeners[type] || []).filter((other) => other !== fn); },
      fire(type, event = {}) {
        for (const fn of listeners[type] || []) fn({ type, preventDefault() {}, stopPropagation() {}, ...event });
      },
      dispatchEvent(event) { el.fire(event.type, event); },
      listenerCount(type) { return (listeners[type] || []).length; },
      setAttribute(name, value) { attrs[name] = String(value); },
      removeAttribute(name) { delete attrs[name]; },
      getAttribute(name) { return attrs[name] ?? null; },
      setPointerCapture(pointerId) { el.captured = pointerId; },
      releasePointerCapture() { el.captured = null; },
      contains(other) { return other === el; },
      querySelector(selector) {
        // No canvases (no light) unless a test is watching the light's frames.
        if (selector.startsWith('.')) return frames && selector.startsWith('.modify-glow-') ? fakeCanvas() : null;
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

  // A canvas whose 2D context accepts every drawing call and draws nothing.
  function fakeCanvas() {
    const context = new Proxy({}, {
      get: (target, name) => name in target ? target[name]
        : name === 'createConicGradient' ? () => ({ addColorStop: (at, colour) => colours?.push(colour) }) : () => {},
      set: (target, name, value) => { target[name] = value; return true; }
    });
    return { width: 0, height: 0, getContext: () => context };
  }

  const page = { byId: (id) => elements.get(id) || element(id) };
  const order = ['modify-stage', 'modify-conversation', 'modify-conversation-heading',
    'modify-conversation-open', 'modify-conversation-close', 'modify-float', 'modify-grabber',
    'modify-done', 'modify-pen-toggle', 'modify-compose', 'modify-request', 'modify-send'];
  for (const id of order) page.byId(id);
  // The conversation's header and reply row bound where the picture may float.
  page.byId('modify-conversation-head').rect = { left: 0, top: 0, width, height: 56, right: width, bottom: 56 };
  page.byId('modify-conversation-foot').rect = { left: 0, top: height - 80, width, height: 80, right: width, bottom: height };
  page.byId('modify-float').dataset = { labelOpen: 'Back to Tea timer', labelTucked: 'Show Tea timer' };

  const frame = { id: 'artifact-frame', src: 'https://render.example/a/one?t=abc', contentWindow: {} };
  page.byId('modify-stage').children.push(frame);

  const root = {
    dataset: {},
    classList: {
      set: new Set(),
      add(...names) { names.forEach((name) => this.set.add(name)); },
      remove(...names) { names.forEach((name) => this.set.delete(name)); },
      contains(name) { return this.set.has(name); },
      toggle(name, on) { if (on === undefined ? !this.set.has(name) : on) this.add(name); else this.remove(name); }
    },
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
  const stored = new Map(Object.entries(storage || {}));
  // The page's clock, which a test can move past the click guard after a drag.
  const clock = { offset: 0 };
  class PageDate extends Date {
    static now() { return Date.now() + clock.offset; }
  }
  // When a test asks, ResizeObserver is a recorder it can fire by hand.
  const ResizeObserver = observers ? class {
    constructor(callback) { this.callback = callback; this.targets = []; observers.push(this); }
    observe(target) { this.targets.push(target); }
    disconnect() { this.targets = []; }
  } : undefined;
  // When a test asks, timers wait in a list for it to run them, in order.
  const manualTimers = timers ? {
    setTimeout(callback, ms) { timers.push({ callback, ms, cleared: false }); return timers.length; },
    clearTimeout(id) { if (timers[id - 1]) timers[id - 1].cleared = true; }
  } : {};
  const harness = loadPageScript([], {
    ...manualTimers,
    ...(ResizeObserver ? { ResizeObserver } : {}),
    ...(mutations ? { MutationObserver: class {
      constructor(callback) { this.callback = callback; mutations.push(this); }
      observe(target, options) { this.target = target; this.options = options; }
      disconnect() {}
    } } : {}),
    Date: PageDate,
    Event: class { constructor(type) { this.type = type; } },
    localStorage: storage === null
      ? { getItem() { throw new Error('denied'); }, setItem() { throw new Error('denied'); } }
      : {
          getItem: (key) => (stored.has(key) ? stored.get(key) : null),
          setItem: (key, value) => { stored.set(key, String(value)); }
        },
    innerWidth: width,
    innerHeight: height,
    // A test can change the pointer and reduced-motion answers.
    matchMedia: (query) => query.includes('reduced-motion') ? motion
      : { matches: query.includes('pointer: fine') ? finePointer : false },
    // A test watching the light gets the frames it asks for, to run by hand.
    requestAnimationFrame: frames ? (callback) => frames.push({ callback, cancelled: false }) : () => 1,
    cancelAnimationFrame: frames ? (id) => { if (frames[id - 1]) frames[id - 1].cancelled = true; } : () => {},
    visualViewport: null,
    addEventListener(type, fn) { (windowListeners[type] ||= []).push(fn); },
    removeEventListener(type, fn) { windowListeners[type] = (windowListeners[type] || []).filter((other) => other !== fn); }
  });
  // The page's own location, which the entry query reads.
  harness.window.location.search = search;
  harness.window.location.pathname = '/artifacts/abc123';
  // A recording document: the shell dispatches the bar lock on it and listens
  // for keys and visibility there.
  harness.document.getElementById = page.byId;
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
    sendDraft: async () => {
      const text = page.byId('modify-request').value;
      recorded.sent.push(text);
      page.byId('modify-request').value = '';
      return { kind: 'accepted' };
    },
    setLayout(layout) { recorded.layout.push(layout); },
    setMarks(snapshot) { recorded.marks.push(snapshot); },
    setRun(run) { recorded.run.push(run); }
  };
  const session = { prepare() { recorded.prepares += 1; }, submit: () => Promise.resolve({ kind: 'accepted' }) };
  const outcome = { setRun() {} };

  page.root = root;
  page.stored = stored;
  page.advance = (ms) => { clock.offset += ms; };
  page.frame = frame;
  page.harness = harness;
  page.documentListeners = documentListeners;
  page.windowListeners = windowListeners;
  page.recorded = recorded;
  page.services = { marks, composer, session, outcome };
  page.active = () => activeElement;
  page.barLocks = () => (page.locks || []);
  page.locks = [];
  documentListeners['jigsmith:modify-bar-lock'] ||= [];
  documentListeners['jigsmith:modify-bar-lock'].push((event) => page.locks.push(event.detail.locked));
  page.press = (key, init = {}) => {
    for (const fn of documentListeners.keydown || []) fn({ key, preventDefault() {}, defaultPrevented: false, ...init });
  };
  return page;
}

async function loadShell(options = {}, { attachLater = false } = {}) {
  const page = buildPage(options);
  const module = await page.harness.loadModule(SHELL_JS);
  page.module = module;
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

test('Modify enters from the bar and from the menu', async () => {
  const page = await loadShell();
  assert.equal(page.root.dataset.intent, 'use');
  assert.deepEqual(page.locks, [], 'Use dispatches nothing: the bar was never held');

  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  assert.equal(page.root.dataset.intent, 'modify');
  assert.equal(page.recorded.prepares, 1, 'entering prepares one session');
  assert.deepEqual(page.locks, [true], 'Modify owns the bar');
  assert.equal(JSON.stringify(page.recorded.layout.at(-1)), JSON.stringify({ intent: 'modify', surface: 'artifact', pen: 'off' }));
  assert.equal(page.active(), page.byId('modify-pen-toggle'), 'focus lands on the pen, the first thing Modify is for');

  await page.byId('modify-done').fire('click');
  await page.root.querySelectorAll('[data-modify-enter]')[1].fire('click');
  assert.equal(page.root.dataset.intent, 'modify', 'the menu entry is the same entry');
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

test('a tap on the grabber opens the conversation, and the picture returns to the artifact', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-grabber').fire('click');
  assert.equal(page.root.dataset.surface, 'conversation');
  assert.equal(page.byId('modify-grabber').getAttribute('aria-expanded'), 'true');
  assert.equal(page.recorded.visible.at(-1), false, 'marks are not visible over the transcript');

  await page.byId('modify-float').fire('click');
  assert.equal(page.root.dataset.surface, 'artifact');
  assert.equal(page.byId('modify-grabber').getAttribute('aria-expanded'), 'false');
  assert.equal(page.active(), page.byId('modify-grabber'), 'focus comes back to the handle');
});

test("the conversation's X leaves Modify altogether, like Done", async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-grabber').fire('click');
  assert.equal(page.root.dataset.surface, 'conversation');
  await page.byId('modify-conversation-close').fire('click');
  assert.equal(page.root.dataset.surface, 'artifact');
  assert.equal(page.root.dataset.intent, 'use');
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
  const modifying = page.byId('modify-stage').style.transform;
  pull(grabber, { down: { y: 700, t: 1000 }, moves: [{ x: 20, y: 660, t: 1100 }], up: { y: 660, t: 1600 } });
  assert.equal(page.root.dataset.surface, 'artifact', 'a slow 40px pull is not enough');
  assert.equal(page.byId('modify-stage').style.transform, modifying, 'the stage springs back to where it was');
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
  const modifying = page.byId('modify-stage').style.transform;
  pull(grabber, {
    down: { y: 700, t: 1000 },
    moves: [{ x: 90, y: 690, t: 1010 }, { x: 90, y: 520, t: 1060 }],
    up: { y: 520, t: 1100 }
  });
  assert.equal(page.root.dataset.surface, 'artifact', 'lateral travel cancels the gesture');
  assert.equal(page.byId('modify-stage').style.transform, modifying, 'and the stage never left its place');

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
  await page.byId('modify-float').fire('click');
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

// The scale and position a stage transform draws: {x, y, scale}.
function drawn(stage) {
  const match = /translate\(([-\d.]+)px, ([-\d.]+)px\) scale\(([\d.]+)\)/.exec(stage.style.transform);
  return match ? { x: Number(match[1]), y: Number(match[2]), scale: Number(match[3]) } : null;
}

// A press on the floating picture, in the order a finger delivers it.
function drag(handle, { from, to, t0 = 1000, dt = 200 }) {
  handle.fire('pointerdown', { pointerId: 7, button: 0, clientX: from.x, clientY: from.y, timeStamp: t0 });
  const steps = 6;
  for (let i = 1; i <= steps; i += 1) {
    handle.fire('pointermove', {
      pointerId: 7,
      clientX: from.x + (to.x - from.x) * i / steps,
      clientY: from.y + (to.y - from.y) * i / steps,
      timeStamp: t0 + dt * i / steps
    });
  }
  handle.fire('pointerup', { pointerId: 7, clientX: to.x, clientY: to.y, timeStamp: t0 + dt + 100 });
}

test('a wide window floats the artifact beside the reading column, never over it', async () => {
  const page = await loadShell({ width: 1280, height: 800 });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const stage = page.byId('modify-stage');
  const box = drawn(stage);
  assert.equal(stage.getAttribute('inert'), '', 'the picture is a picture');
  const width = 1280 * box.scale;
  assert.ok(box.x >= (1280 + 640) / 2, 'the picture starts right of the 640px column, at ' + box.x);
  assert.ok(box.x + width <= 1280 - 16 + 0.5, 'and keeps its margin from the window edge');
  assert.ok(box.y >= 56 + 16, 'it floats below the header');
});

test('the handle is laid exactly over the picture and is the way back', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const handle = page.byId('modify-float');
  const box = drawn(page.byId('modify-stage'));
  assert.equal(handle.style.transform, `translate(${box.x}px, ${box.y}px)`);
  assert.equal(handle.getAttribute('aria-label'), 'Back to Tea timer');
  // Default corner: top right, below the header, inside the margin.
  assert.ok(box.y >= 56 + 12 - 0.5 && box.y <= 56 + 12 + 0.5, 'top corner, got ' + box.y);
  handle.fire('click');
  assert.equal(page.root.dataset.surface, 'artifact');
  assert.equal(handle.style.transform, '', 'the handle leaves with the picture');
});

test('a throw docks the picture in the corner it is carried toward, and is remembered', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const handle = page.byId('modify-float');
  const before = drawn(page.byId('modify-stage'));
  drag(handle, { from: { x: 320, y: 150 }, to: { x: 120, y: 560 } });
  const after = drawn(page.byId('modify-stage'));
  assert.ok(after.x < before.x && after.y > before.y, 'bottom left, from top right');
  assert.ok(Math.abs(after.x - 12) < 0.5, 'docked at the left margin, got ' + after.x);
  assert.equal(page.root.dataset.surface, 'conversation', 'a drag never returns to the artifact');
  let prevented = false;
  handle.fire('click', { preventDefault() { prevented = true; } });
  assert.equal(prevented, true, 'nor does the click a drag leaves behind');
  assert.equal(page.root.dataset.surface, 'conversation');
  assert.deepEqual(JSON.parse(page.stored.get('exhibit:modify-float')), { mode: 'corner', corner: 'bl' });

  // The next visit opens the picture where it was left.
  const again = await loadShell({ storage: Object.fromEntries(page.stored) });
  await again.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await again.byId('modify-conversation-open').fire('click');
  assert.deepEqual(drawn(again.byId('modify-stage')), after);
});

test('a release against a side tucks the picture away, and a tap brings it back', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const handle = page.byId('modify-float');
  const stage = page.byId('modify-stage');
  drag(handle, { from: { x: 320, y: 150 }, to: { x: 385, y: 300 } });
  const tucked = drawn(stage);
  assert.equal(tucked.x, 390 - 32, 'a sliver stays on screen');
  assert.equal(handle.dataset.tucked, 'right');
  assert.equal(handle.getAttribute('aria-label'), 'Show Tea timer');
  assert.equal(page.byId('modify-glow').classList.contains('modify-glow-tucked'), true);

  page.advance(450);                                             // past the drag's click guard
  handle.fire('click');
  assert.equal(page.root.dataset.surface, 'conversation', 'the tab brings the picture, not the artifact');
  assert.equal(handle.dataset.tucked, undefined);
  assert.ok(drawn(stage).x < tucked.x, 'back in a corner on its side');
});

test('the arrow keys move the picture between corners and tuck it away', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const handle = page.byId('modify-float');
  const stage = page.byId('modify-stage');
  const start = drawn(stage);
  handle.fire('keydown', { key: 'ArrowDown' });
  assert.ok(drawn(stage).y > start.y, 'down a corner');
  handle.fire('keydown', { key: 'ArrowLeft' });
  assert.ok(drawn(stage).x < start.x, 'across a corner');
  handle.fire('keydown', { key: 'ArrowLeft' });
  assert.equal(handle.dataset.tucked, 'left', 'past the side, tucked away');
  handle.fire('keydown', { key: 'ArrowRight' });
  assert.equal(handle.dataset.tucked, undefined, 'and back');
  assert.equal(page.root.dataset.surface, 'conversation');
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

test('entering to read or watch prepares nothing', async () => {
  // A conversation link, a live observation and a build handoff all enter
  // Modify without the bounded startup a write needs (Exh-xj41): none of them
  // asked for a session, and a passive route that starts one is the defect the
  // entry contract exists to prevent.
  const page = await loadShell();
  page.shell.enter({ prepare: false });
  assert.equal(page.root.dataset.intent, 'modify', 'the surface is Modify\'s');
  assert.equal(page.recorded.prepares, 0, 'nothing was prepared');

  page.shell.exit();
  page.shell.enter();
  assert.equal(page.recorded.prepares, 1, 'a bare entry still prepares its one session');
});

test('the URL entry is one decision, and a live id is only live once the server confirms it', async () => {
  const { parseModifyEntry } = (await loadShell()).module;
  const cases = [
    ['', {}, { kind: 'none' }],
    ['?foo=1', {}, { kind: 'none' }],
    ['?modify=1', {}, { kind: 'modify' }],
    ['?modify=1&build=1', {}, { kind: 'build' }],
    ['?build=1', {}, { kind: 'none' }, 'build alone enters nothing'],
    ['?conversation=sess-1', {}, { kind: 'conversation', sessionId: 'sess-1' }],
    ['?modify=1&conversation=sess-1', {}, { kind: 'conversation', sessionId: 'sess-1' }],
    ['?modify=1&live=sess-1', { liveSession: 'sess-1' }, { kind: 'live', sessionId: 'sess-1' }],
    // The server did not confirm it: an expired, settled or fabricated run is a
    // transcript of the same name, which is what a finished run leaves behind.
    ['?modify=1&live=sess-1', {}, { kind: 'conversation', sessionId: 'sess-1' }],
    ['?modify=1&live=sess-1', { liveSession: 'other' }, { kind: 'conversation', sessionId: 'sess-1' }],
    // A confirmed live link wins over a transcript, and `build` never overrides
    // what the link is about.
    ['?modify=1&live=l&conversation=c', { liveSession: 'l' }, { kind: 'live', sessionId: 'l' }],
    ['?modify=1&live=l&conversation=c&build=1', { liveSession: 'l' }, { kind: 'live', sessionId: 'l' }],
    ['?conversation=c&build=1', {}, { kind: 'conversation', sessionId: 'c' }],
    // A page's own conversation after a reload (Exh-f6ok): taken back only when
    // the server confirmed the process and said it is this page's address.
    ['?saved_session=s', { liveSession: 's', reloadSession: true }, { kind: 'reload', sessionId: 's' }],
    ['?saved_session=s', { liveSession: 's' }, { kind: 'conversation', sessionId: 's' }],
    ['?saved_session=s', {}, { kind: 'conversation', sessionId: 's' }, 'a gone process is read as its transcript'],
    ['?live=l&saved_session=s', { liveSession: 'l' }, { kind: 'live', sessionId: 'l' }],
    ['?conversation=c&saved_session=s', { liveSession: 's', reloadSession: true }, { kind: 'conversation', sessionId: 'c' }],
  ];
  for (const [search, options, expected, why] of cases) {
    // JSON rather than deepEqual: the entry object is built inside the page's
    // realm, whose Object prototype is not this file's.
    assert.equal(JSON.stringify(parseModifyEntry(search, options)), JSON.stringify(expected), why || search);
  }
});

test('the transient entry flags are dropped and the conversation stays bookmarkable', async () => {
  const { modifyEntryURL } = (await loadShell()).module;
  const at = (search, hash = '') => ({ pathname: '/artifacts/one', search, hash });
  assert.equal(modifyEntryURL(at('?modify=1'), {}), '/artifacts/one', 'a reload in Use stays in Use');
  assert.equal(modifyEntryURL(at('?modify=1&connection=one'), {}), '/artifacts/one', 'a linked account starts only one draft');
  assert.equal(modifyEntryURL(at('?modify=1&build=1'), {}), '/artifacts/one', 'a build sends once');
  assert.equal(modifyEntryURL(at('?modify=1&live=s'), {}), '/artifacts/one?live=s', 'a live link is bookmarkable');
  assert.equal(modifyEntryURL(at('?conversation=s'), {}), '/artifacts/one?conversation=s');
  assert.equal(modifyEntryURL(at('?conversation=s', '#turn-4'), {}), '/artifacts/one?conversation=s#turn-4',
    'the fragment is not the entry and survives it');
  assert.equal(modifyEntryURL(at('?saved_session=s'), { kind: 'reload', sessionId: 's' }), '/artifacts/one?saved_session=s',
    'a reloaded conversation keeps its address for the next reload');
  assert.equal(modifyEntryURL(at('?saved_session=s'), { kind: 'conversation', sessionId: 's' }), '/artifacts/one?conversation=s',
    'one whose process is gone is named as the transcript it now is');
});

// The entry dispatch: which module each address calls, in one place. The
// modules are stubs, because what is asserted here is the wiring — the shell,
// the history panel, the session and package A's build handoff are each
// somebody else's behaviour.
test('each entry address calls exactly the module that owns it', async () => {
  const harness = loadPageScript([], {
    innerWidth: 390, innerHeight: 700,
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    requestAnimationFrame: () => 1, cancelAnimationFrame: () => {}, visualViewport: null
  });
  const { enterModifyFromEntry } = await harness.loadModule(SERVICES_JS);

  function stubs(attached = { kind: 'attached' }) {
    const calls = { enter: [], open: [], transcript: [], attach: [], build: [] };
    return {
      calls,
      shell: {
        enter: options => calls.enter.push(options),
        openConversation: options => calls.open.push(options)
      },
      services: { composer: { id: 'composer' }, session: { attachExisting: (id, options) => {
        calls.attach.push(options?.reloaded ? id + ' (reloaded)' : id);
        return Promise.resolve(attached);
      } } },
      history: { showTranscript: id => calls.transcript.push(id) },
      build: brief => { calls.build.push(brief); return Promise.resolve(); }
    };
  }

  for (const test of [
    { entry: { kind: 'none' }, expect: s => assert.equal(s.calls.enter.length, 0, 'nothing to do on a plain load') },
    { entry: { kind: 'modify' }, expect: s => {
      assert.equal(s.calls.enter.length, 1, 'a bare entry enters Modify');
      assert.equal(s.calls.enter[0], undefined, 'with the shell\'s default: prepare');
      assert.equal(s.calls.transcript.length, 0);
    } },
    { entry: { kind: 'conversation', sessionId: 'sess-1' }, expect: s => {
      assert.equal(JSON.stringify(s.calls.enter), JSON.stringify([{ prepare: false }]), 'reading prepares nothing');
      assert.deepEqual(s.calls.transcript, ['sess-1']);
      assert.equal(s.calls.attach.length, 0, 'a conversation is never attached as a live run');
    } },
    { entry: { kind: 'live', sessionId: 'sess-2' }, expect: s => {
      assert.equal(JSON.stringify(s.calls.enter), JSON.stringify([{ prepare: false }]), 'watching prepares nothing');
      assert.deepEqual(s.calls.attach, ['sess-2']);
      assert.equal(JSON.stringify(s.calls.open), JSON.stringify([{ source: 'live' }]), 'a run that is there is what the surface shows');
    } },
    { entry: { kind: 'reload', sessionId: 'sess-3' }, expect: s => {
      assert.equal(JSON.stringify(s.calls.enter), JSON.stringify([{ prepare: false }]));
      assert.deepEqual(s.calls.attach, ['sess-3 (reloaded)'], 'a reload attaches as this page\'s own conversation');
      assert.equal(JSON.stringify(s.calls.open), JSON.stringify([{ source: 'live' }]));
    } },
    { entry: { kind: 'build' }, expect: s => {
      assert.equal(JSON.stringify(s.calls.enter), JSON.stringify([{ prepare: false }]), 'the brief\'s own send claims the session');
      assert.deepEqual(s.calls.build.map(brief => ({ ...brief, shell: brief.shell === s.shell, composer: brief.composer === s.services.composer })),
        [{ root: 'root', artifactId: 'art-1', shell: true, composer: true, build: true }]);
    } }
  ]) {
    const s = stubs();
    await enterModifyFromEntry({ root: 'root', artifactId: 'art-1', entry: test.entry, ...s });
    test.expect(s);
  }

  const linked = stubs();
  const focusTarget = {};
  const root = {
    querySelector: selector => ({ '#modify-connection': {}, '#modify-request': focusTarget })[selector]
  };
  linked.services.composer.restoreDraft = () => assert.fail('a connection must not replace the draft');
  await enterModifyFromEntry({ root, artifactId: 'art-1', entry: { kind: 'modify' }, ...linked });
  assert.equal(linked.calls.enter[0].prepare, false);
  assert.equal(linked.calls.enter[0].focusTarget, focusTarget);
  assert.deepEqual(linked.calls.open, [], 'the normal artifact stays in view');
  assert.deepEqual(linked.calls.build, [], 'linking must never auto-send a build');

  // A live link whose run is gone — settled, expired, or never there — reads
  // the transcript instead of starting anything.
  const fallback = stubs({ kind: 'missing' });
  await enterModifyFromEntry({ root: 'root', artifactId: 'art-1', entry: { kind: 'live', sessionId: 'gone' }, ...fallback });
  assert.deepEqual(fallback.calls.transcript, ['gone']);
  assert.equal(fallback.calls.open.length, 0, 'no surface is claimed for a run that is not there');
  assert.equal(JSON.stringify(fallback.calls.enter), JSON.stringify([{ prepare: false }]));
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

// The artifact is set back a little on every width while modifying, with its
// corners rounded at the size they are seen, so the light has a margin to sit
// in around it (review on device, Exh-64uv).
test('Modify sets the artifact back slightly, phone and desktop alike', async () => {
  for (const size of [{ width: 390, height: 844 }, { width: 1280, height: 800 }]) {
    const page = await loadShell(size);
    const stage = page.byId('modify-stage');
    assert.equal(stage.style.transform || '', '', 'Use is full size');
    await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
    const scale = Number(/scale\(([\d.]+)\)/.exec(stage.style.transform)?.[1]);
    assert.ok(scale > 0.9 && scale < 1, 'set back slightly at ' + size.width + 'px, got ' + scale);
    assert.match(stage.style.borderRadius, /px$/, 'with rounded corners');
  }
});

test('the light runs while it can be seen, and stops while the picture is tucked away', async () => {
  const frames = [];
  const page = await loadShell({ frames });
  const pending = () => frames.filter((entry) => !entry.cancelled && !entry.ran);
  const runFrame = (at) => { const entry = pending().at(-1); entry.ran = true; entry.callback(at); };
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  assert.equal(pending().length, 1, 'entering lights it');
  runFrame(16);
  runFrame(1000);
  runFrame(5000);
  assert.equal(pending().length, 1, 'it keeps running long after the entrance has settled');
  await page.byId('modify-conversation-open').fire('click');
  page.byId('modify-float').fire('keydown', { key: 'ArrowRight' });
  assert.equal(page.byId('modify-float').dataset.tucked, 'right');
  assert.equal(pending().length, 0, 'tucked away, nothing is drawn');
  page.byId('modify-float').fire('click');
  assert.equal(pending().length, 1, 'and it runs again once the picture is back');
});

test('a wide window gives focus back to the Conversation button it was opened from', async () => {
  const page = await loadShell({ width: 1280, height: 800 });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  await page.byId('modify-float').fire('click');
  assert.equal(page.active(), page.byId('modify-conversation-open'));
});

test('a question lifts a bottom-corner picture clear of it, and it goes back after', async () => {
  const page = await loadShell({ storage: { 'exhibit:modify-float': JSON.stringify({ mode: 'corner', corner: 'bl' }) } });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const stage = page.byId('modify-stage');
  const resting = drawn(stage);
  page.shell.setRun({ phase: 'asking', pending: true });
  const asking = drawn(stage);
  assert.ok(asking.y < resting.y, 'up to the top corner on its side');
  assert.equal(asking.x, resting.x);
  page.shell.setRun({ phase: 'working' });
  assert.deepEqual(drawn(stage), resting, 'and back where it was put');
  assert.deepEqual(JSON.parse(page.stored.get('exhibit:modify-float') || '{}'), { mode: 'corner', corner: 'bl' });
});

test('a mouse that leaves the picture before the slop still ends the press there', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const handle = page.byId('modify-float');
  handle.fire('pointerdown', { pointerId: 1, button: 0, clientX: 300, clientY: 150, timeStamp: 1000 });
  assert.equal(handle.captured, 1, 'captured from the press, so the release comes back here');
  // Had the release gone elsewhere, the next press must replace the stale one.
  handle.fire('pointerdown', { pointerId: 1, button: 0, clientX: 300, clientY: 150, timeStamp: 2000 });
  handle.fire('pointerup', { pointerId: 1, clientX: 300, clientY: 150, timeStamp: 2050 });
  handle.fire('keydown', { key: 'ArrowRight' });
  assert.equal(handle.dataset.tucked, 'right', 'nothing is left stuck mid-drag');
});

test('a pointercancel mid-drag puts the picture back and swallows the click after it', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const handle = page.byId('modify-float');
  const stage = page.byId('modify-stage');
  const resting = drawn(stage);
  handle.fire('pointerdown', { pointerId: 1, button: 0, clientX: 300, clientY: 150, timeStamp: 1000 });
  handle.fire('pointermove', { pointerId: 1, clientX: 200, clientY: 300, timeStamp: 1050 });
  assert.notDeepEqual(drawn(stage), resting, 'following the finger');
  handle.fire('pointercancel', { pointerId: 1 });
  assert.deepEqual(drawn(stage), resting, 'back where it was');
  assert.equal(page.root.classList?.contains?.('modify-float-dragging') ?? false, false);
  handle.fire('click');
  assert.equal(page.root.dataset.surface, 'conversation', 'the cancelled drag is not a tap');
});

test('a browser that refuses storage still floats the picture, top right', async () => {
  const page = await loadShell({ storage: null });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const handle = page.byId('modify-float');
  const top = drawn(page.byId('modify-stage'));
  assert.ok(top.x > 200 && Math.abs(top.y - 68) < 0.5);
  handle.fire('keydown', { key: 'ArrowDown' });
  assert.ok(drawn(page.byId('modify-stage')).y > top.y, 'and it still moves');
});

test('the arrow keys move the picture from where a question has lifted it', async () => {
  const page = await loadShell({ storage: { 'exhibit:modify-float': JSON.stringify({ mode: 'corner', corner: 'br' }) } });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  page.shell.setRun({ phase: 'asking', pending: true });
  const lifted = drawn(page.byId('modify-stage'));
  page.byId('modify-float').fire('keydown', { key: 'ArrowLeft' });
  assert.ok(drawn(page.byId('modify-stage')).x < lifted.x, 'from the corner it is drawn in');
});

test('while the conversation covers the notice, its buttons leave the tab order and its words do not', async () => {
  const page = await loadShell();
  const notice = page.byId('modify-notice');
  const actions = page.byId('modify-notice-actions');
  page.harness.document.querySelector = (selector) => (selector === '#modify-notice .modify-notice-actions' ? actions : null);
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  assert.equal(actions.getAttribute('inert'), '', 'the buttons nobody can see');
  assert.equal(notice.getAttribute('inert'), null, 'the live region keeps announcing');
  await page.shell.closeConversation();
  assert.equal(actions.getAttribute('inert'), null);
  await page.byId('modify-conversation-open').fire('click');
  page.shell.dispose();
  assert.equal(actions.getAttribute('inert'), null, 'and nothing is left inert on disconnect');
});

test('a growing conversation follows the end until the reader scrolls away', async () => {
  const observers = [];
  const page = await loadShell({ observers });
  const area = page.byId('modify-transcript');
  const live = page.byId('modify-current-conversation');
  Object.assign(area, { scrollTop: 0, clientHeight: 500, scrollHeight: 900 });
  live.clientHeight = 900;
  page.shell.openConversation({ source: 'live' });
  assert.equal(area.scrollTop, 400, 'open at the latest message');
  const observer = observers.find(item => item.targets.includes(live));
  area.scrollHeight += 100;
  observer.callback();
  assert.equal(area.scrollTop, 500, 'follow streamed text');
  area.scrollTop = 200;
  area.scrollHeight += 100;
  observer.callback();
  assert.equal(area.scrollTop, 200, 'leave earlier messages in place');
  // On a narrower screen the browser can anchor the same text below the
  // old end of the transcript. That is still a reader looking back.
  area.scrollTop = 750;
  area.scrollHeight = 1500;
  observer.callback();
  assert.equal(area.scrollTop, 750, 'keep the reading position after reflow');
  area.scrollTop = 1000;
  area.clientHeight -= 50;
  observer.callback();
  assert.equal(area.scrollTop, 1050, 'follow again when back at the bottom and the reply field grows');
  live.clientHeight = 0;
  area.scrollHeight = 2000;
  observer.callback();
  assert.equal(area.scrollTop, 1050, 'History owns the scroll position while the live view is hidden');
  page.shell.dispose();
  assert.deepEqual(observer.targets, []);
});

test('the picture follows the reply row when it grows', async () => {
  const observers = [];
  const page = await loadShell({ observers, storage: { 'exhibit:modify-float': JSON.stringify({ mode: 'corner', corner: 'br' }) } });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const stage = page.byId('modify-stage');
  const before = drawn(stage);
  const foot = page.byId('modify-conversation-foot');
  const bounds = observers.find((observer) => observer.targets.includes(foot));
  assert.ok(bounds, 'the reply row is watched');
  foot.rect = { left: 0, top: 700 - 140, width: 390, height: 140, right: 390, bottom: 700 };
  bounds.callback([]);
  assert.equal(drawn(stage).y, before.y - 60, 'up by exactly what the row grew');
});

test('under reduced motion the light is drawn still, and follows the setting', async () => {
  const frames = [];
  let changed;
  const motion = { matches: true, addEventListener(type, fn) { changed = fn; }, removeEventListener() {} };
  const page = await loadShell({ frames, motion });
  const running = () => frames.filter((entry) => !entry.cancelled).length;
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  assert.equal(running(), 0, 'nothing animates');
  assert.equal(page.byId('modify-glow').style.height, '700px', 'the light reaches the foot of the window');
  assert.equal(page.byId('modify-glow').classList.contains('modify-glow-settling'), false,
    'the light does not wait for a move that never happens');
  motion.matches = false;
  changed();
  assert.equal(running(), 1, 'motion allowed again: the light runs');
  await page.byId('modify-float').fire('click');
  motion.matches = true;
  changed();
  assert.equal(running(), 0, 'and stops at once');
  assert.equal(page.byId('modify-glow').classList.contains('modify-glow-settling'), false,
    'a move cut short still leaves the light showing');
});

test('under reduced motion the still light is drawn again when private mode changes', async () => {
  const mutations = [], colours = [];
  const page = await loadShell({ frames: [], mutations, colours, motion: { matches: true, addEventListener() {}, removeEventListener() {} } });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  colours.length = 0;
  page.root.dataset.private = 'true';
  mutations.find((each) => each.options.attributeFilter?.includes('data-private')).callback();
  assert.ok(colours.length > 0, 'nothing else would redraw it');
  assert.ok(colours.every((colour) => colour === 'rgba(112,84,224,1.000)'), 'in the private violet');
});

test('the light steps aside when a question lifts the picture', async () => {
  const page = await loadShell({ storage: { 'exhibit:modify-float': JSON.stringify({ mode: 'corner', corner: 'bl' }) } });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const glow = page.byId('modify-glow');
  glow.classList.remove('modify-glow-settling');
  page.shell.setRun({ phase: 'asking', pending: true });
  assert.equal(glow.classList.contains('modify-glow-settling'), true);
  glow.classList.remove('modify-glow-settling');
  page.shell.setRun({ phase: 'asking', pending: true });
  assert.equal(glow.classList.contains('modify-glow-settling'), false, 'a layout that moves nothing leaves the light alone');
});

test('Escape mid-drag cancels the drag and keeps the conversation', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const handle = page.byId('modify-float');
  const stage = page.byId('modify-stage');
  const resting = drawn(stage);
  handle.fire('pointerdown', { pointerId: 1, button: 0, clientX: 300, clientY: 150, timeStamp: 1000 });
  handle.fire('pointermove', { pointerId: 1, clientX: 200, clientY: 300, timeStamp: 1050 });
  page.press('Escape', { target: handle });
  assert.equal(page.root.dataset.surface, 'conversation');
  assert.deepEqual(drawn(stage), resting);
  handle.fire('pointermove', { pointerId: 1, clientX: 100, clientY: 400, timeStamp: 1100 });
  assert.deepEqual(drawn(stage), resting, 'later moves of that press draw nothing');
});

test('a conversation that closes mid-drag takes the drag with it', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const handle = page.byId('modify-float');
  const stage = page.byId('modify-stage');
  handle.fire('pointerdown', { pointerId: 1, button: 0, clientX: 300, clientY: 150, timeStamp: 1000 });
  handle.fire('pointermove', { pointerId: 1, clientX: 200, clientY: 300, timeStamp: 1050 });
  await page.shell.closeConversation();
  const modifying = stage.style.transform;
  handle.fire('pointermove', { pointerId: 1, clientX: 100, clientY: 400, timeStamp: 1100 });
  handle.fire('pointerup', { pointerId: 1, clientX: 100, clientY: 400, timeStamp: 1150 });
  assert.equal(stage.style.transform, modifying, 'the artifact stays where Modify puts it');
  assert.equal(stage.getAttribute('inert'), null);
});

test('a forced question on a wide window gives focus back to the Conversation button', async () => {
  const page = await loadShell({ width: 1280, height: 800 });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  page.byId('modify-pen-toggle').blur();          // nothing focused when it arrives
  page.shell.setRun({ phase: 'asking', pending: true });
  page.byId('modify-conversation-heading').blur();
  page.shell.setRun({ phase: 'working' });
  assert.equal(page.root.dataset.surface, 'artifact');
  assert.equal(page.active(), page.byId('modify-conversation-open'), 'not the grabber a wide window hides');
});

test('an automatically sent build brief clears from the open conversation reply', async () => {
  const page = buildPage();
  const briefStorage = new Map();
  page.harness.context.sessionStorage = {
    getItem: key => briefStorage.get(key),
    setItem: (key, value) => briefStorage.set(key, value),
    removeItem: key => briefStorage.delete(key)
  };
  const { connectModifyComposer } = await page.harness.loadModule(path.join(path.dirname(SHELL_JS), 'modify-composer.js'));
  const { connectModifyShell } = await page.harness.loadModule(SHELL_JS);
  const { storeBuildBrief, startModifyBuild } = await page.harness.loadModule(path.join(path.dirname(SHELL_JS), 'modify-build.js'));
  const reply = page.byId('modify-reply-text');
  const request = page.byId('modify-request');
  request.value = '';
  const sent = [];
  let replyDuringAdmission;
  const composer = connectModifyComposer({
    root: page.root,
    marks: { getState: () => null },
    submit(draft) {
      sent.push(draft.text);
      replyDuringAdmission = reply.value;
      return { kind: 'accepted' };
    }
  });
  const shell = connectModifyShell({ root: page.root, services: { ...page.services, composer } });
  shell.enter({ prepare: false });
  storeBuildBrief({ artifactId: 'abc123', title: 'Session timer', description: 'A timer for work and breaks.' });
  assert.equal(await startModifyBuild({ root: page.root, artifactId: 'abc123', shell, composer }), true);

  assert.deepEqual(sent, ['Build this artifact, replacing the placeholder page.\n\nTitle: Session timer\n\nA timer for work and breaks.']);
  assert.equal(replyDuringAdmission, sent[0], 'the reply holds the brief while admission is pending');
  assert.equal(request.value, '');
  assert.equal(reply.value, '', 'the conversation reply clears with the canonical draft');
});

test('the reply is the artifact\'s draft, sent with its marks, and steps aside for a question', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  const request = page.byId('modify-request');
  const reply = page.byId('modify-reply-text');
  request.value = 'Make the start button green';
  await page.byId('modify-conversation-open').fire('click');
  assert.equal(reply.value, 'Make the start button green', 'the same change, carried over');
  assert.equal(reply.getAttribute('placeholder'), 'Describe the change…');
  assert.equal(page.byId('modify-draft-carry').hidden, false);
  assert.equal(page.byId('modify-draft-carry-text').textContent, '2 marks on the artifact go with this change.');

  reply.value = 'Make the start button dark green';
  reply.fire('input');
  assert.equal(request.value, 'Make the start button dark green', 'and carried back');

  page.shell.setRun({ phase: 'asking', pending: true });
  assert.equal(reply.value, '', 'a question gets an empty field of its own');
  assert.equal(reply.getAttribute('placeholder'), 'Type your answer…');
  reply.value = 'Later';
  reply.fire('input');
  assert.equal(request.value, 'Make the start button dark green', 'an answer is not the draft');
  page.shell.setRun({ phase: 'working' });
  assert.equal(reply.value, 'Make the start button dark green', 'and the draft comes back after');

  let stopped = false;
  page.byId('modify-reply').fire('submit', { stopImmediatePropagation() { stopped = true; } });
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(stopped, true, 'the session\'s own reply path never sees it');
  assert.deepEqual(page.recorded.sent, ['Make the start button dark green'], 'sent the way the artifact sends, with its marks');
  assert.equal(reply.value, '', 'and both fields are clear');

  page.byId('messages').children.push({});
  page.shell.setRun({ phase: 'idle' });
  assert.equal(reply.getAttribute('placeholder'), 'Reply…');
  await page.byId('modify-draft-carry-return').fire('click');
  assert.equal(page.root.dataset.surface, 'artifact');
  assert.equal(page.active(), page.byId('modify-pen-toggle'), 'Review marks goes to the pen');
});

test('a question answered in the reply goes to the session, not the composer', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  page.shell.setRun({ phase: 'asking', pending: true });
  let stopped = false;
  page.byId('modify-reply').fire('submit', { stopImmediatePropagation() { stopped = true; } });
  assert.equal(stopped, false);
  assert.deepEqual(page.recorded.sent, []);
});

// A transcript whose only content is one control at `rect`, measured where a
// browser would draw it.
function transcriptWith(page, rect) {
  const transcript = page.byId('modify-transcript');
  transcript.rect = { left: 0, top: 56, width: 390, height: 564, right: 390, bottom: 620 };
  transcript.scrollTop = 0;
  const content = { nodeType: 1, matches: () => true, getBoundingClientRect: () => content.rect, rect };
  // A walker over the one node, asking the filter as a browser's would.
  page.harness.document.createTreeWalker = (_root, _show, filter) => {
    let done = false;
    return { nextNode() {
      if (done) return null;
      done = true;
      return filter.acceptNode(content) === 1 ? content : null;
    } };
  };
  page.harness.document.createRange = () => ({});
  return { transcript, content };
}

test('the picture steps aside for words under it, and comes back when its corner is clear', async () => {
  const timers = [];
  const page = await loadShell({ timers });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  const { transcript, content } = transcriptWith(page, { left: 300, top: 100, width: 80, height: 40, right: 380, bottom: 140 });
  page.harness.window.requestAnimationFrame = (callback) => { callback(0); return 7; };
  await page.byId('modify-conversation-open').fire('click');
  const handle = page.byId('modify-float');
  assert.equal(handle.dataset.tucked, 'right', 'a button under the top-right corner: it peeks instead');
  assert.equal(handle.getAttribute('aria-label'), 'Show Tea timer');
  assert.equal(page.stored.get('exhibit:modify-float'), undefined, 'and nothing about where it was put changes');

  content.rect = { left: 20, top: 500, width: 80, height: 40, right: 100, bottom: 540 };
  transcript.fire('scroll');
  assert.equal(handle.dataset.tucked, 'right', 'not while the page is still moving');
  page.advance(300);
  runTimers(timers);
  assert.equal(handle.dataset.tucked, undefined, 'the corner is clear and the reading has settled: back it comes');

  content.rect = { left: 300, top: 100, width: 80, height: 40, right: 380, bottom: 140 };
  transcript.fire('scroll');
  assert.equal(handle.dataset.tucked, 'right');
  handle.fire('click');
  assert.equal(page.root.dataset.surface, 'conversation', 'a tap on the peek brings the picture, not the artifact');
  assert.equal(handle.dataset.tucked, undefined, 'held over the words on purpose');
  transcript.scrollTop = 20;
  transcript.fire('scroll');
  assert.equal(handle.dataset.tucked, undefined, 'a nudge keeps the hold');
  transcript.scrollTop = 120;
  transcript.fire('scroll');
  assert.equal(handle.dataset.tucked, undefined, 'the transcript scrolling itself is not the person');
  transcript.scrollHeight = 3000;
  transcript.clientHeight = 560;
  transcript.fire('wheel');
  assert.equal(handle.dataset.tucked, 'right', 'the person reading on lets it step aside at once');
});

test('a draft restored from the queue shows in the reply and is not overwritten by it', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const request = page.byId('modify-request');
  const reply = page.byId('modify-reply-text');
  // The composer writes the field directly and says so with an input event.
  request.value = 'Make the ring blue';
  request.fire('input');
  assert.equal(reply.value, 'Make the ring blue');
  // Even without the event, a draft that moved underneath is kept.
  request.value = 'Make the ring teal';
  reply.value = 'Make the ring blue!';
  reply.fire('input');
  assert.equal(request.value, 'Make the ring teal', 'the newer draft is not overwritten');
  assert.equal(reply.value, 'Make the ring teal', 'and the reply shows it');
});

test('a reply the composer skips while a change is queued says why', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  page.services.composer.sendDraft = async () => ({ kind: 'skipped', message: 'Type a message first.' });
  page.shell.setRun({ phase: 'working', queued: true });
  const reply = page.byId('modify-reply-text');
  reply.value = 'And make it bigger';
  reply.fire('input');
  page.byId('modify-reply').fire('submit');
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(page.byId('modify-reply-status').textContent, 'One change is already waiting. Try again after it’s sent or removed.');
  reply.fire('input');
  assert.equal(page.byId('modify-reply-status').textContent, '', 'typing clears it');
});

test('a wrapper shorter than what it holds is never a reason to skip what is under the picture', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  const transcript = page.byId('modify-transcript');
  transcript.rect = { left: 0, top: 56, width: 390, height: 564, right: 390, bottom: 620 };
  // A History wrapper drawn above the picture whose view spills down past it,
  // and a line of that view under the picture's corner.
  const wrapper = { nodeType: 1, matches: () => false, scrollHeight: 2000, getBoundingClientRect: () => ({ left: 0, top: -700, width: 390, height: 640, right: 390, bottom: -60 }) };
  const line = { nodeType: 1, matches: () => true, scrollHeight: 0, getBoundingClientRect: () => ({ left: 300, top: 100, width: 80, height: 20, right: 380, bottom: 120 }) };
  page.harness.document.createTreeWalker = (_root, _show, filter) => {
    const queue = [wrapper];
    return { nextNode() {
      while (queue.length) {
        const node = queue.shift();
        const verdict = filter.acceptNode(node);
        if (node === wrapper && verdict === 1) queue.push(line);   // its subtree, unless rejected
        if (verdict === 1) return node;
      }
      return null;
    } };
  };
  page.harness.document.createRange = () => ({});
  page.harness.window.requestAnimationFrame = (callback) => { callback(0); return 7; };
  await page.byId('modify-conversation-open').fire('click');
  assert.equal(page.byId('modify-float').dataset.tucked, 'right');
});

test('the picture steps aside as soon as reading resumes, and keeps the column\'s width while it does', async () => {
  const timers = [];
  const page = await loadShell({ timers });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  const { transcript } = transcriptWith(page, { left: 20, top: 500, width: 80, height: 40, right: 100, bottom: 540 });
  transcript.scrollHeight = 3000;
  transcript.clientHeight = 560;
  page.harness.window.requestAnimationFrame = (callback) => { callback(0); return 7; };
  await page.byId('modify-conversation-open').fire('click');
  const handle = page.byId('modify-float');
  assert.equal(handle.dataset.tucked, undefined, 'its corner is clear');
  assert.equal(page.root.dataset.floatSide, 'right', 'the gutter is on its side already');
  transcript.fire('keydown', { key: 'PageDown' });
  assert.equal(handle.dataset.tucked, 'right', 'out of the way before the words arrive');
  assert.equal(page.root.classList.contains('modify-float-quick'), true, 'and quickly');
  assert.equal(page.root.dataset.floatSide, 'right', 'the same gutter: nothing rewraps');
  // At the end of the transcript the key moves nothing and no scroll follows:
  // it still comes back by itself once the reading would have settled.
  page.advance(300);
  runTimers(timers);
  assert.equal(handle.dataset.tucked, undefined, 'back once reading stops, with the corner clear');

  // Typing in a question's field, or Space on a choice, is not reading.
  const field = { closest: (selector) => (selector.includes('textarea') ? field : null) };
  transcript.fire('keydown', { key: 'End', target: field });
  assert.equal(handle.dataset.tucked, undefined, 'a key typed into a field');
  const choice = { closest: (selector) => (selector.includes('button') ? choice : null) };
  transcript.fire('keydown', { key: ' ', target: choice });
  assert.equal(handle.dataset.tucked, undefined, 'Space on a choice');
});

// Runs every pending timer once, as the page's own clock would by then.
function runTimers(timers) {
  const due = timers.splice(0).filter((timer) => !timer.cleared);
  for (const timer of due) timer.callback();
}

test('a question or approval shown as its card is answered there alone', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const transcript = page.byId('modify-transcript');
  let card = null;
  transcript.querySelector = (selector) => (selector === '[data-interaction-id][data-pending="true"] form' ? card : null);
  page.shell.setRun({ phase: 'asking', pending: true });
  assert.equal(page.root.dataset.answerIn, undefined, 'until the card is there, the reply answers');
  card = {};
  page.shell.setRun({ phase: 'asking', pending: true });
  assert.equal(page.root.dataset.answerIn, 'card', 'then only the card does');
  card = null;
  page.shell.setRun({ phase: 'working' });
  assert.equal(page.root.dataset.answerIn, undefined);
});

test('Page Down on the picture reads on in the transcript', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  const { transcript } = transcriptWith(page, { left: 20, top: 500, width: 80, height: 40, right: 100, bottom: 540 });
  transcript.scrollHeight = 3000;
  transcript.clientHeight = 500;
  let scrolled = 0;
  transcript.scrollBy = ({ top }) => { scrolled += top; };
  transcript.hasAttribute = (name) => transcript.getAttribute(name) !== null;
  page.harness.window.requestAnimationFrame = (callback) => { callback(0); return 7; };
  await page.byId('modify-conversation-open').fire('click');
  const handle = page.byId('modify-float');
  handle.fire('keydown', { key: 'PageDown' });
  assert.equal(scrolled, 450, 'a page of the transcript');
  assert.equal(page.active(), transcript, 'and the next key reads on from there');
  assert.equal(transcript.getAttribute('tabindex'), '-1');
  assert.equal(handle.dataset.tucked, 'right', 'the picture steps aside for it');
});

test('a wide picture beside the column stays put when reading resumes', async () => {
  const page = await loadShell({ width: 1280, height: 800 });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  const { transcript } = transcriptWith(page, { left: 320, top: 100, width: 640, height: 40, right: 960, bottom: 140 });
  transcript.rect = { left: 0, top: 56, width: 1280, height: 664, right: 1280, bottom: 720 };
  transcript.scrollHeight = 3000;
  transcript.clientHeight = 660;
  page.harness.window.requestAnimationFrame = (callback) => { callback(0); return 7; };
  await page.byId('modify-conversation-open').fire('click');
  transcript.fire('wheel');
  assert.equal(page.byId('modify-float').dataset.tucked, undefined, 'it never meets the words, so it does not move');
});

test('opening "Something else" keeps the question and its field in view together', async () => {
  const page = await loadShell();
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  page.harness.window.requestAnimationFrame = (callback) => { callback(0); return 7; };
  const fieldset = { scrolledTo: null, scrollIntoView(options) { this.scrolledTo = options.block; } };
  const other = { open: true, matches: (selector) => selector === 'details.question-other', closest: () => fieldset };
  page.byId('modify-transcript').fire('toggle', { target: other });
  assert.equal(fieldset.scrolledTo, 'nearest', 'the whole question, not just its field');
  fieldset.scrolledTo = null;
  page.byId('modify-transcript').fire('toggle', { target: { ...other, open: false } });
  assert.equal(fieldset.scrolledTo, null, 'closing it moves nothing');
  // A question asked as words alone: its field taking focus is the moment.
  const free = { scrolledTo: null, scrollIntoView(options) { this.scrolledTo = options.block; } };
  page.byId('modify-transcript').fire('focusin', { target: { matches: (selector) => selector === '.agent-questions textarea', closest: () => free } });
  assert.equal(free.scrolledTo, 'nearest');
  // A question too tall to fit above the keyboard gives way to its field.
  page.byId('modify-transcript').clientHeight = 200;
  const tallField = { scrolledTo: null, scrollIntoView(options) { this.scrolledTo = options.block; }, matches: (selector) => selector === '.agent-questions textarea' };
  const tall = { scrolledTo: null, scrollIntoView(options) { this.scrolledTo = options.block; }, getBoundingClientRect: () => ({ height: 480 }) };
  tallField.closest = () => tall;
  page.byId('modify-transcript').fire('focusin', { target: tallField });
  assert.equal(tall.scrolledTo, null);
  assert.equal(tallField.scrolledTo, 'nearest');
  page.shell.setRun({ phase: 'asking', pending: true });
  assert.equal(page.byId('modify-conversation-status').textContent, 'Answer needed');
  page.shell.setRun({ phase: 'idle' });
  assert.equal(page.byId('modify-conversation-status').textContent, '', 'idle says nothing');
});

test('the question follows a keyboard that arrives in stages, and stops when the field lets go', async () => {
  const timers = [];
  const page = await loadShell({ timers });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const resize = [];
  page.harness.window.visualViewport = {
    addEventListener(type, fn) { if (type === 'resize') resize.push(fn); },
    removeEventListener(type, fn) { const at = resize.indexOf(fn); if (at >= 0) resize.splice(at, 1); }
  };
  let brought = 0;
  const fieldset = { scrollIntoView() { brought += 1; }, getBoundingClientRect: () => ({ height: 120 }) };
  const blur = [];
  const field = {
    matches: (selector) => selector === '.agent-questions textarea',
    closest: () => fieldset,
    addEventListener(type, fn) { if (type === 'blur') blur.push(fn); },
    removeEventListener(type, fn) { const at = blur.indexOf(fn); if (at >= 0) blur.splice(at, 1); }
  };
  page.byId('modify-transcript').fire('focusin', { target: field });
  const first = brought;
  resize[0]();                       // 640 → 560
  resize[0]();                       // 560 → 360: still listening
  assert.equal(brought, first + 2, 'each step of the keyboard is followed');
  runTimers(timers);                 // it has been still: one last look, then stop
  assert.equal(resize.length, 0, 'no longer listening once it has landed');
  assert.equal(blur.length, 0);

  page.byId('modify-transcript').fire('focusin', { target: field });
  assert.equal(resize.length, 1);
  blur[0]();                         // the field lets go before the keyboard lands
  assert.equal(resize.length, 0, 'following stops with the focus');
});

test('following the keyboard: a new question takes over, a closing one lets go, and the limit ends it', async () => {
  const timers = [];
  const page = await loadShell({ timers });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-conversation-open').fire('click');
  const resize = [];
  page.harness.window.visualViewport = {
    addEventListener(type, fn) { if (type === 'resize') resize.push(fn); },
    removeEventListener(type, fn) { const at = resize.indexOf(fn); if (at >= 0) resize.splice(at, 1); }
  };
  let brought = 0;
  const fieldset = { scrollIntoView() { brought += 1; }, getBoundingClientRect: () => ({ height: 120 }) };
  const textarea = { scrollIntoView() {}, addEventListener() {}, removeEventListener() {} };
  const other = (open) => ({ open, matches: (selector) => selector === 'details.question-other', closest: () => fieldset, querySelector: () => textarea });
  const transcript = page.byId('modify-transcript');

  transcript.fire('toggle', { target: other(true) });
  const first = resize[0];
  transcript.fire('focusin', { target: { ...textarea, matches: (selector) => selector === '.agent-questions textarea', closest: () => fieldset } });
  assert.equal(resize.length, 1, 'the second takes over from the first');
  assert.notEqual(resize[0], first);

  transcript.fire('toggle', { target: other(false) });
  assert.equal(resize.length, 0, 'closing Something else lets go');

  // A keyboard that never settles is let go of at the limit, with a last look
  // because it did resize; with no resize at all (a desktop) there is none.
  transcript.fire('toggle', { target: other(true) });
  resize[0]();
  const before = brought;
  const limit = timers.filter((timer) => !timer.cleared && timer.ms === 1500).at(-1);
  limit.callback();
  assert.equal(resize.length, 0);
  assert.equal(brought, before + 1);
  transcript.fire('toggle', { target: other(true) });
  const quiet = brought;
  timers.filter((timer) => !timer.cleared && timer.ms === 1500).at(-1).callback();
  assert.equal(brought, quiet, 'a desktop that never resized is not pulled back');
  assert.equal(resize.length, 0);
});

test('leaving the conversation while History is open goes back to the current one', async () => {
  const page = await loadShell();
  const calls = [];
  page.shell.attachHistory({ showCurrent: () => calls.push('current') });
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  await page.byId('modify-grabber').fire('click');
  await page.byId('modify-float').fire('click');
  assert.equal(calls.length, 1, 'back to the artifact');
  await page.byId('modify-grabber').fire('click');
  await page.byId('modify-conversation-close').fire('click');
  assert.equal(calls.length, 2, 'and out of Modify');
});

// The pen's undo, recorded: what each press asked for and whether it took.
function recordUndo(page, answer = true) {
  const calls = [];
  page.services.marks.undo = (options) => { calls.push(options); return typeof answer === 'function' ? answer(options) : answer; };
  return calls;
}

test('Ctrl or Cmd+Z takes back a mark while modifying, and leaves text fields their own undo', async () => {
  const page = await loadShell();
  const calls = recordUndo(page);
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  const key = (extra, name = 'z') => {
    let prevented = false;
    page.press(name, { preventDefault() { prevented = true; }, ...extra });
    return prevented;
  };
  assert.equal(key({ metaKey: true }), true);
  assert.equal(key({ ctrlKey: true }), true);
  assert.equal(key({ ctrlKey: true }, 'Z'), true, 'Caps Lock');
  assert.equal(calls.length, 3);
  assert.equal(calls[0], undefined, 'outside the message field, anything drawn');
  key({ ctrlKey: true, shiftKey: true });
  key({ ctrlKey: true, target: { tagName: 'TEXTAREA' } });
  key({ ctrlKey: true, target: { tagName: 'INPUT', type: 'search' } });
  assert.equal(calls.length, 3, 'redo and text fields are not the pen\u2019s');
  key({ ctrlKey: true, target: { tagName: 'INPUT', type: 'checkbox' } });
  assert.equal(calls.length, 4, 'a checkbox has no text to undo');
  await page.byId('modify-grabber').fire('click');
  key({ ctrlKey: true });
  assert.equal(calls.length, 4, 'not over the conversation');
});

test('Ctrl+Z is not the pen\u2019s while a dialog is open', async () => {
  const page = await loadShell();
  const calls = recordUndo(page);
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  const doc = page.harness.document;
  const original = doc.querySelector;
  doc.querySelector = selector => (selector === 'dialog[open]' ? { tagName: 'DIALOG' } : original?.call(doc, selector));
  page.press('z', { ctrlKey: true });
  doc.querySelector = original;
  assert.equal(calls.length, 0);
});

test('Ctrl+Z is the Z key on a layout with no Latin letters, and never an IME composing', async () => {
  const page = await loadShell();
  const calls = recordUndo(page);
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  page.press('я', { ctrlKey: true, code: 'KeyZ' });
  assert.equal(calls.length, 1, 'Cyrillic layout: the key in Z\u2019s place');
  page.press('w', { ctrlKey: true, code: 'KeyZ' });
  assert.equal(calls.length, 1, 'a Latin layout whose Z sits elsewhere (AZERTY) is read by letter');
  page.press(';', { ctrlKey: true, code: 'KeyZ' });
  assert.equal(calls.length, 1, 'Dvorak\u2019s semicolon on that key is not undo');
  page.press('z', { ctrlKey: true, isComposing: true });
  page.press('Process', { ctrlKey: true, keyCode: 229, code: 'KeyZ' });
  assert.equal(calls.length, 1, 'an input method mid-composition keeps its keys');
});

test('a press with nothing left to take back is left to the browser', async () => {
  const page = await loadShell();
  recordUndo(page, false);
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  let prevented = false;
  page.press('z', { ctrlKey: true, preventDefault() { prevented = true; } });
  assert.equal(prevented, false);
});

test('in the message field, Ctrl+Z asks the pen only for drawing newer than the typing', async () => {
  const page = await loadShell();
  const calls = recordUndo(page);
  await page.root.querySelectorAll('[data-modify-enter]')[0].fire('click');
  const request = page.byId('modify-request');
  const undo = () => page.press('z', { ctrlKey: true, target: request });
  undo();
  assert.equal(calls.pop().after, -Infinity, 'nothing typed yet: anything drawn');
  page.shell.setMarks({ marks: [], resolving: true, drawnStrokes: 2 });
  request.value = 'make it blue';
  request.fire('input');
  undo();
  assert.equal(calls.pop().after, 2, 'typed after two strokes');
  page.shell.setMarks({ marks: [{ id: 'm1' }], resolving: false, drawnStrokes: 3 });
  undo();
  assert.equal(calls.pop().after, 2, 'drawing alone does not move the reading');
  request.fire('input');
  undo();
  assert.equal(calls.pop().after, 3, 'typing again does');
});
