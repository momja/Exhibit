import assert from 'node:assert/strict';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const page = loadPageScript([]);
const load = name => page.loadModule(fileURLToPath(new URL(name, import.meta.url)));
const geometry = await load('./modify-geometry.js');
const { sampleStrokeMove, sampleStrokeEnd } = await load('./modify-marks.js');
const TAU = 2 * Math.PI;
const VARIANTS = {
  arrow: ['hook', 'continuous V', 'separate V', 'two barbs', 'wide V'],
  circle: ['oval', 'rounded rectangle', 'inward hook', 'flat loop', 'overshoot', 'multiple turns'],
  point: ['tap'],
  strike: ['cross', 'underline'],
  stroke: ['zigzag', 'wave', 'checkmark', 'L', 'plain line', 'scrub', 'scribble'],
};

// Change the drawing space as well as the seed so the held-out split probes
// different pen cadences, proportions and amounts of noise.
const SPLITS = {
  train: {
    seed: 0x85a31b27, cadence: 1, bend: 1, tap: 1,
    scale: [16, 720], denseScale: [380, 800], jitter: [0.004, 0.038], maxJitter: 5,
    aspect: [0.42, 1], flatAspect: [0.08, 0.4], corner: [0.22, 0.42], harmonics: 5,
    sweep: [0.75, 1.02], overshoot: [1.02, 1.48], turns: [1.5, 2],
    headBack: [0.12, 0.35], headSide: [0.08, 0.23], wideBack: [0.29, 0.41], wideSide: [0.33, 0.45],
    waveCycles: 2, zigzagTeeth: 4, scrubRise: 0.035, scribblePhase: 0,
  },
  'held-out': {
    seed: 0xe718ab43, cadence: 1.4, bend: 1.6, tap: 0.6,
    scale: [20, 960], denseScale: [460, 980], jitter: [0.006, 0.042], maxJitter: 6,
    aspect: [0.48, 1.16], flatAspect: [0.09, 0.32], corner: [0.43, 0.65], harmonics: 3,
    sweep: [0.76, 1.04], overshoot: [1.08, 1.47], turns: [1.57, 2.13],
    headBack: [0.15, 0.38], headSide: [0.10, 0.26], wideBack: [0.26, 0.43], wideSide: [0.35, 0.44],
    waveCycles: 1.5, zigzagTeeth: 5, scrubRise: 0.046, scribblePhase: 0.34,
  },
};

function random(seed) {
  return () => {
    seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
    return seed / 2 ** 32;
  };
}

function retainStroke(points) {
  const retained = { points: [points[0]], last: points[0], sample: 0, stride: 1 };
  for (const point of points.slice(1, -1)) sampleStrokeMove(retained, point);
  sampleStrokeEnd(retained, points.at(-1));
  return retained;
}

function* corpus(profile, perVariant = 160) {
  const roll = random(profile.seed);
  const between = (min, max) => min + (max - min) * roll();
  for (const [label, variants] of Object.entries(VARIANTS)) {
    for (const variant of variants) {
      for (let i = 0; i < perVariant; i++) {
        const dense = label !== 'point' && i % 4 === 0;
        const [minScale, maxScale] = profile.scale;
        const scale = dense ? between(...profile.denseScale) : minScale * (maxScale / minScale) ** roll();
        const theta = between(0, TAU), phase = between(0, TAU);
        const offsetX = between(-10, 500), offsetY = between(-10, 800);
        const noise = Math.min(profile.maxJitter, scale * between(...profile.jitter));
        const direction = roll() < 0.5 ? -1 : 1;
        const samples = (count, fn) => {
          const steps = Math.max(2, Math.round(count * profile.cadence * (dense ? 9 : 1)));
          return Array.from({ length: steps + 1 }, (_, j) => {
            const time = (j === 0 || j === steps ? j : j + between(-0.4, 0.4)) / steps;
            return fn(time ** profile.cadence);
          });
        };
        const line = ([ax, ay], [bx, by], count = 16) => samples(count, t => [ax + t * (bx - ax), ay + t * (by - ay)]);
        const path = (vertices, count) => vertices.slice(1).flatMap((end, j) => line(vertices[j], end, count).slice(j ? 1 : 0));
        let strokes, arrowTip, angle = theta;
        if (label === 'circle') {
          const sweep = variant === 'multiple turns' ? profile.turns
            : variant === 'overshoot' ? profile.overshoot : profile.sweep;
          const end = between(...sweep);
          const aspect = between(...(variant === 'flat loop' ? profile.flatAspect : profile.aspect));
          const power = variant === 'rounded rectangle' ? between(...profile.corner) : 1;
          const wobble = between(0, 0.09);
          const ring = samples(85, t => {
            const a = phase + direction * TAU * end * t;
            const curve = n => Math.sign(n) * Math.abs(n) ** power;
            const radius = 0.5 + wobble * Math.sin(profile.harmonics * a + theta);
            // Keep the narrowest loops large enough to enclose several pixels.
            const width = Math.max(1, 7 / (scale * aspect));
            return [width * radius * curve(Math.cos(a)), width * radius * aspect * curve(Math.sin(a))];
          });
          if (variant === 'inward hook') {
            const [x, y] = ring.at(-1);
            ring.push(...line([x, y], [x * 0.5, y * 0.5], 4).slice(1));
          }
          strokes = [ring];
        } else if (label === 'arrow') {
          const curve = between(-0.26, 0.26);
          const shaft = samples(50, t => [t, curve * Math.sin(Math.PI * t ** profile.bend)]);
          const tip = [1, 0];
          const back = () => between(...(variant === 'wide V' ? profile.wideBack : profile.headBack));
          const side = () => between(...(variant === 'wide V' ? profile.wideSide : profile.headSide));
          const upper = [1 - back(), -side()], lower = [1 - back(), side()];
          if (variant === 'hook' || variant === 'continuous V') {
            const head = variant === 'hook' ? [tip, upper] : [tip, upper, tip, lower];
            strokes = [[...shaft, ...path(head, 8).slice(1)]];
          } else {
            const headTip = [1 + between(-0.09, 0.09), between(-0.08, 0.08)];
            strokes = variant === 'two barbs'
              ? [shaft, line(upper, headTip, 8), line(headTip, lower, 8)]
              : [shaft, path([upper, headTip, lower], 8)];
            if (roll() < 0.5) strokes.reverse();
          }
          strokes = strokes.map(stroke => roll() < 0.5 ? stroke.reverse() : stroke);
          arrowTip = tip;
        } else if (variant === 'tap') {
          strokes = [[[0, 0], [profile.tap / scale, -profile.tap / scale]]];
        } else if (variant === 'cross') {
          strokes = [line([-0.45, -0.44], [0.46, 0.48]), line([-0.43, 0.5], [0.44, -0.49])];
        } else if (variant === 'underline') {
          angle = (i % 4 ? 0 : Math.PI / 2) + between(-0.12, 0.12);
          strokes = [samples(40, t => [t, between(0.035, 0.07) * Math.sin(Math.PI * t)])];
        } else if (variant === 'plain line') {
          // An axis-aligned line is a strike in the pen vocabulary.
          angle = Math.PI / 4 + between(-0.23, 0.23) + (i % 4) * Math.PI / 2;
          strokes = [line([0, 0], [1, 0], 50)];
        } else if (variant === 'checkmark') {
          strokes = [path([[0, 0], [between(0.22, 0.32), 0.28], [0.9, -0.4]])];
        } else if (variant === 'L') {
          strokes = [path([[0, 0], [0, 0.7], [between(0.6, 0.8), 0.7]])];
        } else if (variant === 'scrub') {
          const reach = between(0.87, 1);
          const rise = profile.scrubRise;
          strokes = [path([[0, 0], [1, 0], [1 - reach, rise], [reach, 2 * rise], [0, 3 * rise]])];
        } else if (variant === 'scribble') {
          strokes = [samples(70, t => [0.49 * Math.sin(TAU * t), 0.31 * Math.sin(2 * TAU * t + profile.scribblePhase)])];
        } else {
          strokes = [samples(50, t => {
            const tooth = profile.zigzagTeeth * t;
            const y = variant === 'wave' ? Math.sin(profile.waveCycles * TAU * t)
              : 2 * Math.abs(tooth - Math.round(tooth)) - 0.5;
            return [t, 0.24 * y];
          })];
        }
        const transform = ([x, y]) => ({
          x: offsetX + scale * (Math.cos(angle) * x - Math.sin(angle) * y),
          y: offsetY + scale * (Math.sin(angle) * x + Math.cos(angle) * y),
        });
        let thinned = false;
        const input = strokes.map(stroke => {
          const points = stroke.map((p, j) => {
            const point = transform(p);
            const jitter = label === 'point' ? 0 : noise;
            return {
              x: point.x + jitter * (0.6 * Math.sin(j / 5 + phase) + between(-0.4, 0.4)),
              y: point.y + jitter * (0.6 * Math.cos(j / 7 + phase) + between(-0.4, 0.4)),
            };
          });
          const retained = retainStroke(points);
          thinned ||= retained.stride > 1;
          return geometry.strokeOf(retained.points);
        });
        yield { label, variant, input, scale, thinned, tip: arrowTip && transform(arrowTip) };
      }
    }
  }
}

for (const [split, profile] of Object.entries(SPLITS)) {
  test(`gesture corpus (${split})`, t => {
    const classes = new Map();
    const variants = new Map();
    const thinnedClasses = new Set();
    for (const { label, variant, input, scale, thinned, tip } of corpus(profile)) {
      if (thinned) thinnedClasses.add(label);
      const verdict = geometry.classifyStrokes(input);
      const correctTip = !tip || (verdict.tip && geometry.distance(tip, verdict.tip) <= Math.max(3, 0.12 * scale));
      const error = verdict.gesture !== label ? verdict.gesture : correctTip ? null : 'wrong tip';
      for (const [totals, key] of [[classes, label], [variants, variant]]) {
        const outcome = totals.get(key) || { passed: 0, total: 0, mistakes: {} };
        outcome.total++;
        if (!error) outcome.passed++;
        else outcome.mistakes[error] = (outcome.mistakes[error] || 0) + 1;
        totals.set(key, outcome);
      }
    }
    assert.deepEqual([...thinnedClasses], ['arrow', 'circle', 'strike', 'stroke']);
    for (const [label, { passed, total, mistakes }] of [...classes, ...variants]) {
      t.diagnostic(`${label}: ${passed}/${total} (${(100 * passed / total).toFixed(2)}%) ${JSON.stringify(mistakes)}`);
    }
    for (const [group, minimum] of [[classes, 0.97], [variants, 0.93]]) {
      for (const [label, { passed, total }] of group) {
        assert.ok(passed / total >= minimum, `${label} accuracy was ${passed}/${total}, need ${minimum * 100}%`);
      }
    }
  });
}

test('a flat ring along a full-width row is a circle, and an underline is not', () => {
  const ring = (width, height) => Array.from({ length: 80 }, (_, i) => {
    const angle = TAU * i / 80;
    return { x: 500 + width / 2 * Math.cos(angle), y: 200 + height / 2 * Math.sin(angle) };
  });
  const gesture = points => geometry.classifyStrokes([geometry.strokeOf(points)]).gesture;
  assert.equal(gesture(ring(900, 34)), 'circle');
  assert.notEqual(gesture(ring(900, 8)), 'circle');
});
