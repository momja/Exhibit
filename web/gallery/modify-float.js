/* Where the floating artifact goes while the conversation is open (Exh-xj41),
 * as plain geometry.
 *
 * The conversation owns the window and the artifact floats over it as a small
 * live picture, like a call's picture-in-picture: it docks in a corner, a throw
 * carries it to another, and a release against a side edge tucks it away with
 * a sliver left showing. The rules are the original artifact pill's (removed
 * in be813fd5), so the two surfaces that ever floated over a page move alike.
 *
 * No DOM here: every function takes rectangles and numbers and returns a
 * decision, so the rules are tested by calling them. modify-shell.js measures
 * the page, asks these, and draws the answer.
 *
 * Corners are two letters, vertical then horizontal: "tl", "tr", "bl", "br".
 * Edges are "left" and "right", the two sides it can be tucked away on.
 */

// A release with the pointer this close to a side edge tucks the artifact away.
// Positional only: how fast it was thrown never tucks it, because a throw that
// projected past the edge hid pictures people meant to keep.
export const TUCK_ZONE_PX = 24;

// How much of a tucked artifact stays on screen: enough to see it is there and
// to grab, not enough to read.
export const TUCK_PEEK_PX = 32;

// A throw lands where its centre would be this long after release, so a flick
// toward a corner reaches it while a slow drop lands where it was dropped.
export const PROJECTION_MS = 200;

// Velocity is read from the pointer's last moments, and counts as zero once the
// pointer has rested this long before release.
export const VELOCITY_WINDOW_MS = 80;
export const VELOCITY_REST_MS = 60;

// Travel before a press on the picture is a drag rather than a tap.
export const DRAG_SLOP_PX = 6;

export const DEFAULT_PLACEMENT = Object.freeze({ mode: 'corner', corner: 'tr' });

export function isTop(corner) { return corner[0] === 't'; }
export function isLeft(corner) { return corner[1] === 'l'; }

// The picture's size for the artifact's aspect. A phone gets a thumbnail a
// thumb can grab without hiding the conversation; a wide window gets one sized
// to the margin beside the reading column, which it fits once the window is
// wide enough to have one (about 1100px; narrower, it overlaps the column and
// the transcript keeps its corner clear).
//
// It never outgrows the free area it docks in (`area`, when given): a short
// window with the keyboard up gets a smaller picture, not one that reaches
// over the reply the person is typing.
export function floatSize(artifact, viewport, column, area = null) {
  const aspect = artifact.width > 0 ? artifact.height / artifact.width : 1;
  const wide = viewport.width >= 760;
  let width = wide
    ? clamp((viewport.width - column) / 2 - 32, 200, 400)
    : clamp(viewport.width * 0.3, 96, 132);
  if (area) width = Math.min(width, area.width);
  const maxHeight = Math.min(viewport.height * (wide ? 0.42 : 0.34), area ? area.height : Infinity);
  if (width * aspect > maxHeight) width = maxHeight / aspect;
  return { width: Math.round(width), height: Math.round(width * aspect) };
}

// The picture's top-left point when docked in a corner of `area` (the part of
// the window the conversation leaves free: below its header, above its reply).
export function cornerPosition(corner, size, area) {
  return {
    x: isLeft(corner) ? area.x : area.x + area.width - size.width,
    y: isTop(corner) ? area.y : area.y + area.height - size.height
  };
}

// Tucked against a side, with TUCK_PEEK_PX of it showing, at its height on
// that side (a fraction of the area, so a rotation keeps it in proportion).
export function tuckPosition(edge, yFraction, size, area, viewport) {
  const free = Math.max(0, area.height - size.height);
  return {
    x: edge === 'left' ? TUCK_PEEK_PX - size.width : viewport.width - TUCK_PEEK_PX,
    y: area.y + clamp(yFraction, 0, 1) * free
  };
}

// Where a placement draws the picture: {x, y, width, height}.
export function placementBox(placement, size, area, viewport) {
  const point = placement.mode === 'tucked'
    ? tuckPosition(placement.edge, placement.yFraction, size, area, viewport)
    : cornerPosition(placement.corner, size, area);
  return { x: point.x, y: point.y, width: size.width, height: size.height };
}

// The side a release tucks the picture away on, or null to dock in a corner.
export function tuckEdgeAt(pointerX, viewportWidth) {
  if (pointerX <= TUCK_ZONE_PX) return 'left';
  if (pointerX >= viewportWidth - TUCK_ZONE_PX) return 'right';
  return null;
}

// Pointer velocity in px/ms from samples [{t, x, y}] oldest first, or zero if
// the pointer came to rest before `now`.
export function pointerVelocity(samples, now) {
  if (samples.length < 2) return { x: 0, y: 0 };
  const since = samples[samples.length - 1].t - VELOCITY_WINDOW_MS;
  const first = samples.find((sample) => sample.t >= since) || samples[0];
  const last = samples[samples.length - 1];
  const dt = last.t - first.t;
  if (now - last.t > VELOCITY_REST_MS || dt < 8) return { x: 0, y: 0 };
  return { x: (last.x - first.x) / dt, y: (last.y - first.y) / dt };
}

// The corner a release docks in: the quadrant of `area` the throw carries the
// picture's centre into.
export function releaseCorner(position, size, velocity, area) {
  const cx = position.x + size.width / 2 + velocity.x * PROJECTION_MS;
  const cy = position.y + size.height / 2 + velocity.y * PROJECTION_MS;
  return (cy < area.y + area.height / 2 ? 't' : 'b') + (cx < area.x + area.width / 2 ? 'l' : 'r');
}

// The height a tucked picture keeps, as a fraction of the area.
export function tuckFraction(y, size, area) {
  const free = area.height - size.height;
  return free > 0 ? clamp((y - area.y) / free, 0, 1) : 0;
}

// What an arrow key on the picture does from a corner: move to the
// neighbouring corner, or, pushed past a side edge, tuck it away on that side.
// From a tucked picture the arrow away from its edge brings it back.
// Returns a placement, or null for a key that does nothing.
export function arrowMove(placement, key) {
  if (placement.mode === 'tucked') {
    const back = placement.edge === 'left' ? 'ArrowRight' : 'ArrowLeft';
    return key === back ? untuck(placement) : null;
  }
  const v = placement.corner[0];
  const h = placement.corner[1];
  if (key === 'ArrowUp') return { mode: 'corner', corner: 't' + h };
  if (key === 'ArrowDown') return { mode: 'corner', corner: 'b' + h };
  if (key === 'ArrowLeft') return h === 'l' ? tuck('left', v) : { mode: 'corner', corner: v + 'l' };
  if (key === 'ArrowRight') return h === 'r' ? tuck('right', v) : { mode: 'corner', corner: v + 'r' };
  return null;
}

function tuck(edge, vertical) {
  return { mode: 'tucked', edge, yFraction: vertical === 't' ? 0 : 1 };
}

// The corner a tucked picture comes back to: the nearer one on its side.
export function untuck(placement) {
  const vertical = placement.yFraction < 0.5 ? 't' : 'b';
  return { mode: 'corner', corner: vertical + (placement.edge === 'left' ? 'l' : 'r') };
}

// A stored placement is trusted only in a shape this module would have written.
export function parsePlacement(value) {
  if (value?.mode === 'corner' && typeof value.corner === 'string' && /^[tb][lr]$/.test(value.corner)) {
    return { mode: 'corner', corner: value.corner };
  }
  if (value?.mode === 'tucked' && (value.edge === 'left' || value.edge === 'right')
      && Number.isFinite(value.yFraction)) {
    return { mode: 'tucked', edge: value.edge, yFraction: clamp(value.yFraction, 0, 1) };
  }
  return { ...DEFAULT_PLACEMENT };
}

function clamp(value, low, high) {
  return Math.min(high, Math.max(low, value));
}
