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

// Nearby strokes can form an X or an arrow with a separate head, including a
// closed triangle. A standalone enclosure is one continuous stroke.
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
  if (!intersects(padRect(group.box, GROUP_REACH_PX), stroke.box)) return false;
  // A pending pointer press only has a box. Once the ink is complete, a
  // standalone enclosure gets its own target even beside a multi-stroke mark.
  if (!stroke.points) return true;
  const nextIsLoop = !!enclosureOutline(stroke.points);
  if (group.strokes.length !== 1) return !nextIsLoop;
  const [first] = group.strokes;
  const firstIsLoop = !!enclosureOutline(first.points);
  if (!firstIsLoop && !nextIsLoop) return true;
  if (firstIsLoop === nextIsLoop) return false;
  const [shaft, head] = firstIsLoop ? [stroke, first] : [first, stroke];
  return !!closedHeadArrow(simplifyStroke(shaft.points), head.points);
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
  if (strokes.length === 1) {
    const outline = enclosureOutline(strokes[0].points);
    if (outline) return { gesture: 'circle', outline };
  }
  const paths = strokes.map(stroke => simplifyStroke(stroke.points));
  const closedHead = paths.length === 2 &&
    (closedHeadArrow(paths[0], strokes[1].points) || closedHeadArrow(paths[1], strokes[0].points));
  const arrow = closedHead || (paths.length === 1 ? singleArrow(paths[0]) : groupedArrow(paths));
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
const STROKE_JITTER_RATIO = 0.031;

function simplifyStroke(points, tolerance) {
  if (points.length < 3) return points;
  if (tolerance === undefined) {
    const box = boundsOf(points);
    tolerance = Math.max(1.2, STROKE_JITTER_RATIO * Math.max(box.width, box.height));
  }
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

// A quarter-turn gap on a circle takes about 30% of the remaining ink
// to close. A long gap in screen pixels needs a stronger fit in the
// normalized box, as when it crosses the long axis of a narrow enclosure.
const MAX_LOOP_GAP_TO_INK = 0.38;
const LONG_SCREEN_GAP_TO_INK = 0.42;
const MAX_NORMALIZED_LONG_GAP_TO_INK = 0.275;
// Signed area cancels retraces and figure eights. Comparing it with ink
// length also discounts the alternating backtracking of a scrub.
const MIN_LOOP_AREA_PER_INK = 0.133;
const OPEN_LOOP_AREA_PER_INK = 0.175;
const NEARLY_CLOSED_GAP_TO_INK = 0.23;
const MAX_WEAK_LOOP_GAP_TO_INK = 0.36;
const MAX_WEAK_NORMALIZED_GAP_TO_INK = 0.22;
const MIN_LOOP_AREA_SHARE = 0.46;
const MIN_LOOP_THICKNESS_PX = 5;
const MIN_LOOP_ASPECT = 0.055;
// A ring along a full-width row is flatter than that and still taller than a
// line drawn by hand.
const CLEAR_LOOP_THICKNESS_PX = 24;

function enclosureOutline(points) {
  const outline = sampleStroke(points, 64);
  return encloses(outline) ? outline : null;
}

function encloses(points) {
  if (points.length < 3) return false;
  const center = points.reduce((sum, p) => ({ x: sum.x + p.x, y: sum.y + p.y }), { x: 0, y: 0 });
  center.x /= points.length;
  center.y /= points.length;
  let xx = 0, xy = 0, yy = 0;
  for (const p of points) {
    const x = p.x - center.x, y = p.y - center.y;
    xx += x * x;
    xy += x * y;
    yy += y * y;
  }
  const angle = 0.5 * Math.atan2(2 * xy, xx - yy);
  const axis = { x: Math.cos(angle), y: Math.sin(angle) };
  const normal = { x: -axis.y, y: axis.x };
  const aligned = points.map(p => ({ x: along(p, center, axis), y: along(p, center, normal) }));
  const { width, height } = boundsOf(aligned);
  if (height < Math.max(MIN_LOOP_THICKNESS_PX, Math.min(CLEAR_LOOP_THICKNESS_PX, width * MIN_LOOP_ASPECT))) return false;

  // Measure in a unit box so a ring around a short row is judged like a round
  // one. Simplify after scaling to discount jitter without erasing its thin side.
  const unit = aligned.map(p => ({ x: p.x / width, y: p.y / height }));
  const path = simplifyStroke(unit, STROKE_JITTER_RATIO);
  const gap = distance(path[0], path.at(-1));
  const length = strokeLength(path);
  const unscaledGap = distance(points[0], points.at(-1)) / strokeLength(points);
  const normalizedGap = gap / length;
  if (normalizedGap > MAX_LOOP_GAP_TO_INK ||
      (unscaledGap > LONG_SCREEN_GAP_TO_INK && normalizedGap > MAX_NORMALIZED_LONG_GAP_TO_INK)) return false;
  let doubleArea = 0;
  for (let i = 0, j = path.length - 1; i < path.length; j = i++) {
    doubleArea += path[j].x * path[i].y - path[j].y * path[i].x;
  }
  const area = Math.abs(doubleArea) / 2;
  if (area < MIN_LOOP_AREA_SHARE) return false;
  const areaPerInk = area / (length + gap);
  // Weaker area evidence needs closer ends to distinguish a ring from a
  // curved arrow with a continuous V head.
  const endsAreClose = unscaledGap <= NEARLY_CLOSED_GAP_TO_INK ||
    (normalizedGap <= MAX_WEAK_NORMALIZED_GAP_TO_INK && unscaledGap <= MAX_WEAK_LOOP_GAP_TO_INK);
  return areaPerInk >= OPEN_LOOP_AREA_PER_INK || (areaPerInk >= MIN_LOOP_AREA_PER_INK && endsAreClose);
}

function along(point, origin, axis) {
  return (point.x - origin.x) * axis.x + (point.y - origin.y) * axis.y;
}

function axisFrom(tail, tip, chord) {
  return { x: (tip.x - tail.x) / chord, y: (tip.y - tail.y) / chord };
}

// A curved shaft can bow out, but it still makes steady progress towards its
// tip. A loop or an earlier barb doubles back along that same axis.
const MIN_ARROW_SHAFT_PX = 10;
const MAX_SHAFT_BACKTRACK = 0.13;
const MAX_SHAFT_BOW = 0.34;

function shaftFollowsAxis(points, end, tail, axis, chord) {
  let furthest = 0;
  const normal = { x: -axis.y, y: axis.x };
  for (let i = 1; i < end; i++) {
    const progress = along(points[i], tail, axis);
    if (progress < furthest - MAX_SHAFT_BACKTRACK * chord ||
        Math.abs(along(points[i], tail, normal)) > MAX_SHAFT_BOW * chord) return false;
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

// Measure the initial turn across roughly one tenth of the shaft. The barb
// should reverse along the shaft immediately and stay near its tip.
const BARB_LOOKAHEAD = 0.095;
const MIN_BARB_REVERSE = 0.17;
const MAX_HEAD_REACH_BACK = 0.60;
const MIN_BARB_SIDE_REACH = 0.032;
// A continuous V may trace one barb out and back before drawing the other.
const MAX_CONTINUOUS_HEAD_INK = 1.9;
const MIN_CONTINUOUS_HEAD_INK = 0.09;
const MIN_CONTINUOUS_HEAD_REACH_BACK = 0.08;
// In a continuous stroke the turn marks the tip. A separately drawn head can
// land a little farther forward when the finger returns to the glass.
const MAX_CONTINUOUS_HEAD_OVERSHOOT = 0.045;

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
    if (chord < MIN_ARROW_SHAFT_PX || head < MIN_CONTINUOUS_HEAD_INK * chord || head > MAX_CONTINUOUS_HEAD_INK * chord) continue;

    const axis = axisFrom(tail, tip, chord);
    if (!shaftFollowsAxis(points, i, tail, axis, chord)) continue;
    const projections = points.slice(i).map(point => along(point, tip, axis));
    const back = Math.min(...projections);
    if (Math.max(...projections) > MAX_CONTINUOUS_HEAD_OVERSHOOT * chord ||
        back > -MIN_CONTINUOUS_HEAD_REACH_BACK * chord || back < -MAX_HEAD_REACH_BACK * chord) continue;
    const normal = { x: -axis.y, y: axis.x };
    if (!points.slice(i + 1).some(point => Math.abs(along(point, tip, normal)) > MIN_BARB_SIDE_REACH * chord)) continue;
    // A barb immediately moves back along the shaft axis. A smooth bend only
    // turns back later, and a zigzag's earlier reversals use up too much ink.
    const at = shaft + Math.min(head, BARB_LOOKAHEAD * chord);
    next = Math.max(next, i + 1);
    while (next < points.length - 1 && lengths[next] < at) next++;
    const barb = atLength(points, lengths, next, at);
    const reverse = -along(barb, tip, axis) / (at - shaft);
    if (reverse < MIN_BARB_REVERSE) continue;
    const quality = chord / shaft + reverse;
    if (!best || quality > best.quality) best = { tip, tail, quality };
  }
  return best;
}

// A closed head can start along any edge and the shaft can end at its base
// rather than its point. Allow finger jitter while keeping the three corners.
const TRIANGLE_CLOSURE_RATIO = 0.12;
const TRIANGLE_JITTER_RATIO = 0.13;
const TRIANGLE_JITTER_PX = 3.5;
const TRIANGLE_MIN_SIDE = 0.04;
const TRIANGLE_MAX_SHAFT_GAP = 0.08;
const TRIANGLE_MAX_TIP_OVERSHOOT = 0.60;

function closedHeadArrow(shaftPath, head) {
  if (head.length < 4) return null;
  const box = boundsOf(head);
  const size = Math.max(box.width, box.height);
  if (distance(head[0], head.at(-1)) > Math.max(3, TRIANGLE_CLOSURE_RATIO * size)) return null;
  const ends = [shaftPath[0], shaftPath.at(-1)];
  const chord = distance(...ends);
  if (chord < MIN_ARROW_SHAFT_PX) return null;
  for (const shaftEnd of ends) {
    const tail = shaftEnd === ends[0] ? ends[1] : ends[0];
    const axis = axisFrom(tail, shaftEnd, chord);
    const path = shaftEnd === ends[0] ? [...shaftPath].reverse() : shaftPath;
    if (!shaftFollowsAxis(path, path.length - 1, tail, axis, chord)) continue;
    const tip = triangleTip(head, shaftEnd, axis, chord, size);
    if (tip) return { tip, tail };
  }
  return null;
}

function triangleTip(head, shaftEnd, axis, chord, size) {
  const loop = head.slice(0, -1);
  let apexIndex = 0;
  for (let i = 1; i < loop.length; i++) {
    if (along(loop[i], loop[apexIndex], axis) > 0) apexIndex = i;
  }
  const apex = loop[apexIndex];
  const reach = along(apex, shaftEnd, axis);
  const gap = Math.max(3, TRIANGLE_MAX_SHAFT_GAP * chord);
  if (reach < -gap || reach > TRIANGLE_MAX_TIP_OVERSHOOT * chord) return null;

  const closed = [...loop.slice(apexIndex), ...loop.slice(0, apexIndex), apex];
  const corners = simplifyStroke(closed, Math.max(TRIANGLE_JITTER_PX, TRIANGLE_JITTER_RATIO * size));
  if (corners.length !== 4) return null;
  const normal = { x: -axis.y, y: axis.x };
  const sides = corners.slice(1, 3).map(point => along(point, shaftEnd, normal));
  if (Math.min(...sides) > -TRIANGLE_MIN_SIDE * chord || Math.max(...sides) < TRIANGLE_MIN_SIDE * chord) return null;
  if (corners.slice(1, 3).some(point => along(point, apex, axis) > -MIN_GROUPED_HEAD_REACH_BACK * chord ||
    along(point, shaftEnd, axis) < -MAX_HEAD_REACH_BACK * chord)) return null;

  // The shaft must enter the head or end close to one of its edges.
  const distances = corners.slice(0, 3).map((point, i) => {
    const edge = axisFrom(point, corners[i + 1], distance(point, corners[i + 1]));
    return along(shaftEnd, point, { x: -edge.y, y: edge.x });
  });
  return distances.every(d => d >= -gap) || distances.every(d => d <= gap) ? apex : null;
}

function groupedArrow(paths) {
  const strokes = paths.map(points => ({ points, length: strokeLength(points) }))
    .sort((a, b) => distance(b.points[0], b.points.at(-1)) - distance(a.points[0], a.points.at(-1)));
  for (const shaft of strokes) {
    const ends = [shaft.points[0], shaft.points.at(-1)];
    const chord = distance(...ends);
    if (chord < MIN_ARROW_SHAFT_PX) continue;
    for (const tip of ends) {
      const tail = tip === ends[0] ? ends[1] : ends[0];
      const axis = axisFrom(tail, tip, chord);
      const points = tip === ends[0] ? [...shaft.points].reverse() : shaft.points;
      if (!shaftFollowsAxis(points, points.length - 1, tail, axis, chord)) continue;
      if (strokes.every(head => head === shaft || isArrowHead(head, tip, axis, chord))) return { tip, tail };
    }
  }
  return null;
}

// A broad V can use more ink than the shaft. Limit both its total ink and how
// far it reaches behind the tip so crossing lines do not become arrowheads.
const MAX_GROUPED_HEAD_INK = 1.32;
const MAX_HEAD_TIP_GAP = 0.17;
const MAX_GROUPED_HEAD_OVERSHOOT = 0.16;
const MIN_GROUPED_HEAD_REACH_BACK = 0.065;
const MIN_GROUPED_HEAD_INK = 0.06;
const ARROW_HEAD_SAMPLES = 16;

function isArrowHead(head, tip, axis, chord) {
  if (head.length > MAX_GROUPED_HEAD_INK * chord) return false;
  let near = Infinity, front = -Infinity, back = Infinity;
  for (const point of sampleStroke(head.points, ARROW_HEAD_SAMPLES)) {
    near = Math.min(near, distance(tip, point));
    const projection = along(point, tip, axis);
    front = Math.max(front, projection);
    back = Math.min(back, projection);
  }
  return near <= Math.max(2, MAX_HEAD_TIP_GAP * chord) && front < MAX_GROUPED_HEAD_OVERSHOOT * chord &&
    back > -MAX_HEAD_REACH_BACK * chord && back < -MIN_GROUPED_HEAD_REACH_BACK * chord && head.length > MIN_GROUPED_HEAD_INK * chord;
}

function isStrike(paths) {
  if (paths.length === 2) return crossed(...paths);
  if (paths.length !== 1 || paths[0].length < 2) return false;
  const points = paths[0];
  const box = boundsOf(points);
  const chord = distance(points[0], points.at(-1));
  return strokeLength(points) < 1.4 * chord && Math.min(box.width, box.height) < 0.28 * Math.max(box.width, box.height);
}

// Two straight-ish strokes must meet well away from their ends (a V or L)
// and at a clear angle. The normalized determinant is the sine of that angle.
const MAX_CROSS_INK_RATIO = 1.35;
const MIN_CROSS_ANGLE_SINE = 0.35;
const CROSS_END_MARGIN = 0.15;

function crossed(a, b) {
  if (a.length < 2 || b.length < 2) return false;
  const da = { x: a.at(-1).x - a[0].x, y: a.at(-1).y - a[0].y };
  const db = { x: b.at(-1).x - b[0].x, y: b.at(-1).y - b[0].y };
  const lenA = Math.hypot(da.x, da.y), lenB = Math.hypot(db.x, db.y);
  if (strokeLength(a) > MAX_CROSS_INK_RATIO * lenA || strokeLength(b) > MAX_CROSS_INK_RATIO * lenB) return false;
  const determinant = da.x * db.y - da.y * db.x;
  if (Math.abs(determinant) <= MIN_CROSS_ANGLE_SINE * lenA * lenB) return false;
  const dx = b[0].x - a[0].x, dy = b[0].y - a[0].y;
  const t = (dx * db.y - dy * db.x) / determinant;
  const u = (dx * da.y - dy * da.x) / determinant;
  return [t, u].every(progress => progress > CROSS_END_MARGIN && progress < 1 - CROSS_END_MARGIN);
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
