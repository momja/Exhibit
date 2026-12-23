/* av-v991 — the frame half of the state channel, run rather than read.
 *
 * The storage shim is a Go string literal (internal/render/render.go's
 * shimTemplate) that becomes the first script of every render document. Nothing
 * on the Go side can assert what it DOES: a Go test can check that a substring
 * is in the emitted bytes, which is exactly how "the diff fires a storage event
 * per changed key" would be got wrong. So this file lifts the shipped template
 * out of render.go, fills in the values the render surface fills in, and runs it
 * over a frame-shaped environment — the same trick testdom.mjs plays for a page
 * script, one origin further in.
 *
 * It is the counterpart to detail.statesync.test.mjs, which drives the host end
 * of the same postMessage channel. Neither file proves the pair works; together
 * they cover both ends of it, and the message shapes are written out in each so
 * a change to one fails the other.
 *
 * Reading render.go rather than a rendered fixture is deliberate: a fixture is a
 * copy, and a copy of security-sensitive code is a thing that goes stale
 * silently. The extraction below is narrow enough to fail loudly if the literal
 * moves.
 */
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import vm from "node:vm";

const here = path.dirname(fileURLToPath(import.meta.url));
const RENDER_GO = path.join(here, "../../internal/render/render.go");

const ARTIFACT_ID = "art-1";
const API_ORIGIN = "https://app.test";

// shimSource returns the shim exactly as injectPreamble would compose it, minus
// the surrounding <script> tags. Go raw strings carry no escapes, so the first
// backtick after the opener closes the literal; the format verbs are then
// filled in the order render.go's Sprintf fills them.
function shimSource({ cache = {}, anonymous = false, widget = false, versionView = false } = {}) {
  const go = readFileSync(RENDER_GO, "utf8");
  const opener = "const shimTemplate = `";
  const start = go.indexOf(opener);
  assert.notEqual(start, -1, "shimTemplate moved; this test extracts it by name");
  const from = start + opener.length;
  const end = go.indexOf("`", from);
  assert.notEqual(end, -1, "shimTemplate's raw string literal is unterminated");

  const values = [
    JSON.stringify(ARTIFACT_ID),   // %q ARTIFACT_ID
    "1",                          // %d VERSION_SEQ
    JSON.stringify(API_ORIGIN),    // %q API_ORIGIN
    String(widget),                // %t WIDGET
    String(anonymous),             // %t ANONYMOUS
    String(versionView),           // %t VERSION_VIEW
    "[]",                          // %s ALLOWED_ORIGINS
    "[]",                          // %s BLOCKED_ORIGINS
    JSON.stringify(cache),         // %s the inlined state
    ""                             // %s the capability bridges — the widget
                                   //    narrowing, which keeps this harness to
                                   //    the storage half it is about
  ];
  let i = 0;
  return go.slice(from, end)
    .replace(/<\/?script>/g, "")
    .replace(/%[qdts]/g, () => values[i++]);
}

// A frame: a window whose parent is somebody else, which is the condition the
// shim installs its host-facing halves under.
function loadShim(opts = {}) {
  const posted = [];
  const sentPorts = [];
  // Where each posted message was addressed, in step with `posted`. The shim pins
  // every message to the app origin, and a message that reached the wrong window
  // is the failure a test of its shape alone cannot see.
  const targets = [];
  const listeners = {};
  const dispatched = [];

  // Nothing satisfies this, which is the point: StorageEventInit types
  // storageArea as `Storage?`, so a plain object throws on construction. That
  // is measured browser behaviour (Chromium 149: "Failed to convert value to
  // 'Storage'"), and the shim is written to avoid it — this stub is what makes
  // re-adding the field fail here instead of in a browser.
  class Storage {}
  class StorageEvent {
    constructor(type, init = {}) {
      if ("storageArea" in init && init.storageArea !== null &&
          !(init.storageArea instanceof Storage)) {
        throw new TypeError(
          "Failed to construct 'StorageEvent': Failed to convert value to 'Storage'.");
      }
      this.type = type;
      this.key = init.key === undefined ? null : init.key;
      this.oldValue = init.oldValue === undefined ? null : init.oldValue;
      this.newValue = init.newValue === undefined ? null : init.newValue;
      this.url = init.url || "";
      this.constructedAsStorageEvent = true;
    }
  }

  const parent = { postMessage: (msg, target, ports) => { posted.push(msg); targets.push(target); sentPorts.push(ports?.[0]); } };
  const window = {
    parent,
    onstorage: null,
    addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
    removeEventListener(type, fn) {
      listeners[type] = (listeners[type] || []).filter((f) => f !== fn);
    },
    dispatchEvent(ev) {
      dispatched.push(ev);
      (listeners[ev.type] || []).forEach((fn) => fn(ev));
      return true;
    }
  };

  // A top-level document is its own parent: there is no host frame to post to.
  // Its postMessage is recorded too, so "posted nothing" is a claim about the
  // window the shim would have addressed rather than about a stub nobody calls.
  if (opts.topLevel) {
    window.parent = window;
    window.postMessage = (msg, target) => { posted.push(msg); targets.push(target); };
  }

  const context = vm.createContext({
    window, Object, JSON, String, Promise, console, crypto,
    Event, StorageEvent, Storage, ARTIFACT_CHANNEL: "authorized",
    MessageChannel: class {
      port1 = { close() {} };
      port2 = { postMessage: data => this.port1.onmessage({ data }) };
    },
    location: { href: "https://render.test/a/" + ARTIFACT_ID },
    document: { addEventListener() {}, createElement: () => ({}) }
  });
  context.globalThis = context;
  vm.runInContext(shimSource(opts), context, { filename: "shimTemplate" });

  // Delivers a message the way the host frame does: from the parent window, on
  // the app origin.
  const fromHost = async ({ state, ...data }, { origin = API_ORIGIN, source = parent } = {}) => {
    const index = sentPorts.length;
    await Promise.all((listeners.message || []).map((fn) => fn({ data, origin, source })));
    sentPorts[index]?.postMessage(state);
  };

  // Messages the shim built came out of the vm's realm, so their prototype is
  // not this file's Object.prototype and a strict deep-equal against a literal
  // fails on that alone. Copying the own properties out is what makes the
  // comparison about the message rather than about which realm made it.
  // The document's name is random, and has its own test below.
  const flat = (msg) => {
    const { document, ...rest } = structuredClone(msg);
    return rest;
  };

  return { window, posted, targets, dispatched, fromHost, flat, storage: window.localStorage };
}

const sync = (state) => ({ __avStateSyncRequest: true, artifactId: ARTIFACT_ID, request: 1, state });

// --- the diff -------------------------------------------------------------

test("a resync applies adds, changes and deletes to the live cache", async () => {
  const { storage, fromHost } = loadShim({ cache: { keep: "1", change: "old", drop: "x" } });

  await fromHost(sync({ keep: "1", change: "new", added: "y" }));

  assert.equal(storage.getItem("keep"), "1");
  assert.equal(storage.getItem("change"), "new");
  assert.equal(storage.getItem("added"), "y");
  assert.equal(storage.getItem("drop"), null,
    "a key the server no longer holds is gone here too, or the frame keeps a ghost forever");
  assert.equal(storage.length, 3);
});

test("one storage event per changed key, and none for the unchanged", async () => {
  const { dispatched, fromHost } = loadShim({ cache: { keep: "1", change: "old", drop: "x" } });

  await fromHost(sync({ keep: "1", change: "new", added: "y" }));

  const byKey = Object.fromEntries(dispatched.map((e) => [e.key, e]));
  assert.deepEqual(Object.keys(byKey).sort(), ["added", "change", "drop"],
    "'keep' did not change, so reporting it would be a lie about what happened");

  assert.equal(byKey.change.oldValue, "old");
  assert.equal(byKey.change.newValue, "new");
  assert.equal(byKey.added.oldValue, null, "an added key had no previous value");
  assert.equal(byKey.added.newValue, "y");
  assert.equal(byKey.drop.newValue, null, "a removal is newValue null, per the platform");
  assert.equal(byKey.drop.oldValue, "x");

  for (const ev of dispatched) {
    assert.equal(ev.type, "storage");
    assert.equal(ev.constructedAsStorageEvent, true,
      "a real StorageEvent, so an artifact written to the platform contract needs " +
      "nothing new from us — and so the storageArea trap stays caught here");
  }
});

// The whole reason the clear() fix had to land first: `store = {}` rebinds the
// local and leaves the resync writing into an object nothing reads, so an
// artifact that ever calls clear() would go permanently deaf.
test("the cache survives clear(), so a later resync still reaches the artifact", async () => {
  const { storage, fromHost } = loadShim({ cache: { note: "old" } });

  storage.clear();
  assert.equal(storage.length, 0);

  await fromHost(sync({ note: "from somebody else" }));

  assert.equal(storage.getItem("note"), "from somebody else",
    "after a clear the shim must still be reading the object the resync writes");
  assert.equal(storage.length, 1);
});

test("clear() reports itself to the host, as it always did", () => {
  const { storage, posted, flat } = loadShim({ cache: { note: "old" } });
  storage.clear();
  assert.deepEqual(posted.filter((m) => m.__avState).map(flat),
    [{ __avState: true, artifactId: ARTIFACT_ID, version: 1, op: "clear", expected: { all: { note: "old" } } }]);
});

// --- what the frame reports back -----------------------------------------

for (const [name, write, expected] of [
  ["setItem", (s) => s.setItem("note", "mine"), "mine"],
  ["removeItem", (s) => s.removeItem("note"), null],
  ["clear", (s) => s.clear(), null]
]) {
  test(`a local ${name} overtakes a snapshot in transit to the frame`, async () => {
    const { storage, posted, targets, dispatched, fromHost, flat } = loadShim({ cache: { note: "old" } });
    // What follows the document's word that it started.
    posted.length = targets.length = 0;

    // fromHost requests a port synchronously, then yields before delivering the reply.
    const reply = fromHost(sync({ note: "old", extra: "stale" }));
    assert.equal(posted[0].__avStateSyncPort, true);
    write(storage);
    await reply;

    assert.equal(storage.getItem("note"), expected);
    assert.equal(storage.getItem("extra"), null, "discard the whole snapshot");
    assert.deepEqual(dispatched, []);
    assert.equal(posted[1].__avState, true, "the write precedes the catch-up request");
    assert.deepEqual(flat(posted[2]), {
      __avStateSynced: true, artifactId: ARTIFACT_ID, changed: 0, superseded: true
    });
    assert.equal(targets[2], API_ORIGIN);

    await fromHost(sync({ extra: "fresh" }));
    assert.equal(storage.getItem("extra"), "fresh", "the next refresh still applies");
  });
}

test("the frame reports how much changed and whether anything is listening", async () => {
  const { window, posted, fromHost, flat } = loadShim({ cache: {} });

  await fromHost(sync({ a: "1", b: "2" }));
  const [first] = posted.filter((m) => m.__avStateSynced);
  assert.deepEqual(flat(first), {
    __avStateSynced: true, artifactId: ARTIFACT_ID, changed: 2, live: false
  }, "nothing listened, so the host offers a reload");

  window.addEventListener("storage", () => {});
  await fromHost(sync({ a: "1", b: "3" }));
  const last = posted.filter((m) => m.__avStateSynced).pop();
  assert.equal(last.changed, 1);
  assert.equal(last.live, true,
    "an artifact that listens updated itself; the host must not also nag about it");
});

test("an onstorage handler counts as listening too", async () => {
  const { window, posted, fromHost } = loadShim({ cache: {} });
  window.onstorage = () => {};

  await fromHost(sync({ a: "1" }));

  assert.equal(posted.filter((m) => m.__avStateSynced).pop().live, true,
    "the older spelling of the same contract; missing it would show a reload " +
    "banner over an artifact that is already up to date");
});

test("a resync that changed nothing is reported as nothing", async () => {
  const { posted, fromHost } = loadShim({ cache: { a: "1" } });

  await fromHost(sync({ a: "1" }));

  assert.equal(posted.filter((m) => m.__avStateSynced).pop().changed, 0);
});

// --- who the frame will listen to ----------------------------------------

test("a sync from the wrong origin or the wrong window is ignored", async () => {
  const { storage, fromHost } = loadShim({ cache: { note: "mine" } });

  await fromHost(sync({ note: "injected" }), { origin: "https://evil.test" });
  await fromHost(sync({ note: "injected" }), { source: { postMessage() {} } });
  await fromHost({ ...sync({ note: "injected" }), artifactId: "someone-else" });

  assert.equal(storage.getItem("note"), "mine",
    "the host is a real origin, so unlike the messages this frame sends, both " +
    "halves of its identity are checkable — and both are checked");
});

test("an anonymous render accepts no resync at all", async () => {
  const { storage, fromHost, posted } = loadShim({ cache: {}, anonymous: true });

  await fromHost(sync({ note: "somebody's" }));

  assert.equal(storage.getItem("note"), null,
    "a viewer with no principal has no rows to keep in step; their frame is " +
    "rendered with none inlined and persists none either");
  assert.deepEqual(posted.filter((m) => m.__avStateSynced), []);
});

// The honest ceiling, written down as a test so nobody reads liveness as
// collaboration. Two people appending to one JSON blob under one key still lose
// an item: the shim delivers the other person's whole value, and whichever
// write lands second is the one that survives. Liveness shrinks the window from
// "until somebody reloads" to seconds; it does not merge, and cannot here.
test("a resync replaces a value; it does not merge one", async () => {
  const { storage, fromHost } = loadShim({ cache: { list: '["milk"]' } });

  // Both people added an item to the list they each last read.
  storage.setItem("list", '["milk","bread"]');
  await fromHost(sync({ list: '["milk","eggs"]' }));

  assert.equal(storage.getItem("list"), '["milk","eggs"]',
    "last write wins, whole value at a time — 'bread' is gone, and no channel " +
    "at this layer could have saved it");
});

// --- a version view -----------------------------------------------------------
// A version is shown running, beside the data it left behind, and nothing it does
// may outlive the frame. The shim is one of three independent reasons that holds
// (the host and the response's own sandbox are the others), and the one that
// can be run here.

test("a version view reads the snapshot and its writes stop at the cache", () => {
  const { storage, posted } = loadShim({ cache: { score: "10" }, versionView: true });

  assert.equal(storage.getItem("score"), "10", "it shows the data the version left");

  // The artifact works inside its own frame — a counter still counts — ...
  storage.setItem("score", "11");
  storage.setItem("added", "x");
  assert.equal(storage.getItem("score"), "11");
  assert.equal(storage.getItem("added"), "x");
  storage.removeItem("added");
  assert.equal(storage.getItem("added"), null);
  storage.clear();
  assert.equal(storage.length, 0);

  // ... and tells nobody.
  assert.deepEqual(posted.filter((m) => m.__avState), [],
    "no write may reach the host, whichever op it was");
});

// The snapshot is how the data was; a resync is the host posting in how it is
// now. Applying one would overwrite the thing the view exists to show.
test("a version view cannot be resynced over its snapshot", async () => {
  const { storage, posted, dispatched, fromHost } = loadShim({ cache: { score: "10" }, versionView: true });

  await fromHost(sync({ score: "99", extra: "x" }));

  assert.equal(storage.getItem("score"), "10", "the snapshot stands");
  assert.equal(storage.getItem("extra"), null);
  assert.deepEqual(dispatched, [], "and no storage event reports a change that did not happen");
  assert.deepEqual(posted.filter((m) => m.__avStateSynced), [], "nor is a sync acknowledged");
});

// A tool that saves quietly looks exactly like one that has, so the view does not
// drop a write in silence: the first one it refuses is reported to the host, which
// says so in its own chrome. The report is a notice, not a write — it must carry
// nothing about what was written, because the host has one use for it (revealing a
// fixed sentence) and the artifact's code is what chooses the key and the value.
test("a version view tells the host once that a write was refused, and nothing about it", () => {
  const { storage, posted, targets, flat } = loadShim({ cache: { score: "10" }, versionView: true });

  storage.setItem("a-distinctive-key", "a-distinctive-value");
  storage.setItem("score", "12");
  storage.removeItem("score");
  storage.clear();

  assert.deepEqual(posted.map(flat), [{ __avVersionUnsaved: true }],
    "one notice however many writes — a tool that autosaves must not post one per " +
    "tick — and not a field of it names the key, the value or the op");
  assert.deepEqual(targets, [API_ORIGIN], "pinned to the app origin like every message this frame sends");
});

// Each way of writing is a way of persisting, so each is a way of being told.
// removeItem and clear are the ones a refactor of "what counts as a write" drops.
for (const [name, write] of [
  ["setItem", (s) => s.setItem("k", "v")],
  ["removeItem", (s) => s.removeItem("score")],
  ["clear", (s) => s.clear()]
]) {
  test(`a refused ${name} is reported`, () => {
    const { storage, posted, flat } = loadShim({ cache: { score: "10" }, versionView: true });
    write(storage);
    assert.deepEqual(posted.map(flat), [{ __avVersionUnsaved: true }]);
  });
}

test("a version view that is only read says nothing", () => {
  const { storage, posted } = loadShim({ cache: { score: "10" }, versionView: true });

  storage.getItem("score");
  storage.key(0);
  void storage.length;

  assert.deepEqual(posted, [], "looking at a version is not an attempt to change it");
});

// Opened top-level — a version URL on its own — there is no host frame to tell,
// and the shim must not post into the void or throw at the artifact.
test("a version view with no host frame has nobody to tell", () => {
  const { storage, posted } = loadShim({ cache: { score: "10" }, versionView: true, topLevel: true });

  storage.setItem("score", "11");

  assert.equal(storage.getItem("score"), "11", "it still behaves like Storage in its own frame");
  assert.deepEqual(posted, []);
});

// The host sees one window whatever document the frame holds (Exh-3qkq).
test("every write names its document, and no other document shares the name", () => {
  const first = loadShim({ cache: {} });
  first.storage.setItem("a", "1");
  first.storage.removeItem("a");
  first.storage.clear();
  const names = first.posted.filter((m) => m.__avState).map((m) => m.document);
  assert.equal(names.length, 3);
  assert.match(names[0], /^[0-9a-z]{8,}$/);
  assert.deepEqual(new Set(names).size, 1);

  const second = loadShim({ cache: {} });
  second.storage.setItem("a", "1");
  assert.notEqual(second.posted.find((m) => m.__avState).document, names[0]);
});

test("a document tells the host its name when the host asks, and only then", async () => {
  const { storage, posted, fromHost } = loadShim({ cache: {} });
  storage.setItem("a", "1");
  const name = posted.find((m) => m.__avState).document;
  const check = { __avStateDocumentCheck: true, artifactId: ARTIFACT_ID, check: 7 };

  await fromHost(check, { origin: "https://elsewhere.test" });
  assert.equal(posted.filter((m) => m.__avStateDocument).length, 0);

  await fromHost(check);
  const answers = posted.filter((m) => m.__avStateDocument);
  assert.deepEqual(answers.map((m) => ({ ...m })),
    [{ __avStateDocument: true, artifactId: ARTIFACT_ID, check: 7, document: name }]);
});

test("a document says it has started before the artifact's own code runs", () => {
  const started = (posted) => posted.filter((m) => m.__avStateDocumentStarted).map((m) => ({ ...m }));
  assert.deepEqual(started(loadShim({ cache: {} }).posted), [{ __avStateDocumentStarted: true, artifactId: ARTIFACT_ID }]);
  assert.deepEqual(started(loadShim({ cache: {}, anonymous: true }).posted), [], "it saves nothing to hold");
});

// The notice is the version view's alone. A widget and an anonymous render also
// refuse writes, but for reasons the person looking at them has no decision to
// make about, and the ordinary render writes through.
test("only a version view sends the notice", () => {
  for (const opts of [{ widget: true }, { anonymous: true }, {}]) {
    const { storage, posted } = loadShim({ cache: { score: "10" }, ...opts });
    storage.setItem("score", "11");
    assert.deepEqual(posted.filter((m) => m.__avVersionUnsaved), [], JSON.stringify(opts));
  }
});

// The control for the two above: the ordinary render, same harness, same
// messages — so they are about VERSION_VIEW and not about this file's setup.
test("an ordinary render still writes through and still resyncs", async () => {
  const { storage, posted, fromHost, flat } = loadShim({ cache: { score: "10" } });

  storage.setItem("score", "11");
  assert.deepEqual(posted.filter((m) => m.__avState).map(flat),
    [{ __avState: true, artifactId: ARTIFACT_ID, version: 1, op: "set", key: "score", value: "11", expected: { value: "10" } }]);

  await fromHost(sync({ score: "99" }));
  assert.equal(storage.getItem("score"), "99");
});

test("a resync alone cannot silently rebase a form still editing old data", async () => {
  const { storage, posted, fromHost, flat } = loadShim({ cache: { count: "3" } });
  assert.equal(storage.getItem("count"), "3");
  await fromHost(sync({ count: "4" }));
  storage.setItem("count", "30");
  assert.deepEqual(flat(posted.at(-1).expected), { value: "3" });
  storage.removeItem("count");
  assert.deepEqual(flat(posted.at(-1).expected), { value: "30" });
  storage.setItem("count", "1");
  assert.deepEqual(flat(posted.at(-1).expected), { value: null });
  await fromHost(sync({ count: "7" }));
  assert.equal(storage.getItem("count"), "7");
  storage.setItem("count", "8");
  assert.deepEqual(flat(posted.at(-1).expected), { value: "7" });
});
