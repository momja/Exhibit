/* The hosted side of the portable artifact bridge (mct-ioe4).
 *
 * Every message here crosses the app/render boundary in a real browser, so the
 * test plays the frame: it answers `hello` with the channel its render inlined,
 * completes the MessagePort handshake the host offers, posts `commit` and the
 * error reports the runtime sends, and reads what the host sends back over the
 * established port. The point is not the wire format for its own sake — it is
 * the properties the format doc names and that a user would notice:
 *
 *   - a legacy frame that never says hello sees exactly what it saw before;
 *   - a document that cannot prove it is the one this page rendered receives no
 *     saved state, and a port outlives neither a navigation nor a revoke;
 *   - a committed operation is durable before it is sent, so a reload cannot
 *     lose it and a re-send after a lost response does not apply twice;
 *   - a conflict hands the pending work back to the frame (or to the person)
 *     instead of dropping it or silently overwriting the newer state.
 *
 * The state queue is the real module over an in-memory storage, so "durable"
 * means "readable by a second host instance", not "setItem was called".
 */
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { loadPageScript } from "./testdom.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const ASSETS = path.join(here, "../../internal/api/assets/gallery");

const ID = "art-1";
const CHANNEL = "viewer-channel-art-1";
const POLICY = "render-policy";
const STATE_PATH = "/api/artifacts/art-1/portable-state";
const COMMIT_PATH = "/api/artifacts/art-1/portable-state/commit";
const STATE_KEY = "exhibit:run-tracker";

const settle = () => new Promise((resolve) => setTimeout(resolve, 0));
const flush = async () => {
  for (let i = 0; i < 4; i++) await settle();
};

// plain keeps assertions in this realm. The page runs in the test's vm context,
// so an object it posted is not this realm's Object and deepEqual compares
// prototypes; JSON is the wire format anyway, so compare that.
const plain = (value) => JSON.parse(JSON.stringify(value));

const response = (body, status = 200) => ({
  ok: status >= 200 && status < 300,
  status,
  json: async () => body
});

const snapshot = (revision, document, sourceRevision = "src-1") => response({
  revision,
  source_revision: sourceRevision,
  protocol: 2,
  state: { [STATE_KEY]: JSON.stringify(document) }
});

const committed = (revision, replayed = false) => response({ revision, replayed });

function memoryStorage() {
  const map = new Map();
  return {
    map,
    getItem(key) { return map.has(key) ? map.get(key) : null; },
    setItem(key, value) { map.set(key, value); }
  };
}

// frameHarness is the document in the frame. `hello` is the only message it
// sends over the window; everything after the host's `port` offer travels the
// port, exactly as the runtime does it.
function frameHarness(page) {
  const inbox = [];
  let port = null;
  let currentEpoch = null;

  // offers pairs each window message with the ports transferred with it.
  function offers() {
    const { posted, transfers } = page.frame.contentWindow;
    const pairs = [];
    for (let i = 0; i < posted.length; i++) {
      if (posted[i].type === "port") pairs.push({ message: posted[i], port: transfers[i]?.[0] || null });
    }
    return pairs;
  }

  const harness = {
    inbox,
    offers,
    lastOffer() { return offers().at(-1) || null; },
    async hello(extra = {}) {
      await page.postFromFrame(hello(extra));
      await flush();
    },
    // accept is the runtime's port listener: take the offered port, answer
    // `ready` with the channel the bootstrap was rendered with, and collect
    // everything the host sends afterwards.
    async accept({ readyChannel = CHANNEL, stateKey = STATE_KEY, epoch } = {}) {
      const offer = harness.lastOffer();
      if (!offer || !offer.port) return null;
      port = offer.port;
      currentEpoch = epoch === undefined ? offer.message.epoch : epoch;
      port.onmessage = (event) => inbox.push(event.data);
      port.postMessage({
        __exhibitPortable: true,
        artifactId: ID,
        type: "ready",
        epoch: currentEpoch,
        channel: readyChannel,
        stateKey,
        format: 1
      });
      await flush();
      return offer;
    },
    async post(data) {
      assert.ok(port, "the frame has no established port");
      // postHost stamps every message with the handshake it belongs to; the
      // host drops one whose epoch is not the port's.
      port.postMessage({ ...data, epoch: currentEpoch });
      await flush();
    },
    posts(type) {
      return type ? inbox.filter((message) => message.type === type) : inbox.slice();
    },
    // reconnects are the host's only message after hello that carries neither
    // state nor a channel: a request for whoever is in the frame to announce
    // itself, sent when a load retired the previous port.
    reconnects() {
      return page.frame.contentWindow.posted.filter((message) => message.type === "reconnect");
    },
    port() { return port; },
    // load is the frame navigating: the WindowProxy stays, the document does
    // not. The host must retire the port rather than keep talking to it.
    async load() {
      await page.frame.dispatchEvent({ type: "load" });
      await flush();
    }
  };
  return harness;
}

// host builds one hosted page over the shipped modules. responses is the script
// of server answers, keyed by the path being asked, so a test states the
// conversation rather than queuing anonymous blobs. An entry marked
// `deferred: true` leaves the request on the wire until the test resolves it —
// that is how a navigation races a snapshot read.
async function host(t, {
  responses = [],
  storage = memoryStorage(),
  viewer = "7",
  retryBaseMs = 60_000,
  policy = POLICY,
  channel = CHANNEL
} = {}) {
  const page = loadPageScript([], { ID, STATE_WRITABLE: true, VIEWER: viewer, TOKEN: "" });
  page.frame.dataset.artifactChannel = channel;
  const { connectPortableHost } = await page.loadModule(path.join(ASSETS, "portable-host.js"));
  const { createStateQueue } = await page.loadModule(path.join(ASSETS, "state-queue.js"));

  const calls = [];
  const deferred = [];
  const scripts = responses.map((entry) => ({ ...entry }));
  const fetchImpl = (requestPath, init = {}) => {
    calls.push({
      path: requestPath,
      method: init.method || "GET",
      body: init.body ? JSON.parse(init.body) : null,
      headers: init.headers || {}
    });
    const at = scripts.findIndex((entry) => entry.path === requestPath);
    if (at < 0) {
      // A path nobody scripted is a request the test did not expect; answer as
      // the server would for a route that is not there.
      return Promise.resolve(response({ code: "unexpected", error: requestPath }, 404));
    }
    const [entry] = scripts.splice(at, 1);
    if (entry.deferred) {
      return new Promise((resolve) => deferred.push({ path: requestPath, resolve }));
    }
    if (entry.unreachable) return Promise.reject(new TypeError("Failed to fetch"));
    return Promise.resolve(entry.response);
  };

  const reports = [];
  const queue = createStateQueue({ artifactId: ID, viewer, storage });
  const instance = connectPortableHost({
    artifactId: ID,
    viewer,
    frame: () => page.frame,
    fetchImpl,
    queue,
    policy,
    retryBaseMs,
    retryMaxMs: retryBaseMs,
    onChange: (report) => reports.push(report)
  });
  // Cleanup runs on failure too: a retry timer keeps the event loop alive, and
  // a failed assertion should not turn into a test runner that waits it out.
  t.after(() => instance.stop());
  return {
    page,
    instance,
    queue,
    calls,
    reports,
    storage,
    deferred,
    frame: frameHarness(page)
  };
}

const hello = (extra = {}) => ({
  __exhibitPortable: true,
  artifactId: ID,
  type: "hello",
  format: 1,
  stateKey: STATE_KEY,
  hasActions: true,
  channel: CHANNEL,
  ...extra
});

const commitMessage = (extra = {}) => ({
  __exhibitPortable: true,
  artifactId: ID,
  type: "commit",
  operationId: "op-1",
  action: "log_run",
  actionVersion: 1,
  args: { distance: 5, unit: "mi" },
  date: "2026-12-09",
  baseRevision: "0",
  state: { runs: [{ id: "op-1", km: 8.05 }] },
  retry: "replay",
  ...extra
});

test("a frame that never says hello is left exactly as it was", async (t) => {
  const { page, calls, instance, frame } = await host(t);

  await page.postFromFrame(commitMessage());
  await flush();

  assert.equal(instance.speaking(), false, "no hello means local mode, and that is a supported outcome");
  assert.deepEqual(calls, [], "a legacy frame's legacy bridge traffic is the only traffic");
  assert.deepEqual(frame.offers(), [], "no hello means no port offer");
  assert.equal(frame.port(), null);
  assert.deepEqual(page.frame.contentWindow.posted, []);
});

test("hello opens a port and the proof is answered with the snapshot at its revision", async (t) => {
  const { page, calls, instance, frame } = await host(t, {
    responses: [{ path: STATE_PATH, response: snapshot("3", { runs: [{ id: "s1" }] }) }]
  });

  await frame.hello();
  assert.equal(frame.offers().length, 1, "the host offers one port to a hello that names its channel");
  assert.equal(calls.length, 0, "nothing is read before the document proves which document it is");

  await frame.accept();

  assert.equal(instance.speaking(), true);
  assert.deepEqual(calls.map((call) => call.method + " " + call.path), ["GET " + STATE_PATH]);
  const [message] = frame.posts("snapshot");
  const { epoch, ...fields } = plain(message);
  assert.equal(typeof epoch, "number", "every message on the port names the handshake it belongs to");
  assert.deepEqual(fields, {
    __exhibitPortable: true,
    artifactId: ID,
    type: "snapshot",
    revision: "3",
    sourceRevision: "src-1",
    state: { runs: [{ id: "s1" }] },
    stateKey: STATE_KEY
  });
  assert.equal(instance.revision(), "3");
  // The offer itself carries no state and no channel: a document that only
  // holds the port learns nothing from it.
  const offer = plain(frame.lastOffer().message);
  const { epoch: offerEpoch, ...offerFields } = offer;
  assert.equal(typeof offerEpoch, "number");
  assert.deepEqual(offerFields, {
    __exhibitPortable: true,
    artifactId: ID,
    type: "port"
  });
  assert.equal(page.frame.contentWindow.transfers[0].length, 1, "exactly one port is handed over");
});

test("the snapshot read presents the channel and the page's policy token", async (t) => {
  const { calls, frame } = await host(t, {
    policy: POLICY,
    responses: [{ path: STATE_PATH, response: snapshot("0", {}) }]
  });

  await frame.hello();
  await frame.accept();

  const [read] = calls;
  assert.equal(read.headers["X-Exhibit-State-Channel"], CHANNEL, "the read is bound to the channel this page rendered");
  assert.equal(read.headers["X-Exhibit-Relay-Policy"], POLICY, "and to the policy it is hosting under");
  assert.equal(read.headers["Cache-Control"], "no-store");
});

test("a hello that does not name this page's channel gets no port and no data", async (t) => {
  const { calls, instance, frame } = await host(t, {
    responses: [{ path: STATE_PATH, response: snapshot("0", {}) }]
  });

  await frame.hello({ channel: "a-guessed-channel" });

  assert.deepEqual(frame.offers(), [], "the wrong channel is not an offer-worthy frame identity");
  assert.deepEqual(calls, []);
  assert.equal(instance.speaking(), false);
});

test("a ready that cannot prove the channel receives nothing, and its port is retired", async (t) => {
  const { calls, instance, queue, frame } = await host(t, {
    responses: [{ path: STATE_PATH, response: snapshot("0", {}) }]
  });

  await frame.hello();
  assert.equal(frame.offers().length, 1);
  await frame.accept({ readyChannel: "another-documents-channel" });

  assert.deepEqual(calls, [], "saved data is not read for an unproven document");
  assert.equal(instance.speaking(), false);

  // The handshake is over: a commit on the retired port is not heard.
  await frame.post(commitMessage());
  assert.equal(queue.size(), 0, "the host does not enqueue work from an unproven port");
  assert.deepEqual(calls, []);
});

test("a ready for a different epoch is not this handshake's proof", async (t) => {
  const { calls, instance, frame } = await host(t, {
    responses: [{ path: STATE_PATH, response: snapshot("0", {}) }]
  });

  await frame.hello();
  await frame.accept({ epoch: 9999 });

  assert.deepEqual(calls, [], "an epoch the host did not offer proves nothing");
  assert.equal(instance.speaking(), false);
});

test("a commit is not accepted over the window once a port is established", async (t) => {
  const { page, calls, queue, frame } = await host(t, {
    responses: [{ path: STATE_PATH, response: snapshot("0", {}) }]
  });

  await frame.hello();
  await frame.accept();
  await page.postFromFrame(commitMessage());
  await flush();

  assert.equal(queue.size(), 0, "commits travel the verified port, not the WindowProxy");
  assert.deepEqual(calls.filter((call) => call.method === "POST"), []);
});

test("a commit is durable, revision-checked, and acknowledged", async (t) => {
  const { calls, queue, frame } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      { path: COMMIT_PATH, response: committed("1") }
    ]
  });

  await frame.hello();
  await frame.accept();
  await frame.post(commitMessage());

  const [sent] = calls.filter((call) => call.method === "POST");
  assert.equal(sent.path, COMMIT_PATH);
  assert.deepEqual(plain(sent.body), {
    expected_revision: "0",
    operation_id: "op-1",
    action_hash: "log_run@v1",
    set: { [STATE_KEY]: JSON.stringify({ runs: [{ id: "op-1", km: 8.05 }] }) },
    delete: []
  }, "the commit names the revision it was computed from, and the document it produces");

  assert.equal(queue.size(), 0, "an acknowledged operation is no longer pending");
  const [message] = frame.posts("committed");
  assert.equal(message.operationId, "op-1");
  assert.equal(message.revision, "1");
  assert.deepEqual(plain(message.state), { runs: [{ id: "op-1", km: 8.05 }] });
});

test("pending work survives a reload and is handed to the document that can run it", async (t) => {
  const storage = memoryStorage();
  const first = await host(t, {
    storage,
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      // The connection dies after the frame's change is recorded but before the
      // server confirms it.
      { path: COMMIT_PATH, response: { ok: false, status: 503, json: async () => ({}) } }
    ]
  });
  await first.frame.hello();
  await first.frame.accept();
  await first.frame.post(commitMessage());

  assert.equal(first.queue.size(), 1, "a failed send keeps the record");
  first.instance.stop();

  // The reload: a new host over the same storage. Its frame says hello again.
  const second = await host(t, {
    storage,
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      { path: COMMIT_PATH, response: committed("1") }
    ]
  });
  await second.frame.hello();
  await second.frame.accept();

  // Only the document can run the handler and produce the document to commit,
  // so the host hands the record back over the verified port and sends nothing
  // of its own until the frame answers.
  const [handover] = second.frame.posts("pending");
  assert.ok(handover, "the durable queue is offered to the verified document");
  const [record] = plain(handover.operations);
  assert.equal(record.operationId, "op-1");
  assert.equal(record.baseRevision, "0");
  assert.equal(record.retry, "replay");
  assert.equal(second.calls.filter((call) => call.method === "POST").length, 0,
    "a record is committed by the page only after the frame offers it again");
  assert.equal(second.queue.size(), 1);

  await second.frame.post(commitMessage());
  assert.equal(second.queue.size(), 0);
  assert.equal(second.frame.posts("committed")[0].operationId, "op-1");
});

test("a lost acknowledgement replays without applying twice", async (t) => {
  const { calls, queue, frame } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      // The server committed it; the answer never arrived, so the browser
      // retried. The store answers a replay with the recorded revision.
      { path: COMMIT_PATH, response: committed("1", true) }
    ]
  });

  await frame.hello();
  await frame.accept();
  await frame.post(commitMessage());

  const sends = calls.filter((call) => call.method === "POST");
  assert.equal(sends.length, 1);
  assert.equal(sends[0].body.operation_id, "op-1", "the retry keeps the operation id, which is what deduplicates it");
  assert.equal(queue.size(), 0);
  assert.equal(frame.posts("committed")[0].revision, "1");
});

test("a conflict refetches, hands the work back, and keeps it", async (t) => {
  const { calls, queue, instance, reports, frame } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      { path: COMMIT_PATH, response: response({ code: "state_conflict", expected: "0", current: "2" }, 409) },
      // The refetch after the conflict.
      { path: STATE_PATH, response: snapshot("2", { runs: [{ id: "agent" }] }) }
    ]
  });

  await frame.hello();
  await frame.accept();
  await frame.post(commitMessage());

  const [conflict] = frame.posts("conflict");
  assert.equal(conflict.operationId, "op-1");
  assert.equal(conflict.revision, "2", "the frame is given the revision it must rebase onto");
  assert.deepEqual(plain(conflict.state), { runs: [{ id: "agent" }] });
  assert.equal(conflict.retryable, true, "log_run declares retry: replay, so the frame may re-run it");

  assert.equal(queue.size(), 1, "the pending operation is kept: it is the person's work, not the host's to drop");
  assert.deepEqual(reports.at(-1).conflict.operationId, "op-1");
  assert.equal(reports.at(-1).pending, 1);

  // Nothing further is sent on its own: the operations behind a conflict were
  // computed from a revision that is no longer current either.
  const sends = calls.filter((call) => call.method === "POST");
  assert.equal(sends.length, 1);
  assert.equal(instance.speaking(), true);
});

test("the rebased commit a conflict prompts is sent, not held", async (t) => {
  const { queue, calls, instance, reports, frame } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      { path: COMMIT_PATH, response: response({ code: "state_conflict", current: "2" }, 409) },
      { path: STATE_PATH, response: snapshot("2", { runs: [{ id: "agent" }] }) },
      // The frame re-ran the handler against the snapshot and offers the same
      // operation at the revision it now names.
      { path: COMMIT_PATH, response: committed("3") }
    ]
  });
  await frame.hello();
  await frame.accept();
  await frame.post(commitMessage());
  assert.equal(frame.posts("conflict").length, 1);

  // The conflicting operation clears the pause: this record is the frame's
  // rebase of it, so holding the queue would strand the person's work.
  await frame.post(commitMessage({ baseRevision: "2", state: { runs: [{ id: "agent" }, { id: "op-1" }] } }));

  const sends = calls.filter((call) => call.method === "POST");
  assert.equal(sends.length, 2, "the rebased commit was sent");
  assert.equal(sends[1].body.expected_revision, "2");
  assert.equal(sends[1].body.operation_id, "op-1", "the same operation, so a lost first response still deduplicates");
  assert.equal(queue.size(), 0);
  assert.equal(reports.at(-1).conflict, null);
});

test("a conflict on an action without replay is not retryable", async (t) => {
  const { frame } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      { path: COMMIT_PATH, response: response({ code: "state_conflict", current: "2" }, 409) },
      { path: STATE_PATH, response: snapshot("2", {}) }
    ]
  });
  await frame.hello();
  await frame.accept();
  await frame.post(commitMessage({ retry: "none" }));

  assert.equal(frame.posts("conflict")[0].retryable, false,
    "an action with no replay semantics waits for the person, not for the host");
});

test("a refused operation is held, reported, and discarded only when the person says so", async (t) => {
  const { queue, instance, reports, frame } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      { path: COMMIT_PATH, response: response({ code: "artifact_not_portable", error: "no" }, 409) }
    ]
  });
  await frame.hello();
  await frame.accept();
  await frame.post(commitMessage());

  assert.equal(queue.size(), 1, "a refusal is a fact about this attempt, not permission to drop the change");
  assert.equal(queue.entries()[0].status, "rejected");
  assert.equal(queue.entries()[0].reason, "artifact_not_portable");
  assert.equal(reports.at(-1).error, "artifact_not_portable");
  assert.equal(reports.at(-1).rejected, 1);
  assert.equal(reports.at(-1).recoverable, false,
    "this artifact will never accept the change, so only discarding can close it");

  const [rejected] = frame.posts("rejected");
  assert.equal(rejected.operationId, "op-1");
  assert.equal(rejected.code, "artifact_not_portable");

  instance.discardRejected();
  await flush();
  assert.equal(queue.size(), 0);
  const [discarded] = frame.posts("discarded");
  assert.equal(discarded.operationId, "op-1");
});

test("a source change holds the commit until an explicit recover re-runs it", async (t) => {
  const { calls, queue, instance, reports, frame } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      { path: COMMIT_PATH, response: response({ code: "source_conflict", error: "moved" }, 409) },
      // The refresh after the source edit names the new source.
      { path: STATE_PATH, response: snapshot("0", {}, "src-2") },
      { path: COMMIT_PATH, response: committed("1") }
    ]
  });
  await frame.hello();
  await frame.accept();
  await frame.post(commitMessage({ sourceRevision: "src-1" }));

  const sends = calls.filter((call) => call.method === "POST");
  assert.equal(sends.length, 1);
  assert.equal(sends[0].body.expected_source_revision, "src-1",
    "the browser commit pins the source the frame's code came from");
  assert.equal(queue.size(), 1, "the change is kept");
  assert.equal(queue.entries()[0].status, "rejected");
  assert.equal(queue.entries()[0].reason, "source_conflict");
  assert.equal(reports.at(-1).error, "source_conflict");
  assert.equal(reports.at(-1).recoverable, true);
  assert.equal(frame.posts("conflict").length, 0,
    "a source change is not a revision conflict, and it is never replayed on its own");

  instance.recover("op-1");
  await flush();

  const [recover] = frame.posts("recover");
  assert.deepEqual(plain(recover.operationIds), ["op-1"]);
  assert.equal(queue.entries()[0].status, "queued");
  assert.equal(calls.filter((call) => call.method === "POST").length, 1,
    "the host waits for the frame to run it under the current source");

  // The frame re-runs the operation and offers the commit pinned to the source
  // it now has.
  await frame.post(commitMessage({ sourceRevision: "src-2", baseRevision: "0" }));

  const after = calls.filter((call) => call.method === "POST");
  assert.equal(after.length, 2);
  assert.equal(after[1].body.expected_source_revision, "src-2");
  assert.equal(queue.size(), 0);
});

test("a queue of two operations is sent one at a time, each at its own revision", async (t) => {
  const { calls, queue, frame } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      { path: COMMIT_PATH, response: committed("1") },
      { path: COMMIT_PATH, response: committed("2") }
    ]
  });
  await frame.hello();
  await frame.accept();
  await frame.post(commitMessage());

  assert.equal(calls.filter((call) => call.method === "POST").length, 1,
    "the second operation waits for the first answer");

  // The frame reconciles its queue onto the committed state and offers the next
  // operation at the revision that commit produced.
  await frame.post(commitMessage({
    operationId: "op-2",
    baseRevision: "1",
    state: { runs: [{ id: "op-1", km: 8.05 }, { id: "op-2", km: 5 }] }
  }));

  const sends = calls.filter((call) => call.method === "POST");
  assert.equal(sends.length, 2);
  assert.equal(sends[0].body.expected_revision, "0");
  assert.equal(sends[1].body.expected_revision, "1",
    "the second operation names the revision the first produced");
  assert.equal(queue.size(), 0);
});

test("offline keeps the change and says so", async (t) => {
  const { queue, instance, reports, frame } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      { path: COMMIT_PATH, unreachable: true }
    ]
  });
  await frame.hello();
  await frame.accept();
  await frame.post(commitMessage({ operationId: "op-offline" }));

  assert.equal(queue.size(), 1, "a change the server never saw is still the person's change");
  assert.equal(reports.at(-1).error, "offline", "and the page can say it is saved here and not yet synced");
  assert.equal(reports.at(-1).pending, 1);
});

test("a message from another window is not the artifact's", async (t) => {
  const { page, calls, instance, frame } = await host(t, {
    responses: [{ path: STATE_PATH, response: snapshot("0", {}) }]
  });

  await page.postFromFrame(hello(), { postMessage() {} });
  await flush();

  assert.deepEqual(calls, [], "the frame's origin is opaque, so identity is the source window and nothing else");
  assert.deepEqual(frame.offers(), []);
  assert.equal(instance.speaking(), false);
});

test("a message for another artifact is not this artifact's", async (t) => {
  const { calls, frame } = await host(t, {
    responses: [{ path: STATE_PATH, response: snapshot("0", {}) }]
  });

  await frame.hello({ artifactId: "someone-else" });
  await flush();

  assert.deepEqual(calls, []);
  assert.deepEqual(frame.offers(), []);
});

test("an answer that returns after the frame navigated is not delivered", async (t) => {
  const { calls, instance, deferred, frame } = await host(t, {
    responses: [
      { path: STATE_PATH, deferred: true },
      { path: STATE_PATH, response: snapshot("4", { runs: [{ id: "next" }] }) }
    ]
  });

  await frame.hello();
  await frame.accept();
  assert.equal(deferred.length, 1, "the snapshot read is on the wire");
  assert.equal(instance.speaking(), true);

  // The frame navigates while the read is outstanding. The WindowProxy is the
  // same object; the document is not.
  await frame.load();
  assert.equal(instance.speaking(), false, "the new document has announced nothing yet");

  deferred[0].resolve(snapshot("3", { runs: [{ id: "replaced" }] }));
  await flush();

  assert.deepEqual(frame.posts("snapshot"), [], "the replaced document receives nothing");
  assert.equal(instance.revision(), null, "and its revision is not mistaken for the new document's");

  // The document that really is in the frame establishes its own handshake and
  // gets its own snapshot, at its own epoch.
  await frame.hello();
  await frame.accept();
  const [delivered] = frame.posts("snapshot");
  assert.equal(delivered.revision, "4");
  assert.deepEqual(plain(delivered.state), { runs: [{ id: "next" }] });
  assert.equal(calls.filter((call) => call.method === "GET").length, 2);
});

test("a load that lands after the handshake is repaired by one re-announcement", async (t) => {
  const { calls, instance, frame } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("5", { runs: [{ id: "first" }] }) },
      { path: STATE_PATH, response: snapshot("5", { runs: [{ id: "first" }] }) }
    ]
  });

  await frame.hello();
  await frame.accept();
  assert.equal(frame.posts("snapshot").length, 1);

  // This is the document's own load arriving after it handshook: a child's
  // DOMContentLoaded and a parent's iframe load are separate tasks. The host
  // cannot tell it from a navigation, so it retires the port and asks.
  await frame.load();
  assert.equal(instance.speaking(), false);
  const [prompt] = frame.reconnects();
  assert.ok(prompt, "the frame is asked to announce itself again");
  assert.equal("channel" in prompt, false, "the prompt proves nothing and carries no channel");
  assert.equal("state" in prompt, false, "and no state");

  // The same document answers with one hello and earns a fresh port.
  await frame.hello();
  await frame.accept();
  assert.equal(instance.speaking(), true);
  assert.equal(frame.posts("snapshot").length, 2);
  assert.equal(calls.filter((call) => call.method === "GET").length, 2);
});

test("a reload retires the port, and the new document gets a new one", async (t) => {
  const { calls, queue, frame } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      { path: STATE_PATH, response: snapshot("0", {}) },
      { path: COMMIT_PATH, response: committed("1") }
    ]
  });

  await frame.hello();
  await frame.accept();
  await frame.load();

  // The old port is closed. A commit written to it is heard by nobody, even
  // though the window that owns it is the same window.
  await frame.post(commitMessage());
  assert.equal(queue.size(), 0, "a retired port cannot enqueue work");

  await frame.hello();
  await frame.accept();
  await frame.post(commitMessage({ operationId: "op-after-reload" }));
  const sends = calls.filter((call) => call.method === "POST");
  assert.equal(sends.length, 1);
  assert.equal(sends[0].body.operation_id, "op-after-reload");
});

test("a stale grant or policy stops state reaching the frame", async (t) => {
  const { calls, instance, reports, frame } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("2", { runs: [{ id: "before" }] }) },
      // The next read is the page's own credential being refused: the grant was
      // revoked, or the channel/policy it presents is no longer current.
      { path: STATE_PATH, response: response({ error: "forbidden" }, 403) }
    ]
  });

  await frame.hello();
  await frame.accept();
  assert.equal(frame.posts("snapshot").length, 1);

  await instance.refresh();

  assert.equal(reports.at(-1).error, "unavailable", "the page can say the saved data is no longer available");
  // The port is gone, so a commit the old document still believes in is heard
  // by nobody, and the new snapshot the read might have carried is not sent.
  await frame.post(commitMessage());
  assert.deepEqual(calls.filter((call) => call.method === "POST"), []);
  assert.equal(frame.posts("snapshot").length, 1, "no state follows a refused read");
});

test("a snapshot the frame already has is not sent again", async (t) => {
  const { instance, frame } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("4", {}) },
      { path: STATE_PATH, response: snapshot("4", {}) }
    ]
  });
  await frame.hello();
  await frame.accept();
  assert.equal(frame.posts("snapshot").length, 1);

  // A notification for the revision already rendered: refetching is cheap, but
  // re-sending would make the frame diff a document against itself.
  await instance.refresh();

  assert.equal(frame.posts("snapshot").length, 1, "an equal revision is not a new snapshot");
});
