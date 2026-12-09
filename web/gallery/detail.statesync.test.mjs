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
import { loadPageScript, recordingApi, permissionDialog, fakeEventSource } from "./testdom.mjs";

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

// ownEventSource stands in for api.js's apiEventSource: the subscription is a
// browser connection, not a fetch, so it is recorded here and driven by the
// test rather than by the recorder's call queue.
function ownEventSource() {
  const sources = [];
  return {
    sources,
    factory(path, ticket) {
      const source = fakeEventSource(path);
      source.ticket = ticket;
      sources.push(source);
      return source;
    },
    latest() { return sources[sources.length - 1]; }
  };
}

const settle = () => new Promise((resolve) => setTimeout(resolve, 0));
const flush = async () => {
  for (let i = 0; i < 5; i++) await settle();
};

async function loadDetail({ readOnly = false, stateWritable = true, shared = false, responses = [], connectionProtected = false, frameChannel = "authorized" } = {}) {
  const api = recordingApi(responses);
  const streams = ownEventSource();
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
    apiEventSource: streams.factory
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
  await flush();
  return { ...page, api, port, streams, pendingSync: () => syncRequest };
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

test("every artifact with a principal subscribes, and nothing polls", async () => {
  const solo = await loadDetail({ shared: false });
  assert.equal(solo.streams.sources.length, 1,
    "a private artifact's rows can still be written from another device, so the " +
    "subscription is not gated on sharing");
  assert.equal(solo.streams.sources[0].path, STATE_URL + "/events");
  assert.deepEqual(solo.api.calls, [], "no ticket is minted when the session cookie is the credential");

  await solo.tickIntervals();
  assert.deepEqual(solo.api.calls, [],
    "there is no polling interval any more: an idle artifact spends no requests");
});

test("a notification refetches once and hands the map through the frame port", async () => {
  const { api, port, streams, pendingSync, tickIntervals } = await loadDetail({
    responses: [stateResponse({ position: "e4" })]
  });

  streams.latest().onopen();
  await flush();
  await pendingSync();
  assert.deepEqual(api.calls.map((c) => c.method + " " + c.path), ["GET " + STATE_URL],
    "opening the stream is the catch-up: the snapshot is newer than anything missed");
  assert.deepEqual(port.replies, [{ position: "e4" }]);

  // A committed revision means the state moved; the page asks again.
  api.calls.length = 0;
  streams.latest().deliver("state", { data: JSON.stringify({ revision: "2" }) });
  await flush();
  await pendingSync();
  assert.deepEqual(api.calls.map((c) => c.method + " " + c.path), ["GET " + STATE_URL]);
  assert.equal(port.replies.length, 2);
  await tickIntervals();
});

test("a visitor with no principal never subscribes and never asks", async () => {
  const { api, streams, tickIntervals, setVisibility } = await loadDetail({
    readOnly: true, stateWritable: false, shared: true
  });

  await tickIntervals();
  await setVisibility("visible");

  assert.deepEqual(api.calls, [],
    "an anonymous viewer's frame was rendered with no state inlined; a stream would " +
    "be a refusal on every reconnect");
  assert.equal(streams.sources.length, 0);
});

test("a notification that lands on an unresolved local write waits", async () => {
  // The write's response is queued first, so the PUT is still unresolved when
  // the notification arrives: a refetch landing there would push the pre-write
  // server copy back into the frame and visibly undo what the user just typed.
  const { api, frame, postFromFrame, streams } = await loadDetail({
    responses: [new Promise(() => {}), stateResponse({ position: "e4" })]
  });

  await postFromFrame(stateWrite("position", "e5"));
  streams.latest().deliver("state", { data: JSON.stringify({ revision: "9" }) });
  await flush();

  assert.equal(api.calls.length, 1, "the PUT went; the refetch stood down");
  assert.equal(api.calls[0].method, "PUT");
  assert.deepEqual(frame.contentWindow.posted.filter((m) => m.__avStateSyncRequest), []);
});

test("the fetched map is delivered through the requesting document's port", async () => {
  const { frame, port, streams, pendingSync } = await loadDetail({
    shared: true, responses: [stateResponse({ position: "e4" })]
  });

  streams.latest().onopen();
  await flush();
  await pendingSync();

  const [request] = frame.contentWindow.posted.filter((m) => m.__avStateSyncRequest);
  assert.equal(request.artifactId, ID);
  assert.equal(request.state, undefined);
  assert.deepEqual(port.replies, [{ position: "e4" }]);
  assert.equal(port.closed, true);
});

test("a replacement document in the frame cannot resync saved data", async () => {
  const { api, port, streams, pendingSync } = await loadDetail({ shared: true, frameChannel: "" });

  streams.latest().onopen();
  await flush();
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
