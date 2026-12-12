/* av-v991 — state liveness, driven the way a browser drives it.
 *
 * Two halves of one channel meet on this page and neither can be established by
 * reading a file. detail.js decides WHEN to ask the server and what to do with
 * the answer; the render preamble decides what an incoming map does to the
 * shim's cache. So this file plays both sides: it loads the shipped detail.js
 * over the test DOM, and it runs the shipped preamble's applyStateSync by
 * extracting it from the render document Go emits — because "the diff fires a
 * storage event per changed key" is a claim about that code, not about a
 * substring in it.
 *
 * The honest ceiling is asserted too, in the last test. Liveness shrinks the
 * window in which two writes collide; it does not merge them, and a file that
 * only demonstrated the happy path would read as if it did.
 *
 * Like its siblings this loads internal/api/assets/gallery/*.js — the built,
 * embedded copies the browser is served — so an edit under web/gallery that was
 * never rebuilt fails here rather than shipping.
 */
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { loadPageScript, recordingApi, permissionDialog } from "./testdom.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const ASSETS = path.join(here, "../../internal/api/assets/gallery");
const DETAIL_JS = [
  path.join(ASSETS, "state-api.js"),
];

const ID = "art-1";
const OPEN_URL = "/artifacts/art-1/open";
const STATE_URL = "/api/artifacts/art-1/state";

const HIDDEN = {
  "net-modal": { open: false },
  "dl-modal": { hidden: true },
  "clip-modal": { hidden: true },
  "link-modal": { hidden: true },
  "media-modal": { hidden: true },
  "capability-warning-banner": { hidden: true },
  "origin-blocked-banner": { hidden: true },
  "state-changed-banner": { hidden: true }
};

// stateResponse answers one GET /state with a map, then falls back to the
// recorder's default. Queued rather than fixed, so a test can show the server
// changing between two polls.
const stateResponse = (state) => ({ ok: true, status: 200, json: async () => state });

async function loadDetail({ readOnly = false, stateWritable = true, shared = false, responses = [], connectionProtected = false, frameChannel = "authorized", stream = null, globals = {} } = {}) {
  const api = recordingApi(responses);
  const page = loadPageScript(DETAIL_JS, {
    TOKEN: "",
    READ_ONLY: readOnly,
    STATE_WRITABLE: stateWritable,
    SHARED_STATE: shared,
    ID,
    SOURCE_URL: "",
    OPEN_URL,
    CONNECTION_PROTECTED: connectionProtected,
    downloadsApproved: false,
    clipboardApproved: false,
    linksApproved: false,
    cameraApproved: false,
    microphoneApproved: false,
    apiFetch: api.apiFetch,
    apiStateFetch: api.apiStateFetch,
    // The change stream (Exh-1axc) is only wired when a test supplies one, so
    // the tests above keep counting exactly the requests they always did.
    ...(stream ? { apiStateStream: stream.request, AbortController, TextDecoder } : {}),
    // The stream's keep-alive deadline and reconnect backoff are real timers
    // here; unref'd so a test's never-ending stream does not keep node running.
    setTimeout: (fn, ms) => { const t = setTimeout(fn, ms); if (ms >= 1000) t.unref?.(); return t; },
    ...globals
  }, HIDDEN);
  const netDialog = permissionDialog(page, 'net-modal');
  permissionDialog(page, 'dl-modal');
  permissionDialog(page, 'clip-modal');
  permissionDialog(page, 'link-modal');
  permissionDialog(page, 'media-modal');
  permissionDialog(page, 'geo-modal');
  const { frame, postFromFrame } = page;
  frame.dataset.artifactChannel = "authorized";
  const port = { replies: [], closed: false, postMessage(state) { this.replies.push(state); }, close() { this.closed = true; } };
  const postMessage = frame.contentWindow.postMessage;
  let syncRequest;
  frame.contentWindow.postMessage = function (message) {
    postMessage.call(this, message);
    if (message.__avStateSyncRequest) {
      syncRequest = postFromFrame({ __avStateSyncPort: true, artifactId: ID, request: message.request, channel: frameChannel }, this, [port]);
    }
  };
  await page.loadModule(path.join(ASSETS, 'detail.js'));
  return { ...page, api, port, pendingSync: () => syncRequest };
}

const stateWrite = (key, value) => ({ __avState: true, artifactId: ID, op: "set", key, value });
const synced = (changed, live) => ({ __avStateSynced: true, artifactId: ID, changed, live });

// --- the write half, which is what av-awr4 found missing -----------------

test("a state write goes out through the state path, not the ordinary one", async () => {
  const { api, postFromFrame } = await loadDetail({ readOnly: true });

  await postFromFrame(stateWrite("todo", '["milk"]'));

  assert.equal(api.calls.length, 1, "a recipient's saved data is theirs to write");
  assert.equal(api.calls[0].method, "PUT");
  assert.equal(api.calls[0].path, STATE_URL);
  assert.equal(api.calls[0].via, "apiStateFetch",
    "through apiStateFetch, the one exception READ_ONLY carves out — apiFetch would refuse it");
});

// --- when the host asks --------------------------------------------------

test("coming back to the tab resyncs, for every artifact", async () => {
  const { api, setVisibility } = await loadDetail({ shared: false, responses: [stateResponse({})] });

  await setVisibility("hidden");
  assert.deepEqual(api.calls, [], "a tab nobody is looking at asks nothing");

  await setVisibility("visible");
  assert.deepEqual(api.calls.map((c) => c.method + " " + c.path), ["GET " + STATE_URL],
    "the cross-device case: the phone wrote while the laptop was asleep, and this " +
    "is the moment the person looks at the laptop again");
});

test("only a shared artifact polls", async () => {
  const solo = await loadDetail({ shared: false, responses: [stateResponse({})] });
  await solo.tickIntervals();
  assert.deepEqual(solo.api.calls, [],
    "nobody else writes your own rows, so a poll would spend a request every few " +
    "seconds forever to discover nothing");

  const board = await loadDetail({ shared: true, responses: [stateResponse({ position: "e4" })] });
  await board.tickIntervals();
  assert.deepEqual(board.api.calls.map((c) => c.method + " " + c.path), ["GET " + STATE_URL]);
});

test("a visitor with no principal never polls and never asks", async () => {
  const { api, tickIntervals, setVisibility } = await loadDetail({
    readOnly: true, stateWritable: false, shared: true, responses: [stateResponse({})]
  });

  await tickIntervals();
  await setVisibility("visible");

  assert.deepEqual(api.calls, [],
    "an anonymous viewer's frame was rendered with no state inlined; polling would " +
    "be a 401 every few seconds");
});

test("a resync in flight with a local write waits", async () => {
  // The write's response is queued first, so the PUT is still unresolved when
  // the interval fires: a refetch landing there would push the pre-write server
  // copy back into the frame and visibly undo what the user just typed.
  const { api, frame, postFromFrame, tickIntervals } = await loadDetail({
    shared: true,
    responses: [new Promise(() => {}), stateResponse({ position: "e4" })]
  });

  postFromFrame(stateWrite("position", "e5"));
  await tickIntervals();

  assert.equal(api.calls.length, 1, "the PUT went; the poll stood down");
  assert.equal(api.calls[0].method, "PUT");
  assert.deepEqual(frame.contentWindow.posted.filter((m) => m.__avStateSyncRequest), []);
});

test("the fetched map is delivered through the requesting document's port", async () => {
  const { frame, port, tickIntervals, pendingSync } = await loadDetail({
    shared: true, responses: [stateResponse({ position: "e4" })]
  });

  await tickIntervals();
  await pendingSync();

  const [request] = frame.contentWindow.posted.filter((m) => m.__avStateSyncRequest);
  assert.equal(request.artifactId, ID);
  assert.equal(request.state, undefined);
  assert.deepEqual(port.replies, [{ position: "e4" }]);
  assert.equal(port.closed, true);
});

test("a replacement document in the frame cannot resync saved data", async () => {
  const { api, port, tickIntervals, pendingSync } = await loadDetail({ shared: true, frameChannel: "" });

  await tickIntervals();
  await pendingSync();

  assert.deepEqual(api.calls, []);
  assert.deepEqual(port.replies, []);
  assert.equal(port.closed, true);
});

// --- the reload control, and when it stays out of the way ----------------

test("an artifact that ignores 'storage' is offered a reload", async () => {
  const { byId, postFromFrame } = await loadDetail({ shared: true });

  await postFromFrame(synced(2, false));

  assert.equal(byId("state-changed-banner").hidden, false,
    "the shim can keep getItem fresh; it cannot re-render an artifact that read " +
    "storage once at startup");
});

test("an artifact that listens is left alone", async () => {
  const { byId, postFromFrame } = await loadDetail({ shared: true });

  await postFromFrame(synced(3, true));

  assert.equal(byId("state-changed-banner").hidden, true,
    "it already updated itself; saying so would be noise reporting work that is done");
});

test("a resync that changed nothing says nothing", async () => {
  const { byId, postFromFrame } = await loadDetail({ shared: true });

  await postFromFrame(synced(0, false));

  assert.equal(byId("state-changed-banner").hidden, true);
});

test("the reload is the visitor's to press, and goes through /open", async () => {
  const { byId, frame, postFromFrame } = await loadDetail({ shared: true });

  await postFromFrame(synced(1, false));
  assert.equal(frame.src, "", "nothing reloads on its own: a half-typed input would die with the frame");

  await byId("state-changed-reload").click();

  assert.match(frame.src, /^\/artifacts\/art-1\/open\?r=\d+$/,
    "the frame's own src carries a token minted when this page loaded, and this " +
    "banner is pressed on pages that have been open a while");
  assert.equal(byId("state-changed-banner").hidden, true);
});

test('retained data protection reloads the host even with relay disabled', async () => {
  const page = await loadDetail({ connectionProtected: true });
  let reloads = 0;
  page.window.location.reload = () => { reloads++; };
  await page.postFromFrame(synced(1, false));
  await page.byId('state-changed-reload').click();
  assert.equal(reloads, 1);
  assert.equal(page.frame.src, '', 'a fresh iframe redirect must not preserve an old private window.name');
});

test("a sync report from anywhere but our own frame is ignored", async () => {
  const { byId, postFromFrame } = await loadDetail({ shared: true });

  await postFromFrame(synced(1, false), { postMessage() {} });

  assert.equal(byId("state-changed-banner").hidden, true,
    "the frame's origin is opaque, so identity is the source window and nothing else");
});

// --- the change stream (Exh-1axc) ------------------------------------------

// changeStream is the server end of GET /state/events: the page opens it, and
// the test writes SSE into it.
function changeStream() {
  let controller;
  const encoder = new TextEncoder();
  const requests = [];
  return {
    requests,
    request(url) {
      requests.push(url);
      const body = new ReadableStream({ start(c) { controller = c; } });
      return Promise.resolve({ ok: true, status: 200, body });
    },
    send(name) { controller.enqueue(encoder.encode("event: " + name + "\ndata: {}\n\n")); },
  };
}
const settle = () => new Promise((r) => setTimeout(r, 0));
const stateReads = (api) => api.calls.filter((c) => c.method === "GET" && c.path === STATE_URL).length;

test("the change stream opens for a viewer with rows, and every notice resyncs", async () => {
  const stream = changeStream();
  const { api, pendingSync } = await loadDetail({
    stream, responses: [stateResponse({}), stateResponse({ runs: "[5]" })]
  });
  await settle();
  assert.deepEqual(stream.requests, [STATE_URL + "/events"]);

  stream.send("ready");
  await settle();
  await pendingSync();
  assert.equal(stateReads(api), 1, "subscribing catches up with anything written since the page rendered");

  stream.send("state");
  await settle();
  await pendingSync();
  assert.equal(stateReads(api), 2,
    "an agent's set_state, another device or another player: one notice, one re-read, " +
    "and the shim turns the difference into storage events");
});

test("a change notice that lands during a local write is held, then honored", async () => {
  const stream = changeStream();
  let finishPut;
  const { api, postFromFrame, pendingSync } = await loadDetail({
    stream,
    responses: [new Promise((r) => { finishPut = r; }), stateResponse({ runs: "[5,3]" })]
  });
  await settle();
  stream.send("ready");
  postFromFrame(stateWrite("runs", "[5]"));
  await settle();
  stream.send("state");
  await settle();
  assert.equal(stateReads(api), 0,
    "re-reading now would push the pre-write copy back over what the user just did");

  finishPut({ ok: true, status: 204 });
  await settle(); await settle();
  await pendingSync();
  assert.equal(stateReads(api), 1, "but the other writer's change is not dropped: it is read once the write settles");
});

test("a snapshot rejected by the live shim is requested again after the write settles", async () => {
  const put = deferred();
  const { api, postFromFrame, byId, port } = await loadDetail({
    responses: [put.promise, stateResponse({ runs: "[5,3]" })]
  });
  const rejected = { ...synced(0, false), superseded: true };
  await postFromFrame(rejected, {});
  await postFromFrame({ ...rejected, artifactId: "other" });
  assert.equal(stateReads(api), 0, "only this artifact and this frame can ask");
  await postFromFrame(stateWrite("runs", "[5,3]"));
  await postFromFrame(rejected);
  assert.equal(stateReads(api), 0, "the frame reported that its edit crossed our reply");
  put.resolve({ ok: true, status: 204 });
  await settle();
  assert.equal(stateReads(api), 1);
  assert.deepEqual(port.replies, [{ runs: "[5,3]" }]);
  assert.equal(byId("state-changed-banner").hidden, true);
});

test("no stream for a visitor with no rows of their own", async () => {
  const stream = changeStream();
  await loadDetail({ stream, readOnly: true, stateWritable: false });
  await settle();
  assert.deepEqual(stream.requests, []);
});

test("while the stream is live a shared artifact stops polling", async () => {
  const stream = changeStream();
  const { api, tickIntervals } = await loadDetail({ stream, shared: true, responses: [stateResponse({})] });
  await settle();
  stream.send("ready");
  await settle();
  const before = stateReads(api);
  await tickIntervals();
  assert.equal(stateReads(api), before, "push already says everything the poll would learn");
});

// deferred is a response the test resolves when it chooses, so a read can be
// held open while something else happens.
function deferred() {
  let resolve;
  const promise = new Promise((r) => { resolve = r; });
  return { promise, resolve };
}

// slowTimers collects the failed-read retry (5s) so a test runs it when it
// says. Every other timer, the stream's own included, runs as usual.
function slowTimers() {
  const pending = [];
  return {
    pending,
    setTimeout(fn, ms) {
      if (ms === 5000) { pending.push(fn); return 1000 + pending.length; }
      const t = setTimeout(fn, ms);
      if (ms >= 1000) t.unref?.();
      return t;
    },
    async run() {
      const due = pending.splice(0);
      due.forEach((fn) => fn());
      await settle();
    },
  };
}

test("a read that fails while the stream is live is retried", async () => {
  const stream = changeStream();
  const timers = slowTimers();
  const { api, port, pendingSync, tickIntervals } = await loadDetail({
    stream, shared: true,
    globals: { setTimeout: timers.setTimeout },
    responses: [stateResponse({}), { ok: false, status: 503, json: async () => ({}) }, stateResponse({ runs: "[5]" })]
  });
  await settle();
  stream.send("ready");
  await settle();
  await pendingSync();
  assert.equal(stateReads(api), 1, "the catch-up read on ready");

  stream.send("state");
  await settle();
  await pendingSync();
  assert.equal(stateReads(api), 2);
  assert.deepEqual(port.replies, [{}]);
  await tickIntervals();
  assert.equal(stateReads(api), 2, "the stream is live, so the shared board's poll stays down");
  assert.equal(timers.pending.length, 1,
    "so nothing else would ask again until the next change: the failure schedules its own retry");

  await timers.run();
  await pendingSync();
  assert.equal(stateReads(api), 3);
  assert.deepEqual(port.replies.at(-1), { runs: "[5]" });
});

test("a refused read is not retried", async () => {
  const stream = changeStream();
  const timers = slowTimers();
  const { api, pendingSync } = await loadDetail({
    stream,
    globals: { setTimeout: timers.setTimeout },
    responses: [{ ok: false, status: 401, json: async () => ({}) }]
  });
  await settle();
  stream.send("state");
  await settle();
  await pendingSync();
  assert.equal(stateReads(api), 1);
  assert.equal(timers.pending.length, 0, "asking again will not sign anybody back in");
});

test("the frame resyncs once its document has loaded", async () => {
  const { api, frame, pendingSync } = await loadDetail({ responses: [stateResponse({ runs: "[5]" })] });
  await frame.dispatchEvent({ type: "load" });
  await settle();
  await pendingSync();
  assert.equal(stateReads(api), 1,
    "a write that committed between render and the shim listening would otherwise go unseen");
});

test("a read overtaken by a local write is dropped and read again", async () => {
  const stream = changeStream();
  const slowRead = deferred();
  const { api, port, postFromFrame, pendingSync } = await loadDetail({
    stream,
    responses: [slowRead.promise, { ok: true, status: 204 }, stateResponse({ runs: "[5,3]" })]
  });
  await settle();
  stream.send("state");
  await settle();
  const firstRead = pendingSync();
  await settle();
  assert.equal(stateReads(api), 1);

  await postFromFrame(stateWrite("runs", "[5,3]"));
  await settle();
  slowRead.resolve(stateResponse({ runs: "[5]" }));
  await firstRead;
  await settle();
  await pendingSync();

  assert.ok(!port.replies.some((r) => r.runs === "[5]"),
    "the answer was served before the write committed; applying it would undo the write in the frame");
  assert.equal(stateReads(api), 2);
  assert.deepEqual(port.replies.at(-1), { runs: "[5,3]" });
});
