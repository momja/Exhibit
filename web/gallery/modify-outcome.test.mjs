/* Package E of modify mode (Exh-64uv): outcomes, preview refresh and Undo,
 * driven the way the shell drives them.
 *
 * The three claims this file exists for cannot be established by reading a file.
 *
 *   - Only a settled save reloads the preview, and only the same frame — while
 *     marking it happens straight away, in Use it waits for a tap, and a state
 *     change never navigates.
 *   - Undo is offered only when the version history proves this session wrote
 *     every version between the baseline and the head, and the newest is still
 *     current. A wrong "yes" restores somebody else's work.
 *   - Nothing is announced as saved on the strength of anything but the event
 *     accounting the session handed over.
 *
 * The module is loaded from web/gallery (its source), because new files are
 * wired into the asset build by the lead and this test must run before that.
 * detail.js's half of the contract — the reload adapter — is loaded the same way
 * and driven through the document event, since which frame it navigates and when
 * it refuses are this page's decisions, not this module's.
 */
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { loadPageScript, nativeDialog, mockPreview } from "./testdom.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const OUTCOME_JS = path.join(here, "modify-outcome.js");
const DETAIL_JS = path.join(here, "detail.js");
const STATE_API_JS = path.join(here, "state-api.js");

const ID = "art-1";
const OPEN_URL = "/artifacts/art-1/open";
const HEAD_URL = "/api/artifacts/art-1";
const VERSIONS_URL = HEAD_URL + "/versions";
const RESTORE_URL = VERSIONS_URL + "/7/restore";
const VERSIONS_PANEL = "/artifacts/art-1/edit#versions-panel";

// What the shell renders: the notice starts hidden and its actions appear only
// when they are live. Without this, "the action is not offered" would be a claim
// the harness itself made false.
const HIDDEN = {
  "modify-notice": { hidden: true },
  "modify-view-changes": { hidden: true },
  "modify-load-update": { hidden: true },
  "modify-undo": { hidden: true },
  "modify-dismiss": { hidden: true },
  "modify-versions-link": { hidden: true },
  "modify-undo-dialog": { open: false }
};

// A routed stand-in for api.js: queued answers cannot express "the artifact GET,
// then the version list, then the restore", and those three are the whole subject
// of this file. An unrouted call answers 404 so a mistake looks like a mistake.
function apiStub(routes) {
  const calls = [];
  const apiFetch = (requestPath, options = {}) => {
    const method = options.method || "GET";
    calls.push({ path: requestPath, method });
    const route = routes.find(candidate =>
      candidate.path === requestPath && (candidate.method || "GET") === method);
    return Promise.resolve(route ? route.respond() : { ok: false, status: 404, json: async () => ({}) });
  };
  return { apiFetch, calls };
}

const artifactAt = seq => () => ({ ok: true, status: 200, json: async () => ({ version_seq: seq }) });
const versionsFrom = versions => () => ({ ok: true, status: 200, json: async () => ({ versions }) });
const failed = status => () => ({ ok: false, status, json: async () => ({}) });
const route = (requestPath, respond, method = "GET") => ({ path: requestPath, method, respond });

// Version rows in the shape GET /versions returns: newest first, one current.
function versionsOf(...rows) {
  return versionsFrom(rows.map(row => ({
    seq: row.seq,
    origin: row.origin || "agent",
    session_id: row.session ?? "s1",
    current: row.current === true
  })));
}

function markSnapshot({ generation = 1, versionSeq = 7, marks = [] } = {}) {
  return { getState: () => ({ generation, versionSeq, marks }) };
}

// The notice's own timers are the only thing in this file a test must not wait
// for, so they run from a list instead of a clock.
function timers(page) {
  const pending = [];
  page.context.setTimeout = (callback, delay) => {
    pending.push({ callback, delay });
    return pending.length;
  };
  page.context.clearTimeout = id => { if (id) pending[id - 1] = null; };
  return {
    delays: () => pending.filter(Boolean).map(timer => timer.delay),
    run: async () => {
      const due = pending.splice(0).filter(Boolean);
      for (const timer of due) timer.callback();
      await Promise.resolve();
    }
  };
}

async function mount({
  routes = [], intent = "use", surface = "artifact", marks = markSnapshot(),
  openConversation = null, adapter = null, versionSeq = undefined
} = {}) {
  const api = apiStub(routes);
  const page = loadPageScript([], { apiFetch: api.apiFetch, apiStateFetch: api.apiFetch }, HIDDEN);
  const dialog = nativeDialog(page, page.byId("modify-undo-dialog"),
    [page.byId("modify-undo-confirm"), page.byId("modify-undo-cancel")]);
  dialog.querySelector = selector =>
    selector === "[data-permission-status]" ? page.byId("modify-undo-status") : null;

  // The shell's root carries the two states E reads at the moment a turn
  // settles, and the preview requests it answers for the test.
  const root = { dataset: { intent, surface, ...(versionSeq === undefined ? {} : { versionSeq: String(versionSeq) }) } };
  const requests = [];
  page.document.addEventListener("exhibit:modify-preview-request", event => {
    requests.push({ kind: event.detail.kind, artifactId: event.detail.artifactId });
    event.detail.response = Promise.resolve(adapter ? adapter(event.detail.kind) : "ignored");
  });

  const { connectModifyOutcome } = await page.loadModule(OUTCOME_JS);
  const outcome = connectModifyOutcome({
    root, frame: page.frame, artifactId: ID, marks, openConversation
  });
  return { ...page, api, outcome, root, requests, dialog, clock: timers(page) };
}

const done = (overrides = {}) => ({
  draftId: "d1", sessionId: "s1", startSeq: 7, artifactSaved: false,
  widgetSaved: false, stateChanged: false, permissionSaved: false, themeSaved: false, outcome: "done", complete: true,
  anchor: "m1", ...overrides
});

// --- admission -----------------------------------------------------------

test("beforeSend records the version this send starts from", async () => {
  const { outcome, api } = await mount({ routes: [route(HEAD_URL, artifactAt(7))] });

  const admission = await outcome.beforeSend({ id: "d1", text: "rename it" });

  assert.deepEqual({ ...admission }, { headSeq: 7, frameCurrent: true });
  assert.deepEqual(api.calls.map(call => call.method + " " + call.path), ["GET " + HEAD_URL],
    "the baseline comes from the owner artifact read, not from the frame");
});

test("a failed head read blocks the send with something to try again", async () => {
  const { outcome } = await mount({ routes: [route(HEAD_URL, failed(500))] });

  await assert.rejects(
    () => outcome.beforeSend({ id: "d1", text: "rename it" }),
    /Could not check the artifact’s current version/);
});

test("a mark from a preview that has since reloaded is not sent", async () => {
  const { outcome } = await mount({
    routes: [route(HEAD_URL, artifactAt(7))],
    marks: markSnapshot({ generation: 3, versionSeq: 7, marks: [{ id: "m1", generation: 3 }] })
  });

  await assert.rejects(
    () => outcome.beforeSend({
      id: "d1", text: "", frameGeneration: 2, frameVersionSeq: 7, marks: [{ id: "m1" }]
    }),
    /Mark it again: it no longer points at what is on screen/);
});

test("several stale marks are named together, and the warning agrees with them", async () => {
  const { outcome } = await mount({
    routes: [route(HEAD_URL, artifactAt(7))],
    marks: markSnapshot({ generation: 3, versionSeq: 7, marks: [{ id: "m1", generation: 3 }, { id: "m2", generation: 3 }] })
  });

  await assert.rejects(
    () => outcome.beforeSend({
      id: "d1", text: "", frameGeneration: 2, frameVersionSeq: 7,
      marks: [{ id: "m1", number: 1 }, { id: "m2", number: 2 }]
    }),
    /Mark 1 and 2 again: they no longer point at what is on screen/);
});

test("a render pinned to an older version blocks the marked send even with no local save", async () => {
  const { outcome } = await mount({
    routes: [route(HEAD_URL, artifactAt(9))],
    marks: markSnapshot({ generation: 2, versionSeq: 7, marks: [{ id: "m1", generation: 2 }] })
  });

  await assert.rejects(
    () => outcome.beforeSend({
      id: "d1", text: "", frameGeneration: 2, frameVersionSeq: 7, marks: [{ id: "m1" }]
    }),
    /The preview changed\. Load the update and mark it again/);
});

test("a mark whose target has detached blocks the send and keeps the notes", async () => {
  const { outcome } = await mount({
    routes: [route(HEAD_URL, artifactAt(7))],
    marks: markSnapshot({ generation: 2, versionSeq: 7, marks: [{ id: "m1", generation: 2, detached: true }] })
  });

  await assert.rejects(
    () => outcome.beforeSend({
      id: "d1", text: "rename", frameGeneration: 2, frameVersionSeq: 7, marks: [{ id: "m1" }]
    }),
    /Mark it again/);
});

test("a text-only send needs no frame match, so it rides a stale preview", async () => {
  const { outcome } = await mount({
    routes: [route(HEAD_URL, artifactAt(8))],
    marks: markSnapshot({ generation: 5, versionSeq: 3 })
  });

  const admission = await outcome.beforeSend({ id: "d2", text: "make the list sortable" });

  assert.deepEqual({ ...admission }, { headSeq: 8, frameCurrent: true });
});

test("a slow preview permits text follow-ups, holds marks and cannot overwrite the next turn", async () => {
  let release = () => {};
  const page = await mount({
    intent: "modify",
    routes: [route(HEAD_URL, artifactAt(8)), route(VERSIONS_URL, versionsOf({seq: 8, current: true}, {seq: 7}))],
    adapter: () => new Promise(resolve => { release = resolve; })
  });

  const result = page.outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1 }));

  await assert.rejects(
    () => page.outcome.beforeSend({ id: "d2", text: "the next change", marks: [{ id: "m1" }] }),
    /Wait for the current restore or refresh to finish/,
    "a send during the reload would capture a document that is being replaced");

  page.outcome.setRun({ phase: "sending" });
  const next = await page.outcome.beforeSend({ id: "d2", text: "the next change" });
  assert.equal(next.headSeq, 8);
  release("requested");
  await result;
  await page.clock.run();
  assert.equal(page.byId("modify-notice").hidden, false);
  assert.equal(page.byId("modify-undo").hidden, true);
  assert.match(page.byId("modify-status").textContent, /Working/);
});

// --- progress and outcomes ----------------------------------------------

test("a running turn is one status line with the stage it is on", async () => {
  const { outcome, byId } = await mount();

  outcome.setRun({ phase: "working", stageLabel: "Editing the artifact" });

  assert.equal(byId("modify-notice").hidden, false);
  assert.equal(byId("modify-status").textContent, "Working… Editing the artifact");
  assert.equal(byId("modify-notice").dataset.tone, "working");
  assert.equal(byId("modify-dismiss").hidden, true, "a running turn is stopped in the conversation");
});

test("a save in Use offers the update instead of taking the person's unsaved work", async () => {
  const { outcome, byId, requests } = await mount({ intent: "use" });

  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1 }));

  assert.equal(byId("modify-status").textContent, "Change saved");
  assert.equal(byId("modify-load-update").hidden, false);
  assert.deepEqual(requests, [], "nothing navigates until the person asks");
});

test("a save while marking reloads the same frame straight away", async () => {
  const { outcome, byId, requests } = await mount({ intent: "modify", adapter: () => "requested" });

  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1 }));

  assert.deepEqual(requests, [{ kind: "source", artifactId: ID }]);
  assert.equal(byId("modify-load-update").hidden, true, "there is nothing left to load");
  assert.equal(byId("modify-status").textContent, "Change saved");
});

test("an open conversation counts as marking, so it reloads too", async () => {
  const { outcome, requests } = await mount({ intent: "use", surface: "conversation", adapter: () => "requested" });

  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1 }));

  assert.deepEqual(requests.map(request => request.kind), ["source"]);
});

test("a saved-data change asks for the resync handshake and never navigates", async () => {
  const { outcome, requests, byId } = await mount({ intent: "modify", adapter: () => "requested" });

  await outcome.showResult(done({ stateChanged: true }));

  assert.deepEqual(requests.map(request => request.kind), ["state"]);
  assert.equal(byId("modify-status").textContent, "Change saved",
    "saved data is a save, even though the body did not change");
  assert.equal(byId("modify-load-update").hidden, true);
});

test("a widget-only save needs no new document", async () => {
  const { outcome, requests, byId } = await mount({ intent: "modify", adapter: () => "requested" });

  await outcome.showResult(done({ widgetSaved: true }));

  assert.deepEqual(requests, []);
  assert.equal(byId("modify-status").textContent, "Change saved");
});

test("a saved permission has its own receipt and never offers version Undo or reload", async () => {
  const { outcome, requests, byId } = await mount({ intent: "modify" });
  await outcome.showResult(done({ artifactSaved: false, permissionSaved: true }));
  assert.equal(byId("modify-status").textContent, "Permission saved");
  assert.equal(byId("modify-undo").hidden, true);
  assert.deepEqual(requests, []);
});

test("a theme change uses the refresh policy and skips an unchanged theme", async () => {
  const { outcome, requests, byId, document } = await mount({
    intent: "modify",
    adapter: () => "unchanged"
  });

  await document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });

  assert.deepEqual(requests.map(request => request.kind), ["theme"]);
  assert.equal(byId("modify-load-update").hidden, true);
});

test("a forced question conversation in Use mode does not authorize replacement", async () => {
  const { root, document, requests, byId } = await mount({
    intent: "use",
    surface: "conversation",
    adapter: () => "requested"
  });
  root.dataset.forced = "true";

  await document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });

  assert.deepEqual(requests, []);
  assert.equal(byId("modify-load-update").hidden, false);
  assert.equal(byId("modify-load-update").textContent, "Load update");
});

test("an observer theme update survives the working notice settling", async () => {
  const { outcome, document, byId } = await mount({
    intent: "use",
    surface: "artifact",
    adapter: () => "requested"
  });
  outcome.setRun({ phase: "working" });
  assert.equal(byId("modify-notice").hidden, false);

  await document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  outcome.setRun({ phase: "idle" });

  assert.equal(byId("modify-notice").hidden, false);
  assert.equal(byId("modify-status").textContent, "Theme saved");
  assert.equal(byId("modify-load-update").hidden, false);
  assert.equal(byId("modify-load-update").textContent, "Load update");
});

test("a successful theme reload keeps the rendered version for settlement checks", async () => {
  const { outcome, document, byId, requests } = await mount({
    intent: "modify",
    surface: "conversation",
    versionSeq: 7,
    adapter: () => "requested"
  });

  await document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  assert.deepEqual(requests.map(request => request.kind), ["theme"]);
  await outcome.showResult(done({ themeSaved: true }));
  assert.equal(byId("modify-load-update").hidden, true);
});

test("a pending theme update survives Continue working and idle transitions", async () => {
  const { outcome, document, byId } = await mount({
    intent: "use",
    surface: "artifact",
    adapter: () => "unchanged"
  });
  outcome.setRun({ phase: "working" });
  await document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  outcome.setRun({ phase: "working" });
  outcome.setRun({ phase: "idle" });
  assert.equal(byId("modify-notice").hidden, false);
  assert.equal(byId("modify-status").textContent, "Theme saved");
  assert.equal(byId("modify-load-update").hidden, false);
});

test("a confirmed source reload keeps its rendered version for later settlement checks", async () => {
  const mounted = await mount({
    intent: "modify",
    surface: "conversation",
    versionSeq: 7,
    routes: [route(HEAD_URL, artifactAt(8))],
    adapter: kind => {
      if (kind === "source") {
        mounted.frame.dataset.renderedVersion = "8";
        return "requested";
      }
      return "unchanged";
    }
  });
  await mounted.outcome.showResult(done({ artifactSaved: true }));
  assert.deepEqual(mounted.requests.map(request => request.kind), ["source"]);
  await mounted.document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  await mounted.outcome.refreshExternalChange();
  assert.deepEqual(mounted.requests.map(request => request.kind), ["source", "theme"],
    "settlement must not start another source reload for the version already rendered");
});

test("a theme refresh that confirms the save version prevents a duplicate source reload", async () => {
  const mounted = await mount({
    intent: "modify",
    surface: "conversation",
    versionSeq: 7,
    routes: [route(HEAD_URL, artifactAt(7))],
    adapter: kind => {
      if (kind === "theme") mounted.frame.dataset.renderedVersion = "7";
      return "requested";
    }
  });

  await mounted.document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  await mounted.outcome.showResult(done({ artifactSaved: true }));

  assert.deepEqual(mounted.requests.map(request => request.kind), ["theme"],
    "the confirmed theme reload already carries the saved version");
});

test("a settlement during a theme refresh waits for it instead of reloading source", async () => {
  let releaseTheme;
  let themeStarted;
  const started = new Promise(resolve => { themeStarted = resolve; });
  const mounted = await mount({
    intent: "modify",
    surface: "conversation",
    versionSeq: 7,
    routes: [route(HEAD_URL, artifactAt(8))],
    adapter: kind => {
      if (kind !== "theme") return "requested";
      themeStarted();
      return new Promise(resolve => {
        releaseTheme = () => {
          mounted.frame.dataset.renderedVersion = "8";
          resolve("requested");
        };
      });
    }
  });

  mounted.document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  await started;
  const settling = mounted.outcome.showResult(done({ artifactSaved: true }));
  await Promise.resolve();
  await Promise.resolve();
  releaseTheme();
  await settling;

  assert.deepEqual(mounted.requests.map(request => request.kind), ["theme"],
    "the in-flight theme reload confirms the saved version before settlement checks");
});

test("a second theme change during a refresh queues its own check", async () => {
  let releaseFirst;
  let themeCalls = 0;
  const mounted = await mount({
    intent: "modify",
    adapter: kind => {
      if (kind !== "theme") return "ignored";
      themeCalls++;
      if (themeCalls === 1) {
        return new Promise(resolve => {
          releaseFirst = () => resolve("requested");
        });
      }
      return "requested";
    }
  });

  mounted.document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  await Promise.resolve();
  await Promise.resolve();
  mounted.document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  await Promise.resolve();
  assert.equal(themeCalls, 1);
  assert.equal(typeof releaseFirst, "function");
  releaseFirst();
  for (let i = 0; i < 20 && themeCalls < 2; i++) await Promise.resolve();
  assert.deepEqual(mounted.requests.map(request => request.kind), ["theme", "theme"],
    "the newer theme save is checked after the first refresh ends");
  assert.equal(mounted.byId("modify-load-update").hidden, true);
});

test("theme choices keep offering and loading after a manual Use reload", async () => {
  const { document, byId, requests } = await mount({
    intent: "use",
    adapter: () => "requested"
  });

  await document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  assert.equal(byId("modify-load-update").hidden, false);
  await byId("modify-load-update").click();
  assert.deepEqual(requests.map(request => request.kind), ["theme"]);
  assert.equal(byId("modify-load-update").hidden, true);

  await document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  assert.deepEqual(requests.map(request => request.kind), ["theme"],
    "a later save in Use waits for another deliberate load");
  assert.equal(byId("modify-load-update").hidden, false);
  await byId("modify-load-update").click();
  assert.deepEqual(requests.map(request => request.kind), ["theme", "theme"]);
  assert.equal(byId("modify-load-update").hidden, true);
});

test("a theme notification during a delayed settlement head check still runs", async () => {
  let releaseHead;
  let headStarted;
  const started = new Promise(resolve => { headStarted = resolve; });
  const mounted = await mount({
    intent: "modify",
    surface: "conversation",
    versionSeq: 7,
    routes: [route(HEAD_URL, () => {
      headStarted();
      return new Promise(resolve => {
        releaseHead = () => resolve({ ok: true, status: 200, json: async () => ({ version_seq: 7 }) });
      });
    })],
    adapter: kind => {
      if (kind !== "theme") return "ignored";
      mounted.frame.dataset.renderedVersion = "7";
      return "requested";
    }
  });

  mounted.document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  for (let i = 0; i < 8 && mounted.requests.length < 1; i++) await Promise.resolve();
  assert.deepEqual(mounted.requests.map(request => request.kind), ["theme"]);

  const settling = mounted.outcome.showResult(done({ artifactSaved: true }));
  await started;
  mounted.document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  await Promise.resolve();
  assert.deepEqual(mounted.requests.map(request => request.kind), ["theme"],
    "the queued theme check waits for the settlement head read");
  releaseHead();
  await settling;
  for (let i = 0; i < 12 && mounted.requests.length < 2; i++) await Promise.resolve();
  assert.deepEqual(mounted.requests.map(request => request.kind), ["theme", "theme"]);
});

test("a failed theme refresh offers Retry update and retries the theme check", async () => {
  const { outcome, requests, byId, document } = await mount({
    intent: "modify",
    adapter: kind => requests.length === 1 ? "failed" : "requested"
  });

  await document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  assert.equal(byId("modify-load-update").hidden, false);
  assert.equal(byId("modify-load-update").textContent, "Retry update");
  await byId("modify-load-update").click();
  assert.deepEqual(requests.map(request => request.kind), ["theme", "theme"]);
  assert.equal(byId("modify-load-update").hidden, true);
});

test("a deferred source update after a theme update keeps source precedence", async () => {
  const { outcome, requests, byId, document } = await mount({
    intent: "use",
    adapter: kind => kind === "source" ? "requested" : "unchanged"
  });

  await document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  assert.deepEqual(requests, []);
  await outcome.showResult(done({ artifactSaved: true }));
  await byId("modify-load-update").click();
  assert.deepEqual(requests.map(request => request.kind), ["source"]);
  assert.equal(byId("modify-load-update").hidden, true);
});

test("an observer theme update reveals the notice and keeps its action", async () => {
  const { document, byId } = await mount({
    intent: "use",
    adapter: () => "unchanged"
  });

  await document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  assert.equal(byId("modify-notice").hidden, false);
  assert.equal(byId("modify-status").textContent, "Theme saved");
  assert.equal(byId("modify-load-update").hidden, false);
  assert.equal(byId("modify-load-update").textContent, "Load update");
});

test("a failed theme update keeps its notice and does not time out", async () => {
  const { outcome, byId, document, clock } = await mount({
    intent: "modify",
    adapter: () => "failed"
  });

  await document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  await outcome.showResult(done({ themeSaved: true }));
  assert.equal(byId("modify-notice").hidden, false);
  assert.equal(byId("modify-load-update").hidden, false);
  assert.equal(byId("modify-load-update").textContent, "Retry update");
  assert.deepEqual(clock.delays(), []);
});

test("a theme change in Use mode waits for a deliberate Load update", async () => {
  const { outcome, requests, byId, document } = await mount({
    intent: "use",
    adapter: () => "requested"
  });

  await document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  assert.deepEqual(requests, []);
  assert.equal(byId("modify-load-update").hidden, false);
  assert.equal(byId("modify-load-update").textContent, "Load update");
  await byId("modify-load-update").click();
  assert.deepEqual(requests.map(request => request.kind), ["theme"]);
});

test("a manual source load consumes the queued theme notification it carries", async () => {
  const { outcome, document, byId, requests } = await mount({
    intent: "use",
    adapter: () => "requested"
  });
  await outcome.showResult(done({ artifactSaved: true }));
  assert.equal(byId("modify-load-update").hidden, false);
  assert.equal(byId("modify-load-update").textContent, "Load update");

  await document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  assert.deepEqual(requests, [], "the pending source update covers the theme save");
  await byId("modify-load-update").click();
  assert.deepEqual(requests.map(request => request.kind), ["source"]);
  assert.equal(byId("modify-load-update").hidden, true, "no redundant second Load update");
});

test("a disposed controller cannot replace the frame on a manual load", async () => {
  let release;
  const { outcome, document, byId } = await mount({
    intent: "use",
    adapter: () => new Promise(resolve => { release = () => resolve("requested"); })
  });
  let allowed = null;
  document.addEventListener("exhibit:modify-preview-request", event => {
    if (event.detail.kind === "theme") allowed = event.detail.canReplace;
  });
  await document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID } });
  assert.equal(byId("modify-load-update").hidden, false);
  const loading = byId("modify-load-update").click();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(typeof release, "function");
  assert.equal(allowed(), true);
  outcome.dispose();
  assert.equal(allowed(), false, "a disposed controller passes no replacement permission");
  release();
  await loading;
});

test("a delayed SSE notice for an already handled theme choice is ignored", async () => {
  const { document, byId, requests } = await mount({
    intent: "use",
    adapter: () => "requested"
  });
  await document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID, requestId: "t1" } });
  assert.equal(byId("modify-load-update").hidden, false);
  await byId("modify-load-update").click();
  assert.deepEqual(requests.map(request => request.kind), ["theme"]);
  assert.equal(byId("modify-load-update").hidden, true);
  await document.body.dispatchEvent({ type: "exhibit:library-look-changed", detail: { artifactId: ID, requestId: "t1" } });
  assert.equal(byId("modify-load-update").hidden, true, "the same interaction does not offer a second update");
});

test("a theme-only save says the theme was saved without reloading the artifact", async () => {
  const { outcome, requests, byId } = await mount({ intent: "modify", adapter: () => "requested" });

  await outcome.showResult(done({ themeSaved: true }));

  assert.deepEqual(requests, []);
  assert.equal(byId("modify-status").textContent, "Theme saved");
});

test("a turn that saved nothing says so, and goes away on its own", async () => {
  const { outcome, byId, clock } = await mount();

  await outcome.showResult(done({ artifactSaved: false }));

  assert.equal(byId("modify-status").textContent, "Finished. Nothing was saved.");
  assert.deepEqual(clock.delays(), [6000]);
  await clock.run();
  assert.equal(byId("modify-notice").hidden, true);
});

test("a failure persists instead of timing out", async () => {
  const { outcome, byId, clock } = await mount();

  await outcome.showResult(done({ outcome: "failed", complete: true }));

  assert.equal(byId("modify-status").textContent, "Couldn’t finish");
  assert.equal(byId("modify-notice").dataset.tone, "warning");
  assert.deepEqual(clock.delays(), [], "a failure waits for a person, not a timer");
  await clock.run();
  assert.equal(byId("modify-notice").hidden, false);
});

test("a failure after a committed save keeps the update action", async () => {
  const { outcome, byId } = await mount({ intent: "use" });

  await outcome.showResult(done({ outcome: "failed", artifactSaved: true, artifactSaveCount: 1 }));

  assert.equal(byId("modify-status").textContent, "Some changes were saved");
  assert.equal(byId("modify-load-update").hidden, false);
});

test("a stopped turn that saved something is reported as a partial save", async () => {
  const { outcome, byId } = await mount();

  await outcome.showResult(done({ outcome: "stopped", artifactSaved: true, artifactSaveCount: 1 }));

  assert.equal(byId("modify-status").textContent, "Some changes were saved");

  await outcome.showResult(done({ outcome: "stopped" }));

  assert.equal(byId("modify-status").textContent, "Stopped");
  assert.equal(byId("modify-notice").dataset.tone, "info");
});

test("See what changed opens the conversation at this turn", async () => {
  const opened = [];
  const { outcome, byId } = await mount({ openConversation: detail => opened.push(detail) });

  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1 }));
  assert.equal(byId("modify-view-changes").hidden, false);
  await byId("modify-view-changes").click();

  assert.deepEqual(opened.map(detail => detail.anchor), ["m1"]);
});

test("dismissing leaves the outcome where the person can still read it", async () => {
  const { outcome, byId } = await mount();

  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1 }));
  await byId("modify-dismiss").click();

  assert.equal(byId("modify-notice").hidden, true);
});

// --- loading the update --------------------------------------------------

test("Load update reloads the frame this page is looking at", async () => {
  const { outcome, byId, requests } = await mount({ intent: "use", adapter: () => "requested" });

  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1 }));
  await byId("modify-load-update").click();

  assert.deepEqual(requests.map(request => request.kind), ["source"]);
  assert.equal(byId("modify-load-update").hidden, true);
});

test("a changed private boundary opens only the artifact and only on an explicit tap", async () => {
  const { outcome, byId, window, requests } = await mount({ intent: "modify", adapter: () => "new-tab-required" });
  window.location.href = "https://exhibit.test/artifacts/art-1?modify=1&saved_session=busy";
  const opened = [];
  window.open = (url, target, features) => { opened.push({ url, target, features }); return null; };

  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1 }));

  assert.equal(byId("modify-load-update").hidden, false);
  assert.equal(byId("modify-load-update").textContent, "Open in a new tab");
  assert.deepEqual(opened, [], "asking is not opening");

  await byId("modify-load-update").click();

  assert.deepEqual(opened, [{
    url: "/artifacts/art-1",
    target: "_blank",
    features: "noopener,noreferrer"
  }]);
  assert.deepEqual(requests.map(request => request.kind), ["source"],
    "the tab is a fresh host, so this visit's frame is left exactly as it was");
});

test("a failed preview stays actionable and can be retried in place", async () => {
  const answers = ["failed", "requested"];
  const { outcome, byId, clock } = await mount({ intent: "modify", adapter: () => answers.shift() });
  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1 }));
  await clock.run();
  const button = byId("modify-load-update");
  assert.equal(byId("modify-notice").hidden, false);
  assert.equal(button.textContent, "Retry update");
  await button.click();
  assert.equal(button.hidden, true);
});

// --- a frame that is behind a save ---------------------------------------

// A frame that never caught up with a saved body is the fact the next outcome
// must not contradict: the person still needs the one action that fixes it, and
// a later "Couldn't finish" does not make the frame current.
test("a stale frame keeps offering the update through the next outcome", async () => {
  const page = await mount({ intent: "use" });
  const { byId } = page;

  await page.outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1 }));
  assert.equal(byId("modify-load-update").hidden, false);

  await page.outcome.showResult(done({ outcome: "stopped" }));

  assert.equal(byId("modify-status").textContent, "Stopped");
  assert.equal(byId("modify-load-update").hidden, false,
    "the frame is still behind a body the server has");
});

test("a frame that was reloaded stops offering the update", async () => {
  const { outcome, byId } = await mount({ intent: "use", adapter: () => "requested" });

  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1 }));
  await byId("modify-load-update").click();
  assert.equal(byId("modify-load-update").hidden, true);

  await outcome.showResult(done({ outcome: "failed" }));

  assert.equal(byId("modify-load-update").hidden, true, "the frame caught up, so nothing is stale");
});

// A marked send whose frame is behind the head is refused, and the refusal
// carries the action that resolves it instead of telling the person to look for
// a notice.
test("a marked send against a preview behind the head offers the update it needs", async () => {
  const { outcome, byId } = await mount({
    routes: [route(HEAD_URL, artifactAt(9))],
    marks: markSnapshot({ generation: 2, versionSeq: 7, marks: [{ id: "m1", generation: 2 }] })
  });

  await assert.rejects(
    () => outcome.beforeSend({ id: "d1", text: "", frameGeneration: 2, frameVersionSeq: 7, marks: [{ id: "m1" }] }),
    /The preview changed\. Load the update and mark it again/);

  assert.equal(byId("modify-status").textContent, "Preview out of date");
  assert.equal(byId("modify-load-update").hidden, false);
});

// A frame that reloaded onto the head is current: its old marks need marking
// again, and offering Load update would reload for nothing (review round 2).
test("marks from before a reload ask to be made again, without calling the preview stale", async () => {
  const { outcome, byId } = await mount({
    routes: [route(HEAD_URL, artifactAt(9))],
    marks: markSnapshot({ generation: 3, versionSeq: 9, marks: [{ id: "m1", generation: 2, detached: true }] })
  });

  await assert.rejects(
    () => outcome.beforeSend({ id: "d1", text: "", frameGeneration: 2, frameVersionSeq: 7, marks: [{ id: "m1", number: 1 }] }),
    /Mark 1 again/);

  assert.equal(byId("modify-load-update").hidden, true, "the preview is current; there is nothing to load");
  await outcome.showResult(done({ stateChanged: true }));
  assert.equal(byId("modify-load-update").hidden, true, "and nothing later calls it stale either");
});

// One writer, one region: the question is announced where every other status
// is, so a later "Working…" cannot overwrite it from a second writer.
test("a question is announced in the notice while the agent waits", async () => {
  const { outcome, byId } = await mount({});
  outcome.setRun({ phase: "working" });
  outcome.setRun({ phase: "asking", pending: ["q1"] });
  assert.equal(byId("modify-status").textContent, "Exhibit needs your answer");
  outcome.setRun({ phase: "working" });
  assert.match(byId("modify-status").textContent, /^Working/);
});

// --- Undo ----------------------------------------------------------------

test("Undo is offered when the interval is this session's own agent saves", async () => {
  const { outcome, byId, api } = await mount({
    routes: [
      route(HEAD_URL, artifactAt(7)),
      route(VERSIONS_URL, versionsOf({ seq: 5, origin: "user", session: "" }, { seq: 7 }, { seq: 8, current: true }))
    ]
  });

  await outcome.beforeSend({ id: "d1", text: "rename" });
  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1, startSeq: 7 }));

  assert.equal(byId("modify-undo").hidden, false);
  assert.deepEqual(api.calls.map(call => call.path), [HEAD_URL, VERSIONS_URL]);
});

test("a version somebody else wrote in between hides Undo", async () => {
  const { outcome, byId } = await mount({
    routes: [
      route(HEAD_URL, artifactAt(7)),
      route(VERSIONS_URL, versionsOf({ seq: 7 }, { seq: 8, origin: "user", session: "" }, { seq: 9, current: true }))
    ]
  });

  await outcome.beforeSend({ id: "d1", text: "rename" });
  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1, startSeq: 7 }));

  assert.equal(byId("modify-undo").hidden, true);
});

test("a version from another conversation hides Undo", async () => {
  const { outcome, byId } = await mount({
    routes: [
      route(HEAD_URL, artifactAt(7)),
      route(VERSIONS_URL, versionsOf({ seq: 7 }, { seq: 8, session: "s2", current: true }))
    ]
  });

  await outcome.beforeSend({ id: "d1", text: "rename" });
  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1, startSeq: 7 }));

  assert.equal(byId("modify-undo").hidden, true);
});

test("a head that is no longer the saved version hides Undo", async () => {
  const { outcome, byId } = await mount({
    routes: [
      route(HEAD_URL, artifactAt(7)),
      route(VERSIONS_URL, versionsOf({ seq: 7, current: true }, { seq: 8 }))
    ]
  });

  await outcome.beforeSend({ id: "d1", text: "rename" });
  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1, startSeq: 7 }));

  assert.equal(byId("modify-undo").hidden, true);
});

test("an incomplete stream hides Undo and offers the reload when the head moved", async () => {
  const { outcome, byId, api } = await mount({
    routes: [
      route(HEAD_URL, artifactAt(9)),
      route(VERSIONS_URL, versionsOf({ seq: 7 }, { seq: 8, current: true }))
    ]
  });

  await outcome.beforeSend({ id: "d1", text: "rename" });
  await outcome.showResult(done({ complete: false, startSeq: 7 }));

  assert.equal(byId("modify-undo").hidden, true, "a gap proves nothing about what arrived");
  assert.equal(byId("modify-load-update").hidden, false, "but the artifact did move on");
  assert.deepEqual(api.calls.map(call => call.path), [HEAD_URL, HEAD_URL],
    "the head was asked, not the version list");
});

test("a gap in the stream never reports a turn as finished", async () => {
  const { outcome, byId, clock, api } = await mount({
    routes: [route(HEAD_URL, artifactAt(7))]
  });

  await outcome.showResult(done({ complete: false, startSeq: 7 }));

  assert.equal(byId("modify-status").textContent, "Couldn’t finish",
    "the events that did not arrive are the ones that would have said it finished");
  assert.equal(byId("modify-load-update").hidden, true, "the head is still where the send started");
  assert.deepEqual(clock.delays(), []);
  assert.deepEqual(api.calls.map(call => call.path), [HEAD_URL]);
});

test("a queued request hides Undo, because the head is about to move again", async () => {
  const { outcome, byId } = await mount({
    routes: [
      route(HEAD_URL, artifactAt(7)),
      route(VERSIONS_URL, versionsOf({ seq: 7 }, { seq: 8, current: true }))
    ]
  });

  await outcome.beforeSend({ id: "d1", text: "rename" });
  outcome.setRun({ phase: "idle", queued: true, pending: [] });
  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1, startSeq: 7 }));

  assert.equal(byId("modify-undo").hidden, true);
});

test("a toast carrying Undo does not time out", async () => {
  const { outcome, byId, clock } = await mount({
    intent: "modify",
    adapter: () => "requested",
    routes: [
      route(HEAD_URL, artifactAt(7)),
      route(VERSIONS_URL, versionsOf({ seq: 7 }, { seq: 8, current: true }))
    ]
  });

  await outcome.beforeSend({ id: "d1", text: "rename" });
  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1, startSeq: 7 }));

  assert.equal(byId("modify-undo").hidden, false);
  assert.deepEqual(clock.delays(), [], "the success timer is cancelled when Undo joins the toast");
  await clock.run();
  assert.equal(byId("modify-notice").hidden, false, "and the way back stays on screen");
  assert.equal(byId("modify-undo").hidden, false);
});

test("Undo stays available when its version check finishes during a manual update", async () => {
  let release;
  const { outcome, byId, clock } = await mount({
    adapter: () => new Promise(resolve => { release = resolve; }),
    routes: [route(VERSIONS_URL, versionsOf({ seq: 7 }, { seq: 8, current: true }))]
  });
  const result = outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1 }));
  const loading = byId("modify-load-update").click();
  await result;
  assert.equal(byId("modify-undo").hidden, false);
  release("requested");
  await loading;
  await clock.run();
  assert.equal(byId("modify-notice").hidden, false);
  assert.equal(byId("modify-undo").hidden, false);
});

test("a new turn takes the previous turn's Undo away", async () => {
  const { outcome, byId } = await mount({
    routes: [
      route(HEAD_URL, artifactAt(7)),
      route(VERSIONS_URL, versionsOf({ seq: 7 }, { seq: 8, current: true }))
    ]
  });

  await outcome.beforeSend({ id: "d1", text: "rename" });
  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1, startSeq: 7 }));
  assert.equal(byId("modify-undo").hidden, false);

  outcome.setRun({ phase: "sending" });

  assert.equal(byId("modify-undo").hidden, true);
});

test("Undo confirms, restores the baseline and reloads what it restored", async () => {
  const { outcome, byId, api, requests, dialog } = await mount({
    intent: "modify",
    adapter: () => "requested",
    routes: [
      route(HEAD_URL, artifactAt(7)),
      route(VERSIONS_URL, versionsOf({ seq: 6 }, { seq: 7 }, { seq: 8, current: true })),
      route(RESTORE_URL, () => ({ ok: true, status: 200, json: async () => ({}) }), "POST")
    ]
  });

  await outcome.beforeSend({ id: "d1", text: "rename" });
  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1, startSeq: 7 }));
  await byId("modify-undo").click();

  assert.equal(dialog.open, true, "a restore is confirmed, never taken from a single press");
  assert.equal(byId("modify-undo-copy").textContent,
    "Restore v7? This restores the code, glance, Home Screen widget layout and saved data. You may lose newer data.");

  await byId("modify-undo-confirm").click();
  await Promise.resolve();

  const writes = api.calls.filter(call => call.method === "POST");
  assert.deepEqual(writes, [{ path: RESTORE_URL, method: "POST" }]);
  assert.deepEqual(requests.map(request => request.kind), ["source", "source"],
    "the save reloaded the frame, and so does the restored body that replaced it");
  assert.equal(byId("modify-status").textContent, "Restored v7");
  assert.equal(byId("modify-undo").hidden, true, "a restore is not itself undone here");
});

test("a head that moved before the write is refused, not overwritten", async () => {
  let head = 8;
  const { outcome, byId, api, dialog } = await mount({
    routes: [
      route(HEAD_URL, artifactAt(7)),
      // The list the offer was checked against, and then the list after somebody
      // else wrote a version in between: by the time the person confirms, the
      // head this session saved is no longer current.
      route(VERSIONS_URL, () => versionsFrom(head === 8
        ? [
            { seq: 7, origin: "agent", session_id: "s1", current: false },
            { seq: 8, origin: "agent", session_id: "s1", current: true }
          ]
        : [
            { seq: 7, origin: "agent", session_id: "s1", current: false },
            { seq: 8, origin: "agent", session_id: "s1", current: false },
            { seq: 9, origin: "user", session_id: "", current: true }
          ])()),
      route(RESTORE_URL, () => ({ ok: true, status: 200, json: async () => ({}) }), "POST")
    ]
  });

  await outcome.beforeSend({ id: "d1", text: "rename" });
  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1, startSeq: 7 }));
  await byId("modify-undo").click();
  head = 9;
  await byId("modify-undo-confirm").click();
  await Promise.resolve();

  assert.equal(dialog.open, false);
  assert.deepEqual(api.calls.filter(call => call.method === "POST"), [],
    "the restore never reached the server with a stale expectation");
  assert.equal(byId("modify-status").textContent, "Artifact changed elsewhere");
  assert.equal(byId("modify-versions-link").hidden, false);
  assert.equal(byId("modify-versions-link").href, VERSIONS_PANEL);
});

test("a restore the server reports as already current is treated as moved on", async () => {
  let conflicted = false;
  const { outcome, byId, api, dialog } = await mount({
    routes: [
      route(HEAD_URL, artifactAt(7)),
      route(VERSIONS_URL, versionsOf({ seq: 7 }, { seq: 8, current: true })),
      // First read is the offer check, the second the pre-write re-check: by
      // then somebody has already put the artifact where we were going.
      route(RESTORE_URL, () => {
        conflicted = true;
        return { ok: false, status: 409, json: async () => ({ code: "already_current" }) };
      }, "POST")
    ]
  });

  await outcome.beforeSend({ id: "d1", text: "rename" });
  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1, startSeq: 7 }));
  await byId("modify-undo").click();
  await byId("modify-undo-confirm").click();
  await Promise.resolve();

  assert.equal(conflicted, true);
  assert.equal(dialog.open, false);
  assert.equal(byId("modify-status").textContent, "Artifact changed elsewhere");
  assert.deepEqual(api.calls.filter(call => call.method === "POST"), [{ path: RESTORE_URL, method: "POST" }]);
});

test("a failed restore keeps the dialog open with something to read", async () => {
  const { outcome, byId, dialog } = await mount({
    routes: [
      route(HEAD_URL, artifactAt(7)),
      route(VERSIONS_URL, versionsOf({ seq: 7 }, { seq: 8, current: true })),
      route(RESTORE_URL, failed(500), "POST")
    ]
  });

  await outcome.beforeSend({ id: "d1", text: "rename" });
  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1, startSeq: 7 }));
  await byId("modify-undo").click();
  await byId("modify-undo-confirm").click();
  await Promise.resolve();

  assert.equal(dialog.open, true);
  assert.equal(byId("modify-undo-status").textContent, "Couldn’t restore that version. Try again.");
});

// --- a change this page did not send (Exh-xj41) ---------------------------

// A restore History made, or a save observed in another tab's run, is still a
// new document. It follows the same refresh policy as a save and it takes away
// the Undo checked against the old head; it never claims to be a turn of ours.
test("an external change catches the frame up and posts no outcome of its own", async () => {
  const { outcome, byId, requests, api } = await mount({
    intent: "modify",
    adapter: () => "requested",
    routes: [
      route(HEAD_URL, artifactAt(7)),
      route(VERSIONS_URL, versionsOf({ seq: 7 }, { seq: 8, current: true }))
    ]
  });

  await outcome.beforeSend({ id: "d1", text: "rename" });
  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1, startSeq: 7 }));
  assert.equal(byId("modify-undo").hidden, false, "the turn's own Undo is offered");

  await outcome.refreshExternalChange();

  assert.deepEqual(requests.map(request => request.kind), ["source", "source"],
    "the saved document reloaded, and the externally changed one did too");
  assert.equal(byId("modify-undo").hidden, true, "an Undo checked against the old head is gone");
  assert.equal(byId("modify-status").textContent, "Change saved",
    "the notice still says what this page's turn did");
  assert.deepEqual(api.calls.map(call => call.path), [HEAD_URL, VERSIONS_URL],
    "an observed change is never attributed to this session's versions");
});

test("a replayed save the frame already shows reloads nothing (Exh-f6ok)", async () => {
  // A reloaded page renders the head, then its conversation's replay reports
  // the save that made that head. Only a head the frame does not show reloads it.
  const { outcome, requests, byId } = await mount({
    intent: "modify", versionSeq: 8, adapter: () => "requested",
    routes: [route(HEAD_URL, artifactAt(8))]
  });
  await outcome.refreshExternalChange();
  assert.deepEqual(requests, [], "the frame was rendered at the head");
  assert.equal(byId("modify-load-update").hidden, true);

  const moved = await mount({
    intent: "modify", versionSeq: 8, adapter: () => "requested",
    routes: [route(HEAD_URL, artifactAt(9))]
  });
  await moved.outcome.refreshExternalChange();
  assert.deepEqual(moved.requests.map(request => request.kind), ["source"], "a newer head still reloads it");
});

test("an external change in Use offers the update instead of taking unsaved work", async () => {
  const { outcome, byId, requests } = await mount({ intent: "use" });

  await outcome.refreshExternalChange();

  assert.deepEqual(requests, [], "the person is using the artifact; nothing navigates under them");
  assert.equal(byId("modify-load-update").hidden, false);
});

test("an external change with no adapter still leaves the action that fixes the frame", async () => {
  const { outcome, byId } = await mount({ intent: "modify", adapter: () => "ignored" });

  await outcome.refreshExternalChange();

  assert.equal(byId("modify-load-update").hidden, false);
  assert.deepEqual(byId("modify-load-update").textContent, "Load update");
});

// --- teardown ------------------------------------------------------------

test("dispose takes every listener and timer with it", async () => {
  const { outcome, byId, clock } = await mount();

  // A widget-only save is a success with no update to load, so it is the one
  // result that still carries a dismissal timer.
  await outcome.showResult(done({ widgetSaved: true }));
  assert.deepEqual(clock.delays(), [6000]);

  outcome.dispose();

  assert.equal(byId("modify-dismiss").listenerCount("click"), 0);
  assert.equal(byId("modify-load-update").listenerCount("click"), 0);
  assert.equal(byId("modify-undo").listenerCount("click"), 0);
  assert.deepEqual(clock.delays(), [], "a queued dismissal cannot hide a later notice");
});

// --- detail.js's half: the reload adapter --------------------------------

// The adapter is the detail page's, but it exists for this module, so its
// answers are asserted here rather than left to a page test that would have to
// know the shell.
const DETAIL_HIDDEN = {
  "net-modal": { open: false },
  "dl-modal": { hidden: true },
  "clip-modal": { hidden: true },
  "link-modal": { hidden: true },
  "media-modal": { hidden: true },
  "geo-modal": { hidden: true },
  "capability-warning-banner": { hidden: true },
  "origin-blocked-banner": { hidden: true },
  "state-changed-banner": { hidden: true }
};

async function loadDetail({ connectionProtected = false } = {}) {
  const api = apiStub([]);
  const page = loadPageScript([STATE_API_JS], {
    TOKEN: "",
    READ_ONLY: false,
    STATE_WRITABLE: true,
    SHARED_STATE: false,
    ID,
    SOURCE_URL: "",
    OPEN_URL,
    CONNECTION_PROTECTED: connectionProtected,
    downloadsApproved: false,
    clipboardApproved: false,
    linksApproved: false,
    cameraApproved: false,
    microphoneApproved: false,
    geolocationApproved: false,
    apiFetch: api.apiFetch,
    apiStateFetch: api.apiFetch,
    apiNavigationCheck: async (_id, url) => ({ ok: true, json: async () => ({ url }) })
  }, DETAIL_HIDDEN);
  for (const id of ["net-modal", "dl-modal", "clip-modal", "link-modal", "media-modal", "geo-modal"]) {
    nativeDialog(page, page.byId(id), []);
  }
  page.frame.dataset.artifactChannel = "authorized";
  await page.loadModule(DETAIL_JS);
  return { ...page, api };
}

function previewRequest(page, detail) {
  page.document.dispatchEvent({ type: "exhibit:modify-preview-request", detail });
  return detail.response;
}

test("a protected source update waits for the new window to confirm its version", async () => {
  const page = await loadDetail({ connectionProtected: true });
  const { preview, ready, calls } = mockPreview(page, { autoLoad: false, path: "/p/private" });
  const oldWindow = page.frame.contentWindow;
  page.frame.dataset.relaySrc = page.frame.src;
  const answer = previewRequest(page, { kind: "source", artifactId: ID });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(calls[0].headers["X-Exhibit-State-Channel"], "authorized");
  assert.equal(page.frame.src, preview.url);
  assert.equal(page.frame.dataset.relaySrc, preview.url);
  assert.equal(page.document.body.dataset.relayHostPolicyValue, preview.policy);
  assert.equal(page.frame.dataset.sourceRevision, preview.source_revision);
  await page.postFromFrame({ ...ready, version: 1 }); // no check was sent before load
  await page.frame.dispatchEvent({ type: "load" });
  await page.postFromFrame({ ...ready, version: 1 }, oldWindow);
  await page.postFromFrame({ ...ready, version: 1, channel: "wrong" });
  await page.postFromFrame(ready);
  assert.equal(await answer, "requested");
});

test("a reply from the right window and channel still needs the requested version", async () => {
  const page = await loadDetail();
  const { ready } = mockPreview(page, { autoLoad: false });
  const answer = previewRequest(page, { kind: "source" });
  await new Promise(resolve => setImmediate(resolve));
  await page.frame.dispatchEvent({ type: "load" });
  await page.postFromFrame({ ...ready, version: 1 });
  assert.equal(await answer, "failed");
});

test("a changed protected path never lends new permissions to an old preview", async () => {
  const page = await loadDetail({ connectionProtected: true });
  const { preview } = mockPreview(page, { path: "/p/old" });
  const before = page.frame.contentWindow;
  preview.url = "https://render.test/a/art-1/p/changed?t=new";
  assert.equal(await previewRequest(page, { kind: "source" }), "new-tab-required");
  assert.equal(page.frame.contentWindow, before);
  assert.equal(page.document.body.dataset.relayHostPolicyValue, "old-policy");
});

test("a changed setup cannot put a new document under a previous review", async () => {
  for (const [from, to] of [["first", ""], ["", "new"], ["old", "changed"]]) {
    const page = await loadDetail();
    const { preview } = mockPreview(page);
    page.document.body.dataset.accessReviewSetupValue = from;
    preview.setup_id = to;
    const before = page.frame.contentWindow;
    assert.equal(await previewRequest(page, { kind: "source" }), "new-tab-required");
    assert.equal(page.frame.contentWindow, before);
    assert.equal(page.frame.dataset.sourceRevision, "old-source");
    assert.equal(page.document.body.dataset.relayHostPolicyValue, "old-policy");
  }
});

test("a failed theme replacement leaves the confirmed theme unknown until acknowledged", async () => {
  const page = await loadDetail();
  page.document.documentElement = { dataset: { galleryTheme: "grove" } };
  const metas = new Map();
  const originalQuery = page.document.querySelector.bind(page.document);
  page.document.querySelector = selector => {
    if (String(selector).startsWith('meta[name="theme-color"]')) {
      if (!metas.has(selector)) metas.set(selector, { content: "" });
      return metas.get(selector);
    }
    return originalQuery(selector);
  };
  const { preview, ready, calls } = mockPreview(page, { autoLoad: false });
  const clock = timers(page);
  preview.theme = "iris";
  preview.chrome_light = "#111";
  preview.chrome_dark = "#000";

  const first = previewRequest(page, { kind: "theme", artifactId: ID });
  await new Promise(resolve => setImmediate(resolve));
  await clock.run();
  assert.equal(await first, "failed");
  assert.equal(page.document.documentElement.dataset.galleryTheme, "grove");
  assert.equal(page.frame.dataset.renderedTheme, "", "an unconfirmed replacement has no confirmed theme");

  preview.theme = "grove";
  const second = previewRequest(page, { kind: "theme", artifactId: ID });
  await new Promise(resolve => setImmediate(resolve));
  await page.frame.dispatchEvent({ type: "load" });
  await page.postFromFrame(ready);
  assert.equal(await second, "requested");
  assert.equal(calls.length, 2, "Grove is not skipped as unchanged against the stale toolbar");
  assert.equal(page.frame.dataset.renderedTheme, "grove");
});

test("a failed request leaves the current preview and its permissions alone", async () => {
  const page = await loadDetail();
  mockPreview(page);
  const before = page.frame.contentWindow;
  page.window.apiFetch = failed(403);
  assert.equal(await previewRequest(page, { kind: "source" }), "failed");
  assert.equal(page.frame.contentWindow, before);
  assert.equal(page.document.body.dataset.relayHostPolicyValue, "old-policy");
});

test("a refused render that fires load without a ready reply times out", async () => {
  const page = await loadDetail();
  mockPreview(page, { autoLoad: false });
  const clock = timers(page);
  const answer = previewRequest(page, { kind: "source" });
  await new Promise(resolve => setImmediate(resolve));
  await page.frame.dispatchEvent({ type: "load" });
  await clock.run();
  assert.equal(await answer, "failed");
});

test("overlapping refreshes report the newest result even when the old frame was still loading", async () => {
  const page = await loadDetail();
  const { ready } = mockPreview(page, { autoLoad: false });
  const first = previewRequest(page, { kind: "source" });
  await new Promise(resolve => setImmediate(resolve));
  const waiting = page.frame.contentWindow;
  const second = previewRequest(page, { kind: "source" });
  await new Promise(resolve => setImmediate(resolve));
  assert.notEqual(page.frame.contentWindow, waiting);
  await page.frame.dispatchEvent({ type: "load" });
  await page.postFromFrame(ready);
  assert.deepEqual(await Promise.all([first, second]), ["requested", "requested"]);
});

test("a late response cannot roll back a newer preview or report a spurious failure", async () => {
  const page = await loadDetail();
  const { preview } = mockPreview(page);
  const current = page.window.apiFetch;
  let resume;
  page.window.apiFetch = () => new Promise(resolve => { resume = resolve; });
  const late = previewRequest(page, { kind: "source" });
  page.window.apiFetch = current;
  assert.equal(await previewRequest(page, { kind: "source" }), "requested");
  const fresh = page.frame.contentWindow;
  resume({ ok: true, json: async () => ({ ...preview, policy: "stale" }) });
  assert.equal(await late, "requested");
  assert.equal(page.frame.contentWindow, fresh);
  assert.equal(page.document.body.dataset.relayHostPolicyValue, preview.policy);
});

test("a state request asks for the resync handshake without navigating", async () => {
  const page = await loadDetail();
  const detail = { kind: "state", artifactId: ID, response: null };

  assert.equal(await previewRequest(page, detail), "requested");

  assert.ok(page.frame.contentWindow.posted.some(message => message.__avStateSyncRequest === true),
    "the frame is asked for its current data instead of being reloaded");
  assert.equal(page.frame.src, "");
});

test("a request for another artifact is not this page's to answer", async () => {
  const page = await loadDetail();
  const detail = { kind: "source", artifactId: "art-2", response: null };

  await previewRequest(page, detail);

  assert.equal(detail.response, null);
  assert.equal(page.frame.src, "");
});

test("a later same-session save hides Undo unless the turn observed exactly that many saves", async () => {
  const { outcome, byId } = await mount({
    routes: [
      route(HEAD_URL, artifactAt(9)),
      route(VERSIONS_URL, versionsOf(
        { seq: 7, origin: "user", session: "" },
        { seq: 8, origin: "agent", session: "s1", current: false },
        { seq: 9, origin: "agent", session: "s1", current: true }
      ))
    ]
  });

  await outcome.beforeSend({ id: "d1", text: "rename" });
  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 1, startSeq: 7 }));

  assert.equal(byId("modify-undo").hidden, true,
    "a second same-session version cannot be attributed to this turn");
});

test("two saves reported by the same turn still offer Undo over both versions", async () => {
  const { outcome, byId } = await mount({
    routes: [
      route(HEAD_URL, artifactAt(9)),
      route(VERSIONS_URL, versionsOf(
        { seq: 7, origin: "user", session: "" },
        { seq: 8, origin: "agent", session: "s1", current: false },
        { seq: 9, origin: "agent", session: "s1", current: true }
      ))
    ]
  });

  await outcome.beforeSend({ id: "d1", text: "rename twice" });
  await outcome.showResult(done({ artifactSaved: true, artifactSaveCount: 2, startSeq: 7 }));

  assert.equal(byId("modify-undo").hidden, false);
});

test("an authoritative incomplete refresh requests the update even when the head did not move", async () => {
  const { outcome, byId, requests } = await mount({
    intent: "modify",
    adapter: () => "requested",
    routes: [route(HEAD_URL, artifactAt(7))]
  });

  await outcome.beforeSend({ id: "d1", text: "rename" });
  await outcome.showResult(done({
    complete: false, artifactSaved: false, authoritativeRefresh: true, startSeq: 7
  }));

  assert.deepEqual(requests.map(request => request.kind), ["source"],
    "unproven coverage still reloads the saved document");
  assert.equal(byId("modify-undo").hidden, true);
  assert.notEqual(byId("modify-status").textContent, "Finished. Nothing was saved.");
});

test("a state-only turn never offers version Undo, even when another save advanced the same session", async () => {
  const { outcome, byId, api } = await mount({
    routes: [
      route(HEAD_URL, artifactAt(9)),
      route(VERSIONS_URL, versionsOf(
        { seq: 7, origin: "user", session: "" },
        { seq: 8, origin: "agent", session: "s1", current: false },
        { seq: 9, origin: "agent", session: "s1", current: true }
      ))
    ]
  });

  await outcome.beforeSend({ id: "d1", text: "change saved data" });
  await outcome.showResult(done({
    artifactSaved: false, artifactSaveCount: 0, stateChanged: true, startSeq: 7
  }));

  assert.equal(byId("modify-undo").hidden, true, "a state-only change has no version to restore");
  assert.equal(api.calls.some(call => call.path === VERSIONS_URL), false,
    "zero version saves never even asks for the version history");
});
