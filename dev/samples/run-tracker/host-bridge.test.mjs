// The run tracker's host bridge, exercised against the real runtime.
//
// `portable.test.mjs` calls the handlers directly. This file is the other half
// of the same document: it loads the shipped runtime with a hosted bootstrap,
// plays the host page across a real MessageChannel, and drives the form path the
// person uses. What it asserts is the queue behaviour a person would notice:
//
//   - an action entered before the first snapshot is held and committed once a
//     revision exists, instead of being written to legacy storage;
//   - a queue of two actions commits in order, the second on top of the revision
//     the first produced;
//   - a commit whose answer is lost is offered again after a rehandshake, under
//     the same operation id;
//   - a conflict is only re-run automatically when the action and the source are
//     the ones that produced the operation; anything else stays held until the
//     person recovers or discards it;
//   - a reloaded document takes the host's durable queue back and rebases it,
//     or holds it when the source or the action moved.
//
// The host here answers what the real page answers (format §5.2). Reading the
// rendered regions is how the test sees what the person sees.
import { test, afterEach } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { MessageChannel } from "node:worker_threads";
import vm from "node:vm";

const artifact = readFileSync(new URL("artifact.html", import.meta.url), "utf8");
const runtimeSource = readFileSync(
  new URL("../../../internal/portableactions/assets/runtime.js", import.meta.url), "utf8");

const ARTIFACT_ID = "art-1";
const API_ORIGIN = "https://app.example";
const CHANNEL = "viewer-channel-art-1";
const STATE_KEY = "exhibit.run-tracker.v1";
const SOURCE = "source-1";

const settle = () => new Promise((resolve) => setTimeout(resolve, 5));

// Every port a test opens is closed when it ends. An open MessagePort is a live
// handle, and a suite that leaves one behind never exits.
const openPorts = [];
afterEach(() => {
  while (openPorts.length) {
    try { openPorts.pop().close(); } catch { /* already closed by the runtime */ }
  }

});
const flush = async () => { for (let i = 0; i < 6; i++) await settle(); };

function manifestSource() {
  const match = artifact.match(/<script type="application\/json" id="exhibit-portable-manifest">([\s\S]*?)<\/script>/);
  assert.ok(match, "artifact.html must declare a portable manifest");
  return match[1];
}

function appSource() {
  const scripts = [...artifact.matchAll(/<script>([\s\S]*?)<\/script>/g)];
  assert.ok(scripts.length >= 1, "artifact.html must ship an app script");
  return scripts[scripts.length - 1][1];
}

// regionElement is one declared target. The renderers draw into the element's
// markup, so reading innerHTML after a paint is how a test sees the view.
function regionElement(selector) {
  return {
    id: selector.replace(/^#/, ""),
    innerHTML: "",
    textContent: "",
    hidden: false,
    clientWidth: 640,
    children: [],
    style: {},
    dataset: {},
    addEventListener() {},
    removeEventListener() {},
    querySelector() { return null; },
    querySelectorAll() { return []; },
    appendChild(child) { this.children.push(child); return child; },
    setAttribute() {},
    removeAttribute() {},
    getAttribute() { return null; },
    focus() {}
  };
}

// loadHosted builds one document in the frame: a bootstrap naming its host, and
// the real runtime plus the artifact's own script in a vm. There is no DOM and
// no network, which is the point — the runtime may ask its host for state, and
// the host in this file is the test.
function loadHosted() {
  const elements = new Map();
  const elementFor = (selector) => {
    if (!elements.has(selector)) elements.set(selector, regionElement(selector));
    return elements.get(selector);
  };

  const parent = {
    posted: [],
    postMessage(message) { this.posted.push(message); }
  };

  const storage = new Map();
  const localStorage = {
    getItem(key) { return storage.has(key) ? storage.get(key) : null; },
    setItem(key, value) { storage.set(key, value); }
  };

  const htmx = {
    registerExtension(name, extension) { htmx[name] = extension; }
  };

  const listeners = {};
  const sandbox = {
    console,
    URL,
    URLSearchParams,
    Response,
    FormData,
    Blob,
    MessageChannel,
    // An unref'd timer must not keep the test process alive when a document
    // never receives a snapshot; the hello backoff is real time otherwise.
    setTimeout(fn, ms) {
      const timer = setTimeout(fn, ms);
      if (typeof timer.unref === "function") timer.unref();
      return timer;
    },
    clearTimeout,
    localStorage,
    htmx,
    parent,
    addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
    removeEventListener(type, fn) {
      listeners[type] = (listeners[type] || []).filter((candidate) => candidate !== fn);
    },
    document: {
      readyState: "complete",
      baseURI: "https://render.example/a/demo",
      body: { appendChild() {} },
      addEventListener() {},
      getElementById(id) {
        if (id === "exhibit-portable-manifest") return { textContent: manifestSource() };
        return elementFor("#" + id);
      },
      querySelector(selector) { return elementFor(selector); },
      createElement() { return regionElement("div"); }
    }
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  sandbox.ExhibitPortableBootstrap = {
    mode: "hosted",
    artifactId: ARTIFACT_ID,
    apiOrigin: API_ORIGIN,
    channel: CHANNEL,
    sourceRevision: SOURCE
  };

  vm.createContext(sandbox);
  vm.runInContext(runtimeSource, sandbox, { filename: "runtime.js" });
  vm.runInContext(appSource(), sandbox, { filename: "artifact-app.js" });

  return {
    sandbox,
    htmx,
    parent,
    storage,
    element: elementFor,
    // deliver is the window boundary: the host prompting the frame, or offering
    // it a port. A real browser fires these asynchronously; the ports below are
    // real MessageChannels, so their messages are asynchronous regardless.
    deliver(event) {
      for (const fn of listeners.message || []) fn(event);
    }
  };
}

// handshake plays the host page: answer the frame's hello with a port, check the
// document proved its channel, and return the host end of the conversation.
async function handshake(env, { epoch, reannounce = false } = {}) {
  if (reannounce) {
    // A load retired the host's port. The stateless prompt is the only window
    // message, and the document that holds the channel answers it.
    env.deliver({
      origin: API_ORIGIN,
      source: env.parent,
      data: { __exhibitPortable: true, artifactId: ARTIFACT_ID, type: "reconnect" },
      ports: []
    });
    await flush();
  }
  assert.ok(env.parent.posted.some((message) => message.type === "hello"),
    "the frame announces itself over the window");

  const channel = new MessageChannel();
  const port = channel.port1;
  const inbox = [];
  port.onmessage = (event) => inbox.push(event.data);
  port.start();
  // An open MessagePort is a live handle, and a suite that leaves one behind
  // never exits. `afterEach` closes every port a test opened.
  openPorts.push(port, channel.port2);

  env.deliver({
    origin: API_ORIGIN,
    source: env.parent,
    data: { __exhibitPortable: true, artifactId: ARTIFACT_ID, type: "port", epoch },
    ports: [channel.port2]
  });
  await flush();

  const ready = inbox.find((message) => message.type === "ready");
  assert.ok(ready, "the frame proves its channel on the port it was offered");
  assert.equal(ready.channel, CHANNEL);

  return {
    epoch,
    inbox,
    commits() { return inbox.filter((message) => message.type === "commit"); },
    of(type) { return inbox.filter((message) => message.type === type); },
    async post(message) {
      port.postMessage({ __exhibitPortable: true, artifactId: ARTIFACT_ID, epoch, ...message });
      await flush();
    },
    close() { port.close(); }
  };
}

// submit drives the htmx form path: the runtime answers the request from its own
// state and hands htmx a local response, exactly as a real form submit does.
function submit(env, action, fields) {
  const ctx = {
    request: { action: "/portable/action/" + action, body: new URLSearchParams(fields) },
    target: "#history",
    fetch: null
  };
  env.htmx.portable.htmx_before_request(null, { ctx });
  assert.ok(ctx.fetch, "the runtime answers a portable action locally");
  return ctx;
}

const snapshot = (revision, runs, sourceRevision = SOURCE) => ({
  type: "snapshot",
  revision,
  sourceRevision,
  state: { runs },
  stateKey: STATE_KEY
});

const run = (env) => env.element("#history").innerHTML;

test("an input entered before the first snapshot is held, not written to legacy storage", async () => {
  const env = loadHosted();
  submit(env, "log_run", { distance: "5", unit: "km", note: "Early run" });
  await flush();

  assert.equal(env.storage.size, 0,
    "a hosted document holds the command instead of writing a key the board never reads");

  const host = await handshake(env, { epoch: 1 });
  assert.equal(host.commits().length, 0, "nothing is committed before there is a revision to commit against");

  await host.post(snapshot("3", []));

  const [commit] = host.commits();
  assert.ok(commit, "the held command is offered once the snapshot gives it a revision");
  assert.equal(commit.baseRevision, "3");
  assert.equal(commit.sourceRevision, SOURCE, "the commit is pinned to the source this document was rendered from");
  assert.equal(commit.action, "log_run");
  assert.equal(commit.actionVersion, 1);
  assert.match(commit.today, /^\d{4}-\d{2}-\d{2}$/, "the admission date travels with the command");
  assert.deepEqual(commit.args, { distance: 5, unit: "km", date: "", note: "Early run" });
  assert.deepEqual(commit.state.runs.map((row) => row.note), ["Early run"]);
  assert.ok(run(env).includes("Early run"), "and it is what the person already sees");
});

test("two actions queue in order, the second rebased onto the revision the first produced", async () => {
  const env = loadHosted();
  const host = await handshake(env, { epoch: 1 });
  await host.post(snapshot("3", []));

  submit(env, "log_run", { distance: "5", unit: "km", note: "First" });
  await flush();
  const [first] = host.commits();
  assert.ok(first, "the first action is sent");

  // The person acts again before the first answer arrives. The second command is
  // computed on top of the first and must not be sent until the first is done.
  submit(env, "log_run", { distance: "3", unit: "km", note: "Second" });
  await flush();
  assert.equal(host.commits().length, 1, "one commit is in flight at a time");

  await host.post({ type: "committed", operationId: first.operationId, revision: "4", state: first.state });

  const [second] = host.commits().slice(1);
  assert.ok(second, "the queued action follows the acknowledgement");
  assert.equal(second.baseRevision, "4",
    "it names the revision the first produced, which is the base its document was computed on");
  assert.notEqual(second.operationId, first.operationId);
  assert.deepEqual(second.state.runs.map((row) => row.note).sort(), ["First", "Second"]);

  await host.post({ type: "committed", operationId: second.operationId, revision: "5", state: second.state });

  assert.equal(host.commits().length, 2, "both commands were sent exactly once");
  assert.ok(run(env).includes("First"));
  assert.ok(run(env).includes("Second"), "neither change disappears while the other is acknowledged");
});

test("a commit whose answer is lost is offered again after a rehandshake, under the same id", async () => {
  const env = loadHosted();
  const first = await handshake(env, { epoch: 1 });
  await first.post(snapshot("3", []));

  submit(env, "log_run", { distance: "4", unit: "km", note: "Lost answer" });
  await flush();
  const [sent] = first.commits();
  assert.ok(sent);

  // The frame's load retired the port before the answer arrived. The host asks
  // the document to announce itself; it earns a new port and a new snapshot.
  const second = await handshake(env, { epoch: 2, reannounce: true });
  assert.equal(second.commits().length, 0, "a rehandshake alone sends nothing");

  await second.post(snapshot("3", []));

  const [again] = second.commits();
  assert.ok(again, "the held operation is offered again on the verified port");
  assert.equal(again.operationId, sent.operationId,
    "the same operation id, which is what makes the server answer with the landed revision");
  assert.equal(again.baseRevision, "3");
  assert.equal(again.today, sent.today, "the command is unchanged, not rebuilt");
  assert.deepEqual(again.state, sent.state);
});

test("a conflict from an older source is held, and only an explicit recover re-runs it", async () => {
  const env = loadHosted();
  const host = await handshake(env, { epoch: 1 });
  await host.post(snapshot("3", [], SOURCE));

  submit(env, "log_run", { distance: "5", unit: "km", note: "From the older source" });
  await flush();
  const [sent] = host.commits();

  // The artifact's code changed before this commit landed. It is retryable in
  // principle, but not under a source that did not run it.
  await host.post({
    type: "conflict",
    operationId: sent.operationId,
    revision: "4",
    state: { runs: [] },
    sourceRevision: "source-2",
    retryable: true,
    reason: "source_conflict"
  });

  assert.equal(host.commits().length, 1,
    "an operation built by older action code is never re-run without asking");
  assert.ok(run(env).includes("From the older source"), "the person's change stays visible while it is held");

  await host.post({ type: "recover", operationIds: [sent.operationId] });

  const [recovered] = host.commits().slice(1);
  assert.ok(recovered, "recover applies the held work to the artifact as it is now");
  assert.equal(recovered.operationId, sent.operationId);
  assert.equal(recovered.baseRevision, "4");
  assert.equal(recovered.sourceRevision, "source-2", "and it is pinned to the source that will run it");
  assert.equal(recovered.actionVersion, 1);
  assert.deepEqual(recovered.state.runs.map((row) => row.note), ["From the older source"]);
});

test("a conflict on an action without replay waits for the person", async () => {
  const env = loadHosted();
  const host = await handshake(env, { epoch: 1 });
  await host.post(snapshot("3", []));

  submit(env, "log_run", { distance: "5", unit: "km", note: "Needs a decision" });
  await flush();
  const [sent] = host.commits();

  await host.post({
    type: "conflict",
    operationId: sent.operationId,
    revision: "4",
    state: { runs: [{ id: "remote", date: "2026-08-01", km: 2, note: "Remote" }] },
    sourceRevision: SOURCE,
    retryable: false,
    reason: "state_conflict"
  });

  assert.equal(host.commits().length, 1, "a non-replayable operation is not re-run on its own");
  assert.ok(run(env).includes("Needs a decision"));
  assert.ok(run(env).includes("Remote"), "the authoritative data is rendered behind the held change");

  await host.post({ type: "discarded", operationId: sent.operationId });

  assert.ok(!run(env).includes("Needs a decision"),
    "discarding drops the held change and leaves the committed document");
  assert.ok(run(env).includes("Remote"));
});

test("a reloaded document rebases a replayable operation the host hands back", async () => {
  const env = loadHosted();
  const host = await handshake(env, { epoch: 1 });
  await host.post(snapshot("4", [{ id: "remote", date: "2026-08-01", km: 2, note: "Remote" }], SOURCE));

  // A record written by the previous document: computed against revision 3,
  // which has since moved to 4. log_run declares retry: replay, and the source
  // is the one that produced it, so it may move with the snapshot.
  await host.post({
    type: "pending",
    operations: [{
      operationId: "op-before-reload",
      action: "log_run",
      actionVersion: 1,
      args: { distance: 6, unit: "km", date: "", note: "Before reload" },
      date: "2026-08-01",
      today: "2026-08-01",
      baseRevision: "3",
      sourceRevision: SOURCE,
      document: { runs: [{ id: "op-before-reload", date: "2026-08-01", km: 6, note: "Before reload" }] },
      retry: "replay",
      actionHash: "hash",
      status: "queued"
    }]
  });

  const [rebased] = host.commits();
  assert.ok(rebased, "a replayable record is offered again at the revision the document has");
  assert.equal(rebased.operationId, "op-before-reload");
  assert.equal(rebased.baseRevision, "4");
  assert.equal(rebased.sourceRevision, SOURCE);
  assert.equal(rebased.today, "2026-08-01", "the original admission date survives the reload");
  assert.deepEqual(rebased.args, { distance: 6, unit: "km", date: "", note: "Before reload" });
  assert.deepEqual(rebased.state.runs.map((row) => row.note).sort(), ["Before reload", "Remote"]);
});

test("a reloaded operation from an older source is held until the person recovers it", async () => {
  const env = loadHosted();
  const host = await handshake(env, { epoch: 1 });
  await host.post(snapshot("4", [{ id: "remote", date: "2026-08-01", km: 2, note: "Remote" }], "source-2"));

  const record = {
    operationId: "op-old-source",
    action: "log_run",
    actionVersion: 1,
    args: { distance: 6, unit: "km", date: "", note: "Older source run" },
    date: "2026-08-01",
    today: "2026-08-01",
    baseRevision: "4",
    sourceRevision: SOURCE,
    document: { runs: [{ id: "op-old-source", date: "2026-08-01", km: 6, note: "Older source run" }] },
    retry: "replay",
    actionHash: "hash",
    status: "queued"
  };
  await host.post({ type: "pending", operations: [record] });

  assert.equal(host.commits().length, 0,
    "the base matches, but the code that produced the command is gone, so it is the person's call");
  assert.ok(run(env).includes("Older source run"));

  await host.post({ type: "recover", operationIds: [record.operationId] });

  const [recovered] = host.commits();
  assert.ok(recovered);
  assert.equal(recovered.operationId, record.operationId);
  assert.equal(recovered.sourceRevision, "source-2");
  assert.equal(recovered.baseRevision, "4");
  assert.deepEqual(recovered.state.runs.map((row) => row.note).sort(), ["Older source run", "Remote"]);
});

test("a recovery the person already asked for survives a reload", async () => {
  const env = loadHosted();
  const host = await handshake(env, { epoch: 1 });
  await host.post(snapshot("4", [], "source-2"));

  // The person pressed Retry on a held record; the page reloaded before the
  // frame could run it. The decision travels with the record, so the new
  // document applies it instead of asking again.
  await host.post({
    type: "pending",
    operations: [{
      operationId: "op-recovered",
      action: "log_run",
      actionVersion: 1,
      args: { distance: 7, unit: "km", date: "", note: "Recovered after reload" },
      date: "2026-08-01",
      today: "2026-08-01",
      baseRevision: "4",
      sourceRevision: SOURCE,
      document: { runs: [] },
      retry: "replay",
      actionHash: "hash",
      status: "queued",
      recovered: true
    }]
  });

  const [commit] = host.commits();
  assert.ok(commit, "the explicit decision to apply it under the current source is honoured");
  assert.equal(commit.operationId, "op-recovered");
  assert.equal(commit.sourceRevision, "source-2");
  assert.equal(commit.baseRevision, "4");
  assert.deepEqual(commit.state.runs.map((row) => row.note), ["Recovered after reload"]);
});

test("nothing is sent before the document has proved its channel", async () => {
  const env = loadHosted();
  submit(env, "log_run", { distance: "5", unit: "km", note: "Unproven" });
  await flush();

  assert.equal(env.parent.posted.filter((message) => message.type === "commit").length, 0,
    "commits travel the verified port, never the window");
  assert.equal(env.storage.size, 0);
});


