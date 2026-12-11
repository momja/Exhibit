/* Live state notifications, driven the way a browser drives them (mct-ioe4).
 *
 * What is asserted here is the connection's life rather than a rendering: the
 * ticket is minted by an authenticated request and spent by one connect, every
 * reconnect mints another (EventSource's own retry would replay a spent URL),
 * an open stream is a catch-up signal, and a duplicate revision is not a
 * second render. Those are the properties a dropped notification, a sleeping
 * laptop and a revoked grant each depend on.
 *
 * The ticket rule is kept honest by setting TOKEN: a single-user instance's page
 * holds the static token and therefore needs a ticket in the URL, while a hosted
 * page holds no token and its session cookie authenticates the stream on its
 * own — which is why the retry-on-failed-mint case is expressed with a token
 * present and the others are not.
 */
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { loadPageScript, fakeEventSource } from "./testdom.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const ASSETS = path.join(here, "../../internal/api/assets/gallery");

const ID = "art-1";
const EVENTS = "/api/artifacts/art-1/state/events";
const TICKET = "/api/artifacts/art-1/state/events/ticket";

const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

// open drives the connection's open event. fakeEventSource models named records
// and onmessage; an open is neither, and a browser calls onopen, so the test
// calls it too.
const open = (source) => source.onopen?.();
// Two awaits deep: mint, then open, then the caller's own callback.
const flush = async () => {
  await settle();
  await settle();
  await settle();
};

const json = (body, status = 200) => ({
  ok: status >= 200 && status < 300,
  status,
  json: async () => body
});

async function loadSync({ TOKEN = "", tickets = [], retryBaseMs = 0, retryMaxMs = 0, revokeRetryMs = 0 } = {}) {
  const page = loadPageScript([], { TOKEN, STATE_WRITABLE: true, ID });
  const { connectStateSync } = await page.loadModule(path.join(ASSETS, "state-sync.js"));

  const minted = [];
  const sources = [];
  const changes = [];
  const revokes = [];
  const queue = [...tickets];

  const fetchImpl = (requestPath, init = {}) => {
    minted.push({ path: requestPath, method: init.method || "GET" });
    const next = queue.shift();
    return Promise.resolve(next || json({ ticket: "ticket-" + minted.length }, 201));
  };
  const sourceFactory = (requestPath, ticket) => {
    const source = fakeEventSource(requestPath);
    source.ticket = ticket;
    sources.push(source);
    return source;
  };

  const sync = connectStateSync({
    artifactId: ID,
    fetchImpl,
    sourceFactory,
    retryBaseMs,
    retryMaxMs,
    revokeRetryMs,
    onChange: (event) => changes.push(event),
    onRevoked: () => revokes.push(true)
  });
  await flush();
  return { connectStateSync, sync, minted, sources, changes, revokes, page };
}

test("a connection is one minted ticket and one stream", async () => {
  const { minted, sources } = await loadSync({ TOKEN: "service-token" });

  assert.deepEqual(minted.map((call) => call.method + " " + call.path), ["POST " + TICKET],
    "a ticket is minted by an ordinary authenticated request, never put in the URL by hand");
  assert.equal(sources.length, 1);
  assert.equal(sources[0].path, EVENTS);
  assert.equal(sources[0].ticket, "ticket-1");
});

test("opening the stream is a catch-up, not a no-op", async () => {
  const { sources, changes } = await loadSync({ TOKEN: "service-token" });

  open(sources[0]);

  assert.deepEqual(changes.map((event) => event.reason), ["open"],
    "whatever happened while the page was disconnected is not replayed; the page " +
      "refetches the snapshot, which is newer than any event it missed");
});

test("a committed revision is one change, and its duplicate is none", async () => {
  const { sources, changes } = await loadSync({ TOKEN: "service-token" });
  open(sources[0]);

  sources[0].deliver("state", { data: JSON.stringify({ revision: "4" }) });
  sources[0].deliver("state", { data: JSON.stringify({ revision: "4" }) });
  sources[0].deliver("state", { data: JSON.stringify({ revision: "5" }) });

  assert.deepEqual(changes.map((event) => event.revision), [undefined, "4", "5"],
    "two deliveries of one commit (an event and the refetch it caused) render once");
});

test("an event body the page cannot parse still means 'something changed'", async () => {
  const { sources, changes } = await loadSync({ TOKEN: "service-token" });

  sources[0].deliver("state", { data: "not json" });

  assert.equal(changes.length, 1);
  assert.equal(changes[0].reason, "state", "refetching is the safe reading of an unreadable notification");
});

test("a dropped connection mints a fresh ticket instead of replaying the spent one", async () => {
  const { sources, minted } = await loadSync({ TOKEN: "service-token" });
  assert.equal(minted.length, 1);

  sources[0].onerror();
  await flush();

  assert.equal(sources[0].closed, true);
  assert.equal(minted.length, 2, "the second connect needs its own ticket");
  assert.equal(sources.length, 2);
  assert.equal(sources[1].ticket, "ticket-2", "the spent ticket is never replayed");
});

test("a revoke ends the subscription and tells the page, then retries slowly", async () => {
  const { sources, revokes, minted } = await loadSync({ TOKEN: "service-token" });

  sources[0].deliver("revoke");
  await flush();

  assert.deepEqual(revokes, [true], "the page hears about the revocation rather than a broken pipe");
  assert.equal(sources[0].closed, true);
  assert.equal(minted.length, 2, "access may have been restored (a share mode change), so a slow retry is attempted");

  await flush();
  assert.equal(minted.length, 2, "and not immediately: a revoked stream is not a dropped one");
});

test("a failed mint backs off rather than opening a stream that can only be refused", async () => {
  // A long backoff keeps the retry out of this test's window: what is asserted
  // is that no stream opens on a failed mint. That a later retry mints again is
  // the dropped-connection test's claim.
  const { sources, minted } = await loadSync({
    TOKEN: "service-token",
    tickets: [json({ error: "unauthorized" }, 401)],
    retryBaseMs: 60_000,
    retryMaxMs: 60_000
  });

  assert.equal(sources.length, 0, "a token-authenticated page with no ticket cannot connect");
  assert.equal(minted.length, 1);
});

test("a hosted page needs no ticket and opens with the session cookie", async () => {
  const { minted, sources } = await loadSync({ TOKEN: "" });

  assert.equal(minted.length, 0, "a cookie-authenticated page mints nothing at all");
  assert.equal(sources.length, 1);
  assert.equal(sources[0].ticket, "", "and apiEventSource has nothing to append to the URL");
});

test("stopping the page stops the retry loop", async () => {
  const { sync, sources, minted } = await loadSync({ TOKEN: "service-token" });

  sync.stop();
  sources[0].onerror();
  await flush();

  assert.equal(sources[0].closed, true);
  assert.equal(minted.length, 1, "a page that is going away must not open another connection");
});

test("a revision the page has already applied is not a change", async () => {
  const { sync, sources, changes } = await loadSync({ TOKEN: "service-token" });

  sync.noteAppliedRevision("9");
  sources[0].deliver("state", { data: JSON.stringify({ revision: "9" }) });
  sources[0].deliver("state", { data: JSON.stringify({ revision: "10" }) });

  assert.deepEqual(changes.map((event) => event.revision), ["10"],
    "the notification that caused a refetch arrives after the snapshot it was about");
});
