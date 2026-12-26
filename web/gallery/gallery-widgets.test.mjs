import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { loadPageScript } from "./testdom.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const WIDGETS_JS = path.join(here, "../../internal/api/assets/gallery/gallery-widgets.js");

async function loadWidgets({ intersection = true, framesOnly = false, deferred = false } = {}) {
  let visibility;
  let removals;
  class IntersectionObserver {
    constructor(callback, options) {
      this.callback = callback;
      this.options = options;
      this.observed = new Set();
      visibility = this;
    }
    observe(node) { this.observed.add(node); }
    unobserve(node) { this.observed.delete(node); }
    disconnect() { this.observed.clear(); }
  }
  class MutationObserver {
    constructor(callback) { this.callback = callback; removals = this; }
    observe() {}
    disconnect() { this.disconnected = true; }
  }
  const frames = new Set();
  const page = loadPageScript([], {
    Event, IntersectionObserver: intersection ? IntersectionObserver : undefined, MutationObserver,
    requestAnimationFrame(callback) { frames.add(callback); return callback; },
    cancelAnimationFrame(callback) { frames.delete(callback); },
  });
  page.window.htmx = { process() {} };
  page.document.documentElement = { dataset: framesOnly ? { widgetFramesOnly: "" } : {} };
  const root = page.byId("gallery");
  root.isConnected = true;
  root.parentNode = page.document.body;
  const widgets = [];
  root.querySelectorAll = (selector) => selector === "[data-gallery-widget]"
    ? widgets.filter((widget) => widget.well.isConnected).map((widget) => widget.well) : [];

  function addWidget({ deferred = false, image = false } = {}) {
    const well = page.byId(`well-${widgets.length}`);
    const frame = page.byId(`frame-${widgets.length}`);
    well.isConnected = true;
    well.dataset.widgetReload = `/artifacts/widget-${widgets.length}/widget/open`;
    well.classList.add("has-frame");
    well.matches = (selector) => selector === "[data-gallery-widget]";
    let template = deferred ? {
      content: { firstElementChild: frame },
      remove() { template = null; }
    } : null;
    well.querySelector = (selector) => {
      if (selector === "template[data-widget-preview]") return template;
      return frame.parentNode === well ? frame : null;
    };
    frame.tagName = image ? 'IMG' : 'IFRAME';
    frame.parentNode = template?.content || well;
    frame.removeAttribute = name => { if (name === 'src') frame.src = ''; };
    frame.contentWindow = {};
    frame.src = `https://render.test/w/${widgets.length}?t=original-token`;
    const events = [];
    well.addEventListener('jigsmith:widget-refresh', () => events.push('refresh'));
    frame.addEventListener("jigsmith:widget-dispose", () => events.push("dispose"));
    frame.addEventListener("jigsmith:widget-mounted", () => events.push("mount"));
    frame.remove = () => { frame.parentNode = null; frame.contentWindow = null; };
    well.append = () => { frame.parentNode = well; frame.contentWindow = {}; };
    const widget = { well, frame, events };
    widgets.push(widget);
    return widget;
  }
  const first = addWidget({ deferred });
  const { initializeGalleryWidgets } = await page.loadModule(WIDGETS_JS);
  const disconnect = initializeGalleryWidgets(root);
  return {
    root, first, addWidget, page, disconnect,
    paint() {
      for (const callback of [...frames]) {
        frames.delete(callback);
        callback();
      }
    },
    visibility, removals,
    intersect(widget, visible) {
      visibility.callback([{ target: widget.well, isIntersecting: visible }]);
    },
    process(widget) {
      return root.dispatchEvent({ type: "htmx:after:process", target: widget.well });
    },
    remove(widget) {
      widget.well.isConnected = false;
      removals.callback([{ removedNodes: [widget.well] }]);
    }
  };
}

test("nearby widgets retain their initial frame and direct render URL", async () => {
  const page = await loadWidgets();
  const { frame } = page.first;
  const originalWindow = frame.contentWindow;
  page.intersect(page.first, true);
  page.intersect(page.first, true);
  await page.process(page.first);

  assert.equal(frame.contentWindow, originalWindow);
  assert.equal(frame.src, "https://render.test/w/0?t=original-token");
  assert.deepEqual(page.first.events, []);
  assert.equal(page.visibility.observed.size, 1);
  assert.equal(page.visibility.options.rootMargin, "400px 0px");
});

test("offscreen widgets lose their document and reload with a fresh credential on re-entry", async () => {
  const page = await loadWidgets();
  const { well, frame, events } = page.first;
  const oldWindow = frame.contentWindow;
  well.classList.add("widget-failed");
  page.intersect(page.first, false);

  assert.equal(frame.parentNode, null);
  assert.equal(frame.contentWindow, null);
  assert.equal(well.classList.contains("has-frame"), false, "the monogram is visible while unloaded");
  assert.equal(well.classList.contains("widget-failed"), false);
  page.intersect(page.first, true);

  assert.equal(frame.parentNode, null, "a new well must come from the server");
  assert.notEqual(frame.contentWindow, oldWindow);
  page.intersect(page.first, true);
  assert.deepEqual(events, ["dispose", "refresh"], "only one current-policy request");
});

test("a protected frame is never reused with its old wrapper or privileges", async () => {
  const page = await loadWidgets();
  const { frame, events } = page.first;
  frame.dataset.widgetWrapper = "";
  frame.srcdoc = "old trusted wrapper";
  page.intersect(page.first, false);
  page.intersect(page.first, true);
  assert.equal(frame.parentNode, null);
  assert.deepEqual(events, ["dispose", "refresh"]);
});

test("paging observes new widgets and search releases removed ones", async () => {
  const page = await loadWidgets();
  const added = page.addWidget();
  await page.process(added);
  assert.equal(page.visibility.observed.size, 2);
  page.intersect(added, false);
  page.remove(added);
  page.intersect(added, true); // A callback queued before unobserve.

  assert.equal(page.visibility.observed.size, 1);
  assert.equal(added.frame.parentNode, null, "a removed search result must not be resurrected");
  assert.deepEqual(added.events, ["dispose"]);
});

test("replacing the entire gallery releases every frame and observer", async () => {
  const page = await loadWidgets();
  page.root.isConnected = false;
  page.removals.callback([{ removedNodes: [page.root] }]);

  assert.equal(page.visibility.observed.size, 0);
  assert.equal(page.removals.disconnected, true);
  assert.equal(page.first.frame.parentNode, null);
});

test("browsers without IntersectionObserver retain native lazy loading", async () => {
  const page = await loadWidgets({ intersection: false });
  assert.equal(page.first.frame.parentNode, page.first.well);
  assert.equal(page.visibility, undefined);
});

test("deferred widgets keep their first URL only while near the viewport", async () => {
  const page = await loadWidgets();
  const near = page.addWidget({ deferred: true });
  const far = page.addWidget({ deferred: true });
  await page.process(near);
  await page.process(far);
  const original = near.frame.src;
  page.intersect(near, true);
  page.intersect(far, false);
  assert.equal(near.frame.src, original);
  assert.deepEqual(near.events, ["mount"]);
  assert.deepEqual(far.events, []);
  assert.equal(far.well.classList.contains("has-frame"), false);
  page.intersect(far, true);
  assert.deepEqual(far.events, ["refresh"]);
});

test("deferred widgets mount without IntersectionObserver", async () => {
  const page = await loadWidgets({ intersection: false });
  const card = page.addWidget({ deferred: true });
  await page.process(card);
  assert.equal(card.frame.parentNode, card.well);
  assert.deepEqual(card.events, ["mount"]);
  const image = page.addWidget({ deferred: true, image: true });
  await page.process(image);
  assert.equal(image.frame.loading, "lazy");
  assert.equal(image.frame.parentNode, image.well);
});

test("detaching a preview image releases its source before the next request", async () => {
  const page = await loadWidgets();
  const image = page.addWidget({ image: true });
  await page.process(image);
  page.intersect(image, false);
  assert.equal(image.frame.src, "");
  page.intersect(image, true);
  assert.ok(image.frame.src.startsWith(image.well.dataset.widgetReload + "?r="));
  assert.deepEqual(image.events, ["dispose", "mount"]);
});

test("incompatible browsers request a frame only as the card approaches", async () => {
  const page = await loadWidgets({ framesOnly: true });
  const image = page.addWidget({ deferred: true, image: true });
  await page.process(image);
  page.intersect(image, false);
  assert.deepEqual(image.events, []);
  page.intersect(image, true);
  assert.deepEqual(image.events, ["refresh"]);
});

test("scrolling before load immediately starts observing nearby cards", async () => {
  const { first, page, visibility } = await loadWidgets({ deferred: true });
  assert.equal(visibility.observed.size, 0);
  await page.dispatchOnWindow("scroll");
  assert.ok(visibility.observed.has(first.well));
});

test("offscreen previews wait for a paint after load before observing the preload margin", async () => {
  const { first, page, visibility, paint } = await loadWidgets({ deferred: true });
  await page.dispatchOnWindow("load");
  paint();
  assert.equal(visibility.observed.size, 0);
  paint();
  assert.ok(visibility.observed.has(first.well));
});

test("a disconnected gallery cannot start loading its delayed previews", async () => {
  const { page, visibility, paint, disconnect } = await loadWidgets({ deferred: true });
  await page.dispatchOnWindow("load");
  paint();
  disconnect();
  paint();
  await page.dispatchOnWindow("scroll");
  assert.equal(visibility.observed.size, 0);
});
