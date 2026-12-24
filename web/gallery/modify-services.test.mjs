/* Where Modify's modules are wired together, driven through the shipped source:
 * the shipped createModifyServices over testdom, with a composer that really
 * sends.
 *
 * The one behaviour here is the read-only conversation (Exh-xj41): an explicit
 * conversation or live link on an instance with no agent renders the transcript
 * with nothing that would send. The stylesheet hides the reply form, the
 * composer's field and Send, and Stop; this asserts the guard behind that, so a
 * control reached another way — by a script, by a keyboard before the sheet
 * loaded — still cannot post a request to a server with no process to run it.
 */
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { loadPageScript } from "./testdom.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const SERVICES_JS = path.join(here, "modify-services.js");
const CONVERSATION_CSS = path.join(here, "modify-conversation.css");

// The page as the server renders a conversation link with no agent behind it:
// #modify-mode carries data-modify-history, and the pill's field and the
// conversation's foot would be in the document if the stylesheet let them show.
async function servicesPage({ storage, noAgent = true, modifyPrivate = false, privacyAnswer = null,
  attachmentsEnabled = false, sessionAttachments = [], sessionRevision = 0 } = {}) {
  const posts = [];
  let revision = 0;
  const page = loadPageScript([], {
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    requestAnimationFrame: () => 1,
    cancelAnimationFrame: () => {},
    visualViewport: null,
    navigator: {},
    ...(storage && { localStorage: storage }),
    AbortController,
    apiFetch: async (apiPath, options = {}) => {
      // A query names the process a change is for; the route is the path.
      const [route, query = ""] = apiPath.split("?");
      posts.push({ path: route, query, method: options.method || "GET", body: options.body });
      // The artifact read is the version preflight every send makes; a created
      // session needs an id and reports what it is held to, as does a privacy
      // change. Everything else only has to answer.
      let body = { version_seq: 1, id: "art-1" };
      if (route === "/api/agent/sessions") {
        body = { id: "session-1", artifact_id: "art-1", sse_ticket: "ticket-1",
          private_state: modifyPrivate, privacy_revision: 0,
          attachments: sessionAttachments, attachment_revision: sessionRevision };
      } else if (route.endsWith("/privacy")) {
        if (privacyAnswer) return privacyAnswer(options);
        body = { private_state: JSON.parse(options.body).private_state, privacy_revision: ++revision };
      }
      return { ok: true, status: 200, json: async () => body };
    },
    // A send opens the run's stream; this page is not what is being tested here.
    apiEventSource: () => ({ close() {}, onopen: null, onmessage: null, onerror: null })
  });
  const root = page.byId("modify-mode");
  // What gallery.go writes for an owner's conversation link on an instance with
  // no agent.
  if (noAgent) root.dataset.modifyHistory = "true";
  if (modifyPrivate) root.dataset.modifyPrivate = "true";
  if (attachmentsEnabled) root.dataset.attachmentsEnabled = "true";
  // testdom keeps no attributes; the toggle's pressed state is one.
  const toggle = page.byId("modify-private-toggle"), attributes = new Map();
  toggle.setAttribute = (name, value) => attributes.set(name, String(value));
  toggle.getAttribute = (name) => attributes.get(name) ?? null;
  root.ownerDocument = page.document;

  // The shell's callbacks: this module only ever tells it things.
  const shellCalls = [];
  const shell = {
    pulseMark: () => shellCalls.push("pulseMark"),
    openComposer: () => shellCalls.push("openComposer"),
    setMarks: () => shellCalls.push("setMarks"),
    setRun: () => shellCalls.push("setRun"),
    setPen: () => shellCalls.push("setPen"),
    questionReady: () => shellCalls.push("questionReady"),
    openConversation: () => shellCalls.push("openConversation")
  };

  const { createModifyServices, noAgentRefusal } = await page.loadModule(SERVICES_JS);
  const services = createModifyServices({
    root, frame: page.frame, artifactId: "art-1", shell
  });
  const send = async (text) => {
    page.byId("modify-request").value = text;
    return services.composer.sendDraft();
  };
  return { ...page, root, services, send, posts, shellCalls, noAgentRefusal, shell };
}

test("a conversation with no agent behind it refuses a send and posts nothing", async () => {
  const page = await servicesPage();

  page.root.dataset.modifyReadingHistory = "true";
  const result = await page.send("Change the heading");

  assert.equal(result.kind, "rejected");
  assert.match(result.message, /no agent/);
  assert.deepEqual(page.posts, [], "nothing is posted to a server that has no process to run it");
  assert.equal(page.root.dataset.modifyReadingHistory, "true",
    "and the refusal does not move the panel off the transcript it was reading");
  page.services.dispose();
});

test("the same send on an ordinary Modify page still reaches the session", async () => {
  const page = await servicesPage({ noAgent: false });

  assert.equal(page.noAgentRefusal(page.root), null);
  const result = await page.send("Change the heading");

  assert.equal(result.kind, "accepted", "a page with an agent behind it sends as it always did");
  assert.equal(page.posts.some((call) => call.method === "POST"), true);
  page.services.dispose();
});

// Private saved data (Exh-uf6a): the toggle starts at the artifact's default and
// otherwise shows only what the server confirmed. A press changes the
// conversation, starting one if there is none, and prompts carry nothing.
const flush = async () => { for (let i = 0; i < 5; i++) await new Promise((resolve) => setImmediate(resolve)); };

test("a press changes the conversation, and the toggle shows it once the server has it", async () => {
  const page = await servicesPage({ noAgent: false, modifyPrivate: true });
  const toggle = page.byId("modify-private-toggle");
  assert.equal(toggle.getAttribute("aria-pressed"), "true");
  assert.equal(page.byId("modify-private-note").hidden, false);

  assert.equal((await page.send("Tidy the layout")).kind, "accepted");
  const prompt = page.posts.find((call) => call.path.includes("/prompt"));
  assert.equal("private_state" in JSON.parse(prompt.body), false, "a prompt never carries the choice");

  toggle.click();
  assert.equal(toggle.getAttribute("aria-busy"), "true", "busy while the change is on its way");
  assert.equal(toggle.getAttribute("aria-pressed"), "true", "and still showing what holds now");
  toggle.click();
  await flush();
  const changes = page.posts.filter((call) => call.path.endsWith("/privacy"));
  assert.deepEqual(changes.map((call) => [call.method, JSON.parse(call.body)]), [["PUT", { private_state: false }]],
    "a second press while busy is not a second change");
  assert.equal(toggle.getAttribute("aria-pressed"), "false");
  assert.equal(toggle.getAttribute("aria-busy"), "false");
  assert.equal(page.byId("modify-private-note").hidden, true);
  page.services.dispose();
});

test("Modify looks private exactly while the server says it is", async () => {
  const page = await servicesPage({ noAgent: false });
  assert.equal(page.root.dataset.private, "false");
  page.byId("modify-private-toggle").click();
  assert.equal(page.root.dataset.private, "false", "a press alone changes no look");
  await flush();
  assert.equal(page.root.dataset.private, "true");
  page.services.privacy.show(false, 9);
  assert.equal(page.root.dataset.private, "false", "a change from another tab takes the look away too");
  page.services.dispose();
});

test("a live conversation looks like nothing in particular until it says what it is held to", async () => {
  const page = await servicesPage({ noAgent: false, modifyPrivate: true });
  const { privacy } = page.services;
  const toggle = page.byId("modify-private-toggle");
  const look = () => [page.root.dataset.private, toggle.getAttribute("aria-pressed"), toggle.getAttribute("aria-busy")];
  privacy.hold();
  assert.deepEqual(look(), ["false", "mixed", "true"], "the artifact's private default is not claimed for it");
  toggle.click();
  await flush();
  assert.equal(page.posts.length, 0, "and there is nothing yet to change");
  privacy.adopt(false, 2);
  privacy.release();
  assert.deepEqual(look(), ["false", "false", "false"]);

  privacy.adopt();
  privacy.hold();
  privacy.release();
  assert.deepEqual(look(), ["true", "true", "false"], "an attachment that failed leaves the default");
  page.services.dispose();
});

test("a change nobody can confirm looks neutral, and the next press and message mean private", async () => {
  const page = await servicesPage({ noAgent: false, modifyPrivate: true,
    privacyAnswer: () => Promise.reject(new TypeError("network")) });
  const { privacy } = page.services;
  const toggle = page.byId("modify-private-toggle");
  await page.send("Tidy the layout");
  toggle.click();
  await flush();
  assert.equal(page.root.dataset.private, "false", "it may already be off, so nothing says private");
  assert.equal(page.byId("modify-private-note").hidden, true);
  assert.equal(toggle.getAttribute("aria-pressed"), "mixed");
  assert.equal(privacy.intended, true, "a message sent now is refused unless the conversation is private");

  toggle.click();
  await flush();
  const asked = page.posts.filter((call) => call.method === "PUT").map((call) => JSON.parse(call.body).private_state);
  assert.deepEqual(asked, [false, true]);

  assert.equal(privacy.show(true, 0), false);
  assert.equal(page.root.dataset.private, "false", "a report may predate the change, so it does not end the doubt");
  privacy.show(false, 3);
  privacy.settle(true, 2);
  assert.equal(page.root.dataset.private, "false", "nor does an answer older than a report heard meanwhile");
  privacy.settle(true, 4);
  assert.equal(page.root.dataset.private, "true", "a later answer does");
  page.services.dispose();
});

test("a retry's answer that another tab's change has overtaken does not look private", async () => {
  let answer = () => Promise.reject(new TypeError("network"));
  const page = await servicesPage({ noAgent: false, modifyPrivate: true, privacyAnswer: (options) => answer(options) });
  const toggle = page.byId("modify-private-toggle");
  await page.send("Tidy the layout");
  toggle.click();
  await flush();
  let land;
  answer = () => new Promise((resolve) => { land = resolve; });
  toggle.click();
  await flush();
  page.services.privacy.show(false, 3);
  land({ ok: true, status: 200, json: async () => ({ private_state: true, privacy_revision: 2 }) });
  await flush();
  assert.equal(page.root.dataset.private, "false");
  assert.equal(toggle.getAttribute("aria-pressed"), "mixed");
  page.services.dispose();
});

test("turning private on explains it once in this browser", async () => {
  const kept = new Map();
  const storage = { getItem: (key) => kept.get(key) ?? null, setItem: (key, value) => kept.set(key, value) };
  const open = async (options) => {
    const page = await servicesPage({ noAgent: false, storage, ...options });
    const dialog = page.byId("modify-private-help");
    let shown = 0;
    Object.assign(dialog, { isConnected: true, open: false, querySelector: () => null,
      showModal() { shown++; this.open = true; }, close() { this.open = false; } });
    // A browser bubbles this from the dialog to Modify's root; testdom does not.
    dialog.addEventListener("help-tip:opened", (event) => page.root.dispatchEvent(event));
    return { ...page, dialog, toggle: page.byId("modify-private-toggle"), shown: () => shown };
  };

  const off = await open({ modifyPrivate: true });
  assert.equal(off.shown(), 0, "a private default opens nothing by itself");
  off.toggle.click();
  await flush();
  assert.equal(off.shown(), 0, "nor does turning it off");
  off.services.dispose();

  const first = await open();
  let dictating = true;
  first.services.composer.cancelDictation = () => { dictating = false; };
  first.toggle.click();
  assert.equal(dictating, false, "nothing said behind the dialog is heard");
  assert.equal(first.shown(), 1);
  await flush();
  assert.equal(first.root.dataset.private, "true", "the explanation does not hold up the change");
  first.services.dispose();

  const later = await open();
  later.toggle.click();
  await flush();
  assert.equal(later.shown(), 0);
  later.services.dispose();
});

test("private ending behind its explanation leaves focus where the person answers next", async () => {
  const page = await servicesPage({ noAgent: false, modifyPrivate: true });
  const focused = [];
  page.byId("modify-reply-text").focus = () => focused.push("reply");
  const query = page.root.querySelector;
  page.root.querySelector = selector => selector === '[data-interaction-id][data-pending="true"]'
    ? { focus: () => focused.push("question") } : query?.call(page.root, selector) ?? null;
  page.root.dataset.surface = "conversation";
  page.services.privacy.show(false, 1);
  page.byId("modify-private-help").dispatchEvent({ type: "modal:closed" });
  page.root.dataset.answerIn = "card";
  page.byId("modify-private-help").dispatchEvent({ type: "modal:closed" });
  assert.deepEqual(focused, ["reply", "question"], "the reply field is hidden while a card is open");
  page.services.dispose();
});

test("a press with no conversation yet starts one and changes it", async () => {
  const page = await servicesPage({ noAgent: false });
  const toggle = page.byId("modify-private-toggle");
  toggle.click();
  await flush();
  assert.deepEqual(page.posts.filter((call) => call.method !== "GET").map((call) => [call.method, call.path]), [
    ["POST", "/api/agent/sessions"],
    ["PUT", "/api/agent/sessions/session-1/privacy"]
  ]);
  assert.equal(toggle.getAttribute("aria-pressed"), "true");
  page.services.dispose();
});

test("a press made before the conversation starts still holds a message sent while it settles", async () => {
  let fail;
  // The change fails without a word; asked afterwards, the server says
  // nothing changed.
  const unchanged = { ok: true, status: 200, json: async () => ({ private_state: false, privacy_revision: 0 }) };
  const page = await servicesPage({ noAgent: false,
    privacyAnswer: (options) => options.method === "GET" ? Promise.resolve(unchanged)
      : new Promise((resolve) => { fail = () => resolve({ ok: false, status: 500, json: async () => ({}) }); }) });
  const toggle = page.byId("modify-private-toggle");
  toggle.click();
  await flush();
  assert.ok(page.posts.some((call) => call.path.endsWith("/privacy")), "the conversation started and the change left");
  assert.equal(toggle.getAttribute("aria-busy"), "true", "starting the conversation did not forget the press");

  const sending = page.send("Summarize my entries");
  await flush();
  fail();
  await sending;
  const prompt = page.posts.find((call) => call.path.endsWith("/prompt"));
  assert.equal(JSON.parse(prompt.body).expect_private_state, true,
    "sent meaning private, so the server refuses it while the conversation is not");
  assert.equal(toggle.getAttribute("aria-pressed"), "false", "the change failed, and the toggle says so");
  page.services.dispose();
});

test("reports settle on the latest choice, whatever order they arrive in", async () => {
  const page = await servicesPage({ noAgent: false });
  const { privacy } = page.services;
  const toggle = page.byId("modify-private-toggle");

  privacy.show(true, 2);
  assert.equal(toggle.getAttribute("aria-pressed"), "true");
  privacy.show(false, 1);
  assert.equal(toggle.getAttribute("aria-pressed"), "true", "an older report does not undo a newer one");
  privacy.show(false, 3);
  assert.equal(toggle.getAttribute("aria-pressed"), "false");

  privacy.show(true, 4);
  privacy.adopt();
  assert.equal(toggle.getAttribute("aria-pressed"), "false", "no conversation: the artifact's default");
  privacy.adopt(true, 0);
  assert.equal(toggle.getAttribute("aria-pressed"), "true", "another conversation counts its own changes");
  page.services.dispose();
});

test("the read-only page hides the reply form, the composer's field and Stop", async () => {
  const css = readFileSync(CONVERSATION_CSS, "utf8");

  // The root's data-modify-history is a property of the render, not of a view:
  // there is no current conversation to switch back to on such a page, so the
  // rules hang off it directly.
  assert.match(css, /#modify-mode\[data-modify-history="true"\] \.modify-conversation-foot[^{]*\{display:none\}/,
    "the reply form and Stop are the conversation foot");
  assert.match(css, /#modify-mode\[data-modify-history="true"\] #modify-pill \.modify-field[^{]*\{display:none\}/,
    "the composer's field and its Send are the pill's form");
});

test("the attachments interface follows active state, reuses only in-conversation and marks removals", async () => {
  const saved = { id: "att-1", name: "shot.png", mime_type: "image/png", size: 10 };
  const page = await servicesPage({ noAgent: false, attachmentsEnabled: true,
    sessionAttachments: [saved], sessionRevision: 2 });
  assert.equal(await page.services.session.prepare(), true);
  await page.document.dispatchEvent({
    type: "jigsmith:agent-session-changed",
    detail: { sessionId: "session-1", previousSessionId: null }
  });
  assert.equal(page.services.currentConversationId(), "session-1");
  const list = page.byId("modify-attachment-list");
  assert.equal(list.children.length, 1, "the server's active file reaches the composer");

  const other = { id: "att-2", name: "notes.txt", mime_type: "text/plain", size: 4 };
  assert.equal(page.services.reuseAttachments("another-conversation", other), false,
    "reuse refuses a different conversation");
  assert.equal(page.services.reuseAttachments("session-1", other), true);
  assert.match(textOf(list.children[0]), /notes\.txt/);

  page.services.reportAttachmentRemoval(other.id);
  assert.match(list.children[0].className, /is-unavailable/);
  assert.match(page.byId("modify-draft-status").textContent, /no longer available/);
  page.services.dispose();

  const off = await servicesPage({ noAgent: false, sessionAttachments: [saved], sessionRevision: 2 });
  assert.equal(await off.services.session.prepare(), true);
  await off.document.dispatchEvent({
    type: "jigsmith:agent-session-changed",
    detail: { sessionId: "session-1", previousSessionId: null }
  });
  assert.equal(off.services.reuseAttachments("session-1", saved), false,
    "reuse stays off while uploads are disabled");
  off.services.dispose();
});

test("discard warning includes explicit draft files, including a file-only draft", async () => {
  const page = await servicesPage({ noAgent: false, attachmentsEnabled: true });
  assert.equal(await page.services.session.prepare(), true);
  const input = page.byId("modify-file-input");
  input.files = [{ name: "notes.txt", type: "text/plain", size: 5 }];
  await input.dispatchEvent({ type: "change" });
  assert.equal(page.services.composer.hasDraftAttachments(), true);
  assert.equal(page.byId("modify-request").value, "");
  const warnings = [];
  page.window.confirm = message => { warnings.push(message); return false; };
  const row = { dataset: { provider: "bearer", connectionRequest: "request-events" } };
  const link = { href: "https://app.test/connections?artifact=art-1#connection-access",
    closest: selector => selector === "a" ? link : row };
  let prevented = false;
  await page.byId("agent-connection-requests").dispatchEvent({
    type: "click", target: link, preventDefault() { prevented = true; }
  });
  assert.equal(prevented, true);
  assert.equal(warnings.length, 1);
  assert.match(warnings[0], /attached files/);
  assert.doesNotMatch(warnings[0], /marks|queued/);
  page.services.dispose();
});

function textOf(node) {
  let out = String(node?.textContent || "");
  for (const child of node?.children || []) out += " " + textOf(child);
  return out.replace(/\s+/g, " ").trim();
}
