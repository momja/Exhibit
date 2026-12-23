/* Drive the shipped modify pen (Exh-64uv, docs/designs/modify-mode.md §3,
 * §5 B) through its pointer events, its ink, and the frame–host postMessage
 * boundary, over the small DOM in testdom.mjs.
 *
 * The module under test is the source file, not a built asset: the pen is a
 * native ES module and imports its geometry by relative path, so loading it here
 * exercises exactly the bytes the page imports.
 *
 * What this suite is for. Two things can go quietly wrong in a capture bridge:
 * a mark can describe the wrong document (a stale reply, a shifted stage), and a
 * reply from somewhere other than the mounted frame can be treated as real. Both
 * are cheap to assert at this boundary and expensive to notice by hand.
 */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
const MODULE = path.join(here, 'modify-marks.js');
const GEOMETRY = path.join(here, 'modify-geometry.js');

// The stage the pen draws on: 195 px wide for a 390 px document, so the artifact
// is at half scale and every host coordinate needs doubling to become a frame
// coordinate. Anchored at (10, 20) so a translation bug cannot hide behind zero.
const STAGE = { left: 10, top: 20, width: 195, height: 400, right: 205, bottom: 420 };
const FRAME_LAYOUT = { width: 390, height: 800 };
const SCALE = STAGE.width / FRAME_LAYOUT.width;

// A clock the test advances, because a grouping window and a capture timeout are
// the two things a pen does on a timer and neither should cost a test its
// determinism.
function fakeClock() {
  const timers = new Map();
  let nextId = 1, now = 0;
  return {
    now: () => now,
    setTimeout(fn, delay = 0) {
      const id = nextId++;
      timers.set(id, { fn, due: now + delay });
      return id;
    },
    clearTimeout(id) { timers.delete(id); },
    async advance(by) {
      now += by;
      for (const [id, timer] of [...timers]) {
        if (timer.due > now || !timers.delete(id)) continue;
        await timer.fn();
      }
    },
    get size() { return timers.size; }
  };
}

// SVG children, as far as the ink is concerned: attributes, style, text and
// children. Enough to read numbers and paths back out of the markup.
function inkNode(tag) {
  return {
    tag,
    attributes: {},
    style: {},
    children: [],
    textContent: '',
    setAttribute(name, value) { this.attributes[name] = value; },
    getAttribute(name) { return this.attributes[name]; },
    appendChild(child) { this.children.push(child); return child; }
  };
}

async function fixture({ visible = true, enabled = true } = {}) {
  const clock = fakeClock();
  const page = loadPageScript([], {
    setTimeout: clock.setTimeout,
    clearTimeout: clock.clearTimeout,
    Date: { now: clock.now }
  });
  page.document.createElementNS = (namespace, tag) => inkNode(tag);

  const root = page.byId('modify-mode');
  const pen = page.byId('modify-pen');
  const ink = page.byId('modify-ink');
  const stage = page.byId('modify-stage');
  const hooks = { '#modify-pen': pen, '#modify-ink': ink, '#modify-stage': stage };
  root.querySelector = selector => hooks[selector] || null;

  stage.getBoundingClientRect = () => STAGE;
  page.frame.offsetWidth = FRAME_LAYOUT.width;
  page.frame.offsetHeight = FRAME_LAYOUT.height;
  ink.getBoundingClientRect = () => ({ ...STAGE });
  ink.replaceChildren = (...children) => { ink.children = children; };
  ink.appendChild = child => { ink.children.push(child); return child; };
  ink.removeChild = child => { ink.children = ink.children.filter(candidate => candidate !== child); };

  const geometry = await page.loadModule(GEOMETRY);
  const module = await page.loadModule(MODULE);
  const states = [];
  const marks = module.connectModifyMarks({ root, frame: page.frame, onChange: state => states.push(state) });
  marks.setVisible(visible);
  marks.setEnabled(enabled);

  const posted = () => page.frame.contentWindow.posted;
  const queries = () => posted().filter(message => message.__exSnippet === 'modify-query');
  // Mark queries only: showing the pen also asks the frame for its version,
  // which is a probe rather than a capture.
  const captures = () => queries().filter(message => message.query.kind !== 'info');
  const lastQuery = () => queries()[queries().length - 1];
  const highlights = () => posted().filter(message => message.__exSnippet === 'modify-highlight');

  function pointer(type, x, y, extra = {}) {
    return pen.dispatchEvent({
      type, pointerId: 1, pointerType: 'pen', button: 0, clientX: x, clientY: y,
      preventDefault() {}, ...extra
    });
  }

  async function draw(points, { pointerId = 1, pointerType = 'pen' } = {}) {
    const [first, ...rest] = points;
    await pointer('pointerdown', first.x, first.y, { pointerId, pointerType });
    for (const point of rest.slice(0, -1)) await pointer('pointermove', point.x, point.y, { pointerId, pointerType });
    const last = points[points.length - 1];
    await pointer('pointerup', last.x, last.y, { pointerId, pointerType });
  }

  async function tap(x, y) {
    await pointer('pointerdown', x, y);
    await pointer('pointerup', x, y);
  }

  const answer = (requestId, body = {}) => page.postFromFrame({ __exSnippet: 'modify-result', requestId, ...body });

  return { page, clock, geometry, marks, states, posted, queries, captures, lastQuery, highlights, draw, tap, pointer, answer, ink };
}

const point = (x, y) => ({ x, y });

// Values that crossed the vm boundary have that context's Object prototype, so
// they are compared after a round trip through JSON rather than by prototype.
const plain = value => JSON.parse(JSON.stringify(value));

// A circle drawn by hand, in frame coordinates: 24 samples of a loop.
function circlePoints(centerX, centerY, radius, samples = 24) {
  const points = [];
  for (let i = 0; i < samples; i++) {
    const angle = (i / samples) * Math.PI * 2;
    points.push(point(centerX + Math.cos(angle) * radius, centerY + Math.sin(angle) * radius));
  }
  points.push(points[0]);
  return points;
}

// Host coordinates for a frame-space point.
const hostOf = framePoint => point(framePoint.x * SCALE + STAGE.left, framePoint.y * SCALE + STAGE.top);

// --------------------------------------------------------------------- tests

test('a tap asks the frame about one point, in the frame\u2019s own pixels', async () => {
  const marks = await fixture();
  const host = hostOf(point(180, 160));
  await marks.tap(host.x, host.y);

  const query = marks.lastQuery();
  assert.equal(query.query.kind, 'point');
  assert.equal(query.query.tip.x, 180);
  assert.equal(query.query.tip.y, 160);
  assert.match(query.requestId, /^m[0-9a-f]{32}$/);
  assert.equal(marks.marks.getState().resolving, true);
});

test('a mark carries what the frame reported, and its own number', async () => {
  const marks = await fixture();
  await marks.tap(hostOf(point(180, 160)).x, hostOf(point(180, 160)).y);
  const query = marks.lastQuery();
  await marks.answer(query.requestId, {
    versionSeq: 7,
    rect: { x: 170, y: 150, width: 40, height: 20 },
    elements: [{ selector: 'h2#up', tag: 'H2', id: 'up', classes: ['title'], text: 'Up next', outerHTML: '<h2 id="up">Up next</h2>', rect: { x: 170, y: 150, width: 40, height: 20 }, coverage: 0.94 }]
  });

  const state = marks.marks.getState();
  assert.equal(state.versionSeq, 7);
  assert.equal(state.resolving, false);
  assert.equal(state.marks.length, 1);
  const [mark] = state.marks;
  assert.deepEqual(plain(mark), {
    id: query.requestId,
    number: 1,
    generation: 0,
    versionSeq: 7,
    gesture: 'point',
    rect: { x: 170, y: 150, width: 40, height: 20 },
    elements: [{ selector: 'h2#up', tag: 'h2', id: 'up', classes: ['title'], text: 'Up next', outerHTML: '<h2 id="up">Up next</h2>', rect: { x: 170, y: 150, width: 40, height: 20 }, coverage: 0.94 }],
    image: null,
    detached: false
  });
  // The snapshot the change callback saw is the snapshot getState reports.
  assert.deepEqual(plain(marks.states[marks.states.length - 1]), plain(state));
});

test('an arrow asks about its tip, not its box', async () => {
  const marks = await fixture();
  // A shaft drawn left-to-right, then a barb touching its right-hand end: the
  // two-stroke arrow the classifier knows.
  await marks.draw([hostOf(point(40, 200)), hostOf(point(120, 200)), hostOf(point(160, 200))]);
  await marks.draw([hostOf(point(148, 188)), hostOf(point(160, 200))]);
  await marks.clock.advance(260);

  const query = marks.lastQuery();
  assert.equal(query.query.kind, 'point');
  assert.equal(query.query.tip.x, 160);
  assert.equal(query.query.tip.y, 200);
  assert.equal(query.query.outline, undefined);

  assert.equal(marks.captures().length, 1, 'both strokes are one mark, so only one query went out');
});

test('a slow arrow head can join a shaft when it starts within the grouping window', async () => {
  const marks = await fixture();
  await marks.draw([hostOf(point(40, 200)), hostOf(point(160, 200))]);
  await marks.clock.advance(100);
  const start = hostOf(point(136, 184)), tip = hostOf(point(160, 200)), end = hostOf(point(138, 217));
  await marks.pointer('pointerdown', start.x, start.y);
  await marks.clock.advance(300);
  assert.equal(marks.captures().length, 0);
  await marks.pointer('pointermove', tip.x, tip.y);
  await marks.pointer('pointerup', end.x, end.y);
  await marks.clock.advance(260);
  assert.equal(marks.captures().length, 1);
  assert.equal(marks.lastQuery().query.kind, 'point');
  assert.deepEqual(plain(marks.lastQuery().query.tip), point(160, 200));
});

for (const headFirst of [false, true]) {
  test(`a closed triangle drawn ${headFirst ? 'before' : 'after'} the shaft sends one arrow-tip query`, async () => {
    const marks = await fixture();
    const shaft = [point(40, 200), point(150, 200)];
    const head = [point(150, 200), point(150, 176), point(180, 200), point(150, 224), point(150, 200)];
    const [first, second] = headFirst ? [head, shaft] : [shaft, head];
    await marks.draw(first.map(hostOf));
    await marks.clock.advance(100);
    await marks.draw(second.map(hostOf));
    await marks.clock.advance(260);

    const captures = marks.captures();
    assert.equal(captures.length, 1);
    assert.equal(captures[0].query.kind, 'point');
    assert.deepEqual(plain(captures[0].query.tip), point(180, 200));
  });
}

for (const loopFirst of [false, true]) {
  test(`a round loop touching a line stays separate when drawn ${loopFirst ? 'first' : 'second'}`, async () => {
    const marks = await fixture();
    const line = [point(40, 200), point(150, 200)];
    const loop = circlePoints(172, 200, 22);
    const [first, second] = loopFirst ? [loop, line] : [line, loop];
    await marks.draw(first.map(hostOf));
    await marks.clock.advance(100);
    await marks.draw(second.map(hostOf));
    await marks.clock.advance(260);

    const queries = marks.captures().map(({ query }) => query);
    assert.deepEqual(queries.map(({ kind }) => kind), ['region', 'region']);
    assert.ok(queries[loopFirst ? 0 : 1].outline.length >= 3);
  });
}

test('a circle asks about its region, clipped to the artifact viewport', async () => {
  const marks = await fixture();
  await marks.draw(circlePoints(140, 160, 40).map(hostOf));
  await marks.clock.advance(260);

  const query = marks.lastQuery();
  assert.equal(query.query.kind, 'region');
  assert.ok(query.query.outline.length >= 3 && query.query.outline.length <= 64);
  assert.deepEqual(plain(query.query.outline[0]), point(180, 160));
  const rect = query.query.rect;
  assert.ok(rect.width > 60 && rect.height > 60, `expected the enclosure, got ${JSON.stringify(rect)}`);
  assert.equal(rect.x, 96);
  assert.equal(rect.y, 116);
  assert.ok(rect.x + rect.width <= FRAME_LAYOUT.width);
});

test('nearby rings drawn in quick succession send separate outline queries', async () => {
  const marks = await fixture();
  // Start the second ring near the first one and hold it past the grouping
  // window. A slow next stroke can still join a shaft, but each ring is a mark.
  await marks.draw(circlePoints(100, 160, 30).map(hostOf));
  await marks.clock.advance(100);
  const ring = circlePoints(195, 160, 30).map(({ x, y }) => hostOf(point(390 - x, y)));
  await marks.pointer('pointerdown', ring[0].x, ring[0].y);
  await marks.clock.advance(300);
  for (const p of ring.slice(1, -1)) await marks.pointer('pointermove', p.x, p.y);
  await marks.pointer('pointerup', ring.at(-1).x, ring.at(-1).y);
  await marks.clock.advance(260);

  const captures = marks.captures();
  assert.equal(captures.length, 2);
  assert.notEqual(captures[0].requestId, captures[1].requestId);
  assert.ok(captures.every(({ query }) => query.kind === 'region' && query.outline.length <= 64));
  assert.ok(captures[0].query.rect.x + captures[0].query.rect.width < captures[1].query.rect.x);
  for (const { requestId, query } of captures) await marks.answer(requestId, { versionSeq: 2, rect: query.rect });
  assert.deepEqual(plain(marks.marks.getState().marks.map(mark => [mark.number, mark.gesture])), [[1, 'circle'], [2, 'circle']]);
});

test('a ring drawn next to a two-stroke arrow sends its own query', async () => {
  const marks = await fixture();
  const arrow = [[point(40, 200), point(160, 200)], [point(136, 182), point(160, 200), point(138, 218)]];
  for (const stroke of arrow) await marks.draw(stroke.map(hostOf));
  await marks.clock.advance(100);
  await marks.draw(circlePoints(160, 175, 25).map(hostOf));
  await marks.clock.advance(260);

  assert.deepEqual(marks.captures().map(({ query }) => query.kind), ['point', 'region']);
  assert.ok(marks.lastQuery().query.outline.length >= 3);
});

test('a long open ring keeps its end within the outline point budget', async () => {
  const marks = await fixture();
  const center = point(194, 390);
  const ring = Array.from({ length: 225 }, (_, i) => {
    const angle = 1.8 * Math.PI * i / 224;
    return point(center.x + 162 * Math.cos(angle), center.y + 170 * Math.sin(angle));
  });
  await marks.draw(ring.map(hostOf));
  await marks.clock.advance(260);

  const { kind, outline } = marks.lastQuery().query;
  assert.equal(kind, 'region');
  assert.ok(outline.length <= 64);
  assert.ok(marks.geometry.distance(outline.at(-1), ring.at(-1)) < 0.001);
});

test('no hit leaves a region-only mark', async () => {
  const marks = await fixture();
  await marks.tap(hostOf(point(100, 100)).x, hostOf(point(100, 100)).y);
  const query = marks.lastQuery();
  await marks.answer(query.requestId, { versionSeq: 3, rect: { x: 90, y: 90, width: 30, height: 12 } });

  const [mark] = marks.marks.getState().marks;
  assert.deepEqual(plain(mark.elements), []);
  assert.deepEqual(plain(mark.rect), { x: 90, y: 90, width: 30, height: 12 });
  assert.equal(mark.image, null);
});

// The frame's picture of the mark's main element (Exh-xj41,
// docs/designs/remove-agent-page.md §0 item 3, package E) is context for Send,
// never something the page shows. It is kept whole or dropped whole: a mark
// with a half-valid picture would be worse than one with none.
test('a mark keeps the picture the frame sent, as opaque data', async () => {
  const marks = await fixture();
  await marks.tap(hostOf(point(100, 100)).x, hostOf(point(100, 100)).y);
  const image = { data: 'iVBORw0KGgoAAAANSUhEUg==', mimeType: 'image/png' };
  await marks.answer(marks.lastQuery().requestId, {
    versionSeq: 2,
    rect: { x: 90, y: 90, width: 10, height: 10 },
    image
  });

  const [mark] = marks.marks.getState().marks;
  assert.deepEqual(plain(mark.image), image);
  // The snapshot is the mark's own copy, so the reply's object cannot reach in
  // later and change what a draft already carries.
  image.data = 'tampered';
  assert.deepEqual(plain(marks.marks.getState().marks[0].image), { data: 'iVBORw0KGgoAAAANSUhEUg==', mimeType: 'image/png' });
});

test('bounded input: a picture that is not a small PNG is dropped', async () => {
  const marks = await fixture();
  const host = hostOf(point(100, 100));
  const overBudget = 'A'.repeat(1500001);
  const rejected = [
    { data: 'AAAA', mimeType: 'image/jpeg' },
    { data: 'AAAA', mimeType: 'image/png; charset=utf-8' },
    { data: '', mimeType: 'image/png' },
    { data: 'AAAA' },
    { data: 42, mimeType: 'image/png' },
    { data: overBudget, mimeType: 'image/png' },
    'not an object',
    null
  ];
  for (const image of rejected) {
    await marks.tap(host.x, host.y);
    await marks.answer(marks.lastQuery().requestId, { versionSeq: 2, rect: { x: 90, y: 90, width: 10, height: 10 }, image });
  }

  const state = marks.marks.getState();
  assert.equal(state.marks.length, rejected.length, 'a rejected picture must not cost the mark');
  assert.deepEqual(plain(state.marks.map(mark => mark.image)), rejected.map(() => null));
});

test('a picture at the budget is kept', async () => {
  const marks = await fixture();
  await marks.tap(hostOf(point(100, 100)).x, hostOf(point(100, 100)).y);
  await marks.answer(marks.lastQuery().requestId, {
    versionSeq: 2,
    rect: { x: 90, y: 90, width: 10, height: 10 },
    image: { data: 'A'.repeat(1500000), mimeType: 'image/png' }
  });

  assert.equal(marks.marks.getState().marks[0].image.data.length, 1500000);
});

test('a frame that never answers leaves the mark where it was drawn', async () => {
  const marks = await fixture();
  await marks.tap(hostOf(point(100, 100)).x, hostOf(point(100, 100)).y);
  assert.equal(marks.marks.getState().marks.length, 0);
  assert.equal(marks.marks.getState().resolving, true);

  await marks.clock.advance(750);
  const state = marks.marks.getState();
  assert.equal(state.resolving, false);
  assert.equal(state.marks.length, 1);
  assert.deepEqual(plain(state.marks[0].elements), []);
  assert.ok(state.marks[0].rect.width > 0);
});

test('a reply from anywhere but the mounted frame is ignored', async () => {
  const marks = await fixture();
  const host = hostOf(point(100, 100));
  await marks.tap(host.x, host.y);
  const { requestId } = marks.lastQuery();
  const result = { __exSnippet: 'modify-result', requestId, versionSeq: 2, rect: { x: 1, y: 1, width: 5, height: 5 } };

  await marks.page.postFromFrame(result, { postMessage() {} });
  await marks.page.dispatchOnWindow('message', { data: result, source: marks.page.frame.contentWindow, origin: 'https://evil.test' });
  await marks.page.dispatchOnWindow('message', { data: { ...result, requestId: 'm0000' }, source: marks.page.frame.contentWindow, origin: 'null' });
  await marks.page.dispatchOnWindow('message', { data: { __exSnippet: 'captured', descriptor: {} }, source: marks.page.frame.contentWindow, origin: 'null' });
  assert.equal(marks.marks.getState().marks.length, 0);

  await marks.answer(requestId, { versionSeq: 2, rect: { x: 1, y: 1, width: 5, height: 5 } });
  assert.equal(marks.marks.getState().marks.length, 1);
});

test('bounded input: a reply cannot describe a mark with nonsense geometry', async () => {
  const marks = await fixture();
  const host = hostOf(point(100, 100));
  await marks.tap(host.x, host.y);
  const { requestId } = marks.lastQuery();
  await marks.answer(requestId, {
    versionSeq: 2,
    rect: { x: 'left', y: 0, width: 10, height: 10 },
    elements: [
      { selector: 'x'.repeat(900), tag: 'SPAN', classes: ['a', 'b', 'c', 'd', 'e', 'f', 'g', 'h', 'i'], text: 'y'.repeat(400), outerHTML: 'z'.repeat(3000), rect: { x: 1, y: 2, width: 3, height: 4 }, coverage: 42 },
      null,
      'not an element'
    ]
  });

  const [mark] = marks.marks.getState().marks;
  // The reported rect is unusable, so the mark keeps the region it was drawn in.
  assert.ok(mark.rect.width > 0);
  assert.equal(mark.elements.length, 1);
  assert.equal(mark.elements[0].selector.length, 512);
  assert.equal(mark.elements[0].classes.length, 8);
  assert.equal(mark.elements[0].text.length, 200);
  assert.equal(mark.elements[0].outerHTML.length, 2000);
  assert.equal(mark.elements[0].coverage, 1);
});

test('a new document invalidates the marks it knew, and their numbers stay put', async () => {
  const marks = await fixture();
  const host = hostOf(point(100, 100));
  await marks.tap(host.x, host.y);
  await marks.answer(marks.lastQuery().requestId, { versionSeq: 2, rect: { x: 90, y: 90, width: 10, height: 10 } });

  await marks.page.frame.dispatchEvent({ type: 'load' });
  let state = marks.marks.getState();
  assert.equal(state.generation, 1);
  assert.equal(state.versionSeq, null);
  assert.equal(state.marks[0].detached, true);
  assert.equal(state.marks[0].number, 1);

  await marks.tap(host.x, host.y);
  await marks.answer(marks.lastQuery().requestId, { versionSeq: 9, rect: { x: 90, y: 90, width: 10, height: 10 } });
  state = marks.marks.getState();
  assert.equal(state.versionSeq, 9);
  assert.deepEqual(plain(state.marks.map(mark => mark.number)), [1, 2]);
  assert.equal(state.marks[1].generation, 1);
});

test('a reply that arrives after a reload belongs to no mark', async () => {
  const marks = await fixture();
  const host = hostOf(point(100, 100));
  await marks.tap(host.x, host.y);
  const { requestId } = marks.lastQuery();

  await marks.page.frame.dispatchEvent({ type: 'load' });
  await marks.answer(requestId, { versionSeq: 4, rect: { x: 90, y: 90, width: 10, height: 10 } });

  const state = marks.marks.getState();
  assert.equal(state.marks.length, 0, 'the old document\u2019s geometry must not become a mark');
  assert.equal(state.resolving, false);
});

test('the frame can report a captured node it lost', async () => {
  const marks = await fixture();
  const host = hostOf(point(100, 100));
  await marks.tap(host.x, host.y);
  const { requestId } = marks.lastQuery();
  await marks.answer(requestId, { versionSeq: 2, rect: { x: 90, y: 90, width: 10, height: 10 } });

  await marks.page.postFromFrame({ __exSnippet: 'modify-detached', requestId });
  assert.equal(marks.marks.getState().marks[0].detached, true);
  // The note number is kept: the person can still refer to a detached mark.
  assert.equal(marks.marks.getState().marks[0].number, 1);
});

test('the pen takes no pointer while it is off, and a second pointer cancels', async () => {
  const marks = await fixture({ enabled: false });
  const host = hostOf(point(100, 100));
  await marks.tap(host.x, host.y);
  assert.equal(marks.captures().length, 0, 'the pen must not capture while Use has the frame');

  marks.marks.setEnabled(true);
  await marks.pointer('pointerdown', host.x, host.y);
  await marks.pointer('pointerdown', host.x + 40, host.y + 40, { pointerId: 2 });
  await marks.pointer('pointermove', host.x + 80, host.y + 40);
  await marks.pointer('pointerup', host.x + 80, host.y + 40);
  assert.equal(marks.captures().length, 0);
  assert.equal(marks.marks.getState().resolving, false);
});

test('outlines follow visibility, and only live marks are lit', async () => {
  const marks = await fixture({ visible: false });
  const host = hostOf(point(100, 100));
  await marks.tap(host.x, host.y);
  const { requestId } = marks.lastQuery();
  await marks.answer(requestId, { versionSeq: 2, rect: { x: 90, y: 90, width: 10, height: 10 } });

  marks.marks.setVisible(true);
  assert.deepEqual(plain(marks.highlights().at(-1).requestIds), [requestId]);
  assert.ok(marks.queries().some(query => query.query.kind === 'info'), 'showing the pen asks for the document\u2019s version');

  marks.marks.setVisible(false);
  assert.deepEqual(plain(marks.highlights().at(-1).requestIds), []);
  assert.equal(marks.ink.hidden, true);
  assert.equal(marks.ink.style.display, 'none');
});

test('remove and clear drop marks and their highlights', async () => {
  const marks = await fixture();
  const host = hostOf(point(100, 100));
  for (let i = 0; i < 2; i++) {
    await marks.tap(host.x, host.y + i);
    await marks.answer(marks.lastQuery().requestId, { versionSeq: 2, rect: { x: 90, y: 90, width: 10, height: 10 } });
  }
  const [first, second] = marks.marks.getState().marks;
  marks.marks.remove(first.id);
  assert.deepEqual(plain(marks.marks.getState().marks.map(mark => mark.id)), [second.id]);
  assert.deepEqual(plain(marks.highlights().at(-1).requestIds), [second.id]);

  marks.marks.clear();
  assert.deepEqual(plain(marks.marks.getState().marks), []);
  assert.deepEqual(plain(marks.highlights().at(-1).requestIds), []);
});

const answered = (marks, requestId, y = 90) =>
  marks.answer(requestId, { versionSeq: 2, rect: { x: 90, y, width: 10, height: 10 } });

test('removing the last drawn mark clears its ink', async () => {
  const pen = await fixture();
  for (const y of [90, 190]) {
    await pen.draw(circlePoints(100, y, 40).map(hostOf));
    await pen.clock.advance(260);
    await answered(pen, pen.lastQuery().requestId, y);
  }
  const [first, second] = pen.marks.getState().marks;
  pen.marks.remove(second.id);
  assert.deepEqual(pen.ink.children.map(layer => layer.getAttribute('class')),
    ['modify-mark-strokes', 'modify-mark-badge']);
  assert.deepEqual(plain(pen.highlights().at(-1).requestIds), [first.id]);

  pen.marks.remove(first.id);
  assert.equal(pen.ink.children.length, 0);
  assert.deepEqual(plain(pen.highlights().at(-1).requestIds), []);
});

test('undo takes back the newest mark, then the one before', async () => {
  const marks = await fixture();
  const host = hostOf(point(100, 100));
  for (let i = 0; i < 2; i++) {
    await marks.tap(host.x, host.y + i);
    await answered(marks, marks.lastQuery().requestId);
  }
  const [first] = marks.marks.getState().marks;
  assert.equal(marks.marks.undo(), true);
  assert.deepEqual(plain(marks.marks.getState().marks.map(mark => mark.id)), [first.id]);
  assert.deepEqual(plain(marks.highlights().at(-1).requestIds), [first.id]);
  assert.equal(marks.marks.undo(), true);
  assert.deepEqual(plain(marks.marks.getState().marks), []);
  assert.equal(marks.marks.undo(), false, 'nothing left to take back');
});

test('undo goes by when a mark was drawn, not when the frame answered for it', async () => {
  const marks = await fixture();
  const host = hostOf(point(100, 100));
  await marks.tap(host.x, host.y);
  const slow = marks.lastQuery().requestId;
  await marks.tap(host.x, host.y + 40);
  await answered(marks, marks.lastQuery().requestId, 130);
  const [second] = marks.marks.getState().marks;
  assert.equal(marks.marks.undo(), true);
  assert.equal(marks.marks.getState().marks.length, 0, 'the later drawing went, though it was answered first');
  assert.equal(marks.marks.getState().resolving, true, 'the slow one is still on its way');
  await answered(marks, slow);
  assert.equal(marks.marks.getState().marks.length, 1);
  assert.notEqual(marks.marks.getState().marks[0].id, second.id);
});

test('undo with `after` takes only drawing newer than that reading', async () => {
  const marks = await fixture();
  const host = hostOf(point(100, 100));
  await marks.tap(host.x, host.y);
  await answered(marks, marks.lastQuery().requestId);
  const typedAt = marks.marks.getState().drawnStrokes;
  assert.equal(typedAt, 1);
  assert.equal(marks.marks.undo({ after: typedAt }), false, 'nothing drawn since');
  await marks.tap(host.x, host.y + 40);
  await answered(marks, marks.lastQuery().requestId, 130);
  const [, second] = marks.marks.getState().marks;
  marks.marks.remove(second.id);
  assert.equal(marks.marks.undo({ after: typedAt }), false, 'what was drawn since is already gone');
  assert.equal(marks.marks.getState().marks.length, 1, 'and the older mark stays');
});

test('undo leaves a mark a send is holding, until the send lets it go', async () => {
  const marks = await fixture();
  const host = hostOf(point(100, 100));
  await marks.tap(host.x, host.y);
  await answered(marks, marks.lastQuery().requestId);
  const [mark] = marks.marks.getState().marks;
  marks.marks.hold([mark.id]);
  assert.equal(marks.marks.undo(), false, 'the only mark is carried by a send');
  assert.equal(marks.marks.getState().marks.length, 1);
  marks.marks.release([mark.id]);
  assert.equal(marks.marks.undo(), true);
  assert.deepEqual(plain(marks.marks.getState().marks), []);
});

test('an undo with nothing to take leaves a pulsing mark to finish its pulse', async () => {
  const marks = await fixture();
  const host = hostOf(point(100, 100));
  await marks.tap(host.x, host.y);
  await answered(marks, marks.lastQuery().requestId);
  const [mark] = marks.marks.getState().marks;
  marks.marks.hold([mark.id]);
  marks.marks.highlight(mark.id);
  const before = marks.highlights().length;
  assert.equal(marks.marks.undo(), false);
  await marks.clock.advance(5000);
  assert.ok(marks.highlights().length > before, 'the pulse still ends by restoring the outlines');
});

test('undo takes back strokes still being grouped, and a stroke still under the pointer', async () => {
  const marks = await fixture();
  const from = hostOf(point(60, 60));
  const to = hostOf(point(200, 60));
  await marks.draw([from, hostOf(point(130, 60)), to]);
  const before = marks.marks.getState();
  assert.equal(before.drawnStrokes, 1);
  assert.equal(before.resolving, true, 'the stroke waits to see if another joins it');
  assert.equal(marks.marks.undo(), true);
  assert.equal(marks.ink.children.length, 0, 'undo clears the grouped stroke and its preview');
  await marks.clock.advance(2000);
  assert.equal(marks.captures().length, 0, 'the grouped stroke never became a query');
  assert.equal(marks.marks.getState().resolving, false);

  await marks.pointer('pointerdown', from.x, from.y);
  await marks.pointer('pointermove', to.x, to.y);
  assert.equal(marks.marks.getState().drawing, true);
  assert.equal(marks.ink.children.length, 1, 'the active stroke is visible');
  assert.equal(marks.marks.undo(), true);
  assert.equal(marks.marks.getState().drawing, false);
  assert.equal(marks.ink.children.length, 0, 'cancelling the active stroke clears its preview');
  await marks.pointer('pointerup', to.x, to.y);
  await marks.clock.advance(2000);
  assert.equal(marks.captures().length, 0, 'the cancelled stroke draws nothing');
  assert.equal(marks.marks.getState().drawnStrokes, 1);
});

test('undo takes back a mark the frame has not answered for, and its late answer is dropped', async () => {
  const marks = await fixture();
  const host = hostOf(point(100, 100));
  await marks.tap(host.x, host.y);
  const { requestId } = marks.lastQuery();
  assert.equal(marks.marks.getState().resolving, true);
  assert.equal(marks.marks.undo(), true);
  assert.equal(marks.marks.getState().resolving, false);
  await answered(marks, requestId);
  await marks.clock.advance(750);
  assert.deepEqual(plain(marks.marks.getState().marks), []);
});

test('the ink draws the strokes and one numbered badge per mark', async () => {
  const marks = await fixture();
  const strokes = marks.ink.children.filter(child => child.getAttribute('class') === 'modify-mark-strokes');
  assert.equal(strokes.length, 0);

  await marks.tap(hostOf(point(100, 100)).x, hostOf(point(100, 100)).y);
  await marks.answer(marks.lastQuery().requestId, { versionSeq: 2, rect: { x: 90, y: 90, width: 40, height: 10 } });
  await marks.tap(hostOf(point(200, 300)).x, hostOf(point(200, 300)).y);
  await marks.answer(marks.lastQuery().requestId, { versionSeq: 2, rect: { x: 190, y: 290, width: 40, height: 10 } });

  const badges = marks.ink.children.filter(child => child.getAttribute('class') === 'modify-mark-badge');
  assert.equal(badges.length, 2);
  assert.deepEqual(plain(badges.map(badge => badge.children[1].textContent)), ['1', '2']);
  // Token references, not literal colours: the red follows the page's scheme.
  assert.equal(badges[0].children[0].style.fill, 'var(--color-danger)');
  assert.equal(badges[0].children[1].style.fill, 'var(--color-on-danger)');
});

test('a mark keeps its ink coordinates while the stage moves', async () => {
  const marks = await fixture();
  await marks.draw([hostOf(point(40, 200)), hostOf(point(120, 200)), hostOf(point(160, 200))]);
  await marks.clock.advance(260);
  await marks.answer(marks.lastQuery().requestId, { versionSeq: 2, rect: { x: 30, y: 190, width: 140, height: 20 } });
  const before = marks.ink.children[0].children[0].getAttribute('d');

  // The dock narrows the stage: a mark's rect is frame coordinates, so the ink
  // is redrawn through the new scale rather than carried by old pixels.
  marks.page.byId('modify-stage').getBoundingClientRect = () => ({ ...STAGE, width: 130 });
  marks.marks.setVisible(false);
  marks.marks.setVisible(true);
  const after = marks.ink.children[0].children[0].getAttribute('d');
  assert.notEqual(after, before);
  assert.deepEqual(plain(marks.marks.getState().marks[0].rect), { x: 30, y: 190, width: 140, height: 20 });
});

test('ink lands under the finger on a scaled stage', async () => {
  // The ink is inside the stage, so the stage's transform scales it: its own
  // width is the frame's layout width while its box on screen is the stage's.
  const marks = await fixture();
  marks.ink.clientWidth = FRAME_LAYOUT.width;
  const at = { x: STAGE.left + 50, y: STAGE.top + 80 };
  await marks.draw([at, { x: at.x + 20, y: at.y }, { x: at.x + 40, y: at.y }]);
  const d = marks.ink.children[0].children[0].getAttribute('d');
  assert.match(d, new RegExp('^M' + 50 / SCALE + ' ' + 80 / SCALE + ' '), 'host pixels are divided by the stage scale');
});

test('eight marks is the pen\u2019s limit', async () => {
  const marks = await fixture();
  const notifications = [];
  marks.page.document.addEventListener('exhibit:modify-marks-full', event => notifications.push(event.detail));
  const host = hostOf(point(100, 100));
  for (let i = 0; i < 9; i++) {
    await marks.tap(host.x, host.y + i);
    await marks.answer(marks.lastQuery().requestId, { versionSeq: 2, rect: { x: 90, y: 90 + i, width: 10, height: 10 } });
  }
  assert.equal(marks.marks.getState().marks.length, 8);
  assert.deepEqual(plain(notifications), [{ limit: 8 }]);
});

test('dispose takes every listener down', async () => {
  const marks = await fixture();
  const host = hostOf(point(100, 100));
  marks.marks.dispose();
  await marks.tap(host.x, host.y);
  assert.equal(marks.captures().length, 0);
  assert.equal(marks.page.byId('modify-pen').listenerCount('pointerdown'), 0);
});

// ------------------------------------------------------------ geometry units

test('geometry: strokes join only when they are close in time and place', async () => {
  const page = loadPageScript([]);
  const geometry = await page.loadModule(GEOMETRY);
  const first = geometry.strokeOf([point(10, 10), point(60, 10)]);
  const group = { strokes: [first], box: first.box };

  assert.equal(geometry.joinsGroup(group, geometry.strokeOf([point(40, 40), point(70, 40)]), 200), true);
  assert.equal(geometry.joinsGroup(group, geometry.strokeOf([point(40, 40), point(70, 40)]), 400), false);
  assert.equal(geometry.joinsGroup(group, geometry.strokeOf([point(400, 400), point(430, 400)]), 50), false);
  assert.equal(geometry.joinsGroup(null, first, 0), false);
});

test('geometry: the five gestures a person draws', async () => {
  const page = loadPageScript([]);
  const geometry = await page.loadModule(GEOMETRY);
  const classify = points => geometry.classifyStrokes([geometry.strokeOf(points)]);

  assert.equal(classify([point(100, 100), point(101, 100)]).gesture, 'point');
  assert.equal(classify(circlePoints(200, 200, 60)).gesture, 'circle');
  assert.equal(classify([point(40, 200), point(200, 200)]).gesture, 'strike');
  assert.equal(classify([point(40, 200), point(60, 210), point(90, 230), point(120, 260)]).gesture, 'stroke');

  const arrow = classify([point(40, 200), point(120, 200), point(160, 200), point(148, 188), point(160, 200)]);
  assert.equal(arrow.gesture, 'arrow');
  assert.equal(arrow.tip.x, 160);
});

test('geometry: host and frame pixels convert through the stage scale', async () => {
  const page = loadPageScript([]);
  const geometry = await page.loadModule(GEOMETRY);
  const viewport = geometry.viewportOf(STAGE, FRAME_LAYOUT);
  assert.equal(viewport.scale, 0.5);
  assert.equal(viewport.frameWidth, 390);

  assert.deepEqual(plain(geometry.hostToFramePoint(point(110, 220), viewport)), point(200, 400));
  assert.deepEqual(plain(geometry.frameToHostPoint(point(200, 400), viewport)), point(110, 220));
  assert.deepEqual(
    plain(geometry.hostToFrameRect({ x: 10, y: 20, width: 100, height: 50 }, viewport)),
    { x: 0, y: 0, width: 200, height: 100 }
  );
  assert.equal(geometry.clampRectToViewport({ x: -20, y: 700, width: 100, height: 200 }, { width: 390, height: 800 }).height, 100);
  assert.equal(geometry.clampRectToViewport({ x: 500, y: 0, width: 100, height: 100 }, { width: 390, height: 800 }), null);
});

test('geometry: the region probe grid is bounded and inset', async () => {
  const page = loadPageScript([]);
  const geometry = await page.loadModule(GEOMETRY);
  const points = geometry.sampleRegionPoints({ x: 100, y: 200, width: 50, height: 50 }, 5);
  assert.equal(points.length, 25);
  for (const probe of points) {
    assert.ok(probe.x > 100 && probe.x < 150);
    assert.ok(probe.y > 200 && probe.y < 250);
  }
  assert.equal(geometry.sampleRegionPoints({ x: 0, y: 0, width: 10, height: 10 }, 1).length, 1);
});
