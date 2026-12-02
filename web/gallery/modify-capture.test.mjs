import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { runInNewContext } from 'node:vm';

const source = readFileSync(new URL('../../internal/render/snippet.go', import.meta.url), 'utf8');
const template = name => source.match(new RegExp('const ' + name + ' = `([\\s\\S]*?)`'))[1];
const origin = 'https://app.test';
// Execute the same script the renderer formats, behind its message listener.
const script = template('snippetTemplate')
  .replace('%q', JSON.stringify(origin))
  .replace('%s', () => template('modifyCaptureTemplate').replace('%s', '5').replaceAll('%%', '%'))
  .replace(/^<script>|<\/script>$/g, '');

function box(x, y, width, height) {
  return { x, y, width, height, left: x, top: y, right: x + width, bottom: y + height };
}

function scene(populate) {
  const nodes = [];
  function element(id, rect, parentElement, tagName = 'DIV') {
    const node = {
      id, nodeType: 1, tagName, parentElement, classList: [], textContent: id,
      getBoundingClientRect: () => rect,
      contains(other) {
        for (; other; other = other.parentElement) if (other === node) return true;
        return false;
      },
    };
    nodes.unshift(node);
    return node;
  }
  const documentElement = element('root', box(0, 0, 450, 400));
  const body = element('body', box(0, 0, 450, 400), documentElement);
  if (populate) populate((id, rect, parent = body, tag) => element(id, rect, parent, tag));
  else {
    const wrapper = element('wrapper', box(15, 12, 415, 300), body);
    const row = element('row', box(40, 80, 320, 50), wrapper);
    for (let i = 0; i < 4; i++) {
      const card = element(`card-${i + 1}`, box(56 + 76 * i, 91, 60, 28), row, i === 0 ? 'BUTTON' : 'ARTICLE');
      element(i === 0 ? 'label' : `label-${i + 1}`, box(68 + 76 * i + (i > 1 ? 11 : 0), 100, 26, 10), card, 'SPAN');
    }
    element('small', box(40, 180, 18, 18), wrapper, 'BUTTON');
    element('lower', box(100, 245, 50, 25), wrapper, 'BUTTON');
  }
  const replies = [], handlers = [];
  let hitTests = 0, pictureSource;
  const parent = { postMessage: (reply, targetOrigin) => {
    assert.equal(targetOrigin, origin);
    replies.push(JSON.parse(JSON.stringify(reply)));
  } };
  const window = { parent, innerWidth: 450, innerHeight: 400, addEventListener: (_, handler) => handlers.push(handler) };
  const document = {
    body, documentElement,
    createElement(tag) {
      assert.equal(tag, 'canvas');
      return {
        getContext: () => ({ drawImage: source => { pictureSource = source.id; } }),
        toDataURL: () => 'data:image/png;base64,canvas-picture',
      };
    },
    elementFromPoint(x, y) {
      hitTests++;
      return nodes.find(node => {
        const r = node.getBoundingClientRect();
        return x >= r.left && x < r.right && y >= r.top && y < r.bottom;
      });
    },
  };
  runInNewContext(script, { window, document, setTimeout, clearTimeout });
  return {
    get pictureSource() { return pictureSource; },
    capture(rect, outline, { from = parent, at = origin } = {}) {
      const query = { kind: 'region', rect };
      if (outline !== undefined) query.outline = outline;
      const message = { origin: at, source: from, data: { __exSnippet: 'modify-query', requestId: 'ring', query } };
      const before = replies.length;
      hitTests = 0;
      for (const listener of handlers) listener(message);
      assert.ok(hitTests <= 169, `bounded probe count: ${hitTests}`);
      return replies[before];
    },
  };
}

function polygon(...pairs) {
  return pairs.map(([x, y]) => ({ x, y }));
}

function targets(reply) {
  return reply.elements.map(element => element.id).sort();
}

test('lasso names the button inside it, including when the stroke has an open gap', () => {
  const frame = scene();
  const rect = box(47, 83, 76, 44);
  const open = polygon([52, 94], [60, 84], [113, 84], [121, 93], [121, 118], [111, 126], [60, 126], [51, 117]);
  const reply = frame.capture(rect, open);
  assert.deepEqual(targets(reply), ['card-1']);
  assert.equal(reply.elements[0].coverage, 1);
  assert.deepEqual(reply.rect, { x: 47, y: 83, width: 76, height: 44 });
  assert.equal(reply.versionSeq, 5);
});

test('lasso fitted around the whole row names the row', () => {
  const reply = scene().capture(box(33, 74, 334, 62),
    polygon([38, 85], [48, 76], [350, 76], [365, 85], [365, 124], [350, 134], [47, 134], [38, 123]));
  assert.deepEqual(targets(reply), ['row']);
});

test('lasso selects two cards and excludes a half-covered neighbour and large containers', () => {
  const reply = scene().capture(box(49, 83, 232, 44),
    polygon([51, 86], [277, 86], [239, 97], [239, 125], [51, 125]));
  assert.deepEqual(targets(reply), ['card-1', 'card-2']);
});

test('lasso rejects elements inside the bounding box but outside a concave outline', () => {
  const reply = scene().capture(box(32, 82, 194, 207),
    polygon([32, 83], [124, 83], [124, 130], [73, 130], [73, 278], [226, 278], [226, 288], [32, 288]));
  assert.deepEqual(targets(reply), ['card-1', 'small']);
});

test('small targets tolerate a clipped edge when the ring covers their center and a majority', () => {
  const reply = scene().capture(box(29, 173, 24, 32), polygon([30, 175], [50.3, 175], [50.3, 203], [30, 203]));
  assert.deepEqual(targets(reply), ['small']);
  assert.ok(reply.elements[0].coverage > 0.5 && reply.elements[0].coverage < 0.6);
});

function ellipse(x, y, rx, ry, turns = 1) {
  return Array.from({ length: 64 }, (_, i) => {
    const angle = 0.3 + 2 * Math.PI * turns * i / 63;
    return { x: x + rx * Math.cos(angle), y: y + ry * Math.sin(angle) };
  });
}

test('lasso falls back to the deepest containing element with actual outline coverage', () => {
  const frame = scene(add => {
    const wrapper = add('article', box(5, 5, 440, 390));
    add('heading', box(16, 30, 368, 40), wrapper, 'H1');
    add('chart', box(10, 85, 380, 300), wrapper, 'CANVAS');
  });
  for (const ry of [16, 28]) {
    const heading = frame.capture(box(20, 50 - ry, 100, 2 * ry), ellipse(70, 50, 50, ry));
    assert.deepEqual(targets(heading), ['heading']);
    const expected = ry === 16 ? 0.17 : 0.25;
    assert.ok(Math.abs(heading.elements[0].coverage - expected) <= 0.015);
  }
  const chart = frame.capture(box(140, 180, 120, 100), ellipse(200, 230, 60, 50));
  assert.deepEqual(targets(chart), ['chart']);
  assert.equal(chart.elements[0].coverage, 0.08);
  assert.equal(frame.pictureSource, 'chart');
  assert.deepEqual(chart.image, { data: 'canvas-picture', mimeType: 'image/png' });
});

test('lasso keeps the interior filled after 1.6 or 2 turns', () => {
  for (const turns of [1, 1.6, 2]) {
    const reply = scene().capture(box(43, 79, 86, 52), ellipse(86, 105, 43, 26, turns));
    assert.deepEqual(targets(reply), ['card-1']);
    assert.equal(reply.elements[0].coverage, 1);
  }
});

test('loose elliptical rings name a whole card over its title and text', () => {
  const frame = scene(add => {
    const card = add('card', box(100, 140, 200, 120), undefined, 'ARTICLE');
    add('title', box(112, 152, 176, 24), card, 'H3');
    add('text', box(112, 186, 176, 60), card, 'P');
  });
  for (const margin of [1.1, 1.2, 1.35]) {
    const rx = 142 * margin, ry = 86 * margin;
    const reply = frame.capture(box(200 - rx, 200 - ry, 2 * rx, 2 * ry), ellipse(200, 200, rx, ry));
    assert.deepEqual(targets(reply), ['card']);
    assert.equal(reply.elements[0].coverage, 1);
  }
});

test('a dense grid of sampled leaves leaves room to find their container', () => {
  const frame = scene(add => {
    const grid = add('grid', box(40, 60, 260, 260));
    for (let row = 0; row < 13; row++) {
      for (let column = 0; column < 13; column++) {
        add(`cell-${row}-${column}`, box(40 + column * 20, 60 + row * 20, 20, 20), grid);
      }
    }
  });
  const reply = frame.capture(box(40, 60, 260, 260), polygon([40, 60], [300, 60], [300, 320], [40, 320]));
  assert.deepEqual(targets(reply), ['grid']);
});

test('lasso accepts bounded offscreen vertices and restricts its capture to the viewport', () => {
  const reply = scene().capture(box(-30, 178, 91, 36), polygon([-25, 179], [60, 179], [60, 210], [-25, 210]));
  assert.deepEqual(targets(reply), ['small']);
  assert.equal(reply.rect.x, 0);
});

test('malformed outlines yield no targets and the message remains origin and source gated', () => {
  const frame = scene(), rect = box(47, 83, 76, 44);
  const outline = polygon([48, 84], [123, 84], [123, 126], [48, 126]);
  assert.equal(frame.capture(rect, outline, { at: 'https://other.test' }), undefined);
  assert.equal(frame.capture(rect, outline, { from: {} }), undefined);
  for (const invalid of [outline.slice(0, 2), Array(65).fill(outline[0]),
    [...outline, { x: Infinity, y: 80 }], [...outline, { x: 120, y: 100001 }], null]) {
    assert.deepEqual(targets(frame.capture(rect, invalid)), []);
  }
  assert.deepEqual(targets(frame.capture(rect)), ['label'], 'box queries retain their existing ranking');
});
