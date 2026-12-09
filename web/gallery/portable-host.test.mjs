/* The hosted side of the portable artifact bridge (mct-ioe4).
 *
 * Every message here crosses the app/render boundary in a real browser, so the
 * test plays the frame: it posts `hello`, `commit` and the error reports the
 * runtime sends, and reads what the host posts back. The point is not the wire
 * format for its own sake — it is the three properties the format doc names and
 * that a user would notice:
 *
 *   - a legacy frame that never says hello sees exactly what it saw before;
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

const snapshot = (revision, document) => response({
  revision,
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

// host builds one hosted page over the shipped modules. responses is the script
// of server answers, keyed by the path being asked, so a test states the
// conversation rather than queuing anonymous blobs.
async function host(t, { responses = [], storage = memoryStorage(), viewer = "7", retryBaseMs = 60_000 } = {}) {
  const page = loadPageScript([], { ID, STATE_WRITABLE: true, VIEWER: viewer, TOKEN: "" });
  const { connectPortableHost } = await page.loadModule(path.join(ASSETS, "portable-host.js"));
  const { createStateQueue } = await page.loadModule(path.join(ASSETS, "state-queue.js"));

  const calls = [];
  const scripts = responses.map((entry) => ({ ...entry }));
  const fetchImpl = (requestPath, init = {}) => {
    calls.push({ path: requestPath, method: init.method || "GET", body: init.body ? JSON.parse(init.body) : null });
    const at = scripts.findIndex((entry) => entry.path === requestPath);
    if (at < 0) {
      // A path nobody scripted is a request the test did not expect; answer as
      // the server would for a route that is not there.
      return Promise.resolve(response({ code: "unexpected", error: requestPath }, 404));
    }
    const [entry] = scripts.splice(at, 1);
    if (entry.unreachable) return Promise.reject(new TypeError('Failed to fetch'));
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
    retryBaseMs,
    retryMaxMs: retryBaseMs,
    onChange: (report) => reports.push(report)
  });
  // Cleanup runs on failure too: a retry timer keeps the event loop alive, and
  // a failed assertion should not turn into a test runner that waits it out.
  t.after(() => instance.stop());
  return { page, instance, queue, calls, reports, storage };
}

const hello = (extra = {}) => ({
  __exhibitPortable: true,
  artifactId: ID,
  type: "hello",
  format: 1,
  stateKey: STATE_KEY,
  hasActions: true,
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

const posts = (page, type) => page.frame.contentWindow.posted.filter((message) => message.type === type);

test("a frame that never says hello is left exactly as it was", async (t) => {
  const { page, calls, instance } = await host(t);

  await page.postFromFrame(commitMessage());
  await flush();

  assert.equal(instance.speaking(), false, "no hello means local mode, and that is a supported outcome");
  assert.deepEqual(calls, [], "a legacy frame's legacy bridge traffic is the only traffic");
  assert.deepEqual(page.frame.contentWindow.posted, []);

  instance.stop();
});

test("hello is answered with the snapshot at its revision", async (t) => {
  const { page, calls, instance } = await host(t, {
    responses: [{ path: STATE_PATH, response: snapshot("3", { runs: [{ id: "s1" }] }) }]
  });

  await page.postFromFrame(hello());
  await flush();

  assert.equal(instance.speaking(), true);
  assert.deepEqual(calls.map((call) => call.method + " " + call.path), ["GET " + STATE_PATH]);
  const [message] = posts(page, "snapshot");
  assert.deepEqual(plain(message), {
    __exhibitPortable: true,
    artifactId: ID,
    type: "snapshot",
    revision: "3",
    state: { runs: [{ id: "s1" }] },
    stateKey: STATE_KEY
  });
  assert.equal(instance.revision(), "3");

  instance.stop();
});

test("a commit is durable, revision-checked, and acknowledged", async (t) => {
  const { page, queue, calls, instance } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      { path: COMMIT_PATH, response: committed("1") }
    ]
  });

  await page.postFromFrame(hello());
  await flush();
  await page.postFromFrame(commitMessage());
  await flush();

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
  const [message] = posts(page, "committed");
  assert.equal(message.operationId, "op-1");
  assert.equal(message.revision, "1");
  assert.deepEqual(plain(message.state), { runs: [{ id: "op-1", km: 8.05 }] });

  instance.stop();
});

test("pending work survives a reload and is re-sent", async (t) => {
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
  await first.page.postFromFrame(hello());
  await flush();
  await first.page.postFromFrame(commitMessage());
  await flush();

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
  await second.page.postFromFrame(hello());
  await flush();

  assert.equal(second.queue.size(), 0, "the operation the first page could not send has been committed");
  assert.equal(posts(second.page, "committed")[0].operationId, "op-1");

  second.instance.stop();
});

test("a lost acknowledgement replays without applying twice", async (t) => {
  const { page, calls, queue, instance } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      // The server committed it; the answer never arrived, so the browser
      // retried. The store answers a replay with the recorded revision.
      { path: COMMIT_PATH, response: committed("1", true) }
    ]
  });

  await page.postFromFrame(hello());
  await flush();
  await page.postFromFrame(commitMessage());
  await flush();

  const sends = calls.filter((call) => call.method === "POST");
  assert.equal(sends.length, 1);
  assert.equal(sends[0].body.operation_id, "op-1", "the retry keeps the operation id, which is what deduplicates it");
  assert.equal(queue.size(), 0);
  assert.equal(posts(page, "committed")[0].revision, "1");

  instance.stop();
});

test("a conflict refetches, hands the work back, and keeps it", async (t) => {
  const { page, calls, queue, instance, reports } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      { path: COMMIT_PATH, response: response({ code: "state_conflict", expected: "0", current: "2" }, 409) },
      // The refetch after the conflict.
      { path: STATE_PATH, response: snapshot("2", { runs: [{ id: "agent" }] }) }
    ]
  });

  await page.postFromFrame(hello());
  await flush();
  await page.postFromFrame(commitMessage());
  await flush();

  const [conflict] = posts(page, "conflict");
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

  instance.stop();
});

test("the rebased commit a conflict prompts is sent, not held", async (t) => {
  const { page, queue, calls, instance, reports } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      { path: COMMIT_PATH, response: response({ code: "state_conflict", current: "2" }, 409) },
      { path: STATE_PATH, response: snapshot("2", { runs: [{ id: "agent" }] }) },
      // The frame re-ran the handler against the snapshot and offers the same
      // operation at the revision it now names.
      { path: COMMIT_PATH, response: committed("3") }
    ]
  });
  await page.postFromFrame(hello());
  await flush();
  await page.postFromFrame(commitMessage());
  await flush();
  assert.equal(posts(page, "conflict").length, 1);

  // The conflicting operation clears the pause: this record is the frame's
  // rebase of it, so holding the queue would strand the person's work.
  await page.postFromFrame(commitMessage({ baseRevision: "2", state: { runs: [{ id: "agent" }, { id: "op-1" }] } }));
  await flush();

  const sends = calls.filter((call) => call.method === "POST");
  assert.equal(sends.length, 2, "the rebased commit was sent");
  assert.equal(sends[1].body.expected_revision, "2");
  assert.equal(sends[1].body.operation_id, "op-1", "the same operation, so a lost first response still deduplicates");
  assert.equal(queue.size(), 0);
  assert.equal(reports.at(-1).conflict, null);

  instance.stop();
});

test("a conflict on an action without replay is not retryable", async (t) => {
  const { page, instance } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      { path: COMMIT_PATH, response: response({ code: "state_conflict", current: "2" }, 409) },
      { path: STATE_PATH, response: snapshot("2", {}) }
    ]
  });
  await page.postFromFrame(hello());
  await flush();
  await page.postFromFrame(commitMessage({ retry: "none" }));
  await flush();

  assert.equal(posts(page, "conflict")[0].retryable, false,
    "an action with no replay semantics waits for the person, not for the host");

  instance.stop();
});

test("an operation the server can never accept is dropped and reported", async (t) => {
  const { page, queue, instance, reports } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      { path: COMMIT_PATH, response: response({ code: "artifact_not_portable", error: "no" }, 409) }
    ]
  });
  await page.postFromFrame(hello());
  await flush();
  await page.postFromFrame(commitMessage());
  await flush();

  assert.equal(queue.size(), 0, "retrying a refusal that cannot change would strand the queue forever");
  assert.equal(reports.at(-1).error, "artifact_not_portable");

  instance.stop();
});

test("offline keeps the change and says so", async (t) => {
  const { page, queue, instance, reports } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("0", {}) },
      { path: COMMIT_PATH, unreachable: true }
    ]
  });
  await page.postFromFrame(hello());
  await flush();
  await page.postFromFrame(commitMessage({ operationId: "op-offline" }));
  await flush();

  assert.equal(queue.size(), 1, "a change the server never saw is still the person's change");
  assert.equal(reports.at(-1).error, "offline", "and the page can say it is saved here and not yet synced");
  assert.equal(reports.at(-1).pending, 1);

  instance.stop();
});

test("a message from another window is not the artifact's", async (t) => {
  const { page, calls, instance } = await host(t, {
    responses: [{ path: STATE_PATH, response: snapshot("0", {}) }]
  });

  await page.postFromFrame(hello(), { postMessage() {} });
  await flush();

  assert.deepEqual(calls, [], "the frame's origin is opaque, so identity is the source window and nothing else");

  instance.stop();
});

test("a message for another artifact is not this artifact's", async (t) => {
  const { page, calls, instance } = await host(t, {
    responses: [{ path: STATE_PATH, response: snapshot("0", {}) }]
  });

  await page.postFromFrame(hello({ artifactId: "someone-else" }));
  await flush();

  assert.deepEqual(calls, []);

  instance.stop();
});

test("a snapshot the frame already has is not sent again", async (t) => {
  const { page, instance } = await host(t, {
    responses: [
      { path: STATE_PATH, response: snapshot("4", {}) },
      { path: STATE_PATH, response: snapshot("4", {}) }
    ]
  });
  await page.postFromFrame(hello());
  await flush();
  assert.equal(posts(page, "snapshot").length, 1);

  // A notification for the revision already rendered: refetching is cheap, but
  // re-sending would make the frame diff a document against itself.
  await instance.refresh();
  await flush();

  assert.equal(posts(page, "snapshot").length, 1, "an equal revision is not a new snapshot");

  instance.stop();
});
