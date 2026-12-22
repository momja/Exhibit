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

function scene(populate, { width = 450, height = 400, devicePixelRatio = 1, picture = {} } = {}) {
  const nodes = [];
  function element(id, rect, parentElement, tagName = 'DIV') {
    const node = {
      id, nodeType: 1, tagName, parentElement, children: [], classList: [], textContent: id,
      // A leaf with words shows only them; any other element paints its box.
      get childNodes() { return node.words ? [{ nodeType: 3, data: id, box: node.words }] : node.children; },
      getBoundingClientRect: () => rect,
      contains(other) {
        for (; other; other = other.parentElement) if (other === node) return true;
        return false;
      },
    };
    parentElement?.children.push(node);
    nodes.unshift(node);
    return node;
  }
  const documentElement = element('root', box(0, 0, width, height));
  const body = element('body', box(0, 0, width, height), documentElement);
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
  const window = { parent, innerWidth: width, innerHeight: height, devicePixelRatio, addEventListener: (_, handler) => handlers.push(handler) };
  const document = {
    body, documentElement,
    createRange() {
      let text;
      return { selectNodeContents(node) { text = node; }, getBoundingClientRect: () => text.box };
    },
    createElement(tag) {
      if (picture.createElement) return picture.createElement(tag);
      assert.equal(tag, 'canvas');
      return {
        getContext: () => ({ drawImage: source => { pictureSource = source.id; } }),
        toDataURL: () => 'data:image/png;base64,canvas-picture',
      };
    },
    elementFromPoint(x, y) {
      hitTests++;
      return nodes.find(node => {
        if (node.visibility === 'hidden' || node.clippedByScroller) return false;
        const r = node.getBoundingClientRect();
        return x >= r.left && x < r.right && y >= r.top && y < r.bottom;
      });
    },
  };
  const getComputedStyle = picture.getComputedStyle ?? (node => ({
    visibility: node.visibility ?? 'visible', opacity: '1', overflow: 'visible', boxShadow: 'none', backgroundImage: 'none',
    backgroundColor: node.words || node.unpainted ? 'rgba(0, 0, 0, 0)' : 'white',
  }));
  runInNewContext(script, { window, document, getComputedStyle, performance, setTimeout, clearTimeout, ...picture.globals });
  return {
    get pictureSource() { return pictureSource; },
    capture(rect, outline, { from = parent, at = origin } = {}) {
      const query = { kind: 'region', rect };
      if (outline !== undefined) query.outline = outline;
      const message = { origin: at, source: from, data: { __exSnippet: 'modify-query', requestId: 'ring', query } };
      const before = replies.length;
      hitTests = 0;
      for (const listener of handlers) listener(message);
      assert.ok(hitTests <= 169 + 384, `bounded probe count: ${hitTests}`);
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

function captureEllipse(frame, x, y, rx, ry) {
  return frame.capture(box(x - rx, y - ry, 2 * rx, 2 * ry), ellipse(x, y, rx, ry));
}

const partialWrappers = [
  { count: 3, selected: 2, tag: 'ARTICLE', parent: box(20, 300, 360, 100),
    child: i => box(28 + 118 * i, 308, 108, 84), ring: [141, 350, 132, 62] },
  { count: 3, selected: 2, tag: 'LI', parent: box(20, 200, 360, 180),
    child: i => box(20, 200 + 60 * i, 360, 60), ring: [200, 260, 195, 70] },
  ...[[4, 3, 1.25], [5, 4, 1.1]].map(([count, selected, margin]) => {
    const width = (352 - 6 * (count - 1)) / count;
    const half = (width * selected + 6 * (selected - 1)) / 2;
    return { count, selected, tag: 'BUTTON', parent: box(20, 300, 360, 60),
      child: i => box(24 + i * (width + 6), 308, width, 44),
      ring: [24 + half, 330, half * margin, 22 * margin * 1.15] };
  }),
];

for (const { count, selected, tag, parent, child, ring } of partialWrappers) {
  test('lasso names ' + selected + ' of ' + count + ' ' + tag + ' children inside a partial wrapper', () => {
    const frame = scene(add => {
      const wrapper = add('wrapper', parent);
      for (let i = 0; i < count; i++) add('item-' + i, child(i), wrapper, tag);
    }, { width: 400, height: 800 });
    const expected = Array.from({ length: selected }, (_, i) => 'item-' + i);
    assert.deepEqual(targets(captureEllipse(frame, ...ring)), expected);
  });
}

test('lasso names a whole list when oval corners clip individual row values', () => {
  const frame = scene(add => {
    const card = add('card', box(16, 36, 358, 458));
    for (let i = 0; i < 10; i++) {
      const y = 45 + 44 * i;
      const row = add('row-' + i, box(29, y, 332, 44), card);
      add('label-' + i, box(29, y + 14, 95, 16), row, 'SPAN');
      add('value-' + i, box(318, y + 14, 43, 16), row, 'B');
    }
  }, { width: 390, height: 700 });
  assert.deepEqual(targets(captureEllipse(frame, 195, 265, 179 * 1.15, 229 * 1.15)), ['card']);
});

test('lasso around four of five rows rejects both tbody and table', () => {
  const frame = scene(add => {
    const table = add('table', box(10, 200, 380, 160), undefined, 'TABLE');
    const body = add('tbody', box(10, 200, 380, 160), table, 'TBODY');
    for (let i = 0; i < 5; i++) add('row-' + i, box(10, 200 + 32 * i, 380, 32), body, 'TR');
  }, { width: 400, height: 800 });
  assert.deepEqual(targets(captureEllipse(frame, 200, 264, 224, 90)), ['row-0', 'row-1', 'row-2', 'row-3']);
});

test('lasso around part of a button row also rejects a second wrapper', () => {
  const frame = scene(add => {
    const section = add('section', box(20, 300, 360, 60), undefined, 'SECTION');
    const row = add('row', box(20, 300, 360, 60), section);
    const width = (352 - 6 * 5) / 6;
    for (let i = 0; i < 6; i++) add('button-' + i, box(24 + i * (width + 6), 308, width, 44), row, 'BUTTON');
  }, { width: 400, height: 800 });
  const half = ((352 - 6 * 5) * 5 / 6 + 6 * 4) / 2;
  const selected = targets(captureEllipse(frame, 24 + half, 330, half * 1.25, 33));
  assert.equal(selected.length, 4);
  assert.ok(selected.every(id => /^button-[0-4]$/.test(id)), selected.join(', '));
});

test('lasso prefers a button even if its badge extends past its bounds', () => {
  const frame = scene(add => {
    const button = add('button', box(150, 180, 100, 48), undefined, 'BUTTON');
    add('badge', box(240, 172, 18, 18), button, 'SPAN');
  });
  for (const [rx, ry] of [[68, 40], [75, 42]]) {
    assert.deepEqual(targets(captureEllipse(frame, 204, 202, rx, ry)), ['button']);
  }
});

test('lasso prefers a card with a little corner overflow', () => {
  const frame = scene(add => {
    const card = add('card', box(60, 200, 280, 140), undefined, 'ARTICLE');
    add('title', box(76, 216, 200, 24), card, 'H3');
    add('text', box(76, 250, 248, 70), card, 'P');
    add('badge', box(326, 190, 26, 22), card, 'SPAN');
  });
  assert.deepEqual(targets(captureEllipse(frame, 204, 265, 185, 102)), ['card']);
});

test('lasso around a scroll panel ignores rows clipped by the scroll edge', () => {
  const frame = scene(add => {
    const panel = add('panel', box(20, 100, 360, 240));
    for (let i = 0; i < 9; i++) {
      const row = add('row-' + i, box(20, 100 + 48 * i, 360, 48), panel);
      row.clippedByScroller = i >= 5;
    }
  }, { width: 400, height: 800 });
  assert.deepEqual(targets(captureEllipse(frame, 200, 220, 205, 140)), ['panel']);
});

test('lasso around a dense list still names the list when child checks run out', () => {
  const frame = scene(add => {
    const list = add('list', box(20, 100, 360, 600), undefined, 'UL');
    for (let i = 0; i < 400; i++) add('item-' + i, box(20, 100 + 1.5 * i, 360, 1.5), list, 'LI');
  }, { width: 400, height: 800 });
  assert.deepEqual(targets(captureEllipse(frame, 200, 400, 215, 350)), ['list']);
});

test('lasso names the image or the whole figure according to whether the caption is enclosed', () => {
  const frame = scene(add => {
    const figure = add('figure', box(60, 200, 280, 260), undefined, 'FIGURE');
    add('image', box(70, 210, 260, 170), figure, 'IMG');
    add('caption', box(70, 392, 260, 56), figure, 'FIGCAPTION');
  }, { width: 400, height: 800 });
  assert.deepEqual(targets(captureEllipse(frame, 200, 295, 168, 112)), ['image']);
  assert.deepEqual(targets(captureEllipse(frame, 200, 330, 200, 182)), ['figure']);
});

test('a notch that leaves out a visible child keeps the wrapper from winning', () => {
  const frameWith = visibility => scene(add => {
    const wrapper = add('wrapper', box(40, 40, 320, 320));
    add('chosen', box(60, 70, 160, 80), wrapper);
    add('omitted', box(265, 260, 30, 30), wrapper).visibility = visibility;
  });
  const notch = polygon([40, 40], [360, 40], [360, 360], [305, 360], [305, 245],
    [255, 245], [255, 360], [40, 360]);
  const capture = visibility => targets(frameWith(visibility).capture(box(40, 40, 320, 320), notch));
  assert.deepEqual(capture('visible'), ['chosen']);
  assert.deepEqual(capture('hidden'), ['wrapper']);
});

test('a ring that stops short of the last child names the ones it holds', () => {
  const frame = scene(add => {
    const row = add('row', box(20, 100, 360, 60));
    add('chosen', box(27, 108, 260, 44), row, 'BUTTON');
    add('omitted', box(340, 108, 32, 44), row, 'BUTTON');
  });
  assert.deepEqual(targets(captureEllipse(frame, 169, 130, 170, 96)), ['chosen']);
});

test('a ring around short text in a full-width block names that text alone', () => {
  const frame = scene(add => {
    const card = add('card', box(16, 40, 418, 120));
    add('title', box(32, 56, 386, 24), card, 'H3').words = box(32, 58, 90, 20);
    add('text', box(32, 88, 386, 20), card, 'P').words = box(32, 90, 340, 16);
  });
  const reply = captureEllipse(frame, 77, 68, 58, 22);
  assert.deepEqual(targets(reply), ['title']);
  assert.equal(reply.elements[0].coverage, 1);
});

test('a ring around a row names the row, even when its ends are clipped', () => {
  const frame = scene(add => {
    const list = add('list', box(16, 40, 418, 180), undefined, 'UL');
    for (let i = 0; i < 3; i++) {
      const row = add('row-' + i, box(16, 40 + 60 * i, 418, 60), list, 'LI');
      row.unpainted = true;
      add('date-' + i, box(30, 60 + 60 * i, 70, 20), row, 'SPAN');
      add('note-' + i, box(130, 50 + 60 * i, 150, 40), row, 'SPAN');
      add('delete-' + i, box(392, 58 + 60 * i, 24, 24), row, 'BUTTON');
    }
  });
  assert.deepEqual(targets(captureEllipse(frame, 223, 130, 210, 34)), ['row-1']);
});

test('two rows of a list that runs off the screen are not the whole list', () => {
  const frame = scene(add => {
    const list = add('list', box(16, 280, 418, 1200), undefined, 'UL');
    for (let i = 0; i < 20; i++) add('row-' + i, box(16, 280 + 60 * i, 418, 60), list, 'LI');
  });
  assert.deepEqual(targets(frame.capture(box(8, 274, 434, 126),
    polygon([10, 276], [440, 276], [440, 400], [10, 400]))), ['row-0', 'row-1']);
});

test('an ellipse around a dense grid can clip its corners and still name the grid', () => {
  const frame = scene(add => {
    const grid = add('grid', box(0, 0, 390, 780));
    for (let row = 0; row < 20; row++) {
      for (let column = 0; column < 14; column++) {
        add('cell-' + row + '-' + column, box(5 + 27 * column, 5 + 38 * row, 26, 37), grid);
      }
    }
  }, { width: 400, height: 800 });
  const reply = captureEllipse(frame, 200, 390, 199, 389);
  assert.deepEqual(targets(reply), ['grid']);
  assert.ok(reply.elements[0].coverage >= 0.8 && reply.elements[0].coverage < 0.85);
});

test('a finger-sized ring names a thin line with or without a wrapper', () => {
  for (const wrapped of [false, true]) {
    for (const height of [20, 24, 28]) {
      const frame = scene(add => {
        const wrapper = wrapped ? add('main', box(0, 0, 450, 400), undefined, 'MAIN') : undefined;
        add('line', box(16, 200, 368, height), wrapper, 'P');
      });
      for (const ry of [22, 28, 34]) {
        const reply = captureEllipse(frame, 110, 200 + height / 2, 45, ry);
        assert.deepEqual(targets(reply), ['line'], height + 'px line, ' + 2 * ry + 'px ring, wrapped=' + wrapped);
        assert.ok(reply.elements[0].coverage < 0.3);
      }
    }
  }
});

test('the lasso fallback can name both sections where the ring crosses a boundary', () => {
  const frame = scene(add => {
    const main = add('main', box(0, 0, 450, 400), undefined, 'MAIN');
    add('top', box(0, 35, 450, 165), main, 'SECTION');
    add('bottom', box(0, 200, 450, 165), main, 'SECTION');
  });
  assert.deepEqual(targets(captureEllipse(frame, 200, 200, 80, 70)), ['bottom', 'top']);
});

test('the lasso keeps the deepest containing element when probes are split among its children', () => {
  const frame = scene(add => {
    const wrapper = add('wrapper', box(20, 60, 410, 280));
    const card = add('card', box(60, 100, 280, 220), wrapper, 'ARTICLE');
    for (let i = 0; i < 14; i++) add('strip-' + i, box(60 + 20 * i, 100, 20, 220), card);
  });
  assert.deepEqual(targets(captureEllipse(frame, 200, 200, 80, 40)), ['card']);
});

test('a ring in blank space inside a viewport-sized app root stays region-only', () => {
  for (const top of [0, 28]) {
    const frame = scene(add => {
      const root = add('app', box(0, top, 450, 400));
      add('title', box(20, top + 20, 360, 40), root, 'H1');
    });
    const reply = captureEllipse(frame, 200, 230, 60, 50);
    assert.deepEqual(targets(reply), []);
    assert.ok(!reply.image);
  }
});

test('lasso names a heading or chart under the ring with actual outline coverage', () => {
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

// The fake clock charges for each computed style read, so timing does not
// depend on the machine running the test.
test('picture work stops during style copying and still replies with the target', () => {
  let now = 0, styled = 0;
  let cloned = false, serialized = false;
  const frame = scene(add => {
    const card = add('card', box(30, 60, 300, 240));
    for (let i = 0; i < 30; i++) add('row-' + i, box(40, 70 + i * 7, 280, 7), card);
    card.cloneNode = () => {
      cloned = true;
      return {
        children: card.children.map(() => ({ children: [], setAttribute() {} })),
        setAttribute() {},
        style: { setProperty() {} },
      };
    };
  }, { picture: {
    getComputedStyle() {
      if (cloned) {
        now += 100;
        styled++;
      }
      return Object.assign([], { visibility: 'visible', opacity: '1', backgroundColor: 'white' });
    },
    globals: {
      performance: { now: () => now },
      XMLSerializer: class { serializeToString() { serialized = true; throw new Error('No picture'); } },
    },
  } });
  const reply = frame.capture(box(29, 59, 302, 242),
    polygon([29, 59], [331, 59], [331, 301], [29, 301]));
  assert.deepEqual(targets(reply), ['card']);
  assert.equal(reply.image, undefined);
  assert.ok(styled > 0 && styled < 31, `copied ${styled} styles`);
  assert.equal(serialized, false);
});

test('pictures encode oversized nested canvases at their output resolution', () => {
  for (const size of [2000, 2600]) {
    const encoded = [], drawn = [], timers = [];
    const densePNG = 'data:image/png;base64,' + 'A'.repeat(65_000);
    let embedded;
    const frame = scene(add => {
      const card = add('card', box(30, 60, 300, 240));
      const chart = add('chart', box(50, 100, 260, 180), card, 'CANVAS');
      chart.width = chart.height = size;
      chart.toDataURL = () => {
        encoded.push([size, size]);
        return 'data:image/png;base64,original';
      };
      card.cloneNode = () => ({
        children: [{
          tagName: 'CANVAS', children: [],
          setAttribute() {},
          getAttribute: () => '',
          replaceWith: node => { embedded = node.src; },
        }],
        setAttribute() {},
        style: { setProperty() {} },
      });
    }, { devicePixelRatio: 3, picture: {
      createElement(tag) {
        if (tag === 'img') return { setAttribute(name, value) { this[name] = value; } };
        return {
          getContext() {
            return { drawImage: source => { drawn.push([source.id ?? 'svg', this.width, this.height]); } };
          },
          toDataURL() {
            encoded.push([this.width, this.height]);
            return encoded.length === 1 ? densePNG : 'data:image/png;base64,pixels';
          },
        };
      },
      globals: {
        XMLSerializer: class { serializeToString() { return ''; } },
        Image: class { set src(_) { this.onload(); } },
        setTimeout(callback, ms) {
          timers.push(ms);
          if (ms === 60) callback();
        },
        clearTimeout() {},
      },
    } });
    const reply = frame.capture(box(29, 59, 302, 242),
      polygon([29, 59], [331, 59], [331, 301], [29, 301]));
    assert.deepEqual(targets(reply), ['card']);
    assert.equal(embedded, densePNG);
    assert.deepEqual(encoded, [[178, 178], [300, 240]]);
    assert.deepEqual(drawn, [['chart', 178, 178], ['svg', 300, 240], ['svg', 300, 240]]);
    assert.deepEqual(timers, [400, 60]);
    assert.equal(reply.image.data, 'pixels');
  }
});

test('a canvas target larger than the DOM clone cap is still rasterized at the picture size', () => {
  let output;
  const frame = scene(add => {
    add('chart', box(0, 0, 5000, 2500), undefined, 'CANVAS');
  }, { picture: {
    createElement: () => ({
      getContext() { return { drawImage: (_source, _x, _y, width, height) => { output = [width, height]; } }; },
      toDataURL: () => 'data:image/png;base64,pixels',
    }),
  } });
  const reply = frame.capture(box(150, 130, 60, 60));
  assert.deepEqual(targets(reply), ['chart']);
  assert.deepEqual(output, [1200, 600]);
  assert.equal(reply.image.data, 'pixels');
});
