/* The modify pen: red marks over the artifact preview, and the read-only bridge
 * that asks the artifact what a mark points at (Exh-64uv,
 * docs/designs/modify-mode.md §3, §5 B).
 *
 * Two halves meet here. This module owns everything the person draws — the ink,
 * the numbered badges, the grouping of strokes into one mark — and the host half
 * of the frame protocol: one bounded query per mark, correlated by a fresh
 * request id, answered only by the mounted frame from its opaque origin. The
 * reply is untrusted artifact data. It can describe a mark and nothing else: it
 * never starts a session, opens a question, changes a URL or submits an edit. A
 * reply may also carry a bounded PNG of the element it named (Exh-xj41,
 * docs/designs/remove-agent-page.md §0 item 3, package E). The host validates
 * that picture's type and size and keeps it on the mark as opaque data — it is
 * never parsed and never enters the page — so a later prompt can attach it as
 * context for what the mark pointed at.
 *
 * The pen layer (#modify-pen) sits over the stage and takes the pointer only
 * while the pen is on, so Use keeps working exactly as it did. A tap in pen mode
 * is a point mark, which is what makes marking possible by touch and by
 * keyboard-equivalent taps as well as by drawing.
 *
 * Ink and badges are drawn in the host page's CSS pixels; marks and queries are
 * in the artifact's own viewport CSS pixels. modify-geometry.js owns that
 * arithmetic, and the two never mix: a mark's rect is frame coordinates, so a
 * mark does not have to be redrawn when the layout moves.
 */
import {
  GROUP_WINDOW_MS, MAX_STROKE_POINTS, QUERY_TIMEOUT_MS, TAP_SLOP_PX,
  addStrokeToGroup, boundsOf, classifyStrokes, distance, frameToHostPoint, hostToFramePoint,
  joinsGroup, padRect, sampleRegionPoints, strokeOf, viewportOf, clampRectToViewport
} from './modify-geometry.js';

// Eight unsent marks is what the prompt contract carries (§3), so the pen stops
// there rather than accepting a mark it would have to drop at Send.
const MAX_MARKS = 8;
// A mark's picture is PNG, and the frame already keeps its base64 under this
// bound before sending (internal/render/snippet.go). The same number here is the
// guard rather than the courtesy: a reply from a frame that overshoots loses its
// picture instead of handing Send an image the prompt budget cannot carry.
const MAX_IMAGE_BASE64 = 1500000;
const IMAGE_MIME_TYPE = 'image/png';
// One active gesture, plus the version query and a little slack.
const MAX_PENDING = 4;
// A frame's reply names at most this many targets per mark (§3).
const MAX_ELEMENTS = 4;
const MAX_CLASSES = 8;
const SVG_NS = 'http://www.w3.org/2000/svg';
// A pointer that travels less than this cannot be a stroke, at mouse precision.
const MOUSE_SLOP_PX = 4;
// How long a chip's outline stays on its own before the whole set comes back.
const HIGHLIGHT_MS = 1200;

// Discard sub-pixel noise and avoid filling the history on slow movement.
const STROKE_POINT_SPACING_PX = 2;

function retainPoint(stroke, point) {
  // Thin the whole history evenly so the end of a slow ring or arrow still
  // makes it into a stroke after the point budget fills.
  if (stroke.points.length >= MAX_STROKE_POINTS) {
    stroke.points = stroke.points.filter((_, index) => index % 2 === 0);
    stroke.stride *= 2;
  }
  stroke.points.push(point);
}

export function sampleStrokeMove(stroke, point) {
  if (distance(point, stroke.last) < STROKE_POINT_SPACING_PX) return false;
  stroke.last = point;
  if (++stroke.sample % stroke.stride === 0) retainPoint(stroke, point);
  return true;
}

export function sampleStrokeEnd(stroke, point) {
  if (distance(point, stroke.points.at(-1)) >= STROKE_POINT_SPACING_PX) retainPoint(stroke, point);
}

export function connectModifyMarks({ root, frame, onChange }) {
  const doc = root.ownerDocument || document;
  const pen = root.querySelector('#modify-pen');
  const ink = root.querySelector('#modify-ink');
  const stage = root.querySelector('#modify-stage') || frame;

  const marks = [];
  // The strokes behind each mark, in frame CSS pixels, kept only for drawing.
  const markStrokes = new Map();
  // requestId -> {generation, gesture, strokes, rect, version, timer}
  const pending = new Map();
  // Marks a send has taken: in flight, or waiting in the queue to be checked
  // against the head before it goes. Undo leaves them alone; the send that
  // holds them gives them up (remove, or release when it hands them back).
  const held = new Set();
  // Strokes (taps included) the person has finished, ever; each keeps its serial. A
  // caller keeps a reading and passes it to undo as `after`, which a count of
  // marks could not stand in for (replies land late, marks are removed).
  let drawnStrokes = 0;
  const listeners = [];

  let generation = 0;
  let versionSeq = null;
  let nextNumber = 1;
  let enabled = false;
  let visible = false;
  let gesture = null;
  let group = null;
  let preview = null;
  let highlightTimer = null;
  let disposed = false;

  function listen(target, type, handler, options) {
    target.addEventListener(type, handler, options);
    listeners.push(() => target.removeEventListener(type, handler, options));
  }

  // ------------------------------------------------------------------ state
  function snapshot() {
    return {
      generation,
      versionSeq,
      resolving: gesture !== null || group !== null || [...pending.values()].some(request => request.gesture !== 'info'),
      drawing: gesture !== null,
      drawnStrokes,
      marks: marks.map(mark => ({
        ...mark,
        image: mark.image ? { ...mark.image } : null,
        elements: mark.elements.map(element => ({ ...element, classes: [...element.classes] }))
      }))
    };
  }

  function emit() {
    if (disposed) return;
    if (typeof onChange === 'function') onChange(snapshot());
  }

  // ------------------------------------------------------------- the frame
  function measureViewport() {
    const rect = typeof stage.getBoundingClientRect === 'function'
      ? stage.getBoundingClientRect()
      : { left: 0, top: 0, width: 0, height: 0 };
    return viewportOf(rect, { width: frame.offsetWidth, height: frame.offsetHeight });
  }

  function frameSize() {
    const viewport = measureViewport();
    return { width: viewport.frameWidth, height: viewport.frameHeight };
  }

  function send(message) {
    const target = frame.contentWindow;
    if (!target || typeof target.postMessage !== 'function') return;
    // The frame's origin is opaque, so '*' is the only reachable target Origin.
    // Identity is proven the other way round: a reply is accepted only from this
    // frame's window proxy, at origin 'null', for a request we are waiting on.
    target.postMessage(message, '*');
  }

  // ---------------------------------------------------------- capture ids
  // A fresh unpredictable id per query. It is what correlates a reply with the
  // mark it belongs to, so it must not be guessable from another frame's page.
  function freshRequestId() {
    const bytes = new Uint8Array(16);
    const source = typeof globalThis !== 'undefined' ? globalThis.crypto : null;
    if (source && typeof source.getRandomValues === 'function') source.getRandomValues(bytes);
    else for (let i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256);
    let id = 'm';
    for (const byte of bytes) id += byte.toString(16).padStart(2, '0');
    return id;
  }

  function startQuery(strokes, box) {
    if (marks.length >= MAX_MARKS) {
      notifyFull();
      drawInk();
      return;
    }
    const verdict = classifyStrokes(strokes);
    const size = frameSize();
    const rect = clampRectToViewport(padRect(box, 4), size) || editableBox(box);
    const query = verdict.gesture === 'point' || verdict.gesture === 'arrow'
      ? { kind: 'point', tip: { x: verdict.tip.x, y: verdict.tip.y }, rect }
      : { kind: 'region', rect };
    if (verdict.outline) query.outline = verdict.outline;
    const requestId = freshRequestId();
    const timer = setTimeout(() => expireQuery(requestId), QUERY_TIMEOUT_MS);
    pending.set(requestId, { generation, gesture: verdict.gesture, strokes, rect, timer });
    while (pending.size > MAX_PENDING) expireQuery(pending.keys().next().value);
    send({ __exSnippet: 'modify-query', requestId, query });
    drawInk();
    emit();
  }

  function editableBox(box) {
    return { x: box.x, y: box.y, width: Math.max(1, box.width), height: Math.max(1, box.height) };
  }

  // The version is worth knowing before the first mark: an owner page whose
  // render is behind the head can say so about a text-only request too.
  function requestVersion() {
    if (pending.size >= MAX_PENDING) return;
    const requestId = freshRequestId();
    const timer = setTimeout(() => dropQuery(requestId), QUERY_TIMEOUT_MS);
    pending.set(requestId, { generation, gesture: 'info', strokes: [], rect: null, timer });
    send({ __exSnippet: 'modify-query', requestId, query: { kind: 'info' } });
    emit();
  }

  function dropQuery(requestId) {
    const request = pending.get(requestId);
    if (!request) return;
    pending.delete(requestId);
    clearTimeout(request.timer);
    drawInk();
    emit();
  }

  // A frame that never answers leaves the gesture as a region: the person's mark
  // stays where they put it, with no claim about what is under it.
  function expireQuery(requestId) {
    const request = pending.get(requestId);
    if (!request) return;
    pending.delete(requestId);
    clearTimeout(request.timer);
    if (request.gesture === 'info') {
      drawInk();
      emit();
      return;
    }
    if (request.generation !== generation) {
      drawInk();
      emit();
      return;
    }
    addMark(requestId, request, [], request.rect, versionSeq, null);
  }

  function addMark(id, request, elements, rect, reportedVersion, image) {
    if (marks.length >= MAX_MARKS) {
      notifyFull();
      drawInk();
      emit();
      return;
    }
    marks.push({
      id,
      number: nextNumber++,
      generation,
      versionSeq: reportedVersion,
      gesture: request.gesture,
      rect,
      elements,
      // The frame's picture of the mark's main element, or null when it had
      // none to give. It rides the mark to Send so a prompt can carry it.
      image,
      detached: false
    });
    markStrokes.set(id, request.strokes || []);
    drawInk();
    showHighlights();
    emit();
  }

  function notifyFull() {
    if (typeof CustomEvent !== 'function') return;
    doc.dispatchEvent(new CustomEvent('exhibit:modify-marks-full', { detail: { limit: MAX_MARKS } }));
  }

  // ------------------------------------------------------- replies (untrusted)
  function onMessage(event) {
    if (disposed) return;
    // The mounted frame is the only source that counts, and a sandboxed frame's
    // origin is the string 'null' — the window identity is what proves it.
    if (event.source !== frame.contentWindow) return;
    if (event.origin !== 'null') return;
    const data = event.data;
    if (!data || typeof data !== 'object') return;
    if (data.__exSnippet === 'modify-result') acceptResult(data);
    else if (data.__exSnippet === 'modify-detached') acceptDetached(data);
  }

  function acceptResult(data) {
    const request = typeof data.requestId === 'string' ? pending.get(data.requestId) : null;
    // A reply for a document that has since loaded again describes a page that
    // no longer exists: the generation check is the reload boundary.
    if (!request || request.generation !== generation) return;
    pending.delete(data.requestId);
    clearTimeout(request.timer);
    const reported = finiteVersion(data.versionSeq);
    if (reported !== null) versionSeq = reported;
    if (request.gesture === 'info') {
      drawInk();
      emit();
      return;
    }
    const rect = readRect(data.rect) || request.rect;
    addMark(data.requestId, request, readElements(data.elements), rect, reported !== null ? reported : versionSeq, readImage(data.image));
  }

  function acceptDetached(data) {
    const mark = typeof data.requestId === 'string' ? marks.find(candidate => candidate.id === data.requestId) : null;
    if (!mark || mark.detached) return;
    mark.detached = true;
    drawInk();
    showHighlights();
    emit();
  }

  function finiteVersion(value) {
    return typeof value === 'number' && Number.isFinite(value) && Number.isInteger(value) && value > 0 ? value : null;
  }

  function readRect(rect) {
    if (!rect || typeof rect !== 'object') return null;
    const numbers = [rect.x, rect.y, rect.width, rect.height];
    if (!numbers.every(value => typeof value === 'number' && Number.isFinite(value) && Math.abs(value) <= 100000)) return null;
    if (!(rect.width > 0) || !(rect.height > 0)) return null;
    return { x: rect.x, y: rect.y, width: rect.width, height: rect.height };
  }

  function readElements(elements) {
    if (!Array.isArray(elements)) return [];
    const kept = [];
    for (const element of elements.slice(0, MAX_ELEMENTS)) {
      if (!element || typeof element !== 'object') continue;
      kept.push({
        selector: readString(element.selector, 512),
        tag: readString(element.tag, 32).toLowerCase(),
        id: readString(element.id, 128),
        classes: Array.isArray(element.classes)
          ? element.classes.slice(0, MAX_CLASSES).map(name => readString(name, 80)).filter(Boolean)
          : [],
        text: readString(element.text, 200),
        outerHTML: readString(element.outerHTML, 2000),
        rect: readRect(element.rect),
        coverage: typeof element.coverage === 'number' && Number.isFinite(element.coverage)
          ? Math.max(0, Math.min(1, element.coverage))
          : 0
      });
    }
    return kept;
  }

  // A picture is optional context, so anything that does not arrive whole is
  // dropped rather than repaired: no mark with half an image, no image the
  // prompt budget cannot carry.
  function readImage(image) {
    if (!image || typeof image !== 'object') return null;
    if (image.mimeType !== IMAGE_MIME_TYPE) return null;
    const data = image.data;
    if (typeof data !== 'string' || !data.length || data.length > MAX_IMAGE_BASE64) return null;
    return { data, mimeType: IMAGE_MIME_TYPE };
  }

  function readString(value, max) {
    return typeof value === 'string' ? value.slice(0, max) : '';
  }

  // ------------------------------------------------------------ pen pointer
  function onPointerDown(event) {
    if (!enabled || disposed) return;
    if (event.button !== undefined && event.button !== 0) return;
    if (gesture) {
      // A second pointer is a pinch, not a mark: drop what was drawn.
      cancelGesture();
      return;
    }
    if (typeof event.preventDefault === 'function') event.preventDefault();
    if (typeof pen.setPointerCapture === 'function') {
      try { pen.setPointerCapture(event.pointerId); } catch (error) { /* capture is a convenience */ }
    }
    const viewport = measureViewport();
    const start = hostToFramePoint(pointerPoint(event), viewport);
    const startedAt = Date.now();
    const continuesGroup = group && joinsGroup(group, { box: boundsOf([start]) }, startedAt - group.endedAt);
    // The pause is measured between strokes. Drawing the next barb can take
    // longer than that pause without making it a separate mark.
    if (continuesGroup) clearTimeout(group.timer);
    gesture = {
      pointerId: event.pointerId, viewport, start, last: start, points: [start], sample: 0, stride: 1,
      startedAt, continuedGroup: continuesGroup ? group : null,
      moved: false, slop: event.pointerType === 'mouse' ? MOUSE_SLOP_PX : TAP_SLOP_PX
    };
    emit();
  }

  function onPointerMove(event) {
    if (!gesture || event.pointerId !== gesture.pointerId) return;
    const viewport = gesture.viewport;
    const point = hostToFramePoint(pointerPoint(event), viewport);
    if (!sampleStrokeMove(gesture, point)) return;
    if (!gesture.moved && distance(point, gesture.start) > gesture.slop) gesture.moved = true;
    updatePreview();
  }

  function onPointerUp(event) {
    if (!gesture || event.pointerId !== gesture.pointerId) return;
    const finished = gesture;
    gesture = null;
    releasePointer(event.pointerId);
    // A fast stroke can deliver its whole travel in the release, so the release
    // is the last chance to notice that this was a stroke and not a tap.
    const end = hostToFramePoint(pointerPoint(event), finished.viewport);
    if (distance(end, finished.start) > finished.slop) finished.moved = true;
    if (!finished.moved) {
      if (group && finished.continuedGroup === group) resolveGroup();
      drawInk();
      // A tap is a stroke one point long, and counts as drawing like any other.
      const tap = strokeOf(finished.points.slice(0, 1));
      tap.serial = ++drawnStrokes;
      startQuery([tap], boundsOf(finished.points));
      return;
    }
    sampleStrokeEnd(finished, end);
    captureStroke(strokeOf(finished.points), finished.startedAt);
  }

  function cancelGesture() {
    const cancelled = gesture;
    gesture = null;
    setPreview(null);
    if (cancelled) {
      releasePointer(cancelled.pointerId);
      if (group && cancelled.continuedGroup === group) {
        group.timer = setTimeout(resolveGroup, Math.max(0, group.endedAt + GROUP_WINDOW_MS - Date.now()));
      }
    }
    drawInk();
    if (cancelled) emit();
  }

  function releasePointer(pointerId) {
    if (typeof pen.releasePointerCapture !== 'function') return;
    try { pen.releasePointerCapture(pointerId); } catch (error) { /* already released */ }
  }

  function pointerPoint(event) {
    return { x: event.clientX, y: event.clientY };
  }

  // ---------------------------------------------------------------- grouping
  function captureStroke(stroke, startedAt) {
    const now = Date.now();
    stroke.serial = ++drawnStrokes;
    clearTimeout(group && group.timer);
    if (group && joinsGroup(group, stroke, startedAt - group.endedAt)) {
      group = { ...addStrokeToGroup(group, stroke), timer: 0, endedAt: now };
    } else {
      resolveGroup();
      group = { strokes: [stroke], box: stroke.box, timer: 0, endedAt: now };
    }
    group.timer = setTimeout(resolveGroup, GROUP_WINDOW_MS);
    drawInk();
    emit();
  }

  function resolveGroup() {
    const settled = group;
    group = null;
    if (!settled) return;
    clearTimeout(settled.timer);
    startQuery(settled.strokes, settled.box);
  }

  // ---------------------------------------------------------------------- ink
  // The ink is drawn inside the stage, so the stage's transform (the inset
  // around the artifact while modifying) scales it too: a host pixel is 1/scale
  // of the ink's own units. Drawing in host pixels put the ink short of the
  // finger by the inset, more the further it was from the stage's corner.
  function inkOrigin() {
    if (!ink || typeof ink.getBoundingClientRect !== 'function') return { left: 0, top: 0, scale: 1 };
    const rect = ink.getBoundingClientRect();
    const own = ink.clientWidth || 0;
    const scale = own > 0 && rect.width > 0 ? rect.width / own : 1;
    return { left: rect.left, top: rect.top, scale };
  }

  function inkPoint(host, origin) {
    const scale = origin.scale || 1;
    return { x: (host.x - origin.left) / scale, y: (host.y - origin.top) / scale };
  }

  function svgElement(tag, attributes) {
    const node = doc.createElementNS(SVG_NS, tag);
    for (const [name, value] of Object.entries(attributes)) node.setAttribute(name, String(value));
    return node;
  }

  // The retained points of a mark's strokes, in drawing order.
  function pointsOf(strokes) {
    return strokes.flatMap(stroke => stroke.points);
  }

  function strokeLayer(points, viewport, origin, opacity) {
    const layer = svgElement('g', { class: 'modify-mark-strokes', opacity });
    if (!points.length) return layer;
    const path = svgElement('path', { class: 'modify-mark-ink', fill: 'none', 'stroke-linecap': 'round', 'stroke-linejoin': 'round' });
    // Tokens, not literals: the red follows the page's scheme (tokens.css).
    path.style.stroke = 'var(--color-danger)';
    path.style.strokeWidth = '3';
    path.setAttribute('d', pathData(points, viewport, origin));
    layer.appendChild(path);
    return layer;
  }

  function pathData(points, viewport, origin) {
    const commands = [];
    for (const point of points) {
      const at = inkPoint(frameToHostPoint(point, viewport), origin);
      commands.push(`${commands.length ? 'L' : 'M'}${round(at.x)} ${round(at.y)}`);
    }
    return commands.join(' ');
  }

  function round(value) {
    return Math.round(value * 10) / 10;
  }

  // The badge sits on a part of the mark the person can actually see, so an
  // enclosure drawn half off the stage still gets a number they can find.
  function badgeAnchor(mark, viewport, origin) {
    const probes = mark.rect ? sampleRegionPoints(mark.rect) : [];
    const onScreen = probes.find(point => point.x >= 0 && point.y >= 0 && point.x <= viewport.frameWidth && point.y <= viewport.frameHeight);
    const frame = onScreen || { x: mark.rect ? mark.rect.x : 0, y: mark.rect ? mark.rect.y : 0 };
    return inkPoint(frameToHostPoint(frame, viewport), origin);
  }

  function badge(mark, viewport, origin) {
    const anchor = badgeAnchor(mark, viewport, origin);
    const node = svgElement('g', { class: 'modify-mark-badge', transform: `translate(${round(anchor.x)} ${round(anchor.y)})` });
    const ring = svgElement('circle', { class: 'modify-mark-badge-ring', r: 11 });
    ring.style.fill = 'var(--color-danger)';
    const number = svgElement('text', { class: 'modify-mark-number', 'text-anchor': 'middle', y: 4 });
    number.style.fill = 'var(--color-on-danger)';
    number.textContent = String(mark.number);
    node.appendChild(ring);
    node.appendChild(number);
    return node;
  }

  function drawInk() {
    if (!ink || !visible) return;
    const viewport = measureViewport();
    const origin = inkOrigin();
    const layers = [];
    // Strokes the pen has not finished turning into marks yet stay visible, so a
    // gesture is never silently swallowed while its query is out.
    if (group) layers.push(strokeLayer(pointsOf(group.strokes), viewport, origin, '0.55'));
    for (const request of pending.values()) {
      if (request.strokes && request.strokes.length) layers.push(strokeLayer(pointsOf(request.strokes), viewport, origin, '0.55'));
    }
    for (const mark of marks) {
      if (!mark.detached) layers.push(strokeLayer(pointsOf(markStrokes.get(mark.id) || []), viewport, origin, '1'));
      layers.push(badge(mark, viewport, origin));
    }
    ink.replaceChildren(...layers);
    if (preview) ink.appendChild(preview);
  }

  function setPreview(points, viewport, origin) {
    // Clearing always clears, even while the ink is hidden: a preview that
    // survived would be re-attached with stale coordinates on the way back.
    if (!points) {
      preview = null;
      return;
    }
    if (!ink || !visible) return;
    if (!preview) {
      preview = svgElement('path', { class: 'modify-mark-ink modify-mark-preview', fill: 'none', 'stroke-linecap': 'round', 'stroke-linejoin': 'round' });
      preview.style.stroke = 'var(--color-danger)';
      preview.style.strokeWidth = '3';
      preview.style.opacity = '0.55';
      ink.appendChild(preview);
    }
    preview.setAttribute('d', pathData(points, viewport, origin));
  }

  function updatePreview() {
    if (!gesture) return setPreview(null);
    const { points, last, viewport } = gesture;
    setPreview(points.at(-1) === last ? points : [...points, last], viewport, inkOrigin());
  }

  function showHighlights() {
    const requestIds = visible ? marks.filter(mark => !mark.detached).map(mark => mark.id) : [];
    send({ __exSnippet: 'modify-highlight', requestIds });
  }

  // One mark's outline on its own, for a moment: the host's answer to a chip
  // that names it ("make mark 2 green") is to show which one that is. It uses
  // the same frame message as the whole set, and returns to the set after.
  function highlight(id) {
    if (disposed || !visible) return;
    const mark = marks.find(candidate => candidate.id === id);
    if (!mark || mark.detached) return;
    if (highlightTimer !== null) clearTimeout(highlightTimer);
    send({ __exSnippet: 'modify-highlight', requestIds: [id] });
    highlightTimer = setTimeout(() => {
      highlightTimer = null;
      showHighlights();
    }, HIGHLIGHT_MS);
  }

  // ------------------------------------------------------------------- mount
  function onFrameLoad() {
    generation += 1;
    versionSeq = null;
    cancelGesture();
    dropGroup();
    for (const request of pending.values()) clearTimeout(request.timer);
    pending.clear();
    // A mark's rect and descriptors described the document that just went away.
    // Keep them (their notes are the person's) and flag them for re-marking.
    for (const mark of marks) mark.detached = true;
    drawInk();
    if (visible) {
      showHighlights();
      requestVersion();
    }
    emit();
  }

  function dropGroup() {
    if (!group) return;
    clearTimeout(group.timer);
    group = null;
  }

  function onResize() {
    drawInk();
  }

  if (pen) {
    listen(pen, 'pointerdown', onPointerDown);
    listen(pen, 'pointermove', onPointerMove);
    listen(pen, 'pointerup', onPointerUp);
    listen(pen, 'pointercancel', cancelGesture);
    listen(pen, 'lostpointercapture', event => {
      if (gesture && gesture.pointerId === event.pointerId) cancelGesture();
    });
  }
  listen(window, 'message', onMessage);
  listen(window, 'resize', onResize);
  listen(frame, 'load', onFrameLoad);

  function setEnabled(on) {
    const next = !!on;
    if (next === enabled || disposed) return;
    enabled = next;
    if (!enabled) cancelGesture();
  }

  function setVisible(on) {
    const next = !!on;
    if (next === visible || disposed) return;
    visible = next;
    if (ink) {
      // The hidden attribute is HTML's: an SVG element needs the display
      // property as well, and this one is written by the page's own sheet.
      ink.hidden = !visible;
      ink.style.display = visible ? '' : 'none';
    }
    if (!visible) {
      cancelGesture();
      if (ink) ink.replaceChildren();
    } else {
      drawInk();
      requestVersion();
    }
    showHighlights();
  }

  function remove(id) {
    if (highlightTimer !== null) { clearTimeout(highlightTimer); highlightTimer = null; }
    const at = marks.findIndex(mark => mark.id === id);
    if (at < 0) return;
    marks.splice(at, 1);
    markStrokes.delete(id);
    held.delete(id);
    drawInk();
    showHighlights();
    emit();
  }

  // Undo takes back the last thing drawn, whatever stage it has reached: a
  // stroke still under the pointer, else whichever of the strokes still being
  // grouped, the marks the frame has not answered for and the finished marks a
  // send has not taken was drawn last (a slow answer does not reorder them). A
  // late answer for one taken back finds no request and is dropped. With
  // `after`, a reading of drawnStrokes, only drawing that came after it is
  // taken: the caller's way of asking "was anything drawn since the typing?".
  function undo({ after = -Infinity } = {}) {
    if (gesture) {
      cancelGesture();
      return true;
    }
    const newestStroke = strokes => Math.max(0, ...(strokes || []).map(stroke => stroke.serial || 0));
    const candidates = [];
    if (group) candidates.push({ serial: newestStroke(group.strokes), take: dropGroup });
    for (const [id, request] of pending) {
      if (request.gesture === 'info') continue;
      candidates.push({ serial: newestStroke(request.strokes), take: () => {
        clearTimeout(request.timer);
        pending.delete(id);
      } });
    }
    for (const mark of marks) {
      if (held.has(mark.id)) continue;
      candidates.push({ serial: newestStroke(markStrokes.get(mark.id)), take: () => {
        marks.splice(marks.indexOf(mark), 1);
        markStrokes.delete(mark.id);
      } });
    }
    // Only marks with no strokes recorded can tie (at 0); the later in the
    // list, the newer.
    const newest = candidates.reduce((best, candidate) =>
      !best || candidate.serial >= best.serial ? candidate : best, null);
    if (!newest || newest.serial <= after) return false;
    if (highlightTimer !== null) { clearTimeout(highlightTimer); highlightTimer = null; }
    newest.take();
    drawInk();
    showHighlights();
    emit();
    return true;
  }

  function hold(ids) {
    for (const id of ids || []) held.add(id);
  }

  function release(ids) {
    for (const id of ids || []) held.delete(id);
  }

  function clear() {
    if (highlightTimer !== null) { clearTimeout(highlightTimer); highlightTimer = null; }
    if (!marks.length && !pending.size && !group) return;
    for (const mark of marks) markStrokes.delete(mark.id);
    marks.length = 0;
    held.clear();
    for (const request of pending.values()) clearTimeout(request.timer);
    pending.clear();
    dropGroup();
    drawInk();
    showHighlights();
    emit();
  }

  function dispose() {
    if (disposed) return;
    disposed = true;
    if (highlightTimer !== null) { clearTimeout(highlightTimer); highlightTimer = null; }
    cancelGesture();
    dropGroup();
    for (const request of pending.values()) clearTimeout(request.timer);
    pending.clear();
    send({ __exSnippet: 'modify-highlight', requestIds: [] });
    for (const off of listeners.splice(0)) off();
    if (ink) ink.replaceChildren();
  }

  return { setEnabled, setVisible, getState: snapshot, remove, undo, hold, release, clear, highlight, dispose };
}
