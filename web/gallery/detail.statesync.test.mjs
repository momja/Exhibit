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
import { loadPageScript, recordingApi, permissionDialog, mockPreview } from "./testdom.mjs";
import { msg } from "./messages.js";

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

// Only the page runs on this clock. Let stream and fetch promises settle on
// both sides of a tick so a test can control the order of notices and reads.
function pageClock() {
  const timers = new Map();
  let now = 0;
  return {
    now: () => now,
    setTimeout(fn, ms) {
      const id = Symbol();
      timers.set(id, { fn, due: now + ms });
      return id;
    },
    clearTimeout(id) { timers.delete(id); },
    async advance(ms) {
      await settle();
      now += ms;
      for (const [id, timer] of [...timers]) {
        if (timer.due <= now && timers.delete(id)) timer.fn();
      }
      await settle();
    }
  };
}

async function loadDetail({ readOnly = false, stateWritable = true, shared = false, responses = [], connectionProtected = false, frameChannel = "authorized", stream = null, globals = {}, slowCheck = false } = {}) {
  const api = recordingApi(responses);
  const clock = pageClock();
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
    ...(stream ? { apiStateStream: stream.request, TextDecoder } : {}),
    AbortController,
    setTimeout: clock.setTimeout,
    clearTimeout: clock.clearTimeout,
    performance: { now: clock.now },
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
  // The document the frame holds answers the host's check after each load
  // (Exh-3qkq); loadDocument puts a new one there. With slowCheck, the latest
  // check waits for answerCheck, as from a frame still starting.
  let shownDocument = "first";
  let pendingCheck = null;
  frame.contentWindow.postMessage = function (message) {
    postMessage.call(this, message);
    if (message.__avStateSyncRequest) {
      syncRequest = postFromFrame({ __avStateSyncPort: true, artifactId: ID, request: message.request, channel: frameChannel,
        document: shownDocument }, this, [port]);
    }
    if (message.__avStateDocumentCheck) {
      const answer = () => postFromFrame({ __avStateDocument: true, artifactId: ID, check: message.check, document: shownDocument }, this);
      if (slowCheck) pendingCheck = answer;
      else answer();
    }
  };
  // The banner's markup: its reload button, holding its label.
  page.byId("state-changed-banner").append(page.byId("state-changed-reload"));
  page.byId("state-changed-reload").append(page.byId("state-changed-reload-label"));
  await page.loadModule(path.join(ASSETS, 'detail.js'));
  await settle();
  // A document the frame navigated to itself, whose load event may not have
  // fired yet.
  const showDocument = (name) => { shownDocument = name; };
  const loadDocument = async (name) => {
    showDocument(name);
    await frame.dispatchEvent({ type: "load" });
    await settle();
  };
  // The shim's word that a document has started, before any load event.
  const startDocument = async (name) => {
    showDocument(name);
    await postFromFrame({ __avStateDocumentStarted: true, artifactId: ID });
    await settle();
  };
  const answerCheck = async () => {
    await pendingCheck?.();
    await settle();
  };
  return { ...page, api, port, advance: clock.advance, pendingSync: () => syncRequest, showDocument, loadDocument, startDocument, answerCheck };
}

// Every write names the document it came from (Exh-3qkq); a test that replaces
// the document names the next one.
const stateWrite = (key, value, document = "first") => ({ __avState: true, artifactId: ID, document, op: "set", key, value });
const synced = (changed, live) => ({ __avStateSynced: true, artifactId: ID, changed, live });

const formRequest = {
  __avAction: true, artifactId: ID, channel: 'authorized', version: 1, shared: false,
  name: 'log_run', arguments: { note: 'private draft' }, deadline: 35000
};

test("a form rendered under a different sharing mode must reload before discovery", async () => {
  const { postFromFrame, port, api } = await loadDetail({
    readOnly: true, shared: true, globals: { Date: { now: () => 0 } }
  });
  await postFromFrame(formRequest, undefined, [port]);
  assert.equal(api.calls.length, 0);
  assert.equal(port.replies[0].committed, false);
  assert.match(port.replies[0].error, /reload/i);
});

test('a form uses the refreshed preview policy for discovery and submission', async () => {
  const calls = [];
  const page = await loadDetail({ readOnly: true, globals: {
    Date: { now: () => 0 },
    apiFetch(path, options) {
      calls.push([path, options.method || 'GET', options.headers['X-Exhibit-Relay-Policy']]);
      return stateResponse({ status: 'ready', version: 'v8', revision: 1, operation_id: 'one' });
    },
    apiStateFetch(path, options) {
      calls.push([path, options.method, options.headers['X-Exhibit-Relay-Policy']]);
      return stateResponse({ committed: true });
    }
  } });
  const { preview } = mockPreview(page);
  await page.byId('state-changed-reload').click();
  await page.postFromFrame({ ...formRequest, version: preview.version_seq }, undefined, [page.port]);

  const path = '/api/artifacts/' + ID + '/actions';
  assert.deepEqual(calls, [[path, 'GET', preview.policy], [path, 'POST', preview.policy]]);
  assert.equal(page.port.replies[0].committed, true);
});

for (const event of ['load', 'exhibit:preview-replacing']) {
  test(event + ' immediately refuses pending action discovery', async () => {
    let finish, signal;
    const page = await loadDetail({ globals: {
      Date: { now: () => 0 },
      apiFetch(path, options) {
        signal = options.signal;
        return new Promise(resolve => { finish = resolve; });
      }
    } });
    // The state-sync handshake on load uses a separate port in the browser.
    page.frame.contentWindow.postMessage = () => {};
    const request = page.postFromFrame(formRequest, undefined, [page.port]);
    if (event === 'load') await page.frame.dispatchEvent({ type: 'load' });
    else await page.dispatchOnDocument(event);

    assert.ok(signal.aborted);
    assert.equal(page.port.replies[0].committed, false);
    assert.equal(page.port.replies[0].code, 'version_changed');
    // Even a response already queued when the request was aborted is stale.
    finish(stateResponse({ status: 'ready', version: 'v1', revision: 1, operation_id: 'one' }));
    await request;
    assert.deepEqual(page.api.calls, [], 'no POST from the old document');
    assert.equal(page.port.replies.length, 1);
    assert.ok(page.port.closed);
  });
}

test('preview replacement leaves a submitted action to report its actual result', async () => {
  let finish, signal;
  const page = await loadDetail({ globals: {
    Date: { now: () => 0 },
    apiFetch: () => stateResponse({ status: 'ready', version: 'v1', revision: 1, operation_id: 'one' }),
    apiStateFetch(path, options) {
      signal = options.signal;
      return new Promise(resolve => { finish = resolve; });
    }
  } });
  const request = page.postFromFrame(formRequest, undefined, [page.port]);
  await settle();
  await page.dispatchOnDocument('exhibit:preview-replacing');
  assert.equal(signal.aborted, false);
  assert.deepEqual(page.port.replies, []);
  finish(stateResponse({ committed: true }));
  await request;
  assert.deepEqual(page.port.replies, [{ committed: true }]);
});

for (const expiry of ['port cancellation', 'host timer', 'delayed timer']) {
  test('a late action discovery cannot start a write after ' + expiry, async () => {
    let now = 0, finish, signal;
    const { postFromFrame, advance, port, api } = await loadDetail({
      readOnly: true,
      globals: {
        Date: { now: () => now },
        apiFetch(path, opts) {
          assert.equal(path, '/api/artifacts/' + ID + '/actions');
          signal = opts.signal;
          // Resolve even after abort, as when the body has already arrived.
          return new Promise(resolve => { finish = resolve; });
        }
      }
    });
    const request = postFromFrame(formRequest, undefined, [port]);
    await settle();
    assert.ok(signal && !signal.aborted);
    if (expiry === 'port cancellation') {
      port.onmessage({ data: { cancel: true } });
    } else {
      now = formRequest.deadline;
      if (expiry === 'host timer') await advance(now);
    }
    if (expiry !== 'delayed timer') assert.equal(signal.aborted, true);
    finish(stateResponse({ status: 'ready', version: 'v1', revision: 1, operation_id: 'one' }));
    await request;
    assert.deepEqual(api.calls, [], 'no POST even if the delayed GET succeeds');
    assert.ok(port.closed);
  });
}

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

test("the reload is the visitor's to press and renews the preview", async () => {
  const page = await loadDetail({ shared: true });
  const { byId, frame, postFromFrame } = page;
  const { calls, preview } = mockPreview(page);

  await postFromFrame(synced(1, false));
  assert.equal(calls.length, 0, "a half-typed input would die with the frame");

  await byId("state-changed-reload").click();

  assert.equal(frame.src, preview.url);
  assert.equal(byId("state-changed-banner").hidden, true);
});

test('retained data protection retires the private window even with relay disabled', async () => {
  const page = await loadDetail({ connectionProtected: true });
  const { preview } = mockPreview(page, { path: '/p/private' });
  const oldWindow = page.frame.contentWindow;
  let reloads = 0;
  page.window.location.reload = () => { reloads++; };
  await page.postFromFrame(synced(1, false));
  await page.byId('state-changed-reload').click();
  assert.equal(reloads, 0);
  assert.equal(page.frame.src, preview.url);
  assert.notEqual(page.frame.contentWindow, oldWindow);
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

test("the first notice starts a fixed window, even when notices keep arriving", async () => {
  const stream = changeStream();
  const { api, advance, port } = await loadDetail({
    stream, responses: [stateResponse({}), stateResponse({ runs: "[5]" })]
  });
  await settle();
  assert.deepEqual(stream.requests, [STATE_URL + "/events"]);

  stream.send("ready");
  await advance(100);
  stream.send("state");
  await advance(49);
  assert.equal(stateReads(api), 0, "hold nearby notices for one read");
  stream.send("state");
  await advance(1);
  assert.equal(stateReads(api), 1, "more notices did not push back the initial catch-up");

  for (let i = 0; i < 5; i++) {
    stream.send("state");
    await advance(30);
  }
  assert.equal(stateReads(api), 2, "the next burst got exactly one more read");
  assert.deepEqual(port.replies, [{}, { runs: "[5]" }]);
});

test("changes during a slow read share one follow-up across triggers", async () => {
  const stream = changeStream();
  const body = deferred();
  const { api, advance, port, document } = await loadDetail({
    stream, responses: [{ ok: true, json: () => body.promise }, stateResponse({ latest: "yes" })]
  });
  stream.send("ready");
  await advance(150);
  for (let i = 0; i < 3; i++) {
    stream.send("state");
    await advance(150);
  }
  await document.dispatchEvent({ type: "exhibit:modify-preview-request", detail: { kind: "state" } });
  assert.equal(stateReads(api), 1, "a pending response body still owns the only read");
  body.resolve({ first: "yes" });
  await advance(5000);
  assert.equal(stateReads(api), 2);
  assert.deepEqual(port.replies.at(-1), { latest: "yes" });
});

test("a queued burst sleeps while hidden and catches up when shown", async () => {
  const stream = changeStream();
  const { api, advance, setVisibility } = await loadDetail({ stream });
  stream.send("state");
  await advance(100);
  await setVisibility("hidden");
  await advance(200);
  assert.equal(stateReads(api), 0);
  await setVisibility("visible");
  await advance(200);
  assert.equal(stateReads(api), 1);
});

test("a change notice that lands during a local write is held, then honored", async () => {
  const stream = changeStream();
  let finishPut;
  const { api, advance, postFromFrame, pendingSync } = await loadDetail({
    stream,
    responses: [new Promise((r) => { finishPut = r; }), stateResponse({ runs: "[5,3]" })]
  });
  await settle();
  stream.send("ready");
  postFromFrame(stateWrite("runs", "[5]"));
  await settle();
  stream.send("state");
  await advance(150);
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
  const { api, advance, tickIntervals } = await loadDetail({ stream, shared: true, responses: [stateResponse({})] });
  await settle();
  stream.send("ready");
  await advance(150);
  const before = stateReads(api);
  assert.equal(before, 1);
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

test("a read that fails while the stream is live is retried", async () => {
  const stream = changeStream();
  const { api, advance, port, tickIntervals } = await loadDetail({
    stream, shared: true,
    responses: [stateResponse({}), { ok: false, status: 503, json: async () => ({}) }, stateResponse({ runs: "[5]" })]
  });
  stream.send("ready");
  await advance(150);
  assert.equal(stateReads(api), 1, "the catch-up read on ready");

  stream.send("state");
  await advance(150);
  assert.equal(stateReads(api), 2);
  assert.deepEqual(port.replies, [{}]);
  await tickIntervals();
  assert.equal(stateReads(api), 2, "the stream is live, so the shared board's poll stays down");

  await advance(4999);
  assert.equal(stateReads(api), 2);
  await advance(1);
  assert.equal(stateReads(api), 3);
  assert.deepEqual(port.replies.at(-1), { runs: "[5]" });
});

test("a refused read is not retried", async () => {
  const stream = changeStream();
  const { api, advance } = await loadDetail({
    stream,
    responses: [{ ok: false, status: 401, json: async () => ({}) }]
  });
  await settle();
  stream.send("state");
  await advance(150);
  assert.equal(stateReads(api), 1);
  await advance(5000);
  assert.equal(stateReads(api), 1, "asking again will not sign anybody back in");
});

test("the frame resyncs once its document has loaded", async () => {
  const { api, frame, pendingSync } = await loadDetail({ responses: [stateResponse({ runs: "[5]" })] });
  await frame.dispatchEvent({ type: "load" });
  await settle();
  await pendingSync();
  assert.equal(stateReads(api), 1,
    "a write that committed between render and the shim listening would otherwise go unseen");
});

test("an unanswered handshake cannot block the next document", async () => {
  const { api, frame, setVisibility } = await loadDetail({});
  const reply = frame.contentWindow.postMessage;
  frame.contentWindow.postMessage = () => {};
  await setVisibility("visible");
  assert.equal(stateReads(api), 0);
  frame.contentWindow.postMessage = reply;
  await frame.dispatchEvent({ type: "load" });
  await settle();
  assert.equal(stateReads(api), 1);
});

test("continuous notices do not invalidate a slow handshake with the same document", async () => {
  const stream = changeStream();
  const { frame, postFromFrame, advance, api, port } = await loadDetail({ stream });
  const requests = [];
  frame.contentWindow.postMessage = ({ request }) => requests.push(request);
  stream.send("ready");
  await advance(150);
  stream.send("state");
  await advance(150);
  assert.equal(requests.length, 2);
  for (const request of requests) {
    await postFromFrame({ __avStateSyncPort: true, artifactId: ID, request, channel: "authorized", document: "first" },
      frame.contentWindow, [port]);
    assert.equal(stateReads(api), 1, "the first valid reply starts the read and consumes the request");
  }
});

test("navigation drops an old document's slow reply and catches up the new document", async () => {
  const slowRead = deferred();
  const { api, frame, setVisibility, port } = await loadDetail({
    responses: [slowRead.promise, stateResponse({ current: "yes" })]
  });
  await setVisibility("visible");
  await frame.dispatchEvent({ type: "load" });
  assert.equal(stateReads(api), 1);
  slowRead.resolve(stateResponse({ stale: "yes" }));
  await settle();
  assert.equal(stateReads(api), 2);
  assert.deepEqual(port.replies, [{ current: "yes" }]);
});

test("a stalled read times out and releases the next refresh", async () => {
  let calls = 0;
  let firstSignal;
  const { advance, port, setVisibility } = await loadDetail({
    globals: { apiFetch: async (_path, { signal }) => {
      if (++calls === 1) {
        firstSignal = signal;
        return new Promise((_resolve, reject) => signal.addEventListener("abort", () => reject(signal.reason)));
      }
      return stateResponse({ recovered: "yes" });
    } }
  });
  await setVisibility("visible");
  await advance(15000);
  assert.equal(firstSignal.aborted, true);
  assert.equal(calls, 1);
  await advance(5000);
  assert.equal(calls, 2, "the timeout follows the usual failed-read retry path");
  assert.deepEqual(port.replies, [{ recovered: "yes" }]);
});

test("a read overtaken by a local write is dropped and read again", async () => {
  const stream = changeStream();
  const slowRead = deferred();
  const { api, advance, port, postFromFrame, pendingSync } = await loadDetail({
    stream,
    responses: [slowRead.promise, { ok: true, status: 204 }, stateResponse({ runs: "[5,3]" })]
  });
  await settle();
  stream.send("state");
  await advance(150);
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

test("a delayed conflict holds the next edit and incoming sync until explicit reload", async () => {
  const pending = deferred();
  const { postFromFrame, api, byId, frame, setVisibility } = await loadDetail({ responses: [pending.promise] });
  await postFromFrame({ ...stateWrite("water", "4"), version: 3, expected: { value: "3" } });
  await postFromFrame({ ...stateWrite("water", "5"), version: 3, expected: { value: "4" } });
  assert.equal(api.calls.length, 1);
  const { write, ...sent } = JSON.parse(api.calls[0].body);
  assert.deepEqual(sent, { key: "water", value: "4", expected: { value: "3" } });
  assert.match(write, /^[0-9a-f]{32}$/, "named, so a resend is recognized");
  pending.resolve({ ok: false, status: 409 });
  await settle();
  await setVisibility("visible");
  assert.equal(api.calls.length, 1);
  assert.equal(frame.src, "");
  assert.equal(byId("state-changed-banner").hidden, false);
});

test("a conflicting write during a preview fetch preserves the frame until the visitor reloads", async () => {
  const page = await loadDetail({ responses: [{ ok: false, status: 409 }] });
  const { document, frame, window, postFromFrame, byId, api } = page;
  const { preview } = mockPreview(page);
  const original = frame.contentWindow;
  const pending = deferred();
  const fetch = window.apiFetch;
  window.apiFetch = async (...args) => {
    await pending.promise;
    return fetch(...args);
  };

  const refresh = { kind: "source" };
  await document.dispatchEvent({ type: "exhibit:modify-preview-request", detail: refresh });
  await postFromFrame({ ...stateWrite("water", "4"), version: 3, expected: { value: "3" } });
  await settle();
  pending.resolve();
  assert.equal(await refresh.response, "failed");
  assert.equal(frame.contentWindow, original);
  assert.equal(byId("state-changed-banner").hidden, false);

  await byId("state-changed-reload").click();
  assert.notEqual(frame.contentWindow, original);
  assert.equal(frame.src, preview.url);
  assert.equal(byId("state-changed-banner").hidden, true);
  await postFromFrame({ ...stateWrite("water", "7", "second"), version: 8, expected: { value: "6" } });
  assert.equal(api.calls.filter(call => call.method === "PUT").length, 2);
});

// A refusal that arrives before the frame has said which document it holds
// may be the frame's own; a refresh asks again, and replaces only once told.
for (const [name, shown, answers, expected, held] of [
  ["keeps the frame while the frame has not answered", "first", false, "failed", false],
  ["keeps the refused document on screen", "first", true, "failed", true],
  ["replaces a later document once the frame has answered", "second", true, "requested", false]
]) {
  test(`a refresh before a refusal is placed ${name}`, async () => {
    const page = await loadDetail({ slowCheck: true, responses: [{ ok: false, status: 409 }] });
    const { document, frame, window, postFromFrame, byId, answerCheck, loadDocument } = page;
    mockPreview(page);
    const original = frame.contentWindow;
    await postFromFrame({ ...stateWrite("water", "4"), version: 3, expected: { value: "3" } });
    await settle();
    if (shown !== "first") await loadDocument(shown);
    const pending = deferred();
    const fetch = window.apiFetch;
    window.apiFetch = async (...args) => {
      await pending.promise;
      return fetch(...args);
    };

    const refresh = { kind: "source" };
    await document.dispatchEvent({ type: "exhibit:modify-preview-request", detail: refresh });
    if (answers) await answerCheck();
    pending.resolve();
    assert.equal(await refresh.response, expected);
    assert.equal(frame.contentWindow === original, expected === "failed");
    assert.equal(byId("state-changed-banner").hidden, !held);
  });
}

// After a navigation inside the frame, the host still believes the document
// it last confirmed is on screen until the new one answers a check.
for (const when of ["before", "after"]) {
  test(`a refusal for a new document ${when} its load event holds a refresh until the frame says which it shows`, async () => {
    // The load's own resync reads first.
    const refused = { ok: false, status: 409 };
    const page = await loadDetail({ slowCheck: true, responses: when === "after" ? [stateResponse({}), refused] : [refused] });
    const { document, frame, postFromFrame, byId, answerCheck, showDocument } = page;
    await answerCheck();
    mockPreview(page);
    const original = frame.contentWindow;
    showDocument("second");
    if (when === "after") await frame.dispatchEvent({ type: "load" });
    await postFromFrame({ ...stateWrite("water", "4", "second"), version: 3, expected: { value: "3" } });
    await settle();

    const refresh = { kind: "source" };
    await document.dispatchEvent({ type: "exhibit:modify-preview-request", detail: refresh });
    assert.equal(await refresh.response, "failed");
    assert.equal(frame.contentWindow, original);
    await answerCheck();
    assert.equal(byId("state-changed-banner").hidden, false);
  });
}

// The banner's reload discards the held document's edits, not those of a
// document the frame navigated to while the preview was fetched.
for (const answered of [false, true]) {
  test(`reloading past one document's conflict keeps another's refused edits${answered ? " once the frame has named it" : ""}`, async () => {
    const refused = { ok: false, status: 409 };
    const page = await loadDetail({ slowCheck: true, responses: [refused, refused] });
    const { frame, window, postFromFrame, byId, answerCheck, showDocument } = page;
    await answerCheck();
    mockPreview(page);
    const original = frame.contentWindow;
    await postFromFrame({ ...stateWrite("water", "4"), version: 3, expected: { value: "3" } });
    await settle();
    assert.equal(byId("state-changed-banner").hidden, false);
    const pending = deferred();
    const fetch = window.apiFetch;
    window.apiFetch = async (...args) => {
      await pending.promise;
      return fetch(...args);
    };

    const reloading = byId("state-changed-reload").click();
    showDocument("second");
    await postFromFrame({ ...stateWrite("water", "9", "second"), version: 3, expected: { value: "3" } });
    await settle();
    if (answered) await answerCheck();
    pending.resolve();
    await reloading;
    await settle();
    assert.equal(frame.contentWindow, original);
    assert.equal(byId("state-changed-banner").hidden, false);
  });
}

// A load may have brought a document with unsaved input of its own, which
// the banner never offered to discard.
for (const [event, bring] of [["load", "loadDocument"], ["document starting", "startDocument"]]) for (const status of [409, 401]) {
  test(`a ${event} withdraws the reload offered for a ${status} until the frame says which document it shows`, async () => {
    const page = await loadDetail({ slowCheck: true, responses: [{ ok: false, status }] });
    let reloads = 0;
    page.window.location.reload = () => { reloads++; };
    const { frame, postFromFrame, byId, answerCheck, [bring]: bringDocument, advance } = page;
    const button = () => byId("state-changed-reload");
    await answerCheck();
    mockPreview(page);
    const original = frame.contentWindow;
    await postFromFrame(counted("4", "3"));
    await settle();
    const offered = button();
    assert.equal(offered.getAttribute("aria-disabled"), "false");

    await bringDocument("second");
    assert.equal(button().getAttribute("aria-disabled"), "true");
    await assistiveClick(offered);
    await assistiveClick(button());
    await settle();
    assert.equal(frame.contentWindow, original);
    assert.equal(reloads, 0);
    await answerCheck();
    assert.equal(byId("state-changed-banner").hidden, true, "the new document holds no refused edits");

    await bringDocument("first");
    await answerCheck();
    assert.equal(button().getAttribute("aria-disabled"), "false", "the refused document is offered again");
    await bringDocument("silent");
    await advance(15000);
    assert.equal(byId("state-changed-reload-label").textContent, msg("detail.state.reloadPage"), "a frame that never answers");
    await bringDocument("third");
    assert.equal(button().getAttribute("aria-disabled"), "true", "each load is asked afresh");
    await answerCheck();
    assert.equal(byId("state-changed-banner").hidden, true);
  });
}

test("a refusal the frame never places is held after a while, and the page reload offered", async () => {
  const page = await loadDetail({ slowCheck: true, responses: [{ ok: false, status: 409 }] });
  let reloads = 0;
  page.window.location.reload = () => { reloads++; };
  const { byId, postFromFrame, answerCheck, showDocument, advance } = page;
  await answerCheck();
  showDocument("second");
  await postFromFrame(counted("4", "3", "second"));
  await settle();
  assert.equal(byId("state-changed-banner").hidden, true, "the frame may still answer");
  await advance(15000);
  assert.equal(byId("state-changed-banner").hidden, false);
  assert.equal(byId("state-changed-reload-label").textContent, msg("detail.state.reloadPage"));
  await byId("state-changed-reload").click();
  assert.equal(reloads, 1);

  showDocument("third");
  await answerCheck();
  assert.equal(byId("state-changed-banner").hidden, true, "a late answer naming another document lifts it");
});

for (const by of ["load", "start"]) {
  test(`a refusal that arrives after an unanswered ${by} waits for the frame, then offers the page reload`, async () => {
    const answer = deferred();
    const page = await loadDetail({ slowCheck: true, responses: [answer.promise] });
    let reloads = 0;
    page.window.location.reload = () => { reloads++; };
    const { frame, byId, postFromFrame, answerCheck, startDocument, advance } = page;
    await answerCheck();
    await postFromFrame(counted("4", "3"));
    if (by === "load") await frame.dispatchEvent({ type: "load" });
    else await startDocument("second");
    answer.resolve({ ok: false, status: 409 });
    await settle();
    assert.equal(byId("state-changed-banner").hidden, true, "the refused document may be gone");

    await advance(15000);
    assert.equal(byId("state-changed-banner").hidden, false);
    assert.equal(byId("state-changed-reload-label").textContent, msg("detail.state.reloadPage"));
    await assistiveClick(byId("state-changed-reload"));
    assert.equal(reloads, 1);
  });
}

test("later refusals keep the first one's deadline for the frame to answer", async () => {
  const refused = { ok: false, status: 409 };
  const { byId, postFromFrame, answerCheck, showDocument, advance } = await loadDetail({ slowCheck: true, responses: [refused, refused] });
  await answerCheck();
  showDocument("second");
  await postFromFrame(counted("4", "3", "second"));
  await settle();
  await advance(14000);
  showDocument("third");
  await postFromFrame(counted("5", "3", "third"));
  await settle();
  assert.equal(byId("state-changed-banner").hidden, true);
  await advance(1000);
  assert.equal(byId("state-changed-banner").hidden, false);
});

// What the banner's button offers to discard changes as refusals arrive, and
// a new offer comes with a new button. The browser keeps a press begun on the
// old button with the old one, which then acts on nothing; and a press made
// before an offer does nothing, even when the browser delivers it after.

// The frame's first document refused and held, its banner offering to
// discard its edits; the frame then moves to "second", whose save is refused
// too. Answered, the host places that refusal, and the banner offers to
// discard the second document's edits instead.
async function heldConflict(responses = [{ ok: false, status: 409 }, { ok: false, status: 409 }]) {
  const page = await loadDetail({ slowCheck: true, responses });
  await page.answerCheck();
  const { calls } = mockPreview(page);
  const original = page.frame.contentWindow;
  await page.postFromFrame(counted("4", "3"));
  await settle();
  const refuseSecond = async (answered = true) => {
    page.showDocument("second");
    await page.postFromFrame(counted("9", "3", "second"));
    await settle();
    if (answered) await page.answerCheck();
  };
  const replaced = () => page.frame.contentWindow !== original;
  const button = () => page.byId("state-changed-reload");
  return { ...page, calls, button, refuseSecond, replaced };
}
const assistiveClick = (button, init = {}) => button.dispatchEvent({ type: "click", detail: 0, ...init });

// The button's keys, as the browser would deliver them to it; returns how
// many asked for the browser's own handling to be skipped.
async function press(button, type, key, init = {}) {
  let prevented = 0;
  await button.dispatchEvent({ type, key, repeat: false, preventDefault() { prevented++; }, ...init });
  return prevented;
}

// A finger put down on the button. Browsers tell fingers apart by identifier.
let fingers = 0;
async function touchStart(button, init = {}) {
  const finger = { identifier: ++fingers };
  await button.dispatchEvent({ type: "touchstart", changedTouches: [finger], ...init });
  return finger;
}

// Whether the button cancels the click of a finger lifting from it.
async function cancelsTouch(button, finger) {
  let prevented = false;
  await button.dispatchEvent({ type: "touchend", changedTouches: [finger], preventDefault() { prevented = true; } });
  return prevented;
}

// Whether the button cancels the click of a fresh tap on it.
async function cancelsTap(button) {
  return cancelsTouch(button, await touchStart(button));
}

for (const answers of [false, true]) {
  test(`a press begun before another document's refusal ${answers ? "is placed" : "awaits the frame"} stays with the button it began on`, async () => {
    const { button, calls, refuseSecond, replaced } = await heldConflict();
    const old = button();
    await refuseSecond(answers);
    assert.notEqual(button(), old, "a new offer comes with a new button");
    assert.equal(button().getAttribute("aria-disabled"), String(!answers), "nothing is offered while the frame may hold the refused edits");
    await old.dispatchEvent({ type: "click", detail: 1 });
    await assistiveClick(old);
    await press(old, "keydown", "Enter");
    await settle();
    assert.equal(calls.length, 0, "the old button acts on nothing");
    await assistiveClick(button());
    await settle();
    assert.equal(replaced(), answers, "a press on the new button discards the edits the banner now holds, once it holds them");
  });
}

// Firefox clicks a label a mouse press began on even after it has moved into
// another button.
test("the new button shares nothing a press on the old one could have begun on", async () => {
  const { button, refuseSecond } = await heldConflict();
  const old = button();
  const label = old.children[0];
  await refuseSecond();
  assert.equal(button().children.length, 1);
  assert.notEqual(button().children[0], label);
  assert.equal(label.parent, old);
});

test("a touch begun before the offer cancels its click", async () => {
  const { button, refuseSecond, advance } = await heldConflict();
  await advance(100);
  const old = button();
  const onOld = await touchStart(old);
  await refuseSecond();
  assert.equal(await cancelsTouch(old, onOld), true, "begun on a button since replaced");
  const late = await touchStart(button(), { timeStamp: 50 });
  assert.equal(await cancelsTouch(button(), late), true, "begun before the offer, though delivered after it");
  assert.equal(await cancelsTap(button()), false);
});

test("a press made before the offer does nothing, even when the browser delivers it after", async () => {
  const { button, refuseSecond, replaced, advance } = await heldConflict();
  await advance(100);
  await refuseSecond();
  const before = { timeStamp: 50 };
  await assistiveClick(button(), before);
  await press(button(), "keydown", "Enter", before);
  await press(button(), "keydown", " ", before);
  await press(button(), "keyup", " ");
  await settle();
  assert.equal(replaced(), false);
  await assistiveClick(button());
  await settle();
  assert.equal(replaced(), true);
});

// A mouse press made while the page was busy reaches the button that replaced
// the one it was made on, dated before that button's offer; its click comes
// after. A chorded press's other button does not make it new. What follows is
// a press of its own.
for (const [then, next] of [
  ["a fresh press acts", [{ type: "mousedown", button: 0 }, { type: "click", detail: 1 }]],
  ["a click with no press of its own acts", [{ type: "click", detail: 1 }]],
  ["an assistive click acts", [{ type: "mousedown", button: 0, timeStamp: 50 }, { type: "click", detail: 0 }]]
]) {
  test(`a mouse press made before the offer does nothing, even when the browser delivers it after; ${then}`, async () => {
    const { button, refuseSecond, replaced, advance } = await heldConflict();
    await advance(100);
    await refuseSecond();
    await button().dispatchEvent({ type: "mousedown", button: 0, timeStamp: 50 });
    await button().dispatchEvent({ type: "mousedown", button: 2 });
    await button().dispatchEvent({ type: "click", detail: 1 });
    await settle();
    assert.equal(replaced(), false);
    for (const event of next) await button().dispatchEvent(event);
    await settle();
    assert.equal(replaced(), true);
  });
}

// Each input keeps the time its own press began: another that comes and goes
// meanwhile, or a click turned away, does not make it new. Fingers are told
// apart by identifier, since each part of the button (its icon, its label)
// counts only the fingers on it as its own.
test("a touch begun before the offer cancels its click, though a mouse press or another finger comes meanwhile", async () => {
  const { button, refuseSecond, advance } = await heldConflict();
  await advance(100);
  await refuseSecond();
  const late = await touchStart(button(), { timeStamp: 50 });
  await button().dispatchEvent({ type: "mousedown", button: 0 });
  const fresh = await touchStart(button());
  assert.equal(await cancelsTouch(button(), fresh), true, "a later finger lifts while the late one is down");
  assert.equal(await cancelsTouch(button(), late), true);
  assert.equal(await cancelsTap(button()), false, "once it has lifted");
});

test("a touch begun before the offer and cancelled holds back no later tap", async () => {
  const { button, refuseSecond, advance } = await heldConflict();
  await advance(100);
  await refuseSecond();
  const late = await touchStart(button(), { timeStamp: 50 });
  await button().dispatchEvent({ type: "touchcancel", changedTouches: [late] });
  assert.equal(await cancelsTap(button()), false);
});

// Browsers give the two presses one click between them.
test("a mouse press begun before the offer does nothing, though a pen press begins meanwhile", async () => {
  const { button, refuseSecond, replaced, advance } = await heldConflict();
  await advance(100);
  await refuseSecond();
  await button().dispatchEvent({ type: "mousedown", button: 0, timeStamp: 50 });
  await button().dispatchEvent({ type: "mousedown", button: 0 });
  await button().dispatchEvent({ type: "click", detail: 1 });
  await settle();
  assert.equal(replaced(), false);
});

test("a mouse press begun before the offer does nothing, though a touch comes and goes meanwhile", async () => {
  const { button, refuseSecond, replaced, advance } = await heldConflict();
  await advance(100);
  await refuseSecond();
  await button().dispatchEvent({ type: "mousedown", button: 0, timeStamp: 50 });
  await button().dispatchEvent({ type: "touchcancel", changedTouches: [await touchStart(button())] });
  await button().dispatchEvent({ type: "click", detail: 1 });
  await settle();
  assert.equal(replaced(), false);
});

test("a mouse press begun before the offer does nothing, though a click turned away comes meanwhile", async () => {
  const { button, refuseSecond, replaced, advance } = await heldConflict();
  button().focus();
  await press(button(), "keydown", " ");
  await advance(100);
  await refuseSecond();
  await button().dispatchEvent({ type: "mousedown", button: 0, timeStamp: 50 });
  await assistiveClick(button());
  await press(button(), "keyup", " ");
  await button().dispatchEvent({ type: "click", detail: 1 });
  await settle();
  assert.equal(replaced(), false);
});

test("focus follows to the new button, its name and state already set", async () => {
  const { button, document, refuseSecond, advance } = await heldConflict();
  button().focus();
  const focused = [];
  document.addEventListener("focusin", ({ target }) => focused.push([target.getAttribute("aria-disabled"),
    target.children.find((child) => child.id === "state-changed-reload-label").textContent]));
  await refuseSecond(false);
  await advance(15000);
  assert.equal(document.activeElement, button());
  assert.deepEqual(focused, [["true", ""], ["false", msg("detail.state.reloadPage")]]);
});

// Focus cannot follow into a hidden banner, so the key's release goes
// elsewhere.
test("a Space press ends when the banner hides, and holds back no later click", async () => {
  const refused = { ok: false, status: 409 };
  const { button, byId, answerCheck, loadDocument, postFromFrame, replaced } = await heldConflict([refused, stateResponse({}), refused]);
  button().focus();
  await press(button(), "keydown", " ");
  await loadDocument("second");
  await answerCheck();
  assert.equal(byId("state-changed-banner").hidden, true);
  await postFromFrame(counted("9", "3", "second"));
  await settle();
  assert.equal(byId("state-changed-banner").hidden, false);
  await assistiveClick(button());
  await settle();
  assert.equal(replaced(), true);
});

test("a refusal while nothing is offered keeps the button, and focus where it is", async () => {
  const refused = { ok: false, status: 409 };
  const { button, document, refuseSecond, postFromFrame, showDocument } = await heldConflict([refused, refused, refused]);
  button().focus();
  await refuseSecond(false);
  const waiting = button();
  const focused = [];
  document.addEventListener("focusin", ({ target }) => focused.push(target));
  showDocument("third");
  await postFromFrame(counted("7", "3", "third"));
  await settle();
  assert.equal(button(), waiting);
  assert.deepEqual(focused, []);
});

// A refusal for a document the frame navigated to itself, which the frame
// never names, held once its 15 s are up.
async function timedOutRefusal({ postFromFrame, answerCheck, showDocument, advance }) {
  await answerCheck();
  showDocument("second");
  await postFromFrame(counted("4", "3", "second"));
  await settle();
  await advance(15000);
}

test("a Space press on the page reload is not honored once another refusal arrives, even one offering the same", async () => {
  const page = await loadDetail({ slowCheck: true, responses: [{ ok: false, status: 401 }, { ok: false, status: 409 }] });
  let reloads = 0;
  page.window.location.reload = () => { reloads++; };
  const { byId, postFromFrame, answerCheck, showDocument, advance } = page;
  const button = () => byId("state-changed-reload");
  await answerCheck();
  await postFromFrame(counted("4", "3"));
  await settle();
  await press(button(), "keydown", " ");
  showDocument("second");
  await postFromFrame(counted("9", "3", "second"));
  await settle();
  await advance(15000);
  assert.equal(byId("state-changed-reload-label").textContent, msg("detail.state.reloadPage"));
  await press(button(), "keyup", " ");
  assert.equal(reloads, 0);
  await press(button(), "keydown", " ");
  await press(button(), "keyup", " ");
  assert.equal(reloads, 1);
});

// A key held on the button repeats its keydown; only the first begins a press.
for (const unavailable of [false, true]) {
  test(`a held Space keeps the press it began ${unavailable ? "while nothing was offered" : "under another document's conflict"}`, async () => {
    const refused = { ok: false, status: 409 };
    const page = await loadDetail({ slowCheck: true, responses: [refused, refused] });
    let reloads = 0;
    page.window.location.reload = () => { reloads++; };
    const { frame, postFromFrame, byId, answerCheck, showDocument, advance } = page;
    const button = () => byId("state-changed-reload");
    await answerCheck();
    mockPreview(page);
    const original = frame.contentWindow;
    if (!unavailable) {
      await postFromFrame(counted("4", "3"));
      await settle();
      await press(button(), "keydown", " ");
    }
    showDocument("second");
    await postFromFrame(counted("9", "3", "second"));
    await settle();
    if (unavailable) {
      await press(button(), "keydown", " ");
      await advance(15000);
    } else await answerCheck();
    await press(button(), "keydown", " ", { repeat: true });
    await press(button(), "keyup", " ");
    await settle();
    assert.equal(frame.contentWindow, original);
    assert.equal(reloads, 0);
  });
}

for (const changed of [false, true]) {
  test(`a Space released after focus left the button and came back does nothing${changed ? ", nor after the offer changed" : ""}`, async () => {
    const { button, refuseSecond, replaced } = await heldConflict();
    assert.equal(await press(button(), "keydown", " "), 1, "the browser's own Space activation is skipped");
    await button().dispatchEvent({ type: "blur" });
    if (changed) await refuseSecond();
    assert.equal(await press(button(), "keydown", " ", { repeat: true }), 1);
    assert.equal(await press(button(), "keyup", " "), 1);
    await settle();
    assert.equal(replaced(), false);
  });
}

test("Enter acts on its keydown, and a held Enter does not act again", async () => {
  const page = await loadDetail({ responses: [{ ok: false, status: 401 }] });
  let reloads = 0;
  page.window.location.reload = () => { reloads++; };
  await page.postFromFrame(counted("4", "3"));
  await settle();
  const reload = page.byId("state-changed-reload");
  assert.equal(await press(reload, "keydown", "Enter", { repeat: true }), 1);
  assert.equal(reloads, 0);
  assert.equal(await press(reload, "keydown", "Enter"), 1, "the browser's own Enter click is skipped");
  assert.equal(reloads, 1);
});

// Replacing the focused button blurs it in Chromium, which must not end the
// Space press begun on it.
test("a click waits while a Space press begun under another offer is held", async () => {
  const { button, refuseSecond, replaced } = await heldConflict();
  button().focus();
  await press(button(), "keydown", " ");
  await refuseSecond();
  await assistiveClick(button());
  await settle();
  assert.equal(replaced(), false);
  await press(button(), "keyup", " ");
  await settle();
  assert.equal(replaced(), false, "the Space press began under the first document's offer");
  await assistiveClick(button());
  await settle();
  assert.equal(replaced(), true);
});

test("a Space press on a button that lost focus does not stop a later click", async () => {
  const { button, refuseSecond, replaced } = await heldConflict();
  await press(button(), "keydown", " ");
  await button().dispatchEvent({ type: "blur" });
  await refuseSecond();
  await assistiveClick(button());
  await settle();
  assert.equal(replaced(), true);
});

// Reload page, offered once a refusal's 15 s are up, with a save under way
// from another document: "first", still on the host's books, or "third", a
// further page the frame moved to.
for (const [name, status, writer, answers, outcome, reloadsAfter] of [
  ["reloads once the save is saved", 409, "third", false, { ok: true, status: 200 }, 1],
  ["is dropped when the save is refused", 409, "third", false, { ok: false, status: 409 }, 0],
  ["survives an answer naming the same refused document", 401, "first", true, { ok: true, status: 200 }, 1]
]) {
  test(`a page reload waiting for saves ${name}`, async () => {
    const pending = deferred();
    const page = await loadDetail({ slowCheck: true, responses: [{ ok: false, status }, pending.promise] });
    let reloads = 0;
    page.window.location.reload = () => { reloads++; };
    const { byId, postFromFrame, answerCheck, showDocument } = page;
    await timedOutRefusal(page);
    if (writer !== "first") showDocument(writer);
    await postFromFrame(counted("5", "3", writer === "first" ? undefined : writer));
    await settle();

    await byId("state-changed-reload").click();
    if (answers) await answerCheck();
    assert.equal(byId("state-changed-reload-label").textContent, msg("detail.state.reloadPage"));
    assert.equal(reloads, 0, "a save is under way");
    pending.resolve({ ...outcome, json: async () => ({}) });
    await settle();
    assert.equal(reloads, reloadsAfter);
  });
}

test("a refusal for a document the host has not seen asks the frame at once", async () => {
  const { byId, postFromFrame, showDocument } = await loadDetail({ responses: [{ ok: false, status: 409 }] });
  showDocument("second");
  await postFromFrame(counted("4", "3", "second"));
  await settle();
  assert.equal(byId("state-changed-banner").hidden, false, "the frame says it shows the refused document");
});

test("a late rejection from a retired frame cannot block edits in the new one", async () => {
  const pending = deferred();
  const { api, loadDocument, postFromFrame, byId } = await loadDetail({ responses: [pending.promise] });
  await postFromFrame(stateWrite("water", "4"));
  await loadDocument("second");
  await postFromFrame(stateWrite("water", "6", "second"));
  pending.resolve({ ok: false, status: 409 });
  await settle();
  assert.equal(byId("state-changed-banner").hidden, true);
  assert.equal(api.calls.filter(call => call.method === "PUT").length, 2);
});

// Exh-3qkq. Only the server's refusal means the data changed under the frame.
// A phone drops requests as the app is put away and reopened, and a deploy
// answers 502 for a moment; neither says anything about the saved data.
const dropped = () => ({ then(_resolve, reject) { reject(new TypeError("Load failed")); } });
const never = () => new Promise(() => {});
const puts = (api) => api.calls.filter(call => call.method === "PUT");
const counted = (value, expected, document) => ({ ...stateWrite("water", value, document), version: 3, expected: { value: expected } });
const STILL_SAVING = "Still saving your edits…";

for (const [name, failure] of [
  ["a dropped connection", dropped],
  ["a server error", () => ({ ok: false, status: 502 })],
  ["a request to slow down", () => ({ ok: false, status: 429 })]
]) {
  test(`${name} sends the same write again instead of holding it as a conflict`, async () => {
    const { api, advance, byId, postFromFrame } = await loadDetail({ responses: [failure()] });
    await postFromFrame(counted("4", "3"));
    await settle();
    assert.equal(puts(api).length, 1);
    assert.equal(byId("state-changed-banner").hidden, true);

    await advance(1000);
    assert.equal(puts(api).length, 2);
    assert.equal(puts(api)[1].body, puts(api)[0].body, "the repeat names the same predecessor and the same edit");
    assert.match(JSON.parse(puts(api)[0].body).write, /^[0-9a-f]{32}$/);

    await postFromFrame(counted("5", "4"));
    await settle();
    assert.equal(puts(api).length, 3, "later edits keep saving");
    assert.notEqual(JSON.parse(puts(api)[2].body).write, JSON.parse(puts(api)[0].body).write, "each edit has its own name");
    assert.equal(byId("state-changed-banner").hidden, true);
  });
}

test("edits made while a write is being retried wait behind it", async () => {
  const { api, advance, postFromFrame } = await loadDetail({ responses: [dropped()] });
  await postFromFrame(counted("4", "3"));
  await postFromFrame(counted("5", "4"));
  await settle();
  assert.equal(puts(api).length, 1, "the second edit assumes the first saved");

  await advance(1000);
  assert.deepEqual(puts(api).map(call => JSON.parse(call.body).value), ["4", "4", "5"]);
});

test("an attempt with no answer gives way to the next one", async () => {
  const { api, advance, postFromFrame } = await loadDetail({ responses: [never()] });
  await postFromFrame(counted("4", "3"));
  await postFromFrame(counted("5", "4"));
  await settle();
  assert.equal(puts(api).length, 1);

  await advance(15000);
  assert.ok(puts(api)[0].signal.aborted, "the unanswered request is let go");
  await advance(1000);
  assert.deepEqual(puts(api).map(call => JSON.parse(call.body).value), ["4", "4", "5"]);
});

test("a write that has not saved after a few seconds says so, in its own line, until it saves", async () => {
  const { api, advance, byId, postFromFrame } = await loadDetail({ responses: [dropped(), dropped(), dropped()] });
  const saving = byId("state-save-status");
  byId("al-status").textContent = "Approval couldn’t be saved.";
  await postFromFrame(counted("4", "3"));
  await advance(1000);
  assert.equal(saving.textContent, "", "a lost request usually saves on the next try, unseen");

  await advance(2000);
  assert.equal(saving.textContent, STILL_SAVING);
  assert.equal(byId("state-changed-banner").hidden, true);

  await advance(4000);
  assert.equal(puts(api).length, 4);
  assert.equal(saving.textContent, "");
  assert.equal(byId("al-status").textContent, "Approval couldn’t be saved.", "the page's other status is left alone");
});

test("a slow first attempt says so too", async () => {
  const answer = deferred();
  const { advance, byId, postFromFrame } = await loadDetail({ responses: [answer.promise] });
  await postFromFrame(counted("4", "3"));
  await advance(3000);
  assert.equal(byId("state-save-status").textContent, STILL_SAVING);

  answer.resolve({ ok: true, status: 204 });
  await settle();
  assert.equal(byId("state-save-status").textContent, "");
});

// The frame's own load event comes after the writes an artifact makes while it
// starts, and must not drop them, reorder them, or let a resync overtake them.
test("writes made while the frame loads keep their order through its load event", async () => {
  const first = deferred();
  const { api, frame, byId, postFromFrame } = await loadDetail({ responses: [first.promise] });
  const reads = () => api.calls.filter(call => call.method === "GET" && call.path === STATE_URL).length;
  await postFromFrame(counted("4", "3"));
  await postFromFrame(counted("5", "4"));
  await frame.dispatchEvent({ type: "load" });
  await postFromFrame(counted("6", "5"));
  await settle();
  assert.equal(puts(api).length, 1, "the rest wait for the first");
  assert.equal(reads(), 0, "no resync overtakes a write on its way");

  first.resolve({ ok: true, status: 204 });
  await settle();
  assert.deepEqual(puts(api).map(call => JSON.parse(call.body).value), ["4", "5", "6"]);
  assert.equal(reads(), 1, "the resync the load asked for runs once they have saved");
  assert.equal(byId("state-changed-banner").hidden, true);
});

test("a replaced frame's last edit is still saved, before the new frame's", async () => {
  const { api, advance, loadDocument, byId, postFromFrame } = await loadDetail({ responses: [dropped()] });
  await postFromFrame(counted("4", "3"));
  await settle();
  await loadDocument("second");
  await postFromFrame(counted("9", "4", "second"));
  await settle();
  assert.equal(puts(api).length, 1);

  await advance(1000);
  assert.deepEqual(puts(api).map(call => JSON.parse(call.body).value), ["4", "4", "9"]);
  assert.equal(byId("state-changed-banner").hidden, true);
});

test("a replaced frame's refusal drops its own later edits but not the new frame's", async () => {
  const first = deferred();
  const { api, loadDocument, byId, postFromFrame } = await loadDetail({ responses: [first.promise] });
  await postFromFrame(counted("4", "3"));
  await postFromFrame(counted("5", "4"));
  await loadDocument("second");
  await postFromFrame(counted("9", "3", "second"));
  first.resolve({ ok: false, status: 409 });
  await settle();
  assert.deepEqual(puts(api).map(call => JSON.parse(call.body).value), ["4", "9"],
    "the old document's second edit assumed its first saved");
  assert.equal(byId("state-changed-banner").hidden, true, "the hold belongs to the document on screen");
});

// The load event of the document that was refused is not a new document.
for (const [when, refuseFirst] of [["after", false], ["before", true]]) {
  test(`a refusal that arrives ${when} the frame's own load event still holds its edits`, async () => {
    const first = deferred();
    const { api, byId, postFromFrame, loadDocument } = await loadDetail({ responses: [first.promise] });
    const reads = () => api.calls.filter(call => call.method === "GET" && call.path === STATE_URL).length;
    await postFromFrame(counted("4", "3"));
    if (refuseFirst) {
      first.resolve({ ok: false, status: 409 });
      await settle();
    }
    await loadDocument("first");
    if (!refuseFirst) {
      first.resolve({ ok: false, status: 409 });
      await settle();
    }
    assert.equal(byId("state-changed-banner").hidden, false);
    await postFromFrame(counted("5", "4"));
    await settle();
    assert.equal(puts(api).length, 1, "the next edit assumed the refused one saved");
    assert.equal(reads(), 0, "no resync replaces the edits on screen");

    await loadDocument("second");
    assert.equal(byId("state-changed-banner").hidden, true, "a new document has the latest data");
    assert.equal(reads(), 1, "and is brought up to date");
    await postFromFrame(counted("8", "7", "second"));
    await settle();
    assert.equal(puts(api).length, 2);
  });
}

// A document is the artifact's own code, so what it says about itself does
// not move the hold; only the host's check after a load does.
test("a held document cannot lift its own hold by naming another", async () => {
  const { api, byId, postFromFrame } = await loadDetail({ responses: [{ ok: false, status: 409 }] });
  await postFromFrame(counted("4", "3"));
  await settle();
  await postFromFrame(counted("5", "4", "invented"));
  await postFromFrame({ __avState: true, artifactId: ID, document: "other", op: "bogus" });
  await postFromFrame({ __avStateDocument: true, artifactId: ID, check: 1, document: "unasked" });
  await settle();
  assert.equal(byId("state-changed-banner").hidden, false);
});

// Until the frame answers the check, the host does not know the refused
// document is the one on screen; the document's own sync reply says so.
test("a refused document is not resynced before its check is answered", async () => {
  const { api, frame, byId, port, postFromFrame, answerCheck } = await loadDetail({
    slowCheck: true, responses: [{ ok: false, status: 409 }]
  });
  await postFromFrame(counted("4", "3"));
  await settle();
  assert.equal(byId("state-changed-banner").hidden, true, "not yet known to be on screen");
  await frame.dispatchEvent({ type: "load" });
  await settle();
  assert.equal(stateReads(api), 0, "the edits on screen are not replaced");
  assert.deepEqual(port.replies, []);

  await answerCheck();
  assert.equal(byId("state-changed-banner").hidden, false);
});

// After a rollback, an open page whose frame reloads gets the older shim.
test("a write that names no document is not sent, and the page reload is offered", async () => {
  for (const document of [undefined, "", { name: "x" }, "x".repeat(65)]) {
    const page = await loadDetail();
    let reloads = 0;
    page.window.location.reload = () => { reloads++; };
    const { api, byId, postFromFrame, loadDocument } = page;
    await postFromFrame({ ...counted("4", "3"), document });
    await settle();
    assert.equal(puts(api).length, 0);
    assert.equal(byId("state-changed-banner").hidden, false, "the edit is not lost without a word");
    assert.equal(byId("state-changed-reload-label").textContent, msg("detail.state.reloadPage"));
    await assistiveClick(byId("state-changed-reload"));
    assert.equal(reloads, 1);
    await loadDocument("second");
    assert.equal(byId("state-changed-banner").hidden, true, "a document that names itself saves again");
  }
});

for (const held of [true, false]) for (const answers of [true, false]) {
  test(`a press on the ${held ? "conflict" : "data changed"} banner never discards a document that starts while the preview is fetched${answers ? "" : ", even one yet to say its name"}`, async () => {
    const page = await loadDetail({ slowCheck: true, responses: held ? [{ ok: false, status: 409 }] : [] });
    const { frame, window, postFromFrame, byId, answerCheck, startDocument } = page;
    await answerCheck();
    mockPreview(page);
    const original = frame.contentWindow;
    await postFromFrame(held ? counted("4", "3") : synced(1, false));
    await settle();
    assert.equal(byId("state-changed-banner").hidden, false);
    const pending = deferred();
    const fetch = window.apiFetch;
    window.apiFetch = async (...args) => {
      await pending.promise;
      return fetch(...args);
    };
    const reloading = assistiveClick(byId("state-changed-reload"));
    await startDocument("second");
    if (answers) await answerCheck();
    pending.resolve();
    await reloading;
    await settle();
    assert.equal(frame.contentWindow, original);
  });
}

test("a hold for a session that ended reloads the page, since the frame cannot", async () => {
  const page = await loadDetail({ responses: [{ ok: false, status: 401 }] });
  let reloads = 0;
  page.window.location.reload = () => { reloads++; };
  const { frame } = page;
  const src = frame.src;
  await page.postFromFrame(counted("4", "3"));
  await settle();
  assert.equal(page.byId("state-changed-banner").hidden, false);
  assert.equal(page.byId("state-changed-reload-label").textContent, msg("detail.state.reloadPage"));
  await page.byId("state-changed-reload").click();
  assert.equal(reloads, 1);
  assert.equal(frame.src, src);

  await page.document.dispatchEvent({ type: "exhibit:preview-replacing" });
  assert.equal(page.byId("state-changed-reload-label").textContent, "", "a later hold's button reloads the artifact again");
});

test("a reload replaces the held document, and its late refusals hold nothing", async () => {
  const page = await loadDetail({ responses: [{ ok: false, status: 409 }] });
  const { document, byId, postFromFrame, api } = page;
  await postFromFrame(counted("4", "3"));
  await settle();
  assert.equal(byId("state-changed-banner").hidden, false);
  await document.dispatchEvent({ type: "exhibit:preview-replacing" });
  assert.equal(byId("state-changed-banner").hidden, true);
  await postFromFrame(counted("5", "4"));
  await settle();
  assert.equal(puts(api).length, 1, "the refused document's edits are still dropped");
});

// Asleep, a phone's monotonic clock may stand still while its wall clock moves
// on; a wall clock can be set back while the monotonic one moves on.
for (const [name, asleep, setBack] of [["while asleep", true, false], ["with the clock set back", false, true]]) {
  test(`an edit not saved within a day ${name} is held, since the server may no longer know it`, async () => {
    let wall = Date.UTC(2026, 0, 1), monotonic = 0;
    class Clock extends Date { static now() { return wall; } }
    const { api, advance, byId, postFromFrame } = await loadDetail({
      responses: [dropped(), dropped()],
      globals: { Date: Clock, performance: { now: () => monotonic } }
    });
    await postFromFrame(counted("4", "3"));
    await advance(1000);
    assert.equal(puts(api).length, 2, "an ordinary retry");
    const day = 24 * 60 * 60 * 1000;
    if (asleep) wall += day;
    if (setBack) { wall -= 60 * 60 * 1000; monotonic += day; }
    await advance(2000);
    assert.equal(puts(api).length, 2, "it is not sent again");
    assert.equal(byId("state-changed-banner").hidden, false);
  });
}

test("an edit that names no predecessor is sent once, never repeated", async () => {
  const { api, advance, byId, postFromFrame } = await loadDetail({ responses: [{ ok: false, status: 502 }] });
  await postFromFrame({ __avState: true, artifactId: ID, document: "first", op: "clear" });
  await advance(16000);
  assert.equal(api.calls.filter(call => call.method === "DELETE").length, 1);
  assert.equal(byId("state-changed-banner").hidden, false);
});

test("writes queued behind a slow one say so, counted from when they were made", async () => {
  const first = deferred();
  const second = deferred();
  const { advance, byId, postFromFrame } = await loadDetail({ responses: [first.promise, second.promise] });
  const saving = byId("state-save-status");
  await postFromFrame(counted("4", "3"));
  await postFromFrame(counted("5", "4"));
  await advance(5000);
  assert.equal(saving.textContent, STILL_SAVING);

  first.resolve({ ok: true, status: 204 });
  await settle();
  assert.equal(saving.textContent, STILL_SAVING, "the second edit has waited five seconds too");
  second.resolve({ ok: true, status: 204 });
  await settle();
  assert.equal(saving.textContent, "");
});

for (const status of [401, 403, 409]) {
  test(`a ${status} refusal still holds the edits until reload`, async () => {
    const { api, byId, postFromFrame } = await loadDetail({ responses: [{ ok: false, status }] });
    await postFromFrame(counted("4", "3"));
    await settle();
    await postFromFrame(counted("5", "4"));
    await settle();
    assert.equal(puts(api).length, 1);
    assert.equal(byId("state-changed-banner").hidden, false);
  });
}
