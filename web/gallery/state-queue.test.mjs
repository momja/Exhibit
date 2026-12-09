/* The durable pending queue for portable artifact actions (mct-ioe4).
 *
 * The claim worth testing here is the one a person actually depends on: a
 * change that has been rendered but not yet confirmed is written down before
 * anything is sent, and it is still there after the page is gone. So the tests
 * restart the queue over the same storage — the page-reload case — rather than
 * asserting that `setItem` was called.
 *
 * Storage failure is exercised too, because the honest behaviour there is not
 * "throw": a browser with storage disabled must still let the change be sent.
 * The loss is the reload guarantee, and the queue reports it instead of
 * pretending.
 */
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { loadPageScript } from "./testdom.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const ASSETS = path.join(here, "../../internal/api/assets/gallery");

async function loadQueue() {
  const page = loadPageScript([], {});
  const module = await page.loadModule(path.join(ASSETS, "state-queue.js"));
  return module;
}

// memoryStorage is a localStorage stand-in that can be made to fail, so both
// halves of the durability contract are observable.
function memoryStorage() {
  const map = new Map();
  return {
    map,
    fail: false,
    getItem(key) { return map.has(key) ? map.get(key) : null; },
    setItem(key, value) {
      if (this.fail) throw new Error("QuotaExceededError");
      map.set(key, value);
    }
  };
}

// ids keeps the comparison in this realm. The queue runs in the test's vm
// context, and deepStrictEqual compares prototypes: a vm Array is not an Array.
const ids = (queue) => Array.from(queue.entries(), (record) => record.operationId);

const operation = (operationId, extra = {}) => ({
  operationId,
  action: "log_run",
  actionVersion: 1,
  baseRevision: "0",
  document: { runs: [{ id: operationId }] },
  retry: "replay",
  ...extra
});

test("an enqueued operation is still there for the next page", async () => {
  const { createStateQueue } = await loadQueue();
  const storage = memoryStorage();

  const first = createStateQueue({ artifactId: "art-1", viewer: "7", storage });
  const { durable } = first.enqueue(operation("op-1"));
  assert.equal(durable, true);

  // A reload is a new module instance over the same storage. Nothing is carried
  // in memory between them.
  const second = createStateQueue({ artifactId: "art-1", viewer: "7", storage });
  assert.deepEqual(ids(second), ["op-1"],
    "the operation outlives the page that created it");
});

test("the queue is ordered, and removing takes the acknowledged one", async () => {
  const { createStateQueue } = await loadQueue();
  const queue = createStateQueue({ artifactId: "art-1", viewer: "7", storage: memoryStorage() });

  queue.enqueue(operation("op-1"));
  queue.enqueue(operation("op-2"));
  queue.enqueue(operation("op-3"));
  assert.deepEqual(ids(queue), ["op-1", "op-2", "op-3"],
    "pending operations are sent in the order they were applied");

  queue.remove("op-2");
  assert.deepEqual(ids(queue), ["op-1", "op-3"]);
  queue.remove("op-2");
  assert.equal(queue.size(), 2, "removing an operation that is already gone is not an error");
});

test("re-sending one operation replaces its record instead of duplicating it", async () => {
  const { createStateQueue } = await loadQueue();
  const queue = createStateQueue({ artifactId: "art-1", viewer: "7", storage: memoryStorage() });

  queue.enqueue(operation("op-1"));
  queue.enqueue(operation("op-1", { baseRevision: "2" }));

  assert.equal(queue.size(), 1, "a rebase is the same piece of work, not a second one");
  assert.equal(queue.entries()[0].baseRevision, "2");
});

test("viewers on one artifact do not share a queue", async () => {
  const { createStateQueue } = await loadQueue();
  const storage = memoryStorage();

  createStateQueue({ artifactId: "art-1", viewer: "7", storage }).enqueue(operation("op-owner"));
  const other = createStateQueue({ artifactId: "art-1", viewer: "9", storage });

  assert.equal(other.size(), 0, "one viewer's unconfirmed work must never be sent as another's");
});

test("storage that refuses still accepts work, and says it is not durable", async () => {
  const { createStateQueue } = await loadQueue();
  const storage = memoryStorage();
  storage.fail = true;

  const queue = createStateQueue({ artifactId: "art-1", viewer: "7", storage });
  const { durable } = queue.enqueue(operation("op-1"));

  assert.equal(durable, false, "the caller is told the reload guarantee is gone");
  assert.equal(queue.size(), 1, "but the operation is still pending, and still sendable");
});

test("corrupt storage does not make the page unusable", async () => {
  const { createStateQueue } = await loadQueue();
  const storage = memoryStorage();
  storage.map.set("exhibit:portable-pending:art-1:7", "{not json");

  const queue = createStateQueue({ artifactId: "art-1", viewer: "7", storage });
  assert.deepEqual(ids(queue), [], "unreadable debris is dropped, not thrown at the page");

  queue.enqueue(operation("op-1"));
  assert.equal(queue.size(), 1, "and the queue recovers on the next write");
});

test("a record without an operation id is not pending work", async () => {
  const { createStateQueue } = await loadQueue();
  const storage = memoryStorage();
  storage.map.set("exhibit:portable-pending:art-1:7",
    JSON.stringify([{ action: "log_run" }, { operationId: "" }, { operationId: "op-1" }]));

  const queue = createStateQueue({ artifactId: "art-1", viewer: "7", storage });
  assert.deepEqual(ids(queue), ["op-1"],
    "an operation that cannot be committed cannot be deduplicated either");
});
