// New's build hand-off, driven through the shipped file (Exh-xj41, package A).
//
// The brief travels tab-locally, is spent exactly once, and is submitted through
// the composer's own admission gate. These tests hold the module to that: one
// create's worth of prompt per record, no prompt at all for anything that is
// not this artifact's live record, and a way back to the words when admission
// refuses them.
import { test } from "node:test";
import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { loadPageScript } from "./testdom.mjs";

const modulePath = fileURLToPath(new URL("./modify-build.js", import.meta.url));
const KEY = "exhibit:modify-build-brief";
const INSTRUCTION = "Build the requested artifact by replacing this placeholder with a complete self-contained HTML artifact. Use write_artifact on the current artifact.";

// A sessionStorage stand-in: a Map that can be told to refuse writes, refuse
// reads, or vanish, because a browser can do all three.
function fakeStorage(entries = {}) {
  const data = new Map(Object.entries(entries));
  const denial = { write: false, read: false };
  return {
    data, denial,
    getItem(key) {
      if (denial.read) throw new Error("storage denied");
      return data.has(key) ? data.get(key) : null;
    },
    setItem(key, value) {
      if (denial.write) throw new Error("QuotaExceededError");
      data.set(key, String(value));
    },
    removeItem(key) { data.delete(key); }
  };
}

function record(overrides = {}) {
  return JSON.stringify({ artifactId: "art-1", title: "Session timer", description: "A timer with work and break sessions.", ...overrides });
}

async function fixture({ storage = fakeStorage(), record: raw = record(), admission = { kind: "accepted" } } = {}) {
  if (raw !== null) storage.data.set(KEY, raw);
  const page = loadPageScript([], { sessionStorage: storage });
  const elements = id => page.byId(id);
  elements("modify-build-status").hidden = true;
  elements("modify-build-review").hidden = true;

  const calls = [];
  const drafts = [];
  const composer = {
    restoreDraft(draft) { calls.push("restoreDraft"); drafts.push(draft); return true; },
    sendDraft() { calls.push("sendDraft"); return Promise.resolve(admission); }
  };
  const surfaces = [];
  const shell = {
    openConversation(options) { calls.push("openConversation"); surfaces.push(options); },
    closeConversation() { calls.push("closeConversation"); },
    openComposer() { calls.push("openComposer"); }
  };
  const root = { querySelector: selector => elements(selector.replace(/^#/, "")) };

  const { storeBuildBrief, startModifyBuild } = await page.loadModule(modulePath);
  const start = (overrides = {}) =>
    startModifyBuild({ root, artifactId: "art-1", shell, composer, ...overrides });

  return {
    ...page, storage, calls, drafts, surfaces, composer, shell, root, start, storeBuildBrief,
    status: elements("modify-build-status"),
    message: elements("modify-build-message"),
    review: elements("modify-build-review")
  };
}

// ------------------------------------------------------------- the record

test("storeBuildBrief writes the record the artifact page spends", async () => {
  const f = await fixture({ record: null });
  f.storeBuildBrief({ artifactId: "art-9", title: "Session timer", description: "A timer." });

  assert.deepEqual(JSON.parse(f.storage.data.get(KEY)), {
    artifactId: "art-9", title: "Session timer", description: "A timer."
  });
});

test("storeBuildBrief throws when the browser refuses storage, so New can say so", async () => {
  const f = await fixture({ record: null });
  f.storage.denial.write = true;
  assert.throws(() => f.storeBuildBrief({ artifactId: "art-9", description: "A timer." }));
});

// --------------------------------------------------------------- the send

test("a matching brief is restored, shown and submitted exactly once", async () => {
  const f = await fixture();

  assert.equal(await f.start(), true);

  assert.deepEqual(f.calls, ["restoreDraft", "openConversation", "sendDraft"]);
  // The restored draft is built inside the vm realm, so its fields are read
  // rather than compared structurally against a literal from this one.
  assert.equal(f.drafts.length, 1);
  assert.equal(f.drafts[0].text, [INSTRUCTION, "Title: Session timer", "A timer with work and break sessions."].join("\n\n"));
  assert.equal(f.drafts[0].marks.length, 0);
  assert.equal(f.surfaces.length, 1);
  assert.equal(f.surfaces[0].source, "build");
  assert.equal(f.storage.data.has(KEY), false, "the record is spent before the send, so a reload cannot repeat it");
  assert.equal(f.status.hidden, true, "an accepted brief needs no status line");
  assert.equal(f.review.hidden, true);
});

test("the instruction is the first prompt even when the brief has no title", async () => {
  const f = await fixture({ record: record({ title: "" }) });
  assert.equal(await f.start(), true);
  assert.equal(f.drafts[0].text, [INSTRUCTION, "A timer with work and break sessions."].join("\n\n"));
});

test("a reload does not send the same brief twice", async () => {
  const f = await fixture();
  assert.equal(await f.start(), true);
  assert.equal(await f.start(), false, "the second boot finds no record and sends nothing");
  assert.deepEqual(f.calls, ["restoreDraft", "openConversation", "sendDraft"]);
});

test("a queued admission is consumed like an accepted one", async () => {
  const f = await fixture({ admission: { kind: "queued" } });
  assert.equal(await f.start(), true);
  assert.equal(f.status.hidden, true);
});

// ----------------------------------------------------- what is not a brief

test("no record sends nothing and consumes nothing", async () => {
  const f = await fixture({ record: null });
  assert.equal(await f.start(), false);
  assert.deepEqual(f.calls, []);
});

test("storage denied on read is treated as no brief at all", async () => {
  const f = await fixture();
  f.storage.denial.read = true;
  assert.equal(await f.start(), false);
  assert.deepEqual(f.calls, []);
  assert.equal(f.storage.data.has(KEY), true, "the record is left alone: it was never read");
});

test("a brief for another artifact is left for that artifact to spend", async () => {
  const f = await fixture({ record: record({ artifactId: "art-2" }) });
  assert.equal(await f.start(), false);
  assert.deepEqual(f.calls, []);
  assert.equal(f.storage.data.has(KEY), true);

  assert.equal(await f.start({ artifactId: "art-2" }), true, "its own page still gets its brief");
  assert.deepEqual(f.calls, ["restoreDraft", "openConversation", "sendDraft"]);
});

test("an unreadable record is dropped rather than retried on every visit", async () => {
  const f = await fixture({ record: "{not json" });
  assert.equal(await f.start(), false);
  assert.deepEqual(f.calls, []);
  assert.equal(f.storage.data.has(KEY), false);
});

test("a record with nothing to say is dropped and sends nothing", async () => {
  const f = await fixture({ record: record({ description: "   " }) });
  assert.equal(await f.start(), false);
  assert.deepEqual(f.calls, []);
  assert.equal(f.storage.data.has(KEY), false);
});

test("a page with no composer leaves the brief for an entry that can send it", async () => {
  const f = await fixture();
  assert.equal(await f.start({ composer: {} }), false);
  assert.equal(f.storage.data.has(KEY), true);
});

test("an unavailable agent leaves the brief untouched for a person to recover", async () => {
  const f = await fixture();
  assert.equal(await f.start({ build: { available: false } }), false);
  assert.deepEqual(f.calls, []);
  assert.equal(f.storage.data.has(KEY), true, "nothing is spent on a page that cannot send");
});

// ------------------------------------------------------ refused admissions

test("a refused brief keeps its reason on screen and offers the way back to it", async () => {
  const f = await fixture({ admission: { kind: "rejected", message: "No API key is set up yet." } });
  assert.equal(await f.start(), true);

  assert.equal(f.status.hidden, false);
  assert.equal(f.review.hidden, false);
  assert.equal(f.message.textContent, "No API key is set up yet.");

  await f.review.click();
  assert.deepEqual(f.calls, ["restoreDraft", "openConversation", "sendDraft", "closeConversation", "openComposer"]);
  assert.equal(f.status.hidden, true, "the conversation's refusal line is done once the draft is back in view");
});

test("a held brief explains itself when the admission gives no reason", async () => {
  const f = await fixture({ admission: { kind: "held" } });
  assert.equal(await f.start(), true);
  assert.equal(f.status.hidden, false);
  assert.equal(f.review.hidden, false);
  assert.match(f.message.textContent, /still here/);
  assert.equal(f.storage.data.has(KEY), false, "held work is the composer's draft; the hand-off is not replayed");
});

test("a send that throws is reported instead of swallowed", async () => {
  const f = await fixture();
  f.composer.sendDraft = () => Promise.reject(new Error("connection lost"));
  assert.equal(await f.start(), true);
  assert.equal(f.status.hidden, false);
  assert.match(f.message.textContent, /still in the message field/);
});
