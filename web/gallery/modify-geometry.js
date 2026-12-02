/* Geometry and gesture vocabulary for the modify pen (Exh-64uv,
 * docs/designs/modify-mode.md §3, §5 B).
 *
 * Pure functions and constants: rectangles and points in, rectangles and points
 * out. No DOM, no timers, no messages — so the shapes a mark makes and the
 * arithmetic that carries it into the artifact frame can be tested on their own,
 * and the module that owns the pen reads as one story.
 *
 * Two coordinate spaces meet here. A mark's rect, and the point or box the frame
 * is asked about, are in the artifact document's own viewport CSS pixels (§3:
 * the host converts through the stage's bounding rect and scale, rather than
 * sending page coordinates or applying DPR). The ink is drawn in the host page's
 * CSS pixels, so the same pair of conversions carries a stroke back out.
 */

// Two strokes this close together in time are one mark: an X is two strokes, a
// circle drawn twice is one enclosure.
export const GROUP_WINDOW_MS = 260;

// ...and only when they come this close in space. Two marks on opposite sides of
// a page are two marks however fast the pen was.
export const GROUP_REACH_PX = 60;

// A frame that has not answered a capture query by now leaves a region-only
// mark, rather than a pen that appears to have swallowed the gesture.
export const QUERY_TIMEOUT_MS = 750;

// Keep a bounded stroke history for ink, classification and capture.
export const MAX_STROKE_POINTS = 128;

// A press that travels less than this is a tap, not a stroke.
export const TAP_SLOP_PX = 6;

export function distance(a, b) {
  return Math.hypot(a.x - b.x, a.y - b.y);
}

export function boundsOf(points) {
  if (!points.length) return { x: 0, y: 0, width: 0, height: 0 };
  let left = Infinity, top = Infinity, right = -Infinity, bottom = -Infinity;
  for (const point of points) {
    left = Math.min(left, point.x);
    top = Math.min(top, point.y);
    right = Math.max(right, point.x);
    bottom = Math.max(bottom, point.y);
  }
  return { x: left, y: top, width: right - left, height: bottom - top };
}

export function padRect(rect, by) {
  return { x: rect.x - by, y: rect.y - by, width: rect.width + 2 * by, height: rect.height + 2 * by };
}

export function unionRect(a, b) {
  const left = Math.min(a.x, b.x), top = Math.min(a.y, b.y);
  return {
    x: left,
    y: top,
    width: Math.max(a.x + a.width, b.x + b.width) - left,
    height: Math.max(a.y + a.height, b.y + b.height) - top
  };
}

export function intersects(a, b) {
  return a.x < b.x + b.width && b.x < a.x + a.width && a.y < b.y + b.height && b.y < a.y + a.height;
}

export function strokeLength(points) {
  let total = 0;
  for (let i = 1; i < points.length; i++) total += distance(points[i - 1], points[i]);
  return total;
}

// joinsGroup continues a mark the pen has already started: the new stroke has to
// follow closely in time and land near the strokes so far.
export function joinsGroup(group, stroke, gapMs) {
  if (!group) return false;
  if (!(gapMs >= 0) || gapMs > GROUP_WINDOW_MS) return false;
  return intersects(padRect(group.box, GROUP_REACH_PX), stroke.box);
}

export function addStrokeToGroup(group, stroke) {
  return { strokes: group.strokes.concat([stroke]), box: unionRect(group.box, stroke.box) };
}

export function strokeOf(points) {
  return { points, box: boundsOf(points) };
}

// classifyStrokes names what the pen just did. Five shapes, because a mark has
// to become one of a small, speech-shaped vocabulary: the note says what to
// change, the shape says what part of the artifact it is about.
export function classifyStrokes(strokes) {
  if (!strokes.length || strokes.length > 3 || strokes.some(stroke => !stroke.points.length)) return { gesture: 'stroke' };
  if (strokes.length === 1 && isTap(strokes[0].points)) {
    const [tip] = strokes[0].points;
    return { gesture: 'point', tip: { x: tip.x, y: tip.y } };
  }
  const paths = strokes.map(stroke => simplifyStroke(stroke.points));
  if (paths.length === 1 && encloses(sampleStroke(paths[0], 48))) {
    return { gesture: 'circle', outline: sampleStroke(strokes[0].points, 64) };
  }
  const arrow = paths.length === 1 ? singleArrow(paths[0]) : groupedArrow(paths);
  if (arrow) return { gesture: 'arrow', tip: arrow.tip, tail: arrow.tail };
  return { gesture: isStrike(paths) ? 'strike' : 'stroke' };
}

function isTap(points) {
  if (points.length < 2) return true;
  const box = boundsOf(points);
  return Math.max(box.width, box.height) <= TAP_SLOP_PX && strokeLength(points) <= 2 * TAP_SLOP_PX;
}

// Sampling by distance makes the measurements independent of pointer event rate.
function arcLengths(points) {
  const lengths = [0];
  for (let i = 1; i < points.length; i++) lengths.push(lengths[i - 1] + distance(points[i - 1], points[i]));
  return lengths;
}

function atLength(points, lengths, index, at) {
  const a = points[index - 1], b = points[index];
  const span = lengths[index] - lengths[index - 1];
  if (!span) return b;
  const t = (at - lengths[index - 1]) / span;
  return { x: a.x + t * (b.x - a.x), y: a.y + t * (b.y - a.y) };
}

function sampleStroke(points, count) {
  if (points.length < 2) return points;
  const lengths = arcLengths(points);
  const length = lengths.at(-1);
  let index = 1;
  return Array.from({ length: count }, (_, i) => {
    const at = length * i / (count - 1);
    while (lengths[index] < at && index < points.length - 1) index++;
    return atLength(points, lengths, index, at);
  });
}

// Small moves perpendicular to a segment mostly measure finger jitter. Keep
// the original vertices that break away so the tip and the head survive.
function simplifyStroke(points) {
  if (points.length < 3) return points;
  const box = boundsOf(points);
  const tolerance = Math.max(1.2, 0.031 * Math.max(box.width, box.height));
  const kept = [points[0]];
  function split(first, last) {
    const a = points[first], b = points[last];
    const chord = distance(a, b);
    const axis = chord ? axisFrom(a, b, chord) : { x: 0, y: 0 };
    let furthest = tolerance, index = first;
    for (let i = first + 1; i < last; i++) {
      const p = points[i];
      const projection = Math.max(0, Math.min(chord, along(p, a, axis)));
      const error = Math.hypot(p.x - a.x - projection * axis.x, p.y - a.y - projection * axis.y);
      if (error > furthest) {
        furthest = error;
        index = i;
      }
    }
    if (index !== first) {
      split(first, index);
      split(index, last);
    } else {
      kept.push(b);
    }
  }
  split(0, points.length - 1);
  return kept;
}

function encloses(points) {
  if (points.length < 3) return false;
  const start = points[0];
  const gap = distance(start, points.at(-1));
  const length = strokeLength(points);
  if (gap > 0.36 * length) return false;

  // Close the gap for the area measurement. A loop can have a hook or an
  // overshoot, but it encloses much more area per unit of ink than a reversal.
  let doubleArea = 0;
  for (let i = 1; i < points.length; i++) {
    const a = points[i - 1], b = points[i];
    doubleArea += (a.x - start.x) * (b.y - start.y) - (a.y - start.y) * (b.x - start.x);
  }
  return Math.abs(doubleArea) > 0.054 * (length + gap) ** 2;
}

function along(point, origin, axis) {
  return (point.x - origin.x) * axis.x + (point.y - origin.y) * axis.y;
}

function axisFrom(tail, tip, chord) {
  return { x: (tip.x - tail.x) / chord, y: (tip.y - tail.y) / chord };
}

// A curved shaft can bow out, but it still makes steady progress towards its
// tip. A loop or an earlier barb doubles back along that same axis.
function shaftFollowsAxis(points, end, tail, axis, chord) {
  let furthest = 0;
  const normal = { x: -axis.y, y: axis.x };
  for (let i = 1; i < end; i++) {
    const progress = along(points[i], tail, axis);
    if (progress < furthest - 0.13 * chord || Math.abs(along(points[i], tail, normal)) > 0.34 * chord) return false;
    furthest = Math.max(furthest, progress);
  }
  return true;
}

function singleArrow(points) {
  // Try both drawing orders. Keep the original vertices for the tip so a
  // resampler cannot round off the very corner the person wants to point at.
  const forward = arrowInOrder(points);
  const backward = arrowInOrder([...points].reverse());
  return (backward?.quality || 0) > (forward?.quality || 0) ? backward : forward;
}

function arrowInOrder(points) {
  const tail = points[0];
  const lengths = arcLengths(points);
  const total = lengths.at(-1);
  let best = null;
  let next = 1;
  for (let i = 1; i < points.length - 1; i++) {
    const tip = points[i];
    const shaft = lengths[i], head = total - shaft;
    const chord = distance(tail, tip);
    if (chord < 10 || head < 0.09 * chord || head > 1.5 * chord) continue;

    const axis = axisFrom(tail, tip, chord);
    if (!shaftFollowsAxis(points, i, tail, axis, chord)) continue;
    const projections = points.slice(i).map(point => along(point, tip, axis));
    if (Math.max(...projections) > 0.045 * chord || Math.min(...projections) > -0.08 * chord) continue;
    // A barb immediately moves back along the shaft axis. A smooth bend only
    // turns back later, and a zigzag's earlier reversals use up too much ink.
    const at = shaft + Math.min(head, 0.095 * chord);
    next = Math.max(next, i + 1);
    while (next < points.length - 1 && lengths[next] < at) next++;
    const barb = atLength(points, lengths, next, at);
    const reverse = -along(barb, tip, axis) / (at - shaft);
    if (reverse < 0.17) continue;
    const quality = chord / shaft + reverse;
    if (!best || quality > best.quality) best = { tip, tail, quality };
  }
  return best;
}

function groupedArrow(paths) {
  const [shaft, ...heads] = paths
    .map(points => ({ points, length: strokeLength(points) }))
    .sort((a, b) => b.length - a.length);
  const ends = [shaft.points[0], shaft.points.at(-1)];
  const chord = distance(...ends);
  if (chord < 10) return null;
  for (const tip of ends) {
    const tail = tip === ends[0] ? ends[1] : ends[0];
    const axis = axisFrom(tail, tip, chord);
    const points = tip === ends[0] ? [...shaft.points].reverse() : shaft.points;
    if (!shaftFollowsAxis(points, points.length - 1, tail, axis, chord)) continue;
    if (heads.every(head => isArrowHead(head, tip, axis, chord))) return { tip, tail };
  }
  return null;
}

function isArrowHead(head, tip, axis, chord) {
  if (head.length > 1.03 * chord) return false;
  let near = Infinity, front = -Infinity, back = Infinity;
  for (const point of sampleStroke(head.points, 16)) {
    near = Math.min(near, distance(tip, point));
    const projection = along(point, tip, axis);
    front = Math.max(front, projection);
    back = Math.min(back, projection);
  }
  return near <= Math.max(2, 0.17 * chord) && front < 0.16 * chord &&
    back > -0.58 * chord && back < -0.065 * chord && head.length > 0.06 * chord;
}

function isStrike(paths) {
  if (paths.length === 2) return crossed(...paths);
  if (paths.length !== 1 || paths[0].length < 2) return false;
  const points = paths[0];
  const box = boundsOf(points);
  const chord = distance(points[0], points.at(-1));
  return strokeLength(points) < 1.4 * chord && Math.min(box.width, box.height) < 0.28 * Math.max(box.width, box.height);
}

function crossed(a, b) {
  // A cross has two straight-ish strokes that meet in their interiors. Its
  // slope changes as the person rotates the mark, but its intersection stays.
  if (a.length < 2 || b.length < 2) return false;
  const da = { x: a.at(-1).x - a[0].x, y: a.at(-1).y - a[0].y };
  const db = { x: b.at(-1).x - b[0].x, y: b.at(-1).y - b[0].y };
  const lenA = Math.hypot(da.x, da.y), lenB = Math.hypot(db.x, db.y);
  if (strokeLength(a) > 1.35 * lenA || strokeLength(b) > 1.35 * lenB) return false;
  const determinant = da.x * db.y - da.y * db.x;
  if (Math.abs(determinant) <= 0.35 * lenA * lenB) return false;
  const dx = b[0].x - a[0].x, dy = b[0].y - a[0].y;
  const t = (dx * db.y - dy * db.x) / determinant;
  const u = (dx * da.y - dy * da.x) / determinant;
  return t > 0.15 && t < 0.85 && u > 0.15 && u < 0.85;
}

// The probe grid a region capture uses: a bounded number of points spread inside
// the box, inset so a stroke drawn just outside a thing still lands on it. The
// frame carries this grid inline (an artifact frame cannot import a module); the
// host uses it to place a badge where the person can see it, and it is what the
// tests measure.
export function sampleRegionPoints(rect, steps = 5) {
  const points = [];
  const count = Math.max(1, Math.floor(steps));
  for (let column = 0; column < count; column++) {
    for (let row = 0; row < count; row++) {
      const across = count === 1 ? 0.5 : 0.08 + 0.84 * (column / (count - 1));
      const down = count === 1 ? 0.5 : 0.08 + 0.84 * (row / (count - 1));
      points.push({ x: rect.x + rect.width * across, y: rect.y + rect.height * down });
    }
  }
  return points;
}

// viewportOf measures the coordinate space the artifact draws in. stageRect is
// the stage's bounding rect in the host page's CSS pixels, transform included;
// layout is the frame's own untransformed layout box. A docked stage draws the
// frame smaller than that box, and a frame's document keeps the layout width, so
// the ratio of painted to layout width is exactly the factor the artifact's
// pixels were shrunk by.
export function viewportOf(stageRect, layout = {}) {
  const scale = layout.width > 0 && stageRect.width > 0 ? stageRect.width / layout.width : 1;
  return {
    left: stageRect.left,
    top: stageRect.top,
    width: stageRect.width,
    height: stageRect.height,
    scale,
    frameWidth: stageRect.width / scale,
    frameHeight: stageRect.height / scale
  };
}

export function hostToFramePoint(point, viewport) {
  return { x: (point.x - viewport.left) / viewport.scale, y: (point.y - viewport.top) / viewport.scale };
}

export function hostToFrameRect(rect, viewport) {
  return {
    x: (rect.x - viewport.left) / viewport.scale,
    y: (rect.y - viewport.top) / viewport.scale,
    width: rect.width / viewport.scale,
    height: rect.height / viewport.scale
  };
}

export function frameToHostPoint(point, viewport) {
  return { x: point.x * viewport.scale + viewport.left, y: point.y * viewport.scale + viewport.top };
}

// clampRectToViewport keeps a mark inside the artifact's own viewport: a stroke
// that started above the frame or ran off its right edge asks about the part
// that exists. Null means nothing of it is on screen, which is a region-less
// mark rather than a query with no meaning.
export function clampRectToViewport(rect, size) {
  const left = Math.max(0, rect.x), top = Math.max(0, rect.y);
  const right = Math.min(size.width, rect.x + rect.width), bottom = Math.min(size.height, rect.y + rect.height);
  if (!(right > left) || !(bottom > top)) return null;
  return { x: left, y: top, width: right - left, height: bottom - top };
}
