import assert from 'node:assert/strict';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const geometry = await loadPageScript([]).loadModule(fileURLToPath(new URL('./modify-geometry.js', import.meta.url)));
const CLASSES = ['arrow', 'circle', 'point', 'strike', 'stroke'];
const TAU = 2 * Math.PI;

function random(seed) {
  return () => {
    seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
    return seed / 2 ** 32;
  };
}

function corpus(seed, perClass = 720) {
  const roll = random(seed);
  const between = (min, max) => min + (max - min) * roll();
  const cases = [];
  for (const label of CLASSES) {
    for (let i = 0; i < perClass; i++) {
      const scale = 16 * (720 / 16) ** roll();
      const theta = between(0, TAU);
      const offsetX = between(-10, 500), offsetY = between(-10, 800);
      const noise = Math.min(2, scale * between(0.004, 0.035));
      const direction = roll() < 0.5 ? -1 : 1;
      const phase = between(0, TAU);
      const samples = (count, fn) => Array.from({ length: count + 1 }, (_, j) => {
        const t = j === 0 || j === count ? j / count : (j + between(-0.4, 0.4)) / count;
        return fn(t);
      });
      const line = ([ax, ay], [bx, by], count) => samples(count, t => [ax + t * (bx - ax), ay + t * (by - ay)]);
      let strokes, variant, arrowTip, angle = theta;
      if (label === 'circle') {
        variant = ['oval', 'rounded rectangle', 'inward hook', 'overshoot'][i % 4];
        const end = variant === 'overshoot' ? between(1.02, 1.18) : between(0.75, 1.02);
        const aspect = between(0.42, 1);
        const power = variant === 'rounded rectangle' ? between(0.23, 0.55) : 1;
        const wobble = between(0, 0.12);
        const ring = samples(Math.floor(between(18, 100)), t => {
          const a = phase + direction * TAU * end * t;
          const squircle = n => Math.sign(n) * Math.abs(n) ** power;
          const radius = 0.5 + wobble * Math.sin(5 * a + theta);
          return [radius * squircle(Math.cos(a)), radius * aspect * squircle(Math.sin(a))];
        });
        if (variant === 'inward hook') {
          const [x, y] = ring.at(-1);
          ring.push(...line([x, y], [x * 0.5, y * 0.5], 4).slice(1));
        }
        strokes = [ring];
      } else if (label === 'arrow') {
        const curve = between(-0.26, 0.26);
        const shaft = samples(Math.floor(between(6, 54)), t => [t, curve * Math.sin(t * Math.PI)]);
        const tip = [1, 0];
        const upper = [1 - between(0.12, 0.35), -between(0.08, 0.23)];
        const lower = [1 - between(0.12, 0.35), between(0.08, 0.23)];
        variant = ['hook', 'continuous V', 'separate V', 'two barbs'][i % 4];
        if (variant === 'hook') {
          strokes = [[...shaft, ...line(tip, upper, 5).slice(1)]];
        } else if (variant === 'continuous V') {
          strokes = [[...shaft, ...line(tip, upper, 4).slice(1), ...line(upper, tip, 4).slice(1), ...line(tip, lower, 4).slice(1)]];
        } else {
          const headTip = [1 + between(-0.09, 0.09), between(-0.08, 0.08)];
          strokes = variant === 'separate V'
            ? [shaft, [...line(upper, headTip, 5), ...line(headTip, lower, 5).slice(1)]]
            : [shaft, line(upper, headTip, 5), line(headTip, lower, 5)];
          if (roll() < 0.5) strokes.reverse();
        }
        strokes = strokes.map(stroke => roll() < 0.5 ? stroke.reverse() : stroke);
        arrowTip = tip;
      } else if (label === 'point') {
        variant = 'tap';
        strokes = [[[0, 0], [1 / scale, -1 / scale]]];
      } else if (label === 'strike') {
        variant = i % 2 ? 'cross' : 'underline';
        if (variant === 'cross') {
          strokes = [line([-0.45, -0.44], [0.46, 0.48], 12), line([-0.43, 0.5], [0.44, -0.49], 12)];
        } else {
          angle = (i % 4 ? 0 : Math.PI / 2) + between(-0.12, 0.12);
          strokes = [samples(16, t => [t, 0.06 * Math.sin(Math.PI * t)])];
        }
      } else {
        variant = i % 2 ? 'zigzag' : 'wave';
        strokes = [samples(28, t => [t, 0.24 * (variant === 'wave' ? Math.sin(4 * Math.PI * t) : 2 * Math.abs(4 * t - Math.round(4 * t)) - 0.5)])];
      }
      const transform = ([x, y]) => ({
        x: offsetX + scale * (Math.cos(angle) * x - Math.sin(angle) * y),
        y: offsetY + scale * (Math.sin(angle) * x + Math.cos(angle) * y),
      });
      const input = strokes.map(stroke => geometry.strokeOf(stroke.map(p => {
        const point = transform(p);
        const jitter = label === 'point' ? 0 : noise;
        return { x: point.x + jitter * between(-1, 1), y: point.y + jitter * between(-1, 1) };
      })));
      cases.push({ label, variant, input, scale, tip: arrowTip && transform(arrowTip) });
    }
  }
  return cases;
}

function score(seed) {
  const totals = Object.fromEntries(CLASSES.map(label => [label, { passed: 0, total: 0, mistakes: {} }]));
  for (const { label, variant, input, scale, tip } of corpus(seed)) {
    const verdict = geometry.classifyStrokes(input);
    const outcome = totals[label];
    outcome.total++;
    // Calling the wrong end of an arrow a tip still selects the wrong target.
    const correctTip = !tip || (verdict.tip && geometry.distance(tip, verdict.tip) <= Math.max(3, 0.12 * scale));
    if (verdict.gesture === label && correctTip) outcome.passed++;
    else {
      const error = variant + ' → ' + (verdict.gesture === label ? 'wrong tip' : verdict.gesture);
      outcome.mistakes[error] = (outcome.mistakes[error] || 0) + 1;
    }
  }
  return totals;
}

for (const [split, seed] of [['train', 0x85a31b27], ['held-out', 0xe718ab43]]) {
  test(`gesture corpus (${split})`, t => {
    if (process.env.GESTURE_TRAIN_ONLY && split !== 'train') return t.skip('training pass');
    const results = score(seed);
    for (const [label, { passed, total, mistakes }] of Object.entries(results)) {
      t.diagnostic(`${label}: ${passed}/${total} (${(100 * passed / total).toFixed(2)}%) ${JSON.stringify(mistakes)}`);
    }
    for (const label of CLASSES) {
      const { passed, total } = results[label];
      assert.ok(passed / total >= 0.97, `${label} accuracy was ${passed}/${total}`);
    }
  });
}
