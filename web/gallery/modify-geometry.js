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

// One stroke keeps at most this many points. Sampling is a display concern, not
// a fidelity one: the classifier reads a handful of turns.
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
  if (!strokes.length) return { gesture: 'stroke' };
  if (strokes.length === 1 && isTap(strokes[0].points)) {
    const [tip] = strokes[0].points;
    return { gesture: 'point', tip: { x: tip.x, y: tip.y } };
  }
  const arrow = arrowFrom(strokes);
  if (arrow) return { gesture: 'arrow', tip: arrow.tip, tail: arrow.tail };
  return { gesture: shapeOf(strokes) };
}

function isTap(points) {
  if (points.length < 2) return true;
  const box = boundsOf(points);
  return Math.max(box.width, box.height) <= TAP_SLOP_PX && strokeLength(points) <= 2 * TAP_SLOP_PX;
}

// What an arrow points at. An arrow points rather than encloses: it is open, its
// shaft is straight, and all of its turning is in a head at one end — drawn in
// one stroke, a sharp reversal in the stroke's last stretch; drawn in two or
// three, short barbs that touch one end of a long straight stroke. Unlike a
// cross, whose strokes meet in their middles, a head meets the shaft at its end.
function arrowFrom(strokes) {
  if (strokes.length === 1) {
    const sampled = resample(strokes[0].points);
    const turns = corners(sampled);
    if (!turns.length || turns.length > 3) return null;
    const turn = turns[0];
    const shaft = sampled.slice(0, turn.index + 1);
    const shaftLength = distance(shaft[0], turn.point);
    const headLength = strokeLength(sampled.slice(turn.index));
    if (turn.index < 0.5 * sampled.length || shaftLength < 40) return null;
    if (!straight(shaft) || headLength > 0.8 * shaftLength || headLength < 8) return null;
    // The point is the furthest the pen got along the shaft; the barbs all fall
    // back from it.
    const direction = { x: (turn.point.x - sampled[0].x) / shaftLength, y: (turn.point.y - sampled[0].y) / shaftLength };
    let tip = sampled[0], furthest = -Infinity;
    for (const point of sampled) {
      const along = (point.x - sampled[0].x) * direction.x + (point.y - sampled[0].y) * direction.y;
      if (along > furthest) { furthest = along; tip = point; }
    }
    return { tip: { x: tip.x, y: tip.y }, tail: { x: sampled[0].x, y: sampled[0].y } };
  }
  if (strokes.length === 2 || strokes.length === 3) {
    const byLength = [...strokes].sort((a, b) => strokeLength(b.points) - strokeLength(a.points));
    const shaft = byLength[0].points;
    const length = strokeLength(shaft);
    if (length < 40 || !straight(shaft, 1.2)) return null;
    const ends = [shaft[0], shaft[shaft.length - 1]];
    const reach = Math.max(18, 0.22 * length);
    let tipEnd = null;
    for (const stroke of byLength.slice(1)) {
      if (strokeLength(stroke.points) > 0.6 * length) return null;
      const nearest = ends.map(end => Math.min(...stroke.points.map(point => distance(point, end))));
      const end = nearest[0] < nearest[1] ? 0 : 1;
      if (nearest[end] > reach || (tipEnd !== null && end !== tipEnd)) return null;
      tipEnd = end;
    }
    if (tipEnd === null) return null;
    return { tip: { ...ends[tipEnd] }, tail: { ...ends[1 - tipEnd] } };
  }
  return null;
}

function shapeOf(strokes) {
  if (strokes.length === 1) {
    const points = strokes[0].points;
    const box = boundsOf(points);
    const length = strokeLength(points);
    const span = Math.max(box.width, box.height, 1);
    const chord = distance(points[0], points[points.length - 1]);
    // A loop encloses: it ends near where it began and travels about its own box.
    if (chord < 0.35 * span && length > 1.4 * (box.width + box.height) && box.width > 18 && box.height > 14) return 'circle';
    // A straight run through something, across it or down it.
    if (length < 1.4 * chord && (box.height < 0.28 * box.width || box.width < 0.28 * box.height)) return 'strike';
    return 'stroke';
  }
  if (strokes.length === 2 && crossed(strokes)) return 'strike';
  return 'stroke';
}

// A cross is two straight strokes of opposite slope: proofreading's "strike this
// out". Their middles meet, where an arrow's ends do.
function crossed(strokes) {
  const [a, b] = strokes.map(stroke => stroke.points);
  if (!straightLoose(a) || !straightLoose(b)) return false;
  const da = { x: a[a.length - 1].x - a[0].x, y: a[a.length - 1].y - a[0].y };
  const db = { x: b[b.length - 1].x - b[0].x, y: b[b.length - 1].y - b[0].y };
  return Math.sign(da.y * da.x) !== Math.sign(db.y * db.x);
}

const straightLoose = points => straight(points, 1.35);

function straight(points, slack = 1.25) {
  if (points.length < 2) return true;
  return strokeLength(points) < slack * Math.max(1, distance(points[0], points[points.length - 1]));
}

function resample(points, step = 5) {
  if (points.length < 2) return points;
  const out = [points[0]];
  for (let i = 1; i < points.length; i++) {
    let anchor = out[out.length - 1];
    let remaining = distance(anchor, points[i]);
    while (remaining >= step) {
      const ratio = step / remaining;
      anchor = { x: anchor.x + (points[i].x - anchor.x) * ratio, y: anchor.y + (points[i].y - anchor.y) * ratio };
      out.push(anchor);
      remaining = distance(anchor, points[i]);
    }
  }
  return out.length > 1 ? out : points;
}

// The places the pen sharply reversed — a turn of more than about 110 degrees —
// keeping the sharpest of each cluster.
function corners(points, reach = 3) {
  const found = [];
  for (let i = reach; i < points.length - reach; i++) {
    const a = points[i - reach], b = points[i], c = points[i + reach];
    const incoming = { x: b.x - a.x, y: b.y - a.y }, outgoing = { x: c.x - b.x, y: c.y - b.y };
    const scale = Math.hypot(incoming.x, incoming.y) * Math.hypot(outgoing.x, outgoing.y);
    const cosine = scale > 0 ? (incoming.x * outgoing.x + incoming.y * outgoing.y) / scale : 1;
    if (cosine > -0.34) continue;
    const last = found[found.length - 1];
    if (last && i - last.index <= 2 * reach) {
      if (cosine < last.cosine) found[found.length - 1] = { index: i, point: b, cosine };
    } else {
      found.push({ index: i, point: b, cosine });
    }
  }
  return found;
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
