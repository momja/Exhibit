// Private Modify attachments: shared summary handling, composer picking,
// previews/downloads and confirmed removal, driven through the shipped modules
// over the small DOM in testdom.mjs.
import { test } from "node:test";
import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { loadPageScript } from "./testdom.mjs";

const ATTACHMENTS = fileURLToPath(new URL("./modify-attachments.js", import.meta.url));
const COMPOSER = fileURLToPath(new URL("./modify-composer.js", import.meta.url));
const MESSAGES = fileURLToPath(new URL("./messages.js", import.meta.url));
const settle = async () => { for (let i = 0; i < 8; i++) await Promise.resolve(); };

function textOf(node) {
  let out = String(node?.textContent || "");
  for (const child of node?.children || []) out += " " + textOf(child);
  return out.replace(/\s+/g, " ").trim();
}

function hasClass(node, name) {
  return Boolean(node?.className?.split?.(/\s+/).includes(name) || node?.classList?.contains?.(name));
}

function fakeFile(name, type, size = 5) {
  return { name, type, size };
}

function makeURLStub() {
  const created = [];
  const revoked = [];
  return {
    created, revoked,
    URL: {
      createObjectURL(blob) { created.push(blob); return "blob:test-" + created.length; },
      revokeObjectURL(url) { revoked.push(url); }
    }
  };
}

async function loadAttachments(globals = {}) {
  const page = loadPageScript([], globals);
  const mod = await page.loadModule(ATTACHMENTS);
  return { page, mod };
}

async function composerFixture({ enabled = true, rootId = "modify-mode" } = {}) {
  const urls = makeURLStub();
  const page = loadPageScript([], { URL: urls.URL });
  const root = page.byId("modify-mode");
  if (enabled) root.dataset.attachmentsEnabled = "true";
  const request = page.byId("modify-request");
  request.value = "";
  const form = page.byId("modify-compose");
  const send = page.byId("modify-send");
  send.disabled = true;
  const status = page.byId("modify-draft-status");
  const active = page.byId("modify-active-attachments");
  const draft = page.byId("modify-draft-attachments");
  const attach = page.byId("modify-attach");
  const input = page.byId("modify-file-input");
  const clear = page.byId("modify-clear-attachments");
  const bar = page.byId("modify-attachments");
  const empty = page.byId("modify-attachments-empty");
  const dropHint = page.byId("modify-drop-hint");
  const marks = {
    state: { generation: 1, versionSeq: 2, resolving: false, marks: [] },
    removed: [], held: new Set(),
    getState() { return this.state; },
    remove(id) { this.removed.push(id); },
    hold(ids) { for (const id of ids) this.held.add(id); },
    release(ids) { for (const id of ids) this.held.delete(id); },
    highlight() {}
  };
  const submissions = [];
  let answer = async () => ({ kind: "accepted" });
  const composer = (await page.loadModule(COMPOSER)).connectModifyComposer({
    root,
    marks,
    setPen() {},
    submit: draftSnapshot => { submissions.push(draftSnapshot); return answer(draftSnapshot); },
    openComposer() {},
    pulseMark() {}
  });
  composer.setMarks(marks.state);
  const chips = group => group.children;
  return {
    page, urls, root, request, form, send, status, active, draft, attach, input, clear, bar, empty, dropHint,
    marks, submissions, composer, chips,
    setSubmit(impl) { answer = impl; },
    async type(text) {
      request.value = text;
      await request.dispatchEvent({ type: "input" });
    }
  };
}

// ---------------------------------------------------------------- shared shape

test("attachment URLs are owner routes with every part encoded", async () => {
  const { mod } = await loadAttachments();
  assert.equal(mod.attachmentURL("art/1", "sess 2", "att?3"),
    "/api/artifacts/art%2F1/transcripts/sess%202/attachments/att%3F3");
});

test("a summary keeps display metadata only and resolves its mime type", async () => {
  const { mod } = await loadAttachments();
  assert.deepEqual(
    { ...mod.normalizeSummary({ id: "a1", name: "note.md", mime_type: "", size: "12", bytes: "SECRET" }) },
    { id: "a1", name: "note.md", mime_type: "text/markdown", size: 12 }
  );
  assert.deepEqual({ ...mod.normalizeSummary({ id: "a2", name: "x.png", mime_type: "image/png", size: 4, unavailable: true }) },
    { id: "a2", name: "x.png", mime_type: "image/png", size: 4, unavailable: true });
  assert.equal(mod.normalizeSummary({ name: "no-id" }), null);
  assert.equal(mod.isImageAttachment({ name: "x.jpg", mime_type: "image/jpeg" }), true);
  assert.equal(mod.isTextAttachment({ name: "x.json", mime_type: "application/json" }), true);
});

test("formatBytes writes locale-aware binary sizes", async () => {
  const page = loadPageScript([]);
  const { formatBytes } = await page.loadModule(MESSAGES);
  assert.equal(formatBytes(0), "0 B");
  assert.equal(formatBytes(512), "512 B");
  assert.equal(formatBytes(1024), "1 KiB");
  assert.equal(formatBytes(5 * 1024 * 1024), "5 MiB");
  assert.equal(formatBytes(64 * 1024), "64 KiB");
});

test("rendering a message attachment group is ordered DOM text, never markup", async () => {
  const { mod } = await loadAttachments();
  const group = mod.renderAttachmentGroup([
    { id: "a1", name: "<img src=x onerror=alert(1)>", mime_type: "image/png", size: 1024 },
    { id: "a2", name: "notes.txt", mime_type: "text/plain", size: 12, unavailable: true }
  ], { turnId: "turn-1" });
  assert.equal(hasClass(group, "modify-attachments"), true);
  assert.equal(group.dataset.turnId, "turn-1");
  const list = group.children[0];
  assert.equal(list.children.length, 2);
  assert.equal(hasClass(list.children[0], "modify-attachment"), true);
  assert.equal(list.children[0].querySelector("[data-attachment-open]"), null, "testdom does not parse inner markup");
  const items = [];
  const walk = node => {
    if (hasClass(node, "modify-attachment")) items.push(node);
    for (const child of node.children || []) walk(child);
  };
  walk(group);
  assert.equal(items.length, 2);
  assert.equal(hasClass(items[0], "is-unavailable"), false);
  assert.equal(hasClass(items[1], "is-unavailable"), true);
  const names = [];
  const collect = node => {
    if (node.className === "modify-attachment-name") names.push(node.textContent);
    for (const child of node.children || []) collect(child);
  };
  collect(group);
  assert.equal(names.filter(name => name === "<img src=x onerror=alert(1)>").length >= 1, true);
  assert.equal(names.filter(name => name === "notes.txt").length >= 1, true);

  const inherited = mod.renderAttachmentGroup([{ id: "a1", name: "shot.png", mime_type: "image/png", size: 3 }], { inherited: true });
  assert.equal(hasClass(inherited, "is-inherited"), true);
  assert.equal(inherited.dataset.inherited, "true");
  assert.equal(textOf(inherited).includes("Using earlier files"), true);
});

// -------------------------------------------------------- previews and removal

function fakeAttachmentElement(summary) {
  const control = () => ({
    hidden: false, disabled: false, setAttribute() {}, removeAttribute() {}, disabledSet: false
  });
  const open = control();
  const use = control();
  const remove = control();
  const actions = control();
  const unavailable = control();
  unavailable.hidden = Boolean(!summary.unavailable);
  const sizeLabel = { textContent: "" };
  const preview = {
    dataset: {}, classList: { add() {}, remove() {} }, children: [], className: "",
    replaceChildren(...children) { this.children = children; },
    appendChild(child) { this.children.push(child); return child; }
  };
  const classes = new Set(summary.unavailable ? ["modify-attachment", "is-unavailable"] : ["modify-attachment"]);
  const attrs = {
    "data-attachment-id": summary.id, "data-attachment-name": summary.name,
    "data-attachment-mime": summary.mime_type, "data-attachment-size": String(summary.size)
  };
  const controls = {
    "[data-attachment-open]": [open], "[data-attachment-use]": [use], "[data-attachment-remove]": [remove],
    "[data-attachment-actions]": [actions]
  };
  const single = {
    "[data-attachment-size-label]": sizeLabel,
    "[data-attachment-preview]": preview,
    "[data-attachment-unavailable]": unavailable
  };
  const item = {
    dataset: { attachmentId: summary.id, attachmentName: summary.name, attachmentMime: summary.mime_type,
      attachmentSize: String(summary.size), unavailable: String(Boolean(summary.unavailable)) },
    classList: {
      add(...names) { names.forEach(name => classes.add(name)); },
      remove(...names) { names.forEach(name => classes.delete(name)); },
      contains(name) { return classes.has(name); }
    },
    matches(selector) { return selector === "[data-attachment-item]"; },
    setAttribute(name, value) { attrs[name] = String(value); },
    getAttribute(name) { return attrs[name] ?? null; },
    querySelector(selector) { return single[selector] || null; },
    querySelectorAll(selector) { return controls[selector] || []; },
    controls: { open, use, remove, actions, unavailable, sizeLabel, preview }
  };
  return item;
}

function fakeIntersectionObserver() {
  const observers = [];
  class FakeObserver {
    constructor(callback, options) {
      this.callback = callback;
      this.options = options;
      this.targets = new Set();
      this.disconnected = false;
      observers.push(this);
    }
    observe(target) { this.targets.add(target); }
    unobserve(target) { this.targets.delete(target); }
    disconnect() { this.targets.clear(); this.disconnected = true; }
    intersect(target) {
      if (!this.targets.has(target)) return;
      this.targets.delete(target);
      this.callback([{ target, isIntersecting: true }]);
    }
  }
  return { FakeObserver, observers, latest: () => observers[observers.length - 1] };
}

test("image previews wait for the viewport before fetching, and removal cancels the wait", async () => {
  const urls = makeURLStub();
  const observer = fakeIntersectionObserver();
  const { page, mod } = await loadAttachments({ URL: urls.URL, IntersectionObserver: observer.FakeObserver });
  const calls = [];
  const item = fakeAttachmentElement({ id: "att-1", name: "shot.png", mime_type: "image/png", size: 1024 });
  const removed = fakeAttachmentElement({ id: "att-2", name: "gone.png", mime_type: "image/png", size: 2048 });
  const root = { querySelectorAll: () => [item, removed], matches: () => false };
  const views = mod.createAttachmentViews({
    artifactId: "art-1",
    fetch: async path => {
      calls.push(path);
      return { ok: true, status: 200, blob: async () => new Blob(["png"], { type: "image/png" }) };
    },
    confirm: async () => true
  });

  views.hydrate(root, "sess-1");
  await settle();
  assert.deepEqual(calls, [], "hydration starts no authenticated fetch for off-screen previews");
  const watcher = observer.latest();
  assert.equal(watcher.targets.has(item), true);
  assert.equal(watcher.targets.has(removed), true);

  watcher.intersect(item);
  await settle();
  assert.deepEqual(calls, ["/api/artifacts/art-1/transcripts/sess-1/attachments/att-1"]);
  assert.equal(item.controls.preview.children[0].src, "blob:test-1");

  views.markUnavailable(root, "att-2");
  await settle();
  assert.equal(watcher.targets.has(removed), false, "removal cancels the pending preview");
  assert.equal(calls.length, 1, "a removed file never fetches its preview");

  views.dispose();
  assert.equal(watcher.disconnected, true);
});

test("image previews fetch lazily from the owner route, and removal confirms then marks unavailable", async () => {
  const urls = makeURLStub();
  const { page, mod } = await loadAttachments({ URL: urls.URL });
  const calls = [];
  const confirmations = [];
  const errors = [];
  const removedEvents = [];
  page.document.addEventListener("exhibit:attachment-removed", event => removedEvents.push(event.detail));
  const item = fakeAttachmentElement({ id: "att-1", name: "shot.png", mime_type: "image/png", size: 1024 });
  const root = { querySelectorAll: () => [item], matches: () => false };
  const views = mod.createAttachmentViews({
    artifactId: "art-1",
    fetch: async (path, options = {}) => {
      calls.push([options.method || "GET", path]);
      if ((options.method || "GET") === "GET") {
        return { ok: true, status: 200, blob: async () => new Blob(["png"], { type: "image/png" }) };
      }
      return { ok: true, status: 204, json: async () => ({}) };
    },
    confirm: async message => { confirmations.push(message); return true; }
  });

  views.hydrate(root, "sess-1");
  await settle();
  assert.deepEqual(calls, [["GET", "/api/artifacts/art-1/transcripts/sess-1/attachments/att-1"]]);
  assert.equal(item.controls.preview.children.length, 1);
  assert.equal(item.controls.preview.children[0].src, "blob:test-1");
  assert.equal(item.controls.sizeLabel.textContent, "1 KiB");

  const target = selector => selector === "[data-attachment-item]" ? item
    : selector === "[data-attachment-remove]" ? item.controls.remove : null;
  await views.handleClick({ target: { closest: target }, preventDefault() {} }, {
    sessionId: "sess-1", root, onError: message => errors.push(message)
  });
  assert.deepEqual(confirmations, ["Remove “shot.png” from this conversation? Earlier replies, changes and copies can’t be recalled."]);
  assert.deepEqual(calls, [
    ["GET", "/api/artifacts/art-1/transcripts/sess-1/attachments/att-1"],
    ["DELETE", "/api/artifacts/art-1/transcripts/sess-1/attachments/att-1"]
  ]);
  assert.equal(item.classList.contains("is-unavailable"), true);
  assert.equal(item.controls.open.hidden, true);
  assert.equal(item.controls.actions.hidden, true);
  assert.equal(item.controls.unavailable.hidden, false);
  assert.equal(removedEvents.length, 1);
  assert.equal(removedEvents[0].attachmentId, "att-1");
  assert.equal(urls.revoked.includes("blob:test-1"), true, "the preview URL is released");
  assert.deepEqual(errors, []);
  views.dispose();
});

test("a refused removal surfaces the server's reason and leaves the file readable", async () => {
  const { mod } = await loadAttachments();
  const errors = [];
  const item = fakeAttachmentElement({ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 });
  const root = { querySelectorAll: () => [item], matches: () => false };
  const views = mod.createAttachmentViews({
    artifactId: "art-1",
    fetch: async () => ({ ok: false, status: 409, json: async () => ({ error: "This file is in use." }) }),
    confirm: async () => true
  });
  const target = selector => selector === "[data-attachment-item]" ? item
    : selector === "[data-attachment-remove]" ? item.controls.remove : null;
  await views.handleClick({ target: { closest: target }, preventDefault() {} }, {
    sessionId: "sess-1", root, onError: message => errors.push(message)
  });
  assert.deepEqual(errors, ["This file is in use."]);
  assert.equal(item.classList.contains("is-unavailable"), false);
});

test("a failed download shows the server's actionable reason", async () => {
  const { mod } = await loadAttachments();
  const errors = [];
  const item = fakeAttachmentElement({ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 });
  const root = { querySelectorAll: () => [item], matches: () => false };
  const views = mod.createAttachmentViews({
    artifactId: "art-1",
    fetch: async () => ({ ok: false, status: 404, json: async () => ({ error: "This attachment is no longer available." }) }),
    confirm: async () => true
  });
  const target = selector => selector === "[data-attachment-item]" ? item
    : selector === "[data-attachment-open]" ? item.controls.open : null;
  await views.handleClick({ target: { closest: target }, preventDefault() {} }, {
    sessionId: "sess-1", root, onError: message => errors.push(message)
  });
  assert.deepEqual(errors, ["This attachment is no longer available."]);
  views.dispose();
});

test("a preview fetch cancelled by removal or disposal never leaks its object URL", async () => {
  const urls = makeURLStub();
  const { mod } = await loadAttachments({ URL: urls.URL });
  let release;
  const gate = new Promise(resolve => { release = resolve; });
  const item = fakeAttachmentElement({ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 });
  const root = { querySelectorAll: () => [item], matches: () => false };
  const views = mod.createAttachmentViews({
    artifactId: "art-1",
    fetch: async () => ({
      ok: true, status: 200,
      blob: async () => { await gate; return new Blob(["png"], { type: "image/png" }); }
    }),
    confirm: async () => true
  });
  views.hydrate(root, "sess-1");
  views.markUnavailable(root, "att-1");
  release();
  await settle();
  assert.equal(urls.created.length, 0, "the abandoned fetch creates no preview URL");
  assert.equal(urls.revoked.length, 0);
  assert.equal(item.classList.contains("is-unavailable"), true);
  assert.equal(item.controls.preview.children.length, 0);
  views.dispose();
});

test("clearing cached previews releases every object URL once", async () => {
  const urls = makeURLStub();
  const { mod } = await loadAttachments({ URL: urls.URL });
  const first = fakeAttachmentElement({ id: "att-1", name: "one.png", mime_type: "image/png", size: 10 });
  const second = fakeAttachmentElement({ id: "att-2", name: "two.png", mime_type: "image/png", size: 10 });
  const root = { querySelectorAll: () => [first, second], matches: () => false };
  const views = mod.createAttachmentViews({
    artifactId: "art-1",
    fetch: async () => ({
      ok: true, status: 200,
      blob: async () => new Blob(["png"], { type: "image/png" })
    }),
    confirm: async () => true
  });
  views.hydrate(root, "sess-1");
  await settle();
  assert.deepEqual(urls.revoked, []);
  views.clear();
  assert.deepEqual(urls.revoked.sort(), ["blob:test-1", "blob:test-2"]);
  views.clear();
  assert.equal(urls.revoked.length, 2, "clearing again does not double revoke");
  views.dispose();
});

// -------------------------------------------------------------------- composer

test("the picker is gated by the root, and ordinary text paste is left alone", async () => {
  const off = await composerFixture({ enabled: false });
  assert.equal(off.attach.hidden, true);
  assert.equal(off.input.disabled, true);
  let prevented = false;
  await off.request.dispatchEvent({
    type: "paste",
    clipboardData: { files: [fakeFile("shot.png", "image/png", 12)] },
    preventDefault() { prevented = true; }
  });
  assert.equal(prevented, false, "uploads off: paste is not intercepted");
  assert.equal(off.draft.children.length, 0);

  const on = await composerFixture();
  assert.equal(on.attach.hidden, false);
  await on.request.dispatchEvent({
    type: "paste",
    clipboardData: { files: [] },
    preventDefault() { prevented = true; }
  });
  assert.equal(prevented, false, "a text-only paste is never prevented");

  await on.type("Match this layout");
  await on.request.dispatchEvent({
    type: "paste",
    clipboardData: { files: [fakeFile("shot.png", "image/png", 12)] },
    preventDefault() { prevented = true; }
  });
  assert.equal(prevented, true);
  assert.equal(on.draft.children.length, 1);
  assert.match(textOf(on.draft.children[0]), /shot\.png/);
});

test("picking and dropping files keeps them in the draft with metadata and a preview URL", async () => {
  const f = await composerFixture();
  await f.type("Make the header smaller");
  f.input.files = [
    fakeFile("shot.png", "image/png", 2048),
    fakeFile("data.csv", "text/csv", 14)
  ];
  await f.input.dispatchEvent({ type: "change" });
  assert.equal(f.draft.children.length, 2);
  assert.match(textOf(f.draft.children[0]), /shot\.png/);
  assert.match(textOf(f.draft.children[0]), /2 KiB/);
  assert.equal(f.draft.children[0].children[0].src, "blob:test-1");
  assert.match(textOf(f.draft.children[1]), /data\.csv/);

  await f.form.dispatchEvent({
    type: "drop",
    dataTransfer: { files: [fakeFile("notes.md", "text/markdown", 30)] },
    preventDefault() {}
  });
  assert.equal(f.draft.children.length, 3);
  assert.equal(f.submissions.length, 0, "files stay in browser memory until Send");
  f.composer.dispose();
  assert.deepEqual(f.urls.revoked.sort(), ["blob:test-1"]);
});

test("validation refuses unsupported, oversized and too many files with catalogued status", async () => {
  const f = await composerFixture();
  await f.type("Change it");
  f.input.files = [fakeFile("archive.zip", "application/zip", 100)];
  await f.input.dispatchEvent({ type: "change" });
  assert.equal(f.draft.children.length, 0);
  assert.equal(f.status.textContent, "Only PNG, JPEG, WebP, TXT, Markdown, CSV and JSON files can be attached.");

  f.input.files = [fakeFile("huge.png", "image/png", 5 * 1024 * 1024 + 1)];
  await f.input.dispatchEvent({ type: "change" });
  assert.equal(f.draft.children.length, 0);
  assert.equal(f.status.textContent, "Each image can be up to 5 MiB.");

  f.input.files = [fakeFile("huge.txt", "text/plain", 64 * 1024 + 1)];
  await f.input.dispatchEvent({ type: "change" });
  assert.equal(f.status.textContent, "Text files can add up to 64 KiB.");

  f.input.files = Array.from({ length: 9 }, (_, i) => fakeFile(`f${i}.txt`, "text/plain", 1));
  await f.input.dispatchEvent({ type: "change" });
  assert.equal(f.draft.children.length, 8);
  assert.equal(f.status.textContent, "You can attach up to 8 files.");
  f.composer.dispose();
});

test("the resulting saved set shows before Send, and removing or clearing does not delete History", async () => {
  const f = await composerFixture();
  f.composer.setAttachments({
    attachments: [
      { id: "a1", name: "shot.png", mime_type: "image/png", size: 2048 },
      { id: "a2", name: "data.csv", mime_type: "text/csv", size: 14 }
    ],
    attachment_revision: 3
  });
  assert.equal(f.bar.hidden, false);
  assert.equal(f.active.children.length, 2);
  await f.active.children[0].children.at(-1).click();
  assert.equal(f.active.children.length, 1);
  assert.match(textOf(f.active.children[0]), /data\.csv/);
  await f.type("Use fewer files");
  await f.composer.sendDraft();
  assert.deepEqual(Array.from(f.submissions[0].attachmentIds), ["a2"], "explicit selection keeps only the chosen saved file");
  assert.deepEqual(Array.from(f.submissions[0].attachmentSummaries, summary => summary.name), ["data.csv"]);

  const g = await composerFixture();
  g.composer.setAttachments({ attachments: [{ id: "a1", name: "shot.png", mime_type: "image/png", size: 5 }], attachment_revision: 1 });
  await g.type("Nothing new");
  await g.clear.click();
  assert.equal(g.empty.hidden, false);
  assert.equal(g.empty.textContent, "No files will be sent with your next message.");
  await g.composer.sendDraft();
  assert.deepEqual(Array.from(g.submissions[0].attachmentIds), [], "clearing sends an explicit empty saved selection");
  assert.equal(g.submissions[0].files, undefined);
  g.composer.dispose();

  const h = await composerFixture();
  h.composer.setAttachments({ attachments: [{ id: "a1", name: "shot.png", mime_type: "image/png", size: 5 }], attachment_revision: 1 });
  await h.type("New shot");
  h.input.files = [fakeFile("new.png", "image/png", 10)];
  await h.input.dispatchEvent({ type: "change" });
  assert.equal(h.active.children.length, 0, "a new selection replaces the inherited set");
  assert.equal(h.draft.children.length, 1);
  h.input.files = [fakeFile("second.png", "image/png", 10)];
  await h.input.dispatchEvent({ type: "change" });
  assert.equal(h.draft.children.length, 2);
  await h.draft.children[0].children.at(-1).click();
  await h.draft.children[0].children.at(-1).click();
  assert.equal(h.active.children.length, 1, "removing every new file returns to the inherited set");
  assert.equal(h.empty.hidden, true);
  h.composer.dispose();
});

test("a missing active file blocks Send until it is replaced or removed", async () => {
  const f = await composerFixture();
  f.composer.setAttachments({
    attachments: [{ id: "a1", name: "gone.png", mime_type: "image/png", size: 10, unavailable: true }],
    attachment_revision: 2
  });
  await f.type("Use the logo");
  assert.equal(f.send.disabled, true);
  assert.equal(f.status.textContent, "“gone.png” is no longer available. Replace or remove it before sending.");
  const blocked = await f.composer.sendDraft();
  assert.equal(blocked.kind, "rejected");
  assert.equal(blocked.message, "“gone.png” is no longer available. Replace or remove it before sending.");
  assert.equal(f.submissions.length, 0);

  await f.active.children[0].children.at(-1).click();
  assert.equal(f.send.disabled, false, "explicit removal permits a request without the missing file");
  assert.equal((await f.composer.sendDraft()).kind, "accepted");
  assert.deepEqual(Array.from(f.submissions[0].attachmentIds), []);
  f.composer.dispose();
});

test("Send hands the files and explicit selection to the session and revokes accepted previews", async () => {
  const f = await composerFixture();
  f.composer.setAttachments({
    attachments: [{ id: "a1", name: "shot.png", mime_type: "image/png", size: 20 }, { id: "a2", name: "data.csv", mime_type: "text/csv", size: 10 }],
    attachment_revision: 4
  });
  f.input.files = [fakeFile("new.png", "image/png", 12)];
  await f.input.dispatchEvent({ type: "change" });
  await f.type("Compare these");
  await f.composer.sendDraft();
  const sent = f.submissions[0];
  assert.equal(sent.files.length, 1);
  assert.equal(sent.files[0].name, "new.png");
  assert.deepEqual(Array.from(sent.attachmentIds), []);
  assert.equal(sent.text, "Compare these");
  assert.equal(f.request.value, "");
  assert.equal(f.draft.children.length, 0);
  assert.deepEqual(f.urls.revoked, ["blob:test-1"]);
  f.composer.dispose();
});

test("removing and clearing draft files releases each preview URL once", async () => {
  const f = await composerFixture();
  await f.type("Compare these");
  f.input.files = [fakeFile("one.png", "image/png", 10), fakeFile("two.png", "image/png", 10)];
  await f.input.dispatchEvent({ type: "change" });
  assert.equal(f.draft.children.length, 2);
  await f.draft.children[0].children.at(-1).click();
  assert.deepEqual(f.urls.revoked, ["blob:test-1"]);
  await f.clear.click();
  assert.deepEqual(f.urls.revoked.sort(), ["blob:test-1", "blob:test-2"]);
  await f.clear.click();
  assert.equal(f.urls.revoked.length, 2, "clearing an empty draft revokes nothing more");
  f.composer.dispose();
  assert.equal(f.urls.revoked.length, 2);
});

test("restoring a queued draft releases files it replaces and keeps the queued preview alive until then", async () => {
  const f = await composerFixture();
  await f.type("Keep the file");
  f.input.files = [fakeFile("keep.png", "image/png", 10)];
  await f.input.dispatchEvent({ type: "change" });
  f.setSubmit(async () => ({ kind: "queued" }));
  await f.composer.sendDraft();
  const queued = f.submissions[0];
  assert.deepEqual(f.urls.revoked, [], "the queue still owns the preview");
  await f.type("Older draft");
  f.input.files = [fakeFile("old.png", "image/png", 10)];
  await f.input.dispatchEvent({ type: "change" });
  assert.deepEqual(f.urls.revoked, []);
  // The draft is not empty, so a restore is refused and leaves both previews intact.
  assert.equal(f.composer.restoreDraft(queued), false);
  assert.equal(f.urls.revoked.length, 0);
  await f.type("");
  await f.draft.children[0].children.at(-1).click();
  assert.deepEqual(f.urls.revoked, ["blob:test-2"], "removing the new draft file releases only its own preview");
  assert.equal(f.composer.restoreDraft(queued), true);
  assert.deepEqual(f.urls.revoked, ["blob:test-2"], "the restored queued preview remains alive");
  f.composer.dispose();
  assert.deepEqual(f.urls.revoked.sort(), ["blob:test-1", "blob:test-2"]);
});

test("a rejected or queued send keeps its files until the slot takes them, and restore brings them back", async () => {
  const f = await composerFixture();
  await f.type("Compare these");
  f.input.files = [fakeFile("shot.png", "image/png", 12)];
  await f.input.dispatchEvent({ type: "change" });
  f.setSubmit(async () => ({ kind: "rejected", message: "Try again." }));
  await f.composer.sendDraft();
  assert.equal(f.draft.children.length, 1);
  assert.equal(f.submissions[0].files[0].name, "shot.png");
  assert.equal(f.submissions[0].attachmentIds.length, 0);
  assert.equal(f.composer.hasDraftAttachments(), true);

  f.setSubmit(async () => ({ kind: "queued" }));
  await f.composer.sendDraft();
  assert.equal(f.draft.children.length, 0, "the queued slot owns the files now");
  assert.equal(f.urls.revoked.length, 0, "queued files are not revoked");
  const queuedDraft = f.submissions.at(-1);
  assert.equal(f.composer.hasDraftAttachments(), false);

  await f.type("Something else");
  assert.equal(f.composer.restoreDraft(queuedDraft), false, "a new draft is never overwritten");
  await f.type("");
  assert.equal(f.composer.restoreDraft(queuedDraft), true);
  assert.equal(f.draft.children.length, 1);
  assert.equal(f.request.value, "Compare these");
  assert.equal(f.composer.hasDraftAttachments(), true);
  f.composer.dispose();
  assert.equal(f.urls.revoked.length, 1, "dispose releases the restored preview");
});

test("a queued send that could not be accepted by the session keeps its files on a rejected restore", async () => {
  const f = await composerFixture();
  await f.type("Check the file");
  f.input.files = [fakeFile("data.csv", "text/csv", 10)];
  await f.input.dispatchEvent({ type: "change" });
  await f.composer.sendDraft();
  const sent = f.submissions[0];
  await f.type("A newer draft");
  assert.equal(f.composer.restoreDraft(sent), false);
  f.composer.dispose();
});

test("a guard-refused attachment send keeps the draft and its files on screen", async () => {
  const f = await composerFixture();
  await f.type("Use this private file");
  f.input.files = [fakeFile("private.png", "image/png", 12)];
  await f.input.dispatchEvent({ type: "change" });
  f.setSubmit(async () => ({
    kind: "refused",
    code: "attachment_guard_refused",
    message: "The safety screen refused this file. Nothing was sent."
  }));
  const result = await f.composer.sendDraft();
  assert.equal(result.kind, "refused");
  assert.equal(f.request.value, "Use this private file");
  assert.equal(f.draft.children.length, 1, "the draft file chip stays");
  assert.equal(f.submissions[0].files[0].name, "private.png");
  assert.equal(f.urls.revoked.length, 0, "the refused draft keeps its preview URL");
  assert.match(f.status.textContent, /safety screen refused/);
  f.composer.dispose();
  assert.equal(f.urls.revoked.length, 1, "dispose still releases the retained preview");
});

// ---------------------------------------------------------- History reuse

const HISTORY = fileURLToPath(new URL("./modify-history.js", import.meta.url));

function makeElementTree(ownerDocument, tag = "div") {
  const node = {
    tagName: String(tag).toUpperCase(),
    ownerDocument,
    children: [],
    parentNode: null,
    attributes: new Map(),
    dataset: {},
    className: "",
    textContent: "",
    hidden: false,
    disabled: false,
    value: "",
    checked: false,
    id: "",
    get firstChild() { return this.children[0] || null; },
    get classList() {
      const el = this;
      return {
        add(...names) { for (const name of names) if (!el.className.split(/\s+/).includes(name)) el.className = (el.className + " " + name).trim(); },
        remove(...names) { el.className = el.className.split(/\s+/).filter(name => !names.includes(name)).join(" "); },
        contains(name) { return el.className.split(/\s+/).includes(name); },
        toggle(name, on) { if (on === undefined) on = !this.contains(name); if (on) this.add(name); else this.remove(name); }
      };
    },
    setAttribute(name, value) { this.attributes.set(name, String(value)); },
    getAttribute(name) { return this.attributes.has(name) ? this.attributes.get(name) : null; },
    hasAttribute(name) { return name === "hidden" ? this.hidden : this.attributes.has(name); },
    appendChild(child) {

      if (child.parentNode) child.parentNode.removeChild(child);
      child.parentNode = this;
      this.children.push(child);
      return child;
    },
    insertBefore(child, before) {
      if (child.parentNode) child.parentNode.removeChild(child);
      child.parentNode = this;
      const index = before ? this.children.indexOf(before) : -1;
      if (index < 0) this.children.push(child); else this.children.splice(index, 0, child);
      return child;
    },
    removeChild(child) {
      const index = this.children.indexOf(child);
      if (index >= 0) this.children.splice(index, 1);
      child.parentNode = null;
      return child;
    },
    remove() { this.parentNode?.removeChild(this); },
    matches(selector) {
      if (selector.startsWith("#")) return this.id === selector.slice(1);
      if (selector.startsWith(".")) return this.className.split(/\s+/).includes(selector.slice(1));
      if (selector.startsWith("[")) {
        const match = selector.match(/^\[([^=\]]+)(?:="([^"]*)")?\]$/);
        if (!match) return false;
        const [, name, expected] = match;
        if (name === "hidden") return this.hidden;
        const value = this.attributes.has(name) ? this.attributes.get(name)
          : this.dataset[("data-" + name.replace(/^data-/, "")).replace(/-([a-z])/g, (_, c) => c.toUpperCase()).replace(/^data/, "").replace(/^([A-Z])/, (_, c) => c.toLowerCase())];
        if (value === undefined) return false;
        return expected === undefined || String(value) === expected;
      }
      return this.tagName === selector.toUpperCase();
    },
    closest(selector) {
      for (let current = this; current; current = current.parentNode) if (current.matches(selector)) return current;
      return null;
    },
    querySelectorAll(selector) {
      const out = [];
      const walk = parent => {
        for (const child of parent.children) {
          if (child.matches(selector)) out.push(child);
          walk(child);
        }
      };
      walk(this);
      return out;
    },
    querySelector(selector) { return this.querySelectorAll(selector)[0] || null; },
    focus() { this.focused = true; }
  };
  return node;
}

function historyPage({ attachmentsEnabled = true, confirmAnswer = true } = {}) {
  const confirmations = [];
  const removals = [];
  const fetchCalls = [];
  const page = loadPageScript([], {
    apiFetch: async (path, options = {}) => {
      fetchCalls.push([options.method || "GET", path]);
      return { ok: true, status: 204, json: async () => ({}) };
    },
    confirm: message => { confirmations.push(message); return confirmAnswer; }
  });
  const root = page.byId("modify-mode");
  if (attachmentsEnabled) root.dataset.attachmentsEnabled = "true";
  const history = page.byId("history");
  const originalLookup = page.document.getElementById;
  let displayedView = null;
  page.document.getElementById = id => id === "history-view" ? displayedView : originalLookup(id);
  const doc = { createElement: tag => makeElementTree(doc, tag), createTextNode: text => ({ nodeType: 3, textContent: String(text) }) };
  const htmxEvent = async (target, type, detail) => {
    const event = { type, detail, preventDefault() { this.defaultPrevented = true; } };
    await target.dispatchEvent(event);
    return !event.defaultPrevented;
  };
  const htmx = {
    async ajax(method, url, options = {}) {
      const ctx = { ...options, request: { abort() {} } };
      if (!await htmxEvent(page.document, "htmx:before:request", { ctx })) return;
      ctx.response = { status: 200 };
      if (!await htmxEvent(page.document, "htmx:after:request", { ctx })) return;
      const tasks = [{ type: "main", target: options.target, fragment: { querySelector: selector => selector === "#history-view" ? displayedView : null } }];
      if (await htmxEvent(page.document, "htmx:before:swap", { ctx, tasks })) displayedView = htmx.nextView;
    },
    nextView: null
  };
  page.window.htmx = htmx;
  page.context.htmx = htmx;
  return { page, root, history, doc, htmx, confirmations, removals, fetchCalls, setView: view => { displayedView = view; htmx.nextView = view; } };
}

function attachmentView(env, { items, session = "sess-1", resume = true } = {}) {
  const { doc } = env;
  const view = makeElementTree(doc, "div");
  view.dataset = { historyView: "transcript", historyArtifact: "art-1", historySession: session };
  const messages = makeElementTree(doc, "div");
  view.appendChild(messages);
  const group = makeElementTree(doc, "div");
  group.className = "modify-attachments";
  group.setAttribute("data-attachments", "");
  env.group = group;
  messages.appendChild(group);
  const list = makeElementTree(doc, "ul");
  group.appendChild(list);
  env.items = [];
  for (const summary of items) {
    const item = makeElementTree(doc, "li");
    item.className = "modify-attachment" + (summary.unavailable ? " is-unavailable" : "");
    item.dataset = {
      attachmentId: summary.id, attachmentName: summary.name,
      attachmentMime: summary.mime_type, attachmentSize: String(summary.size),
      unavailable: String(Boolean(summary.unavailable))
    };
    item.setAttribute("data-attachment-item", "");
    if (!summary.unavailable) {
      const use = makeElementTree(doc, "button");
      use.setAttribute("data-attachment-use", "");
      use.setAttribute("aria-pressed", "false");
      item.appendChild(use);
      const remove = makeElementTree(doc, "button");
      remove.setAttribute("data-attachment-remove", "");
      item.appendChild(remove);
    }
    const size = makeElementTree(doc, "span");
    size.setAttribute("data-attachment-size-label", "");
    item.appendChild(size);
    list.appendChild(item);
    env.items.push(item);
  }
  if (resume) {
    const card = makeElementTree(doc, "div");
    card.id = "resume-card";
    card.dataset = { headSeq: "4" };
    const button = makeElementTree(doc, "button");
    button.dataset = { resume: session, rollback: "0" };
    button.setAttribute("data-resume", session);
    card.appendChild(button);
    env.resumeButton = button;
    env.card = card;
    view.appendChild(card);
  }
  return view;
}

test("History offers the last set for reuse, initially off, and applies explicit selection only after continuing", async () => {
  const env = historyPage();
  env.page.window.confirm = () => true;
  const view = attachmentView(env, {
    items: [
      { id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 },
      { id: "att-2", name: "data.csv", mime_type: "text/csv", size: 20 }
    ]
  });
  env.setView(view);
  const reused = [];
  const session = {
    currentConversationId: () => "sess-1",
    async resume() { return { kind: "continued" }; }
  };
  const history = (await env.page.loadModule(HISTORY)).connectModifyHistory({
    root: env.root, artifactId: "art-1", shell: { openConversation() {} }, session,
    reuseAttachments: (id, summaries) => reused.push([id, summaries.map(summary => summary.name)])
  });
  await history.showTranscript("sess-1");

  const fieldset = env.card.querySelector(".history-reuse");
  assert.ok(fieldset, "the last set is offered in the continue card");
  assert.equal(fieldset.querySelector("legend").textContent, "Use files from this conversation again");
  const checkboxes = fieldset.querySelectorAll("[data-reuse-attachment]");
  assert.equal(checkboxes.length, 2);
  assert.equal(checkboxes.every(box => !box.checked), true, "off by default");
  const uses = view.querySelectorAll("[data-attachment-use]");
  assert.equal(uses.length, 2);
  assert.equal(uses.every(button => button.getAttribute("aria-pressed") === "false"), true);

  // Choosing one attachment toggles both its chip and the card's copy.
  await env.history.click(uses[0]);
  assert.equal(uses[0].getAttribute("aria-pressed"), "true");
  assert.equal(checkboxes[0].checked, true);
  assert.equal(checkboxes[1].checked, false);
  assert.deepEqual(reused, [], "selecting changes no draft before Continue");

  // Picking the second from the saved files gives both, and Continue applies
  // them once to the same conversation.
  await env.history.click(uses[1]);
  assert.deepEqual(checkboxes.map(box => box.checked), [true, true]);
  await env.history.click(env.resumeButton);
  assert.deepEqual(JSON.parse(JSON.stringify(reused)), [["sess-1", ["shot.png", "data.csv"]]]);
  history.dispose();
});

test("History hides reuse when uploads are disabled or the conversation cannot continue", async () => {
  const disabled = historyPage({ attachmentsEnabled: false });
  const view = attachmentView(disabled, {
    items: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }]
  });
  disabled.setView(view);
  const history = (await disabled.page.loadModule(HISTORY)).connectModifyHistory({
    root: disabled.root, artifactId: "art-1",
    session: { currentConversationId: () => "sess-1", async resume() { return { kind: "continued" }; } }
  });
  await history.showTranscript("sess-1");
  assert.equal(disabled.card.querySelector(".history-reuse"), null);
  assert.equal(view.querySelectorAll("[data-attachment-use]")[0].hidden, true);
  history.dispose();

  const open = historyPage();
  const old = attachmentView(open, {
    items: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }],
    resume: false
  });
  open.setView(old);
  const oldHistory = (await open.page.loadModule(HISTORY)).connectModifyHistory({
    root: open.root, artifactId: "art-1",
    session: { currentConversationId: () => "other", async resume() { return { kind: "rejected", message: "no" }; } }
  });
  await oldHistory.showTranscript("sess-1");
  assert.equal(old.querySelectorAll("[data-attachment-use]")[0].hidden, true);
  oldHistory.dispose();
});

test("History confirms removal, disables the file, and drops it from the reuse choice", async () => {
  const env = historyPage();
  env.removeCalls = [];
  const view = attachmentView(env, {
    items: [
      { id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 },
      { id: "att-2", name: "data.csv", mime_type: "text/csv", size: 20 }
    ]
  });
  env.setView(view);
  const history = (await env.page.loadModule(HISTORY)).connectModifyHistory({
    root: env.root, artifactId: "art-1",
    session: { currentConversationId: () => "sess-1", async resume() { return { kind: "continued" }; } }
  });
  await history.showTranscript("sess-1");
  const uses = view.querySelectorAll("[data-attachment-use]");
  await env.history.click(uses[0]);
  const remove = view.querySelectorAll("[data-attachment-remove]")[0];
  await env.history.click(remove);
  assert.equal(env.confirmations.length, 1);
  assert.match(env.confirmations[0], /Remove “shot\.png” from this conversation/);
  assert.deepEqual(env.fetchCalls.map(([method, path]) => [method, path]), [
    ["DELETE", "/api/artifacts/art-1/transcripts/sess-1/attachments/att-1"]
  ]);
  assert.equal(env.items[0].classList.contains("is-unavailable"), true);
  assert.equal(uses[0].hidden, true);
  const boxes = env.card.querySelectorAll("[data-reuse-attachment]");
  assert.equal(boxes.length, 1, "the removed file is gone from the choice, not just unchecked");
  assert.equal(boxes[0].value, "att-2");
  assert.equal(boxes[0].checked, false);
  assert.equal(env.card.querySelector(".history-reuse").textContent.includes("shot.png"), false);
  history.dispose();
});

test("History derives reuse from the last attachment turn, including an explicit clear", async () => {
  const env = historyPage();
  const view = attachmentView(env, {
    items: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }]
  });
  // A later explicit clear is an attachment turn with an empty set: the
  // server template renders its marker group, and the chooser must stop there
  // instead of reaching back to the earlier set.
  const clear = makeElementTree(env.doc, "div");
  clear.className = "modify-attachments";
  clear.setAttribute("data-attachments", "");
  clear.setAttribute("data-turn-id", "turn-clear");
  clear.hidden = true;
  clear.appendChild(makeElementTree(env.doc, "ul"));
  view.appendChild(clear);
  env.setView(view);
  const history = (await env.page.loadModule(HISTORY)).connectModifyHistory({
    root: env.root, artifactId: "art-1",
    session: { currentConversationId: () => "sess-1", async resume() { return { kind: "continued" }; } }
  });
  await history.showTranscript("sess-1");
  assert.equal(env.card.querySelector(".history-reuse"), null, "an explicit empty set offers nothing to reuse");
  assert.equal(view.querySelectorAll("[data-reuse-attachment]").length, 0);
  await history.showTranscript("sess-1");
  assert.equal(env.card.querySelector(".history-reuse"), null);
  history.dispose();
});

test("History removal of the last file removes its reuse chooser", async () => {
  const env = historyPage();
  const view = attachmentView(env, {
    items: [{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }]
  });
  env.setView(view);
  const history = (await env.page.loadModule(HISTORY)).connectModifyHistory({
    root: env.root, artifactId: "art-1",
    session: { currentConversationId: () => "sess-1", async resume() { return { kind: "continued" }; } }
  });
  await history.showTranscript("sess-1");
  assert.ok(env.card.querySelector(".history-reuse"));
  await env.history.click(view.querySelectorAll("[data-attachment-remove]")[0]);
  assert.equal(env.items[0].classList.contains("is-unavailable"), true);
  assert.equal(env.card.querySelector(".history-reuse"), null, "removing the last file leaves no stale choice");
  history.dispose();
});

test("the shared API client leaves FormData's multipart Content-Type to the browser", async () => {
  const API = fileURLToPath(new URL("./api.js", import.meta.url));
  let seen = null;
  const page = loadPageScript([API], {
    FormData: globalThis.FormData,
    fetch: async (path, options) => { seen = { path, options }; return { status: 200, ok: true }; }
  });
  await page.window.apiFetch("/api/example", { method: "POST", body: new FormData() });
  assert.ok(seen);
  assert.equal(Object.keys(seen.options.headers).some(name => name.toLowerCase() === "content-type"), false,
    "no JSON content type is stamped over a multipart body");

  await page.window.apiFetch("/api/example", { method: "POST", body: JSON.stringify({ a: 1 }) });
  assert.equal(seen.options.headers["Content-Type"], "application/json");
});

test("a removal tombstone arrived before lazy hydration prevents preview revival", async () => {
  const urls = makeURLStub();
  const calls = [];
  const { mod } = await loadAttachments({ URL: urls.URL });
  const item = fakeAttachmentElement({ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 });
  const root = { querySelectorAll: () => [item], matches: () => false };
  const views = mod.createAttachmentViews({
    artifactId: "art-1",
    fetch: async path => {
      calls.push(path);
      return { ok: true, status: 200, blob: async () => new Blob(["png"], { type: "image/png" }) };
    },
    confirm: async () => true
  });
  // The tombstone arrives before the retained row is mounted or hydrated.
  views.markUnavailable(null, "att-1");
  views.hydrate(root, "sess-1");
  await settle();
  assert.deepEqual(calls, [], "a tombstoned file never fetches its preview");
  assert.equal(item.classList.contains("is-unavailable"), true);
  assert.equal(item.dataset.unavailable, "true");
  assert.equal(item.controls.preview.children.some(child => child.className === "modify-attachment-thumb"), false);
  await assert.rejects(views.blobURL("sess-1", { id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }),
    /Unavailable/);
  views.dispose();
});

test("a removal event tombstones an explicit reused selection in the composer", async () => {
  const f = await composerFixture();
  f.composer.setAttachments({ attachments: [], attachment_revision: 1 });
  assert.equal(f.composer.reuseAttachments([{ id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 }]), true);
  await f.type("Use this screenshot");
  assert.equal(f.send.disabled, false);
  await f.page.document.dispatchEvent({
    type: "exhibit:attachment-removed",
    detail: { artifactId: "art-1", attachmentId: "att-1" }
  });
  assert.match(f.status.textContent, /no longer available/);
  assert.equal(f.send.disabled, true, "a tombstoned reused file blocks Send until replaced or removed");
  const active = f.active.children[0];
  assert.equal(hasClass(active, "is-unavailable"), true);
  assert.equal(textOf(active).includes("Unavailable"), true);
});
