package render

import (
	"fmt"
	"strconv"
)

// snippetTemplate is the element-picker script injected alongside the storage
// shim (Exh-edjk). It sits completely idle until the embedding host page —
// verified by origin — posts {__exSnippet:'activate'}. Then it turns the
// document into a hover-highlight element picker: clicking an element captures
// a structural descriptor (selector, tag/id/classes, trimmed outerHTML) plus a
// best-effort screenshot rasterized inside the sandbox via SVG foreignObject
// (the opaque-origin iframe can screenshot its own DOM; the host cannot), and
// posts both back to the host pinned to the app origin. The host attaches them
// to the next agent prompt as multimodal context.
//
// The script's trailing %s is the modify-mark bridge (Exh-64uv,
// docs/designs/modify-mode.md §3, §5 B), present only where Modify can exist —
// see snippetScript. It is a second, read-only branch beside the picker: the
// owner's detail page sends a point or a region with a correlation id and hears
// back what is under it, so the host can turn a red mark into a description of
// the artifact rather than a screenshot of it.
const snippetTemplate = `<script>
(function() {
  var APP_ORIGIN = %q;
  var active = false;
  var overlay = null, label = null, current = null;

  function ensureOverlay() {
    if (overlay) return;
    overlay = document.createElement('div');
    overlay.style.cssText = 'position:fixed;pointer-events:none;z-index:2147483646;border:2px solid #2563eb;background:rgba(37,99,235,.12);border-radius:2px;display:none';
    label = document.createElement('div');
    label.style.cssText = 'position:fixed;pointer-events:none;z-index:2147483647;background:#2563eb;color:#fff;font:11px/1.6 system-ui,sans-serif;padding:1px 7px;border-radius:3px;display:none;max-width:60vw;overflow:hidden;text-overflow:ellipsis;white-space:nowrap';
    document.documentElement.appendChild(overlay);
    document.documentElement.appendChild(label);
  }

  function shortName(elm) {
    var s = elm.tagName.toLowerCase();
    if (elm.id) s += '#' + elm.id;
    else if (elm.classList.length) s += '.' + Array.prototype.slice.call(elm.classList, 0, 2).join('.');
    return s;
  }

  function cssPath(elm) {
    var parts = [];
    var node = elm;
    while (node && node.nodeType === 1 && parts.length < 6 && node !== document.documentElement) {
      if (node.id) { parts.unshift('#' + node.id); break; }
      var part = node.tagName.toLowerCase();
      var parent = node.parentElement;
      if (parent) {
        var same = Array.prototype.filter.call(parent.children, function(c) { return c.tagName === node.tagName; });
        if (same.length > 1) part += ':nth-of-type(' + (same.indexOf(node) + 1) + ')';
      }
      parts.unshift(part);
      node = parent;
    }
    return parts.join(' > ');
  }

  function descriptorFor(elm) {
    var r = elm.getBoundingClientRect();
    var outer = elm.outerHTML || '';
    if (outer.length > 2000) outer = outer.slice(0, 2000) + '…';
    var text = (elm.textContent || '').trim().replace(/\s+/g, ' ');
    if (text.length > 200) text = text.slice(0, 200) + '…';
    return {
      selector: cssPath(elm),
      tag: elm.tagName.toLowerCase(),
      id: elm.id || '',
      classes: Array.prototype.slice.call(elm.classList),
      text: text,
      outerHTML: outer,
      rect: { width: r.width, height: r.height }
    };
  }

  // frozenClone copies the element with each source node's computed style
  // written inline (bounded), so the copy draws away from this document and its
  // stylesheets. Scripts are emptied: a picture is a picture, not a re-run of the
  // artifact. The picker's screenshot and a mark's picture are the same drawing
  // job at two budgets, so both use this one walk (Exh-xj41).
  var MAX_FROZEN_NODES = 300;
  function frozenClone(elm, freezeCanvas, expired) {
    var clone = elm.cloneNode(true);
    var srcWalk = [elm], dstWalk = [clone], count = 0;
    while (srcWalk.length && count < MAX_FROZEN_NODES) {
      if (expired && expired()) return null;
      var s = srcWalk.pop(), d = dstWalk.pop();
      count++;
      if (d.tagName === 'SCRIPT') { d.textContent = ''; continue; }
      var cs = getComputedStyle(s);
      var styleStr = '';
      for (var i = 0; i < cs.length; i++) {
        var p = cs[i];
        styleStr += p + ':' + cs.getPropertyValue(p).replace(/"/g, "'") + ';';
      }
      d.setAttribute('style', styleStr);
      if (freezeCanvas && d.tagName === 'CANVAS' && freezeCanvas(s, d)) continue;
      for (var c = 0; c < s.children.length && c < d.children.length; c++) {
        srcWalk.push(s.children[c]);
        dstWalk.push(d.children[c]);
      }
    }
    return expired && srcWalk.length ? null : clone;
  }

  // Rasterize the element inside the sandbox: clone it with its styles frozen,
  // wrap in an SVG foreignObject, draw to canvas.
  // Best-effort — on any failure the capture proceeds without an image.
  function rasterize(elm, done) {
    try {
      var rect = elm.getBoundingClientRect();
      var w = Math.max(1, Math.ceil(rect.width)), h = Math.max(1, Math.ceil(rect.height));
      if (w > 2000 || h > 2000) { done(null); return; }
      var xml = new XMLSerializer().serializeToString(frozenClone(elm));
      var svg = '<svg xmlns="http://www.w3.org/2000/svg" width="' + w + '" height="' + h + '">' +
        '<foreignObject width="100%%" height="100%%"><div xmlns="http://www.w3.org/1999/xhtml">' +
        xml + '</div></foreignObject></svg>';
      var img = new Image();
      var scale = Math.min(2, window.devicePixelRatio || 1);
      img.onload = function() {
        try {
          var canvas = document.createElement('canvas');
          canvas.width = w * scale;
          canvas.height = h * scale;
          var ctx = canvas.getContext('2d');
          ctx.scale(scale, scale);
          ctx.drawImage(img, 0, 0);
          var dataUrl = canvas.toDataURL('image/png');
          done({ data: dataUrl.split(',')[1], mimeType: 'image/png' });
        } catch (e) { done(null); }
      };
      img.onerror = function() { done(null); };
      img.src = 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(svg);
    } catch (e) { done(null); }
  }

  function post(msg) {
    if (window.parent === window) return;
    window.parent.postMessage(msg, APP_ORIGIN);
  }

  function onMove(e) {
    var elm = document.elementFromPoint(e.clientX, e.clientY);
    if (!elm || elm === overlay || elm === label) return;
    current = elm;
    var r = elm.getBoundingClientRect();
    overlay.style.display = 'block';
    overlay.style.left = r.left + 'px';
    overlay.style.top = r.top + 'px';
    overlay.style.width = r.width + 'px';
    overlay.style.height = r.height + 'px';
    label.style.display = 'block';
    label.style.left = Math.max(4, r.left) + 'px';
    label.style.top = Math.max(4, r.top - 22) + 'px';
    label.textContent = shortName(elm);
  }

  function onClick(e) {
    e.preventDefault();
    e.stopPropagation();
    if (!current) return;
    var target = current;
    var desc = descriptorFor(target);
    deactivate(false);
    rasterize(target, function(image) {
      post({ __exSnippet: 'captured', descriptor: desc, image: image });
    });
  }

  function onKey(e) {
    if (e.key === 'Escape') {
      deactivate(false);
      post({ __exSnippet: 'cancelled' });
    }
  }

  function activate() {
    if (active) return;
    active = true;
    ensureOverlay();
    document.documentElement.style.cursor = 'crosshair';
    document.addEventListener('mousemove', onMove, true);
    document.addEventListener('click', onClick, true);
    document.addEventListener('keydown', onKey, true);
  }

  function deactivate(notify) {
    if (!active) return;
    active = false;
    document.documentElement.style.cursor = '';
    document.removeEventListener('mousemove', onMove, true);
    document.removeEventListener('click', onClick, true);
    document.removeEventListener('keydown', onKey, true);
    if (overlay) { overlay.style.display = 'none'; label.style.display = 'none'; }
    if (notify) post({ __exSnippet: 'cancelled' });
  }
%s
  window.addEventListener('message', function(e) {
    // Only the embedding app-origin host may drive snippet mode.
    if (e.origin !== APP_ORIGIN || !e.data || !e.data.__exSnippet) return;
    if (e.data.__exSnippet === 'activate') activate();
    else if (e.data.__exSnippet === 'deactivate') deactivate(false);
  });
})();
</script>`

// modifyCaptureTemplate is the modify-mark bridge spliced into snippetTemplate.
// It answers point and region queries from the app-origin host (Exh-64uv,
// docs/designs/modify-mode.md §3, §5 B) with bounded descriptors of what sits
// under the mark, paints transient pointer-transparent outlines over those
// nodes, and reports a captured node that leaves the document.
//
// A point or region reply also carries a bounded picture of the mark's main
// element (Exh-xj41, docs/designs/remove-agent-page.md §0 item 3, package E),
// drawn the picker's way but to a prompt's image budget. The host re-validates
// it and keeps it on the mark; a picture that fails or does not fit costs the
// reply its image, never its descriptors.
//
// It is read-only by construction. The host sends viewport geometry and a
// correlation id. This document's own hit testing answers without interacting
// with the artifact or inspecting input values. It is idle until a query
// arrives. The host treats the reply as untrusted data describing a mark. It
// cannot open a question, start a session, change a URL or submit an edit.
//
// %s is the sequence of the document this bridge lives in, so a mark made
// against a stale render is distinguishable from one made against the head the
// host is about to edit. A render with no sequence says null rather than naming
// a version that does not exist.
const modifyCaptureTemplate = `
  var MODIFY_VERSION_SEQ = %s;
  var MAX_CAPTURES = 32;
  var MAX_ELEMENTS = 4;

  // Object.create(null): request ids are attribute-safe strings the host
  // chooses, and a plain object would take '__proto__' as a key.
  var captures = Object.create(null);
  var captureIds = [];
  var outlines = null;
  var outlinePairs = [];
  var highlighted = [];
  var refreshFrame = 0;
  var watcher = null;

  function isRequestId(value) {
    return typeof value === 'string' && value.length > 0 && value.length <= 64 && /^[A-Za-z0-9_-]+$/.test(value);
  }

  function boundedNumber(value, limit) {
    return typeof value === 'number' && isFinite(value) && Math.abs(value) <= limit;
  }

  // cleanRect accepts only a finite, positive box small enough to describe a
  // mark rather than a document.
  function cleanRect(r) {
    if (!r || typeof r !== 'object') return null;
    if (!boundedNumber(r.x, 100000) || !boundedNumber(r.y, 100000)) return null;
    if (!boundedNumber(r.width, 100000) || !boundedNumber(r.height, 100000)) return null;
    if (!(r.width > 0) || !(r.height > 0)) return null;
    return { x: r.x, y: r.y, width: r.width, height: r.height };
  }

  function clipRect(r) {
    var vw = window.innerWidth || 0, vh = window.innerHeight || 0;
    var left = Math.max(0, r.x), top = Math.max(0, r.y);
    var right = Math.min(vw, r.x + r.width), bottom = Math.min(vh, r.y + r.height);
    if (!(right > left) || !(bottom > top)) return null;
    return { x: left, y: top, width: right - left, height: bottom - top };
  }

  // isSurface rejects what is not a mark target: non-elements, the document's
  // own ground (a mark there is a region, not a descriptor) and this bridge's
  // chrome.
  function isSurface(node) {
    if (!node || node.nodeType !== 1) return true;
    if (node === document.documentElement || node === document.body) return true;
    if (node === overlay || node === label) return true;
    return outlines ? outlines.contains(node) : false;
  }

  function hitAt(x, y) {
    var vw = window.innerWidth || 0, vh = window.innerHeight || 0;
    if (!(x >= 0) || !(y >= 0) || !(x < vw) || !(y < vh)) return null;
    var node = document.elementFromPoint(x, y);
    if (isTransparent(node)) node = visibleUnder(x, y);
    return isSurface(node) ? null : node;
  }

  var MAX_TRANSPARENT_LAYERS = 8;
  function visibleUnder(x, y) {
    var layers = document.elementsFromPoint(x, y);
    for (var i = 1; i < layers.length && i <= MAX_TRANSPARENT_LAYERS; i++) {
      if (!isTransparent(layers[i])) return layers[i];
    }
    return null;
  }

  // A fully transparent element takes the pointer, but a person sees past it.
  function isTransparent(node) {
    return !!node && typeof node.checkVisibility === 'function' && !node.checkVisibility({ opacityProperty: true, checkOpacity: true });
  }

  // coverage is how much of the element's own box the queried box covers: 1 for
  // something inside the mark, small for a container the mark merely crosses.
  function coverage(node, rect) {
    var r = node.getBoundingClientRect();
    var w = Math.max(0, Math.min(r.right, rect.x + rect.width) - Math.max(r.left, rect.x));
    var h = Math.max(0, Math.min(r.bottom, rect.y + rect.height) - Math.max(r.top, rect.y));
    var area = r.width * r.height;
    if (!(area > 0)) return 0;
    return Math.round(Math.min(1, (w * h) / area) * 100) / 100;
  }

  // clip bounds a string to the descriptor budgets the host's prompt contract
  // states (docs/designs/modify-mode.md §3): 512 selector, 200 text and 2,000
  // outerHTML characters, 8 classes of 80. The picker's own descriptor keeps its
  // long-standing shape; this path states the contract's limits explicitly.
  function clip(value, max) {
    var text = String(value === undefined || value === null ? '' : value);
    return text.length > max ? text.slice(0, max) + '…' : text;
  }

  // A modify descriptor is the picker's descriptor bounded to those budgets,
  // plus the two things the host ranks a mark's targets by: the element's
  // viewport rect and how much of it the mark covers.
  function modifyDescriptor(node, rect, fraction) {
    var base = descriptorFor(node);
    var r = node.getBoundingClientRect();
    var classes = [];
    for (var i = 0; i < base.classes.length && i < 8; i++) classes.push(clip(base.classes[i], 80));
    return {
      selector: clip(base.selector, 512),
      tag: base.tag,
      id: clip(base.id, 128),
      classes: classes,
      text: base.text,
      outerHTML: base.outerHTML,
      rect: { x: r.left, y: r.top, width: r.width, height: r.height },
      coverage: fraction === undefined ? coverage(node, rect) : Math.round(fraction * 100) / 100
    };
  }

  // rankHits prefers the distinct thing the person marked: an element another
  // hit sits inside loses to that hit, so a card does not stand in for the
  // button in it. The most samples win next, then the smaller box — a row over
  // the list, a word over the paragraph.
  function rankHits(hits) {
    var kept = [];
    for (var i = 0; i < hits.length; i++) {
      var dominated = false;
      for (var j = 0; j < hits.length; j++) {
        if (i === j || hits[i].node === hits[j].node) continue;
        if (hits[i].node.contains(hits[j].node)) { dominated = true; break; }
      }
      if (!dominated) kept.push(hits[i]);
    }
    kept.sort(function(a, b) {
      if (b.count !== a.count) return b.count - a.count;
      return a.area - b.area;
    });
    return kept.slice(0, MAX_ELEMENTS);
  }

  function tally(counts) {
    var hits = [];
    counts.forEach(function(count, node) {
      var r = node.getBoundingClientRect();
      hits.push({ node: node, count: count, area: r.width * r.height });
    });
    return rankHits(hits);
  }

  // A bounded grid over the marked box. Inset, so a stroke drawn just outside a
  // thing still lands on it, and small, so a mark costs a fixed handful of hit
  // tests however large the region is.
  var REGION_STEPS = 5;
  function regionHits(rect) {
    var counts = new Map();
    for (var column = 0; column < REGION_STEPS; column++) {
      for (var row = 0; row < REGION_STEPS; row++) {
        var x = rect.x + rect.width * (0.08 + 0.84 * column / (REGION_STEPS - 1));
        var y = rect.y + rect.height * (0.08 + 0.84 * row / (REGION_STEPS - 1));
        var node = hitAt(x, y);
        if (node) counts.set(node, (counts.get(node) || 0) + 1);
      }
    }
    return tally(counts);
  }

  function cleanOutline(points) {
    if (!Array.isArray(points) || points.length < 3 || points.length > 64) return null;
    var polygon = [];
    for (var i = 0; i < points.length; i++) {
      var p = points[i];
      if (!p || !boundedNumber(p.x, 100000) || !boundedNumber(p.y, 100000)) return null;
      polygon.push({ x: p.x, y: p.y });
    }
    return polygon;
  }

  // Close the gap and count signed crossings. Repeating a loop in the same
  // direction keeps its interior filled.
  function insideOutline(x, y, polygon) {
    var winding = 0;
    for (var i = 0, j = polygon.length - 1; i < polygon.length; j = i++) {
      var a = polygon[j], b = polygon[i];
      if ((a.y > y) !== (b.y > y) && x < a.x + (b.x - a.x) * (y - a.y) / (b.y - a.y)) {
        winding += b.y > a.y ? 1 : -1;
      }
    }
    return winding !== 0;
  }

  function areaOf(rect) {
    return rect.width * rect.height;
  }

  function intersectBoxes(a, b) {
    var x = Math.max(a.x, b.x), y = Math.max(a.y, b.y);
    var width = Math.min(a.x + a.width, b.x + b.width) - x;
    var height = Math.min(a.y + a.height, b.y + b.height) - y;
    return width > 0 && height > 0 ? { x: x, y: y, width: width, height: height } : null;
  }

  function boxContains(outer, inner) {
    return inner.x >= outer.x && inner.y >= outer.y &&
      inner.x + inner.width <= outer.x + outer.width && inner.y + inner.height <= outer.y + outer.height;
  }

  function outlineBounds(polygon) {
    return unionBoxes(polygon.map(function(p) { return { x: p.x, y: p.y, width: 0, height: 0 }; }));
  }

  function unionBoxes(boxes) {
    var left = Infinity, top = Infinity, right = -Infinity, bottom = -Infinity;
    boxes.forEach(function(box) {
      left = Math.min(left, box.x);
      top = Math.min(top, box.y);
      right = Math.max(right, box.x + box.width);
      bottom = Math.max(bottom, box.y + box.height);
    });
    return { x: left, y: top, width: right - left, height: bottom - top };
  }

  var LASSO_PROBE_STEPS = 13;
  var LASSO_COVERAGE_STEPS = 12;
  var MAX_LASSO_CANDIDATES = 128;
  var LASSO_ANCESTOR_RESERVE = 32;
  var MAX_LASSO_ANCESTOR_DEPTH = 6;
  var LASSO_MIN_COVERAGE = 0.60;
  var LASSO_SMALL_TARGET_PX = 28;
  var LASSO_SMALL_MIN_COVERAGE = 0.54;
  // A word-sized ring can overhang a line box. Ignore incidental touches,
  // such as a line barely crossing its edge.
  var LASSO_FALLBACK_PROBE_SHARE = 0.25;
  // Root boxes can start below collapsed margins or small sticky headers.
  var LASSO_VIEWPORT_SIZE = 0.90;
  var LASSO_VIEWPORT_MIN_FALLBACK_COVERAGE = 0.10;

  // A person rings what they see, leaving a little space around it. Fit is the
  // sum of how far each side strays from that space. Ink that cuts into a thing
  // is stronger evidence against it than ink that runs wide of it. Both
  // tolerances grow with the ring, since a longer stroke wanders further.
  var FIT_MARGIN_PX = 8;
  var FIT_CUT_PX = 5;
  var FIT_WIDE_PX = 16;
  var FIT_SIZE_SHARE = 0.05;
  // One thing explains a ring better than several that fit about as well.
  var FIT_SEVERAL = 0.7;
  // Taking an enclosed group apart to name its pieces is a last resort.
  var FIT_PIECES = 2.5;
  // Squared distance from the ring's middle, where 1 touches the oval that fills
  // its bounds. An oval holds what is nearer than this unless it was drawn
  // around it, while the corners beyond are easy to clip by accident. A tilted
  // or shaky ring clips small things nearer in too.
  var LEFT_OUT_REACH = 0.85;
  var LEFT_OUT_SMALL_REACH = 0.60;
  var LEFT_OUT_SMALL_SHARE = 0.10;
  // Limits on the work one ring can ask of an artifact, however large or deep.
  // Past them a subtree is taken as its box, and an element with children not
  // looked at is not taken to be complete. Hit tests are the slow part: one can
  // take over a millisecond on a large page.
  var MAX_LASSO_LIT = 800;
  var MAX_LASSO_MEASURED = 1500;
  var MAX_LASSO_CHILD_CHECKS = 384;
  var MAX_LASSO_CHILD_PROBES = 32;
  var MAX_LASSO_DEPTH = 200;
  var MAX_OUTLINE_MEASURED = 500;

  function lassoThreshold(rect, polygon) {
    var small = Math.max(rect.width, rect.height) <= LASSO_SMALL_TARGET_PX &&
      insideOutline(rect.x + rect.width / 2, rect.y + rect.height / 2, polygon);
    return small ? LASSO_SMALL_MIN_COVERAGE : LASSO_MIN_COVERAGE;
  }

  function lassoCandidates(counts) {
    var ancestorVotes = new Map();
    counts.forEach(function(count, node) {
      var parent = node.parentElement;
      for (var depth = 0; depth < MAX_LASSO_ANCESTOR_DEPTH && !isSurface(parent); depth++) {
        ancestorVotes.set(parent, (ancestorVotes.get(parent) || 0) + count);
        parent = parent.parentElement;
      }
    });
    // A shared ancestor can describe a dense grid even when no probe hits
    // its own background. Keep the most-supported ancestors first.
    var candidates = new Map();
    var ancestors = Array.from(ancestorVotes).sort(function(a, b) { return b[1] - a[1]; });
    ancestors.slice(0, LASSO_ANCESTOR_RESERVE).forEach(function(entry) {
      candidates.set(entry[0], counts.get(entry[0]) || 0);
    });
    var leaves = Array.from(counts).sort(function(a, b) { return b[1] - a[1]; });
    for (var i = 0; i < leaves.length && candidates.size < MAX_LASSO_CANDIDATES; i++) {
      candidates.set(leaves[i][0], leaves[i][1]);
    }
    return candidates;
  }

  // Probe density follows the drawn bounds, but the work never grows with the
  // viewport or the artifact's DOM. The outline is intersected with the clipped
  // query at sampling time so offscreen vertices keep their original edges.
  function lassoHits(rect, polygon) {
    var bounds = intersectBoxes(rect, outlineBounds(polygon));
    if (!bounds) return [];
    var counts = new Map(), insideCount = 0;
    for (var row = 0; row < LASSO_PROBE_STEPS; row++) {
      for (var column = 0; column < LASSO_PROBE_STEPS; column++) {
        var x = bounds.x + bounds.width * (column + 0.5) / LASSO_PROBE_STEPS;
        var y = bounds.y + bounds.height * (row + 0.5) / LASSO_PROBE_STEPS;
        if (!insideOutline(x, y, polygon)) continue;
        insideCount++;
        var node = hitAt(x, y);
        if (node) counts.set(node, (counts.get(node) || 0) + 1);
      }
    }
    if (!counts.size) return [];
    var choices = enclosedChoices(litNodes(counts), polygon, bounds);
    if (choices.length) return bestFit(choices, bounds);
    return crossedHits(counts, insideCount, polygon, bounds);
  }

  // litNodes orders what the probes saw, and everything around it, from the
  // deepest up. Hidden and covered elements never appear. Small things are
  // measured before a large page can use up the budget.
  function litNodes(counts) {
    var depths = new Map();
    counts.forEach(function(count, node) {
      var path = [];
      for (; node && node !== document.documentElement && !depths.has(node); node = node.parentElement) path.push(node);
      var depth = node ? depths.get(node) || 0 : 0;
      while (path.length) depths.set(path.pop(), ++depth);
    });
    var deepest = Array.from(depths).sort(function(a, b) { return b[1] - a[1]; }).slice(0, MAX_LASSO_LIT);
    return new Set(deepest.map(function(entry) { return entry[0]; }));
  }

  function enclosedChoices(lit, polygon, bounds) {
    var enclosure = enclosures(lit, polygon, bounds), choices = [];
    var controls = Array.from(lit).filter(function(node) { return isControl(node) && enclosure(node).whole; });
    lit.forEach(function(node) {
      // An enclosed button is one thing, whatever it is made of.
      if (controls.some(function(control) { return control !== node && control.contains(node); })) return;
      var held = enclosure(node);
      if (held.whole) choices.push({ hits: [held.whole], cost: 0 });
      if (controls.indexOf(node) >= 0) return;
      if (held.parts.length) choices.push({ hits: held.parts, cost: held.parts.length > 1 ? FIT_SEVERAL : 0 });
      if (held.pieces.length > held.parts.length) choices.push({ hits: held.pieces, cost: FIT_PIECES });
    });
    return choices;
  }

  function isControl(node) {
    return /^(BUTTON|A|SUMMARY|SELECT)$/.test(node.tagName);
  }

  // crossedHits answers for a ring that encloses nothing: a word in a line, or
  // part of a chart.
  function crossedHits(counts, insideCount, polygon, bounds) {
    var probeHits = [], containingHits = [], extentOf = visibleExtents(MAX_LASSO_MEASURED);
    lassoCandidates(counts).forEach(function(count, node) {
      var visible = clipRect(node.getBoundingClientRect());
      if (!visible) return;
      var area = areaOf(visible);
      var overlap = intersectBoxes(bounds, visible);
      if (!overlap) return;
      var containsRing = boxContains(visible, bounds);
      var enoughProbes = count >= LASSO_FALLBACK_PROBE_SHARE * insideCount;
      if (!containsRing && !enoughProbes) return;
      // The empty width beside a heading is not the heading.
      var seen = extentOf(node);
      if (seen && !intersectBoxes(seen, bounds)) return;
      var fraction = outlineAreaInBox(overlap, polygon) / area;
      var hit = { node: node, count: count, rect: visible, area: area, coverage: fraction };
      // Blank space in an app root is useful as a region without a page picture.
      if (fraction < LASSO_VIEWPORT_MIN_FALLBACK_COVERAGE &&
          visible.width >= LASSO_VIEWPORT_SIZE * window.innerWidth &&
          visible.height >= LASSO_VIEWPORT_SIZE * window.innerHeight) return;
      if (enoughProbes) probeHits.push(hit);
      if (containsRing) containingHits.push(hit);
    });
    if (probeHits.length) return rankHits(probeHits);
    return rankHits(containingHits).slice(0, 1);
  }

  // Sample the overlap so a small ring inside a large canvas still measures
  // its own area. A grid spread over the whole canvas can miss the ring entirely.
  function outlineAreaInBox(rect, polygon) {
    var inside = 0;
    for (var row = 0; row < LASSO_COVERAGE_STEPS; row++) {
      for (var column = 0; column < LASSO_COVERAGE_STEPS; column++) {
        var x = rect.x + rect.width * (column + 0.5) / LASSO_COVERAGE_STEPS;
        var y = rect.y + rect.height * (row + 0.5) / LASSO_COVERAGE_STEPS;
        if (insideOutline(x, y, polygon)) inside++;
      }
    }
    return areaOf(rect) * inside / (LASSO_COVERAGE_STEPS * LASSO_COVERAGE_STEPS);
  }

  function paintsItsBox(node, style) {
    if (/^(path|rect|circle|ellipse|line|polyline|polygon|use|image)$/.test(node.tagName)) return style.fill !== 'none' || style.stroke !== 'none';
    return /^(IMG|CANVAS|VIDEO|IFRAME|INPUT|SELECT|TEXTAREA|PROGRESS|METER|HR)$/i.test(node.tagName) ||
      !/^(transparent|rgba\(.*, 0\))$/.test(style.backgroundColor) || style.backgroundImage !== 'none' ||
      style.boxShadow !== 'none' || (parseFloat(style.borderLeftWidth) > 0 && parseFloat(style.borderRightWidth) > 0);
  }

  // visibleExtents returns a lookup for the box an element's visible content
  // fills, or null when it shows nothing. A heading's box runs the width of its
  // column, but only its words are there to be ringed. Extents run past the
  // viewport, so a long list is not mistaken for the rows on screen.
  function visibleExtents(budget) {
    var known = new Map(), depth = 0;
    function measure(node) {
      var own = cleanRect(node.getBoundingClientRect());
      if (node.childNodes.length > budget || depth > MAX_LASSO_DEPTH) return own;
      budget -= node.childNodes.length;
      var style = getComputedStyle(node);
      if (style.display === 'none' || Number(style.opacity) === 0) return null;
      var shown = style.visibility === 'visible';
      if (shown && own && paintsItsBox(node, style)) return own;
      var boxes = [];
      for (var i = 0; i < node.childNodes.length; i++) {
        var child = node.childNodes[i], box = null;
        if (child.nodeType === 1) box = extentOf(child);
        else if (shown && isWords(child)) {
          var range = document.createRange();
          range.selectNodeContents(child);
          box = cleanRect(range.getBoundingClientRect());
        }
        if (box) boxes.push(box);
      }
      if (!boxes.length) return shown && hasGeneratedContent(node) ? own : null;
      var extent = unionBoxes(boxes);
      return style.overflow === 'visible' || !own ? extent : intersectBoxes(extent, own);
    }
    function extentOf(node) {
      if (!known.has(node)) {
        depth++;
        known.set(node, measure(node));
        depth--;
      }
      return known.get(node);
    }
    return extentOf;
  }

  function hasGeneratedContent(node) {
    return ['::before', '::after'].some(function(part) {
      var content = getComputedStyle(node, part).content;
      return !!content && !/^(none|normal)$/.test(content);
    });
  }

  function isWords(node) {
    return node.nodeType === 3 && node.data.trim() !== '';
  }

  function isLeftOut(extent, bounds) {
    var dx = 2 * (extent.x + extent.width / 2 - bounds.x) / bounds.width - 1;
    var dy = 2 * (extent.y + extent.height / 2 - bounds.y) / bounds.height - 1;
    var small = areaOf(extent) < LEFT_OUT_SMALL_SHARE * areaOf(bounds);
    return dx * dx + dy * dy < (small ? LEFT_OUT_SMALL_REACH : LEFT_OUT_REACH);
  }

  // enclosures returns a lookup for what the ring holds of an element: the
  // element itself when it is enclosed, and otherwise as few of its descendants
  // as name what is, whole children before the pieces of those it cuts.
  // pieces goes one level finer, for a ring that cuts a group's padding while
  // holding what is in it and a single thing beside it. Rows that all have
  // parts stay rows. held says that nothing the element shows was left outside.
  function enclosures(lit, polygon, bounds) {
    var extentOf = visibleExtents(MAX_LASSO_MEASURED), known = new Map();
    var checks = MAX_LASSO_CHILD_CHECKS, probes = MAX_LASSO_CHILD_PROBES, depth = 0;
    var litChildren = new Map();
    lit.forEach(function(node) {
      var siblings = litChildren.get(node.parentElement);
      if (siblings) siblings.push(node);
      else litChildren.set(node.parentElement, [node]);
    });
    function isShowing(child, overlap) {
      var node = hitAt(overlap.x + overlap.width / 2, overlap.y + overlap.height / 2);
      return !!node && child.contains(node);
    }
    function inspect(node) {
      var extent = extentOf(node), visible = extent && clipRect(extent);
      var overlap = visible && intersectBoxes(visible, bounds);
      var coverage = overlap ? outlineAreaInBox(overlap, polygon) / areaOf(extent) : 0;
      var parts = [], pieces = [], besideOne = false, omits = false, leavesOut = false;
      function include(child) {
        var inside = enclosure(child), seen = extentOf(child);
        if (!inside.held) {
          omits = true;
          leavesOut = leavesOut || inside.leavesOut || (!!seen && isLeftOut(seen, bounds));
        }
        var named = inside.whole ? [inside.whole] : inside.parts;
        named.forEach(function(part) { parts.push(part); });
        var isGroup = inside.parts.length > 0 && !isControl(child);
        besideOne = besideOne || (!!inside.whole && !isGroup);
        (isGroup ? inside.parts : named).forEach(function(piece) { pieces.push(piece); });
      }
      if (depth <= MAX_LASSO_DEPTH) (litChildren.get(node) || []).forEach(include);
      // A child between the probes still counts if it is what shows at its middle.
      var children = node.children, i = 0;
      for (; i < children.length && checks > 0 && depth <= MAX_LASSO_DEPTH; i++) {
        if (lit.has(children[i])) continue;
        checks--;
        var seen = extentOf(children[i]), inRing = seen && intersectBoxes(seen, bounds);
        if (!seen) continue;
        if (!inRing || probes <= 0) omits = true;
        else {
          probes--;
          if (isShowing(children[i], inRing)) include(children[i]);
        }
      }
      if (i < children.length) omits = true;
      var covered = !!extent && !leavesOut && coverage >= lassoThreshold(extent, polygon);
      // An oval can cut the empty ends off a row and still hold all of it.
      var complete = parts.length > 1 && !omits && !Array.prototype.some.call(node.childNodes, isWords);
      // The page is not a target, and an element without a box cannot show one.
      var nameable = !!overlap && !isSurface(node) && !!cleanRect(node.getBoundingClientRect());
      return {
        whole: nameable && (covered || complete) ? { node: node, rect: visible, coverage: coverage } : null,
        parts: parts,
        pieces: besideOne ? pieces : [],
        held: covered || complete,
        leavesOut: leavesOut
      };
    }
    function enclosure(node) {
      if (!known.has(node)) {
        depth++;
        known.set(node, inspect(node));
        depth--;
      }
      return known.get(node);
    }
    return enclosure;
  }

  function misfit(ring, box) {
    var across = FIT_SIZE_SHARE * ring.width, down = FIT_SIZE_SHARE * ring.height;
    function side(margin, slack) {
      var stray = margin - FIT_MARGIN_PX;
      var strays = Math.abs(stray) / ((stray < 0 ? FIT_CUT_PX : FIT_WIDE_PX) + slack);
      // Past its tolerance a side counts in proportion, so a ring that is loose
      // one way can still be decided by the other.
      return strays <= 1 ? strays * strays : 2 * strays - 1;
    }
    return side(box.x - ring.x, across) + side(ring.x + ring.width - box.x - box.width, across) +
      side(box.y - ring.y, down) + side(ring.y + ring.height - box.y - box.height, down);
  }

  function bestFit(choices, ring) {
    var best = null;
    choices.forEach(function(choice) {
      var hits = choice.hits;
      var stray = misfit(ring, unionBoxes(hits.map(function(hit) { return hit.rect; }))) + choice.cost;
      // Of elements that look the same, the outermost comes with all its parts.
      var wraps = best && hits.length === 1 && Math.abs(stray - best.stray) < 0.001 && hits[0].node.contains(best.hits[0].node);
      if (!best || stray < best.stray || wraps) best = { hits: hits, stray: stray };
    });
    return best.hits.sort(function(a, b) {
      return b.coverage - a.coverage || areaOf(b.rect) - areaOf(a.rect);
    }).slice(0, MAX_ELEMENTS);
  }

  // An arrow stops short of what it means and a tap lands near the middle of a
  // word, so a point query probes the point itself and its near neighbourhood.
  var POINT_PROBES = [[0, 0], [8, 0], [-8, 0], [0, 8], [0, -8], [16, 0], [-16, 0], [0, 16], [0, -16]];
  function pointHit(tip) {
    for (var i = 0; i < POINT_PROBES.length; i++) {
      var node = hitAt(tip.x + POINT_PROBES[i][0], tip.y + POINT_PROBES[i][1]);
      if (node) return node;
    }
    return null;
  }

  // ---------------------------------------------------------------- pictures
  // A mark's picture shares one prompt with up to seven others (5 MiB each,
  // 16 MiB total, §5 C), so its base64 is bounded well below that: the element
  // is drawn at decreasing scales until the encoded PNG fits, and a picture that
  // never fits is dropped rather than sent. The host applies the same bound to
  // what arrives, so this one is a courtesy, not the guard.
  //
  // DOM elements use the picker's frozenClone in an SVG foreignObject. A
  // canvas target can supply its pixels directly. The picker rasterizes
  // once at device scale, while a mark starts from the sharpest scale that is also
  // cheap to draw and then shrinks until its picture fits.
  var MAX_IMAGE_BASE64 = 1500000;
  var MAX_PICTURE_PX = 2000;
  // Device pixels on a picture's longer side. A 2,000px element at twice its own
  // size would be a 4,000px canvas: hundreds of milliseconds of PNG encoding on
  // a phone for detail nothing downstream can keep.
  var MAX_PICTURE_EDGE = 1200;

  // The host settles a query after about 750 ms. Keep time for hit testing and
  // message delivery even when cloning or drawing an expensive picture.
  var PICTURE_TIMEOUT_MS = 400;
  var CHART_DECODE_DELAY_MS = 60;
  // Nested PNGs are encoded and decoded again inside the SVG. Cap their area
  // so even a noisy chart keeps that second pass cheap on a phone.
  var MAX_EMBEDDED_CANVAS_PIXELS = 32000;
  // Enlarging dense chart pixels adds PNG work without restoring any detail.
  var DENSE_CANVAS_BASE64 = 64000;
  // Allow for four PNG channels, base64 expansion and encoding overhead.
  var CANVAS_BYTES_PER_PIXEL = 6;

  function freezeCanvasPixels(source, clone, picture, budget, expired) {
    if (!source.width || !source.height || budget.bytes < CANVAS_BYTES_PER_PIXEL) return false;
    var rect = source.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) return false;
    var pixels = Math.min(MAX_EMBEDDED_CANVAS_PIXELS, budget.bytes / CANVAS_BYTES_PER_PIXEL);
    var scale = Math.min(1,
      picture.scale * Math.min(rect.width, picture.width) / source.width,
      picture.scale * Math.min(rect.height, picture.height) / source.height,
      Math.sqrt(pixels / (source.width * source.height)));
    var width = Math.max(1, Math.floor(source.width * scale));
    var height = Math.max(1, Math.floor(source.height * scale));
    var url;
    try {
      var canvas = width === source.width && height === source.height ? source : paintCanvas(source, width, height);
      if (expired()) return false;
      url = canvas.toDataURL('image/png');
    } catch (e) { return false; }
    // A tainted or oversized chart can stay blank while the rest of its card
    // still draws. Bound the total embedded data across all charts.
    if (typeof url !== 'string' || url.length > budget.bytes || url.indexOf('data:image/png;base64,') !== 0) return false;
    budget.bytes -= url.length;
    var image = document.createElement('img');
    image.setAttribute('style', clone.getAttribute('style'));
    image.setAttribute('width', source.width);
    image.setAttribute('height', source.height);
    image.setAttribute('src', url);
    clone.replaceWith(image);
    return true;
  }

  // A DOM picture needs the selected element's CSS box. Canvas backing stores
  // can be much larger than that box and are sampled at the output resolution.
  function pictureOf(elm, expired) {
    var rect = elm.getBoundingClientRect();
    var w = Math.max(1, Math.ceil(rect.width)), h = Math.max(1, Math.ceil(rect.height));
    var scale = Math.min(2, window.devicePixelRatio || 1, MAX_PICTURE_EDGE / w, MAX_PICTURE_EDGE / h);
    var picture = { width: w, height: h, scale: scale };
    // Cloning a canvas copies its attributes but loses its painted pixels.
    if (elm.tagName === 'CANVAS') {
      picture.source = elm;
      return picture;
    }
    if (w > MAX_PICTURE_PX || h > MAX_PICTURE_PX) return null;
    var budget = { bytes: MAX_IMAGE_BASE64 };
    var clone = frozenClone(elm, function(source, canvas) {
      if (expired()) return false;
      var copied = freezeCanvasPixels(source, canvas, picture, budget, expired);
      if (copied) picture.hasEmbeddedCanvas = true;
      return copied;
    }, expired);
    if (!clone || expired()) return null;
    if (MAX_IMAGE_BASE64 - budget.bytes > DENSE_CANVAS_BASE64) picture.scale = Math.min(1, picture.scale);
    // The picture starts at the element's own origin. An absolute inset in
    // artifact coordinates can otherwise place the whole clone off the image.
    clone.style.setProperty('position', 'relative');
    clone.style.setProperty('inset', 'auto');
    clone.style.setProperty('margin', '0');
    var xml = new XMLSerializer().serializeToString(clone);
    if (expired()) return null;
    var svg = '<svg xmlns="http://www.w3.org/2000/svg" width="' + w + '" height="' + h + '">' +
      '<foreignObject width="100%%" height="100%%"><div xmlns="http://www.w3.org/1999/xhtml">' +
      xml + '</div></foreignObject></svg>';
    picture.src = 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(svg);
    return picture;
  }

  function paintCanvas(source, width, height) {
    var canvas = document.createElement('canvas');
    canvas.width = Math.max(1, Math.floor(width));
    canvas.height = Math.max(1, Math.floor(height));
    canvas.getContext('2d').drawImage(source, 0, 0, canvas.width, canvas.height);
    return canvas;
  }

  function rasterizeMark(node, done, expired) {
    try {
      var picture = pictureOf(node, expired);
      if (!picture || expired()) { done(null); return; }
      var draw = function(source) {
        var minScale = Math.min(picture.scale, 0.25);
        for (var scale = picture.scale; scale >= minScale && !expired(); scale = scale / 2) {
          var data;
          try {
            var canvas = paintCanvas(source, picture.width * scale, picture.height * scale);
            if (expired()) break;
            data = canvas.toDataURL('image/png').split(',')[1];
          } catch (e) { break; }
          if (data && data.length <= MAX_IMAGE_BASE64 && !expired()) {
            done({ data: data, mimeType: 'image/png' });
            return;
          }
        }
        done(null);
      };
      if (picture.source) { draw(picture.source); return; }
      var img = new Image();
      img.onload = function() {
        if (!picture.hasEmbeddedCanvas) { draw(img); return; }
        // WebKit can start decoding PNGs inside the SVG on its first paint.
        // Paint at the final scale, then let the image decoders finish.
        if (expired()) { done(null); return; }
        try { paintCanvas(img, picture.width * picture.scale, picture.height * picture.scale); }
        catch (e) { done(null); return; }
        if (expired()) { done(null); return; }
        setTimeout(function() { draw(img); }, CHART_DECODE_DELAY_MS);
      };
      img.onerror = function() { done(null); };
      img.src = picture.src;
    } catch (e) { done(null); }
  }

  // The timer covers asynchronous decoding. The same deadline checked during
  // synchronous work lets descriptors through even while the timer cannot run.
  function answerWith(node, reply) {
    if (!node) { post(reply); return; }
    var answered = false;
    var deadline = performance.now() + PICTURE_TIMEOUT_MS;
    var timer = setTimeout(function() { finishReply(null); }, PICTURE_TIMEOUT_MS);
    function expired() {
      return answered || performance.now() >= deadline;
    }
    function finishReply(image) {
      if (answered) return;
      if (image && !expired()) reply.image = image;
      answered = true;
      clearTimeout(timer);
      post(reply);
    }
    rasterizeMark(node, finishReply, expired);
  }

  function remember(requestId, nodes) {
    if (!watcher) startWatching();
    if (!captures[requestId]) captureIds.push(requestId);
    captures[requestId] = nodes;
    while (captureIds.length > MAX_CAPTURES) delete captures[captureIds.shift()];
  }

  function forget(requestId) {
    delete captures[requestId];
    var at = captureIds.indexOf(requestId);
    if (at >= 0) captureIds.splice(at, 1);
  }

  // ---------------------------------------------------------------- outlines
  function ensureOutlines() {
    if (outlines) return;
    outlines = document.createElement('div');
    outlines.style.cssText = 'position:fixed;left:0;top:0;right:0;bottom:0;pointer-events:none;z-index:2147483645';
    document.documentElement.appendChild(outlines);
    var refresh = function() {
      if (refreshFrame) return;
      refreshFrame = window.requestAnimationFrame(function() {
        refreshFrame = 0;
        syncOutlines();
      });
    };
    window.addEventListener('scroll', refresh, true);
    window.addEventListener('resize', refresh, true);
  }

  function createOutline() {
    var box = document.createElement('div');
    box.style.cssText = 'position:fixed;pointer-events:none;border:2px solid #2563eb;background:rgba(37,99,235,.08);border-radius:2px;display:none';
    outlines.appendChild(box);
    return box;
  }

  // syncOutlines follows the live nodes, so an outline never describes stale
  // geometry after a scroll or a reflow. They show what was
  // ringed rather than the empty width beside it.
  function syncOutlines() {
    var height = window.innerHeight || 0, extentOf = visibleExtents(MAX_OUTLINE_MEASURED);
    for (var i = 0; i < outlinePairs.length; i++) {
      var pair = outlinePairs[i], box = pair.box;
      if (!pair.node || !pair.node.isConnected) { box.style.display = 'none'; continue; }
      var r = extentOf(pair.node) || cleanRect(pair.node.getBoundingClientRect());
      if (!r || r.y + r.height < 0 || r.y > height) { box.style.display = 'none'; continue; }
      box.style.display = 'block';
      box.style.left = r.x + 'px';
      box.style.top = r.y + 'px';
      box.style.width = r.width + 'px';
      box.style.height = r.height + 'px';
    }
  }

  // paintOutlines shows the outlines for the captures the host still holds; an
  // empty list clears them, which is how the host says the pen or Modify has
  // gone away.
  function paintOutlines(requestIds) {
    highlighted = Array.isArray(requestIds) ? requestIds.filter(isRequestId).slice(0, MAX_CAPTURES) : [];
    ensureOutlines();
    var wanted = [];
    for (var i = 0; i < highlighted.length; i++) {
      var nodes = captures[highlighted[i]];
      if (!nodes) continue;
      for (var j = 0; j < nodes.length; j++) {
        if (nodes[j].isConnected) wanted.push(nodes[j]);
      }
    }
    while (outlinePairs.length > wanted.length) outlinePairs.pop().box.remove();
    for (var k = 0; k < wanted.length; k++) {
      if (!outlinePairs[k]) outlinePairs.push({ node: null, box: createOutline() });
      outlinePairs[k].node = wanted[k];
    }
    syncOutlines();
  }

  // A captured node leaving the document invalidates its mark: the host is told
  // which correlation it was, so it can stop trusting the descriptor it holds.
  function startWatching() {
    if (watcher || !document.body || typeof MutationObserver !== 'function') return;
    watcher = new MutationObserver(function() {
      var changed = false;
      for (var i = 0; i < captureIds.length; i++) {
        var nodes = captures[captureIds[i]], gone = false;
        for (var j = 0; j < nodes.length; j++) {
          if (!nodes[j].isConnected) { gone = true; break; }
        }
        if (!gone) continue;
        var requestId = captureIds[i];
        forget(requestId);
        i--;
        changed = true;
        post({ __exSnippet: 'modify-detached', requestId: requestId });
      }
      if (changed) paintOutlines(highlighted);
    });
    watcher.observe(document.body, { childList: true, subtree: true });
  }

  function answerQuery(data) {
    // Only the page that framed this document can ask, and a top-level document
    // has no host at all.
    if (window.parent === window) return;
    var requestId = data.requestId;
    if (!isRequestId(requestId)) return;
    var query = data.query;
    if (!query || typeof query !== 'object') return;
    var reply = { __exSnippet: 'modify-result', requestId: requestId, versionSeq: MODIFY_VERSION_SEQ };
    if (query.kind === 'info') {
      post(reply);
      return;
    }
    if (query.kind === 'point') {
      var tip = query.tip;
      if (!tip || !boundedNumber(tip.x, 100000) || !boundedNumber(tip.y, 100000)) return;
      var node = pointHit(tip);
      if (node) {
        var region = clipRect(node.getBoundingClientRect());
        if (region) reply.rect = region;
        reply.elements = [modifyDescriptor(node, region || { x: tip.x, y: tip.y, width: 1, height: 1 })];
        remember(requestId, [node]);
      }
      // A point names one element: the thing under the tip is what it pictures.
      answerWith(node, reply);
      return;
    }
    if (query.kind === 'region') {
      var rect = cleanRect(query.rect);
      var clipped = rect ? clipRect(rect) : null;
      if (!clipped) return;
      var polygon = cleanOutline(query.outline);
      var hits = query.outline === undefined ? regionHits(clipped) : (polygon ? lassoHits(clipped, polygon) : []);
      var nodes = [];
      reply.rect = clipped;
      reply.elements = [];
      for (var i = 0; i < hits.length; i++) {
        nodes.push(hits[i].node);
        reply.elements.push(modifyDescriptor(hits[i].node, clipped, hits[i].coverage));
      }
      if (nodes.length) remember(requestId, nodes);
      // rankLassoHits and rankHits put the primary target first for the picture.
      answerWith(nodes.length ? hits[0].node : null, reply);
    }
  }

  // This branch answers only the page that framed this document: the origin
  // check below proves the app, and the source check proves the embedder.
  window.addEventListener('message', function(e) {
    if (e.origin !== APP_ORIGIN || e.source !== window.parent) return;
    if (!e.data || !e.data.__exSnippet) return;
    if (e.data.__exSnippet === 'modify-query') answerQuery(e.data);
    else if (e.data.__exSnippet === 'modify-highlight') paintOutlines(e.data.requestIds);
  });
`

// snippetScript renders the snippet-mode script for appOrigin. capture adds the
// modify-mark bridge, and belongs only on a host-present render of the owner's
// own live artifact: a public share viewed in a frame, an anonymous visitor's
// render, a widget tile and a version view all have no Modify UI, no
// authenticated host and no head sequence to mark against, so they carry the
// picker alone. versionSeq is the document's sequence, 0 when it has none.
func snippetScript(appOrigin string, capture bool, versionSeq int) string {
	modify := ""
	if capture {
		modify = fmt.Sprintf(modifyCaptureTemplate, intOrNull(versionSeq))
	}
	return fmt.Sprintf(snippetTemplate, appOrigin, modify)
}

// intOrNull renders a version sequence as a JSON number, or null when the
// render has no sequence for a reply to report.
func intOrNull(versionSeq int) string {
	if versionSeq <= 0 {
		return "null"
	}
	return strconv.Itoa(versionSeq)
}
