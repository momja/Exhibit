/* A DOM small enough to read, real enough to run a page script against.
 *
 * The gallery's page scripts are plain files served verbatim from the app
 * origin, with no bundler. This loads classic scripts and native ES modules
 * into a `vm` context over the stubs below. A test drives the *shipped* bytes —
 * the same file a browser gets — through a whole interaction rather than
 * grepping it for a substring.
 *
 * It is deliberately not jsdom. What these scripts do is narrow (look an
 * element up by id, listen, set textContent, toggle `hidden`, post a message
 * between two windows) and a full DOM implementation would be a large
 * dependency for a workspace whose entire build step is copying files. The
 * shortcut has a cost worth knowing: elements are created on demand rather than
 * parsed from the page's template, so this cannot catch an id the template
 * spells differently from the script. The Go template tests cover that half —
 * they assert the ids exist in the rendered markup.
 */
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { dirname, resolve } from "node:path";

// An element. Created on first lookup and cached, so a script and its test
// address the same object without either declaring the page's markup. `page`
// is what it needs of its document: focused(el) when it takes focus,
// replaced(el, node) when another takes its place, and now() for the time its
// events are stamped with.
function makeElement(id, page = {}, nodeType = 1) {
  const listeners = {};
  const attributes = {};
  // A fragment's nodes move into the parent, as in the DOM.
  const flatten = (nodes) => nodes.flatMap((node) => node.nodeType === 11 ? node.children : [node]);
  const el = {
    id,
    nodeType,
    hidden: false,
    textContent: "",
    title: "",
    src: "",
    value: "",
    dataset: {},
    children: [],
    style: {},
    focused: false,
    className: "",
    classList: {
      _set: new Set(),
      add(...classes) { classes.forEach((c) => this._set.add(c)); },
      remove(...classes) { classes.forEach((c) => this._set.delete(c)); },
      contains(c) { return this._set.has(c); },
      toggle(c, on) { if (on) this.add(c); else this.remove(c); }
    },
    addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
    removeEventListener(type, fn) {
      listeners[type] = (listeners[type] || []).filter((f) => f !== fn);
    },
    // Returns a promise settling when every handler has, which a browser has
    // no need for and a test does: these handlers are async (they write a
    // decision through the API before touching the DOM), so a test that only
    // dispatched would assert against the state before the answer landed.
    // An event the test does not date is stamped now, on the page's clock, as
    // a browser stamps every event.
    dispatchEvent(ev) {
      if (ev.timeStamp === undefined && page.now) ev.timeStamp = page.now();
      return Promise.all((listeners[ev.type] || []).map((fn) => fn(ev)));
    },
    // A click carries `target` so the delegated handlers (which read
    // e.target.closest) see what a browser would give them.
    click(target) {
      return el.dispatchEvent({ type: "click", target: target || el, id: el.id });
    },
    // Nothing in a hidden subtree takes focus.
    focus() {
      for (let node = el; node; node = node.parent) if (node.hidden) return;
      el.focused = true;
      page.focused?.(el);
    },
    select() { el.selected = true; },
    setAttribute(name, value) { attributes[name] = String(value); },
    removeAttribute(name) { delete attributes[name]; },
    getAttribute(name) { return name in attributes ? attributes[name] : null; },
    get childNodes() { return el.children; },
    // A copy, as cloneNode: attributes, and the children copied too when
    // deep, but never listeners.
    cloneNode(deep = false) {
      const copy = makeElement(id, page, nodeType);
      for (const [name, value] of Object.entries(attributes)) copy.setAttribute(name, value);
      copy.className = el.className;
      copy.hidden = el.hidden;
      if (deep) {
        copy.append(...el.children.map((child) => child.cloneNode ? child.cloneNode(true) : { ...child }));
        copy.textContent = el.textContent;
      }
      return copy;
    },
    replaceWith(node) {
      const parent = el.parent;
      if (parent) {
        parent.children.splice(parent.children.indexOf(el), 1, node);
        node.parent = parent;
        el.parent = null;
      }
      page.replaced?.(el, node);
    },
    // Children remember their parent and remove themselves from it, because a
    // module that clears its own markup (`transcript.clear()`) is only testable
    // if the node actually leaves the tree it was appended to.
    appendChild(child) { child.parent = el; el.children.push(child); return child; },
    // append and replaceChildren also keep textContent as the children's
    // text, so a sentence built from a message fragment reads back whole.
    append(...nodes) {
      for (const child of flatten(nodes)) { child.parent = el; el.children.push(child); el.textContent += child.textContent; }
    },
    replaceChildren(...children) {
      el.children = flatten(children).map((child) => { child.parent = el; return child; });
      el.textContent = el.children.map((child) => child.textContent).join("");
    },
    remove() {
      const parent = el.parent;
      if (!parent) return;
      const at = parent.children.indexOf(el);
      if (at >= 0) parent.children.splice(at, 1);
      el.parent = null;
    },
    querySelector() { return null; },
    querySelectorAll() { return []; },
    closest() { return null; },
    listenerCount(type) { return (listeners[type] || []).length; }
  };
  return el;
}

// Builds a window/document pair plus the artifact frame, and returns the
// handles a test needs to act as either side of the postMessage boundary.
// initial gives an element the state its template renders it with — chiefly
// `hidden` on the modal overlays. Without it every dialog would start visible,
// and "the prompt is not showing yet" would be a claim the harness itself made
// false.
// scriptPaths is one path or several, run in order in one shared context —
// the page loads them as sibling <script> tags, so a module one of them
// depends on (network-prompt.js under detail.js) has to be listed first here
// exactly as it is in the template.
// documentInit is what the page finds on its document before any script runs,
// such as the cookie it was loaded with.
export function loadPageScript(scriptPaths, globals = {}, initial = {}, documentInit = {}) {
  const elements = new Map();
  let activeElement = null;
  const clock = globals.performance ?? globalThis.performance;
  const page = {
    // Focus is announced to the document (focusin), as a browser does.
    focused(element) {
      activeElement = element;
      document.dispatchEvent({ type: "focusin", target: element });
    },
    // One element replacing another takes its place, and its descendants
    // their namesakes' places, under their ids, as in a document. Focus leaves
    // with the old one, and Chromium says so (blur) as it goes.
    replaced(old, node) {
      if (activeElement === old) {
        activeElement = null;
        old.dispatchEvent({ type: "blur" });
      }
      const register = (element) => {
        if (elements.has(element.id)) elements.set(element.id, element);
        element.children?.forEach(register);
      };
      register(node);
    },
    now: () => clock.now()
  };
  const byId = (id) => {
    if (!elements.has(id)) elements.set(id, makeElement(id, page));
    return elements.get(id);
  };
  for (const [id, props] of Object.entries(initial)) Object.assign(byId(id), props);

  const frame = byId("live-artifact-frame");
  // The frame's window is the identity every bridge in detail.js checks
  // (`e.source === frame.contentWindow`), since a sandboxed frame's origin is
  // the string "null" and proves nothing.
  frame.contentWindow = { posted: [], postMessage(msg) { this.posted.push(msg); } };

  const documentListeners = {};
  const windowListeners = {};
  const intervals = [];

  const document = {
    body: makeElement("body"),
    getElementById: byId,
    querySelector(sel) {
      if (sel === "iframe" || (sel === "iframe[data-artifact-channel]" && frame.dataset.artifactChannel)) return frame;
      return null;
    },
    querySelectorAll() { return []; },
    createElement: (tag) => makeElement(tag),
    createTextNode: (text) => ({ nodeType: 3, textContent: String(text) }),
    createDocumentFragment: () => makeElement("#fragment", {}, 11),
    addEventListener(type, fn, capture) {
      const listeners = documentListeners[type] ||= [];
      if (capture === true) listeners.unshift(fn); else listeners.push(fn);
    },
    dispatchEvent(ev) {
      return Promise.all((documentListeners[ev.type] || []).map((fn) => fn(ev)));
    },
    removeEventListener(type, fn) {
      documentListeners[type] = (documentListeners[type] || []).filter((f) => f !== fn);
    },
    get activeElement() { return activeElement; },
    // Writable, because a script that resyncs when the tab comes back has to be
    // drivable through both states. A real document reports "visible" for a
    // page nobody backgrounded, so that is the default.
    visibilityState: "visible",
    ...documentInit
  };

  const window = {
    document,
    addEventListener(type, fn) { (windowListeners[type] ||= []).push(fn); },
    removeEventListener(type, fn) {
      windowListeners[type] = (windowListeners[type] || []).filter((f) => f !== fn);
    },
    open() {},
    location: { hash: "", reload() {} },
    history: { state: null, replaceState(_state, _title, url) { window.location.href = String(url); } }
  };

  // Page scripts reach for both the bare name and the window-prefixed one
  // (`apiFetch(...)` beside `window.matchMedia(...)`), so a supplied global has
  // to exist on both or the harness fails for a reason the page never would.
  Object.assign(window, globals);

  const context = vm.createContext({
    window,
    document,
    location: window.location,
    URL,
    URLSearchParams,
    Response,
    Blob,
    CustomEvent: class {
      constructor(type, options = {}) { this.type = type; Object.assign(this, options); }
    },
    // The download bridge gates on `d.bytes instanceof ArrayBuffer`, and a vm
    // context is its own realm. Without the outer constructor in here, a
    // buffer a test builds fails that check and the bridge returns early — so
    // the test passes having proved only that the harness and the script
    // disagree about what an ArrayBuffer is.
    ArrayBuffer,
    Date,
    console,
    // A page's long deadlines must not hold the process open once its tests end.
    setTimeout: (fn, delay, ...args) => {
      const timer = setTimeout(fn, delay, ...args);
      return delay >= 5000 ? timer.unref() : timer;
    },
    clearTimeout,
    // Collected rather than scheduled: a polling script under a real timer
    // makes every assertion a race, and every test file slow by the interval
    // it happens to have chosen. tickIntervals() above is the clock.
    setInterval: (fn) => { intervals.push(fn); return intervals.length; },
    clearInterval: (id) => { if (id) intervals[id - 1] = () => {}; },
    encodeURIComponent,
    JSON,
    Promise,
    crypto: globalThis.crypto,
    performance: globalThis.performance,
    ...globals
  });
  context.globalThis = context;
  for (const path of [].concat(scriptPaths)) {
    vm.runInContext(readFileSync(path, "utf8"), context, { filename: path });
  }

  // Modules run in the same page context as the classic scripts, with native
  // linking so tests exercise the actual imported files and module scope.
  const modules = new Map();
  // A test can inspect private bindings without adding production exports.
  async function loadModule(modulePath, inspectBindings = []) {
    if (!vm.SourceTextModule) throw new Error('Module tests require node --experimental-vm-modules');
    const readModule = (filename) => {
      if (!modules.has(filename) && filename.endsWith('.json')) {
        // A JSON module (import … with { type: 'json' }) is one default export,
        // parsed in the page context so its objects belong to that realm.
        const value = vm.runInContext('JSON.parse', context)(readFileSync(filename, 'utf8'));
        modules.set(filename, new vm.SyntheticModule(['default'], function () { this.setExport('default', value); }, { context, identifier: filename }));
      }
      if (!modules.has(filename)) modules.set(filename, new vm.SourceTextModule(
        readFileSync(filename, 'utf8') + (filename === resolve(modulePath) && inspectBindings.length ? '\nexport { ' + inspectBindings.join(', ') + ' };' : ''), { context, identifier: filename }));
      return modules.get(filename);
    };
    const entry = readModule(resolve(modulePath));
    await entry.link((specifier, referencing) => {
      if (!specifier.startsWith('./') && !specifier.startsWith('../')) {
        throw new Error('Page modules must use relative imports: ' + specifier);
      }
      return readModule(resolve(dirname(referencing.identifier), specifier));
    });
    await entry.evaluate();
    return entry.namespace;
  }

  // Delivers a message as if the artifact frame had posted it. `source`
  // defaults to the frame's window, so a test that wants to prove the identity
  // check works passes something else.
  const postFromFrame = (data, source = frame.contentWindow, ports = []) =>
    Promise.all(
      (windowListeners.message || []).map((fn) => fn({ data, source, origin: "null", ports }))
    );

  // init carries whatever else the handler reads off the event: a target, a
  // modifier flag, a preventDefault to observe. A bare key is enough for the
  // Escape handlers, which look at nothing else.
  const pressKey = (key, init = {}) => {
    let stopped = false;
    const event = { key, preventDefault() {}, stopImmediatePropagation() { stopped = true; }, ...init };
    for (const fn of documentListeners.keydown || []) {
      fn(event);
      if (stopped) break;
    }
  };

  // Lets already-resolved promises finish before a test looks. A handler that
  // fetches and then acts on the answer is two awaits deep, and awaiting only
  // the handler itself returns before either of them has run — so the test
  // would assert against a page that has not reacted yet.
  const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

  // Drives a document-level event other than a keypress. visibilitychange is
  // the one that matters: it is how a script learns the tab came back, and a
  // test cannot background a tab any other way.
  const dispatchOnDocument = async (type) => {
    await Promise.all((documentListeners[type] || []).map((fn) => fn({ type })));
    await settle();
  };

  const setVisibility = (state) => {
    document.visibilityState = state;
    return dispatchOnDocument("visibilitychange");
  };

  // Drives a window-level event. pagehide is the one that matters: it is how
  // the chat closes its session when the page is left, and a test cannot
  // close a tab any other way.
  const dispatchOnWindow = async (type, properties = {}) => {
    await Promise.all((windowListeners[type] || []).map((fn) => fn({ type, ...properties })));
    await settle();
  };

  return {
    byId, frame, window, document, context, loadModule,
    postFromFrame, pressKey, dispatchOnDocument, setVisibility, dispatchOnWindow,
    // Runs whatever setInterval callbacks the script registered, once each.
    // Real timers in a test are a race; this makes "a tick happened" a thing
    // the test states rather than waits for.
    tickIntervals: async () => {
      await Promise.all(intervals.map((fn) => fn()));
      await settle();
    }
  };
}

// A signed preview response and the fresh frame window created on remount.
// Tests can hold either half to exercise stale requests and late replies.
export function mockPreview(page, { autoLoad = true, path = '' } = {}) {
  const { frame, context, window, document, postFromFrame } = page;
  const id = context.ID;
  const url = 'https://render.test/a/' + id + path;
  const preview = { url: url + '?t=fresh', policy: 'fresh-policy', source_revision: 'new-source', version_seq: 8 };
  const calls = [];
  context.AbortController = AbortController;
  frame.dataset.sourceRevision = 'old-source';
  document.body.dataset.relayHostPolicyValue = 'old-policy';
  frame.dataset.artifactChannel = 'authorized';
  frame.src = url + '?t=initial';
  frame.isConnected = true;
  frame.remove = () => { frame.isConnected = false; frame.contentWindow = null; };
  frame.parentNode = {
    insertBefore(child) {
      child.isConnected = true;
      child.contentWindow = {
        posted: [],
        postMessage(message) {
          this.posted.push(message);
          if (autoLoad && message.__avPreviewCheck) postFromFrame(ready, this);
        }
      };
      if (autoLoad) queueMicrotask(() => child.dispatchEvent({ type: 'load' }));
    }
  };
  const ready = { __avPreviewReady: true, artifactId: id, channel: 'authorized', version: 8 };
  const original = window.apiFetch;
  window.apiFetch = async (path, options) => {
    if (path !== '/api/artifacts/' + id + '/preview') return original(path, options);
    calls.push(options);
    return { ok: true, json: async () => preview };
  };
  return { preview, ready, calls };
}

// A stand-in for api.js's apiEventSource. A browser's EventSource delivers an
// SSE `event:` record only to addEventListener listeners for that name; only
// unnamed records reach onmessage. deliver() models both, so a test can send a
// named record the page could receive in a real browser and one it could not.
export function fakeEventSource(path) {
  const named = {};
  return {
    path, closed: false,
    addEventListener(type, fn) { named[type] = fn; },
    deliver(type, event) { if (type === "message") this.onmessage?.(event); else named[type]?.(event); },
    close() { this.closed = true; }
  };
}

// A stand-in for api.js's apiFetch that records every call and answers with
// whatever the test queued. Defaults to success, so a test only spells out the
// response it cares about.
//
// apiStateFetch shares the same log and the same queue, deliberately: in the
// shipped file they are two refusal rules over one credentialed send, so a test
// asserting "this session sent nothing" has to see both. Which entry point a
// call came through is recorded as `via`, for the tests that care that a state
// write did not travel the ordinary path.
export function recordingApi(responses = []) {
  const calls = [];
  const queue = [...responses];
  const record = (via) => (path, opts = {}) => {
    calls.push({ path, method: opts.method || "GET", body: opts.body, signal: opts.signal, via });
    const next = queue.shift();
    return Promise.resolve(next || { ok: true, status: 200, json: async () => ({}) });
  };
  return { apiFetch: record("apiFetch"), apiStateFetch: record("apiStateFetch"), calls };
}

// Native-dialog stand-in for feature transactions. Browser tests cover actual
// top-layer behavior, focus traversal, and Stimulus connection/removal.
export function nativeDialog(page, dialog, controls = []) {
  Object.assign(dialog, {
    open: false, isConnected: true, ownerDocument: page.document,
    contains: () => true,
    showModal() { this.open = true; },
    close() { this.open = false; }
  });
  const query = dialog.querySelectorAll;
  dialog.querySelectorAll = selector => selector === 'button, fieldset' ? controls : query(selector);
  return dialog;
}

// Feature transactions use the shipped modal module over this native dialog
// stand-in. Dismiss buttons model markup by sending the native cancel event;
// native top-layer/focus/removal semantics remain browser-tested.
export function permissionDialog(page, id) {
  const buttons = id === 'net-modal' ? ['net-never', 'net-once', 'net-allow']
    : id === 'direct-open-modal' ? ['direct-open-cancel', 'direct-open-confirm']
    : [id.replace('-modal', '-block'), id.replace('-modal', '-allow')];
  const controls = buttons.map(name => page.byId(name));
  controls.forEach(control => { control.disabled = false; });
  const dialog = nativeDialog(page, page.byId(id), controls);
  dialog.querySelector = selector => selector === '[data-permission-status]' ? page.byId(id + '-status') : null;
  const dismiss = page.byId(buttons[buttons.length - 2]);
  dismiss.addEventListener('click', () => dialog.dispatchEvent(new Event('cancel', { cancelable: true })));
  return dialog;
}
