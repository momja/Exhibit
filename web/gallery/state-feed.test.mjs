/* Exh-1axc — the saved-data change stream, driven over a real ReadableStream.
 *
 * Loads the built copy the browser is served, like its siblings, so an edit
 * that was never rebuilt fails here rather than shipping.
 */
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const { watchStateChanges, parseEvents } = await import(
  pathToFileURL(path.join(here, "../../internal/api/assets/gallery/state-feed.js")).href);

const URL = "/api/artifacts/a1/state/events";
const tick = () => new Promise((r) => setTimeout(r, 0));

// A server response we can write SSE text into, one chunk at a time.
function serverStream() {
  let controller;
  const body = new ReadableStream({ start(c) { controller = c; } });
  const encoder = new TextEncoder();
  return {
    response: { ok: true, status: 200, body },
    send(text) { controller.enqueue(encoder.encode(text)); },
    end() { controller.close(); },
  };
}

function fakeDocument() {
  const listeners = [];
  return {
    visibilityState: "visible",
    addEventListener(type, fn) { if (type === "visibilitychange") listeners.push(fn); },
    setVisibility(state) { this.visibilityState = state; listeners.forEach((fn) => fn()); },
  };
}

// Timers the test fires by hand, so backoff is observable without waiting.
function manualTimers() {
  const pending = new Map();
  let next = 1;
  return {
    setTimeout(fn, ms) { const id = next++; pending.set(id, { fn, ms }); return id; },
    clearTimeout(id) { pending.delete(id); },
    delays() { return [...pending.values()].map((t) => t.ms); },
    fire() { const all = [...pending.values()]; pending.clear(); all.forEach((t) => t.fn()); },
  };
}

function harness(responses) {
  const doc = fakeDocument();
  const timers = manualTimers();
  const requests = [];
  let changes = 0;
  let setup = 0;
  let gone = 0;
  const request = (url, opts) => {
    requests.push({ url, signal: opts.signal });
    const next = responses.shift();
    return next instanceof Error ? Promise.reject(next) : Promise.resolve(next);
  };
  const feed = watchStateChanges({
    url: URL, request, doc, timers,
    onChange: () => { changes++; },
    onSetup: () => { setup++; },
    onGone: () => { gone++; },
  });
  return { doc, timers, requests, feed, changes: () => changes, setup: () => setup, gone: () => gone };
}

test("parseEvents keeps an event split across chunks for the next read", () => {
  let out = parseEvents("event: ready\ndata: {}\n\nevent: sta");
  assert.deepEqual(out.names, ["ready"]);
  out = parseEvents(out.rest + "te\ndata: {}\n\n: ping\n\n");
  assert.deepEqual(out.names, ["state"], "a comment-only ping is not an event");
  assert.equal(out.rest, "");
  assert.deepEqual(parseEvents("event: state\r\n\r\n").names, ["state"], "CRLF framing");
});

test("ready catches up, and every state notice asks for a resync", async () => {
  const server = serverStream();
  const h = harness([server.response]);
  await tick();
  assert.equal(h.requests.length, 1);
  assert.equal(h.requests[0].url, URL);
  assert.equal(h.feed.connected(), false, "not live until the server says so");

  server.send("event: ready\ndata: {}\n\n");
  await tick();
  assert.equal(h.changes(), 1, "a write between the page's last read and the subscription is caught up");
  assert.equal(h.feed.connected(), true);

  server.send("event: state\ndata: {}\n\n: ping\n\nevent: state\ndata: {}\n\n");
  await tick();
  assert.equal(h.changes(), 3);
});

test("a dropped stream reconnects with growing backoff, reset once live", async () => {
  const first = serverStream();
  const h = harness([first.response, new Error("offline"), new Error("offline")]);
  await tick();
  first.send("event: ready\n\n");
  first.end();
  await tick(); await tick();
  assert.equal(h.feed.connected(), false);
  assert.deepEqual(h.timers.delays(), [1000]);

  h.timers.fire();
  await tick(); await tick();
  assert.deepEqual(h.timers.delays(), [2000], "a failed reconnect waits longer");
  h.timers.fire();
  await tick(); await tick();
  assert.deepEqual(h.timers.delays(), [4000]);
  assert.equal(h.requests.length, 3);
});

test("the stream is closed while the tab is hidden and reopened when it is seen", async () => {
  const first = serverStream();
  const second = serverStream();
  const h = harness([first.response, second.response]);
  await tick();
  first.send("event: ready\n\n");
  await tick();

  h.doc.setVisibility("hidden");
  assert.equal(h.requests[0].signal.aborted, true, "a background tab holds no connection");
  await tick(); await tick();
  assert.deepEqual(h.timers.delays(), [], "and does not retry while hidden");

  h.doc.setVisibility("visible");
  await tick();
  assert.equal(h.requests.length, 2);
  second.send("event: ready\n\n");
  await tick();
  assert.equal(h.changes(), 2, "coming back is a catch-up");
});

test("gone and a 404 stop for good; a 401 stops without claiming access was lost", async () => {
  const server = serverStream();
  let h = harness([server.response]);
  await tick();
  server.send("event: ready\n\nevent: gone\n\n");
  await tick(); await tick();
  assert.equal(h.gone(), 1);
  assert.deepEqual(h.timers.delays(), []);
  h.doc.setVisibility("hidden");
  h.doc.setVisibility("visible");
  await tick();
  assert.equal(h.requests.length, 1, "a revoked stream is never reopened");

  h = harness([{ ok: false, status: 404 }]);
  await tick(); await tick();
  assert.equal(h.gone(), 1);
  assert.deepEqual(h.timers.delays(), []);

  h = harness([{ ok: false, status: 401 }]);
  await tick(); await tick();
  assert.equal(h.gone(), 0);
  assert.deepEqual(h.timers.delays(), [], "an expired session is the reload's to fix, not a retry loop's");
});

test("a stream that goes silent past the keep-alive deadline is dropped and reopened", async () => {
  const first = serverStream();
  const second = serverStream();
  const h = harness([first.response, second.response]);
  await tick();
  first.send("event: ready\n\n");
  await tick();
  assert.equal(h.feed.connected(), true);
  assert.deepEqual(h.timers.delays(), [45000], "armed while the stream is open");

  first.send(": ping\n\n");
  await tick();
  assert.deepEqual(h.timers.delays(), [45000], "a keep-alive resets it rather than adding another");

  // Half-open: nothing more arrives, and nothing ends or errors.
  h.timers.fire();
  await tick(); await tick();
  assert.equal(h.requests[0].signal.aborted, true);
  assert.equal(h.feed.connected(), false, "so the page's fallback poll runs again");
  assert.deepEqual(h.timers.delays(), [1000]);

  h.timers.fire();
  await tick();
  second.send("event: ready\n\n");
  await tick();
  assert.equal(h.feed.connected(), true);
  assert.equal(h.changes(), 2, "reconnecting catches up");
});

test("a setup signal checks access without triggering a data resync", async () => {
  const server = serverStream();
  const h = harness([server.response]);
  await tick();
  server.send("event: ready\n\nevent: setup\n\n");
  await tick();
  assert.equal(h.changes(), 1);
  assert.equal(h.setup(), 2, "catch-up and setup event");
  server.send("event: state\n\n");
  await tick();
  assert.equal(h.changes(), 2);
  assert.equal(h.setup(), 2);
  h.feed.stop();
});
