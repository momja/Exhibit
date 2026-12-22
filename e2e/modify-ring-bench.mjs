/* How well does circling something in Modify pick what was circled?
 *
 * Draws thousands of imprecise rings around known targets on real artifacts in
 * Chromium, sends each through the shipped classifier (modify-geometry.js) and
 * the shipped frame resolver (snippet.go), and compares the answer with the
 * target the ring was drawn around.
 *
 *   node modify-ring-bench.mjs [--source REPO] [--pages DIR] [--profile tune|held-out]
 *                              [--failures N] [--json FILE]
 *
 * --source measures another checkout's code, so two versions can be compared on
 * identical rings. --pages takes a directory of .html artifacts instead of the
 * repository's samples. Everything is seeded; a run is repeatable.
 */
import { existsSync, readFileSync, readdirSync, writeFileSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { parseArgs } from 'node:util';
import { chromium } from '@playwright/test';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const { values: options } = parseArgs({ options: {
  source: { type: 'string', default: path.join(HERE, '..') },
  pages: { type: 'string' },
  profile: { type: 'string', default: 'tune' },
  failures: { type: 'string', default: '0' },
  json: { type: 'string' },
} });

const HOST = 'http://host.test';
const RENDER = 'http://render.test';
const VIEWS = [{ name: 'phone', width: 390, height: 720 }, { name: 'desktop', width: 1100, height: 760 }];
const MAX_SCROLLS = 3;
const TARGETS_PER_KIND = 6;
const PARALLEL_PAGES = 4;

// Margins are the space a hand leaves between the thing and the ink, in CSS
// pixels. `slip` moves each side separately, so some sides cut into the target
// or into a neighbour. `power` 2 is an ellipse; higher is a rounded rectangle.
const PROFILES = {
  tune: { seed: 0x51a7c3, rings: 3, margin: [3, 16], slip: 4, power: [2, 3.6], wobble: 0.025, tilt: 0.05, sweep: [0.86, 1.12] },
  'held-out': { seed: 0xc0ffee, rings: 3, margin: [2, 20], slip: 5, power: [2, 4.5], wobble: 0.035, tilt: 0.07, sweep: [0.82, 1.2] },
};
const profile = PROFILES[options.profile];
if (!profile) throw new Error(`Unknown profile ${options.profile}`);

function random(seed) {
  return () => {
    seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
    return seed / 2 ** 32;
  };
}

function hash(text) {
  let value = 2166136261;
  for (const char of text) value = Math.imul(value ^ char.codePointAt(0), 16777619) >>> 0;
  return value;
}

function drawRing(box, roll) {
  const between = ([min, max]) => min + (max - min) * roll();
  const normal = () => Math.sqrt(-2 * Math.log(1 - roll())) * Math.cos(2 * Math.PI * roll());
  const margin = between(profile.margin);
  const [left, top, right, bottom] = Array.from({ length: 4 }, () => margin + profile.slip * normal());
  const width = Math.max(14, box.width + left + right), height = Math.max(14, box.height + top + bottom);
  const cx = box.x - left + width / 2, cy = box.y - top + height / 2;
  const power = between(profile.power), tilt = profile.tilt * normal() * Math.min(1, height / width);
  const start = 2 * Math.PI * roll(), sweep = 2 * Math.PI * between(profile.sweep) * (roll() < 0.5 ? -1 : 1);
  const waves = [2, 3, 5].map(cycles => ({ cycles, phase: 2 * Math.PI * roll(), size: profile.wobble * normal() }));
  const steps = Math.round(Math.max(24, Math.min(110, (width + height) / 6)));
  return Array.from({ length: steps }, (_, i) => {
    const angle = start + sweep * i / (steps - 1);
    const cos = Math.cos(angle), sin = Math.sin(angle);
    const reach = 1 + waves.reduce((sum, wave) => sum + wave.size * Math.sin(wave.cycles * angle + wave.phase), 0);
    const x = reach * width / 2 * Math.sign(cos) * Math.abs(cos) ** (2 / power);
    const y = reach * height / 2 * Math.sign(sin) * Math.abs(sin) ** (2 / power);
    return { x: cx + x - y * tilt, y: cy + y + x * tilt };
  });
}

// ------------------------------------------------------------- code under test
async function loadSubject(root) {
  const geometry = await import(path.resolve(root, 'web/gallery/modify-geometry.js'));
  const go = readFileSync(path.join(root, 'internal/render/snippet.go'), 'utf8');
  const template = name => go.match(new RegExp('const ' + name + ' = `([\\s\\S]*?)`'))[1];
  const drawing = 'rasterizeMark(node, finishReply, expired);';
  const capture = template('modifyCaptureTemplate').replace('%s', '1').replaceAll('%%', '%');
  if (!capture.includes(drawing)) throw new Error('The mark picture call moved; update the benchmark');
  // Pictures do not affect the choice and take most of each reply's time.
  const script = template('snippetTemplate').replace('%q', JSON.stringify(HOST))
    .replace('%s', () => capture.replace(drawing, 'reply.took = performance.now() - ringStarted; finishReply(null);').replace('function answerQuery(data) {', 'var ringStarted; function answerQuery(data) { ringStarted = performance.now();'));
  return { geometry, script };
}

// The same query modify-marks.js sends for a finished stroke.
function queryFor(geometry, points, view) {
  const stroke = geometry.strokeOf(points);
  const verdict = geometry.classifyStrokes([stroke]);
  const rect = geometry.clampRectToViewport(geometry.padRect(stroke.box, 4), view);
  if (!rect) return null;
  const query = verdict.gesture === 'point' || verdict.gesture === 'arrow'
    ? { kind: 'point', tip: verdict.tip, rect } : { kind: 'region', rect };
  if (verdict.outline) query.outline = verdict.outline;
  return { gesture: verdict.gesture, query };
}

// ------------------------------------------------------------------- the pages
function pageSources() {
  if (options.pages) {
    return readdirSync(options.pages).filter(name => name.endsWith('.html')).sort()
      .map(name => ({ name: name.replace(/\.html$/, ''), html: readFileSync(path.join(options.pages, name), 'utf8'), state: {} }));
  }
  const samples = path.join(HERE, '../dev/samples');
  return readdirSync(samples).sort().filter(name => existsSync(path.join(samples, name, 'artifact.html'))).map(name => {
    const state = path.join(samples, name, 'state.json');
    return {
      name,
      html: readFileSync(path.join(samples, name, 'artifact.html'), 'utf8'),
      state: existsSync(state) ? JSON.parse(sampleDates(readFileSync(state, 'utf8'))) : {},
    };
  });
}

// Fixed dates keep a run repeatable. They match scripts/seed-samples.py's form.
function sampleDates(text) {
  const day = offset => new Date(Date.UTC(2026, 5, 15 + offset)).toISOString().slice(0, 10);
  return text.replace(/\{\{date:(-?\d+)\}\}/g, (_, n) => day(Number(n))).replace(/\{\{monday:(-?\d+)\}\}/g, (_, n) => day(7 * n));
}

// Runs in the artifact. It decides what a person could mean without using any
// of the resolver's code: an "atom" is one visible thing, and a target is any
// element or run of like siblings, described by the atoms it shows.
function installTruth() {
  const PAINTED = /^(IMG|CANVAS|VIDEO|INPUT|SELECT|TEXTAREA|PROGRESS|METER|IFRAME|HR|path|rect|circle|ellipse|line|polyline|polygon)$/;
  const CONTROL = 'button, a[href], input, select, textarea, summary, [role=button]';
  const union = boxes => {
    const x = Math.min(...boxes.map(b => b.x)), y = Math.min(...boxes.map(b => b.y));
    return { x, y, width: Math.max(...boxes.map(b => b.x + b.width)) - x, height: Math.max(...boxes.map(b => b.y + b.height)) - y };
  };
  const plain = r => ({ x: r.left, y: r.top, width: r.width, height: r.height });
  const paints = style => (style.backgroundColor !== 'rgba(0, 0, 0, 0)' && style.backgroundColor !== 'transparent') ||
    style.backgroundImage !== 'none' || style.boxShadow !== 'none' ||
    ['Top', 'Right', 'Bottom', 'Left'].filter(side => parseFloat(style[`border${side}Width`]) > 0).length > 2;
  const inView = b => b.width > 0 && b.height > 0 && b.x >= 0 && b.y >= 0 && b.x + b.width <= innerWidth && b.y + b.height <= innerHeight;
  const centerIn = (inner, outer) => inner && inner.x + inner.width / 2 > outer.x && inner.x + inner.width / 2 < outer.x + outer.width &&
    inner.y + inner.height / 2 > outer.y && inner.y + inner.height / 2 < outer.y + outer.height;
  let atoms, ids, shown;

  function textBoxes(node) {
    const boxes = [];
    for (const child of node.childNodes) {
      if (child.nodeType !== 3 || !child.data.trim()) continue;
      const range = document.createRange();
      range.selectNodeContents(child);
      boxes.push(...[...range.getClientRects()].filter(r => r.width > 1 && r.height > 1).map(plain));
    }
    return boxes;
  }
  function scan() {
    atoms = new Map(); ids = new Map(); shown = new Map();
    for (const node of document.body.querySelectorAll('*')) {
      if (node.closest('script, style, template, noscript, option')) continue;
      const style = getComputedStyle(node);
      if (style.visibility !== 'visible' || !node.checkVisibility({ opacityProperty: true })) continue;
      const rect = plain(node.getBoundingClientRect());
      const text = textBoxes(node);
      const own = PAINTED.test(node.tagName) || (node.matches('svg') && !node.querySelector('path, rect, circle, ellipse, line, polyline, polygon, text')) || (!node.children.length && paints(style));
      if (!text.length && (!own || rect.width < 3 || rect.height < 3)) continue;
      const box = own ? rect : union(text);
      const hit = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
      if (inView(box) && (!hit || !(hit.contains(node) || node.contains(hit)))) continue;
      ids.set(node, atoms.size);
      atoms.set(node, { box, lines: text });
      for (let up = node; up; up = up.parentElement) shown.has(up) ? shown.get(up).push(node) : shown.set(up, [node]);
    }
  }
  const atomsIn = node => shown.get(node) || [];
  const idsIn = nodes => [...new Set(nodes.flatMap(atomsIn))].map(atom => ids.get(atom)).sort((a, b) => a - b);
  const name = node => node.tagName.toLowerCase() + (node.id ? '#' + node.id : '') + [...node.classList].slice(0, 2).map(c => '.' + c).join('') +
    ` "${(node.textContent || '').trim().replace(/\s+/g, ' ').slice(0, 24)}"`;

  // What the eye sees of an element: its own box if it paints one, otherwise
  // the things in it. A heading's empty right half is not part of the heading.
  function seen(node) {
    if (!atomsIn(node).length) return null;
    const own = atoms.get(node);
    if (paints(getComputedStyle(node))) return plain(node.getBoundingClientRect());
    return union([...(own ? [own.box] : []), ...[...node.children].map(seen).filter(Boolean)]);
  }

  window.ringTruth = {
    targets() {
      scan();
      const found = new Map();
      const add = (kind, nodes, box) => {
        if (!box || !inView(box) || box.width < 12 || box.height < 10) return;
        if (box.width * box.height > 0.75 * innerWidth * innerHeight) return;
        const expected = idsIn(nodes);
        const key = kind === 'word' ? 'word' + expected : expected.join();
        // The outermost element that shows exactly these things owns the target.
        if (expected.length && !found.has(key)) found.set(key, { kind, box, expected, count: nodes.length, name: nodes.map(name).join(' + ') });
      };
      for (const node of document.body.querySelectorAll('*')) {
        if (!atomsIn(node).length || node.parentElement.closest('svg, ' + CONTROL)) continue;
        const kind = node.matches(CONTROL) ? 'control' : atomsIn(node).length === 1 || node.matches('svg') ? 'item' : 'container';
        add(kind, [node], seen(node));
        const text = atoms.get(node);
        if (text && text.lines.length > 1 && node.textContent.length > 60) {
          const line = text.lines[1];
          add('word', [node], { ...line, x: line.x + line.width * 0.3, width: Math.min(70, line.width * 0.3) });
        }
      }
      for (const parent of document.body.querySelectorAll('*:not(svg, svg *)')) {
        const kids = [...parent.children].filter(kid => atomsIn(kid).length);
        for (const size of [2, 3]) {
          for (let i = 0; i + size <= kids.length && kids.length > size; i++) {
            const run = kids.slice(i, i + size);
            if (run.some(kid => kid.tagName !== run[0].tagName || kid.classList[0] !== run[0].classList[0])) continue;
            const boxes = run.map(seen);
            if (!boxes.every(Boolean)) continue;
            // Two of a grid's corners cannot be ringed without the others.
            const box = union(boxes);
            if (kids.some(kid => !run.includes(kid) && centerIn(seen(kid), box))) continue;
            add('group', run, box);
          }
        }
      }
      return [...found.values()];
    },
    // Two answers that show the same things are the same answer.
    identify(selectors) {
      const nodes = selectors.map(selector => document.querySelector(selector)).filter(Boolean);
      return { ids: idsIn(nodes), names: nodes.map(name) };
    },
  };
}

// The host half: post each query to the frame and collect the correlated replies.
const HOST_PAGE = `<!doctype html><style>html,body{margin:0}iframe{border:0;width:100vw;height:100vh;display:block}</style>
<iframe src="${RENDER}/"></iframe><script>
window.ask = queries => new Promise(resolve => {
  const replies = new Array(queries.length); let left = queries.length;
  const take = event => {
    if (!event.data || event.data.__exSnippet !== 'modify-result') return;
    replies[event.data.requestId.slice(1)] = event.data;
    if (!--left) { removeEventListener('message', take); resolve(replies.map(reply => ({ took: reply.took, selectors: (reply.elements || []).map(e => e.selector) }))); }
  };
  addEventListener('message', take);
  queries.forEach((query, i) => frames[0].postMessage({ __exSnippet: 'modify-query', requestId: 'r' + i, query }, '*'));
});</script>`;

function pick(targets, roll) {
  const byKind = Map.groupBy(targets, target => target.kind);
  return [...byKind.values()].flatMap(list => {
    const pool = [...list], chosen = [];
    while (pool.length && chosen.length < TARGETS_PER_KIND) chosen.push(...pool.splice(Math.floor(roll() * pool.length), 1));
    return chosen;
  });
}

async function measure(browser, subject, source, view) {
  const context = await browser.newContext({ viewport: view, reducedMotion: 'reduce' });
  try {
    await context.addInitScript(({ host, state }) => {
      if (location.host !== host) return;
      for (const [key, value] of Object.entries(state)) localStorage.setItem(key, JSON.stringify(value));
    }, { host: new URL(RENDER).host, state: source.state });
    await context.route('**/*', route => {
      const url = route.request().url();
      if (url === `${HOST}/`) return route.fulfill({ contentType: 'text/html', body: HOST_PAGE });
      if (url === `${RENDER}/`) return route.fulfill({ contentType: 'text/html', body: subject.script + source.html });
      return route.abort();
    });
    const page = await context.newPage();
    await page.clock.setFixedTime(new Date('2026-06-15T12:00:00Z'));
    await page.goto(`${HOST}/`);
    const frame = page.frame({ url: `${RENDER}/` });
    await frame.evaluate(installTruth);
    const results = [];
    for (let scroll = 0; scroll < MAX_SCROLLS; scroll++) {
      const moved = await frame.evaluate(top => { const before = scrollY; scrollTo(0, top); return scrollY !== before; }, scroll * view.height * 0.85);
      if (scroll && !moved) break;
      const roll = random(hash(`${source.name}/${view.name}/${scroll}`) ^ profile.seed);
      const cases = [];
      for (const target of pick(await frame.evaluate(() => ringTruth.targets()), roll)) {
        for (let i = 0; i < profile.rings; i++) {
          const asked = queryFor(subject.geometry, drawRing(target.box, roll), view);
          if (asked) cases.push({ ...target, ...asked, where: `${source.name}/${view.name}/${scroll}` });
        }
      }
      if (!cases.length) continue;
      const selected = await page.evaluate(queries => ask(queries), cases.map(entry => entry.query));
      const answers = await frame.evaluate(lists => lists.map(list => ringTruth.identify(list)), selected.map(reply => reply.selectors));
      cases.forEach((entry, i) => results.push({ ...judge(entry, answers[i]), took: selected[i].took ?? 0 }));
    }
    return results;
  } finally {
    await context.close();
  }
}

function judge(entry, answer) {
  const expected = new Set(entry.expected), got = new Set(answer.ids);
  const extra = answer.ids.filter(id => !expected.has(id)).length;
  const missed = entry.expected.filter(id => !got.has(id)).length;
  return {
    ...entry, answer: answer.names, extra, missed,
    // Naming a card by listing the pieces in it still floods the selection.
    exact: !extra && !missed && answer.names.length <= entry.count,
    spill: extra / expected.size,
  };
}

function summarize(results) {
  const share = (list, test) => `${(100 * list.filter(test).length / list.length).toFixed(1)}%`;
  const row = list => ({
    rings: list.length,
    exact: share(list, r => r.exact),
    'extra things': share(list, r => r.extra > 0),
    'extra ≥ target': share(list, r => r.spill >= 1),
    'missed some': share(list, r => r.missed > 0),
    'more elements than meant': share(list, r => r.answer.length > r.count),
    nothing: share(list, r => !r.answer.length),
    'not seen as ring': share(list, r => r.gesture !== 'circle'),
  });
  const table = { all: row(results) };
  for (const [kind, list] of [...Map.groupBy(results, r => r.kind)].sort()) table[kind] = row(list);
  return table;
}

const subject = await loadSubject(options.source);
const browser = await chromium.launch();
const jobs = pageSources().flatMap(source => VIEWS.map(view => ({ source, view })));
const byJob = new Array(jobs.length);
try {
  let next = 0;
  await Promise.all(Array.from({ length: PARALLEL_PAGES }, async () => {
    while (next < jobs.length) {
      const at = next++;
      byJob[at] = await measure(browser, subject, jobs[at].source, jobs[at].view);
    }
  }));
} finally {
  await browser.close();
}
const results = byJob.flat();
console.table(summarize(results));
const times = results.map(r => r.took).sort((a, b) => a - b);
console.log(`Time to choose: median ${times[times.length >> 1].toFixed(1)} ms, 99th percentile ${times[Math.floor(times.length * 0.99)].toFixed(1)} ms`);
for (const failure of results.filter(r => !r.exact).filter((_, i, all) => i % Math.ceil(all.length / (Number(options.failures) || 1)) === 0).slice(0, Number(options.failures))) {
  console.log(`${failure.where} ${failure.gesture} ${failure.kind}: ${failure.name}\n    -> ${failure.answer.join(' | ') || '(nothing)'}`);
}
if (options.json) writeFileSync(options.json, JSON.stringify(results));
