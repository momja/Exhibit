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
async function servicesPage({ noAgent = true, modifyPrivate = false } = {}) {
  const posts = [];
  const page = loadPageScript([], {
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    requestAnimationFrame: () => 1,
    cancelAnimationFrame: () => {},
    visualViewport: null,
    navigator: {},
    AbortController,
    apiFetch: async (apiPath, options = {}) => {
      posts.push({ path: apiPath, method: options.method || "GET", body: options.body });
      // The artifact read is the version preflight every send makes; a created
      // session needs an id. Everything else only has to answer.
      const body = apiPath === "/api/agent/sessions"
        ? { id: "session-1", artifact_id: "art-1", sse_ticket: "ticket-1" }
        : { version_seq: 1, id: "art-1" };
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
  // testdom keeps no attributes; the lock's pressed state is one.
  const lock = page.byId("modify-private-toggle"), attributes = new Map();
  lock.setAttribute = (name, value) => attributes.set(name, String(value));
  lock.getAttribute = (name) => attributes.get(name) ?? null;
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

// Private saved data (Exh-uf6a): the lock starts at the artifact's default,
// a press reaches the running session, and an untouched lock sends nothing,
// so the conversation follows the default the server holds now.
test("the lock starts at the artifact's default and a press reaches the conversation", async () => {
  const page = await servicesPage({ noAgent: false, modifyPrivate: true });
  const lock = page.byId("modify-private-toggle");
  assert.equal(lock.getAttribute("aria-pressed"), "true");
  assert.equal(page.byId("modify-private-note").hidden, false);

  assert.equal((await page.send("Tidy the layout")).kind, "accepted");
  const prompt = page.posts.find((call) => call.path.includes("/prompt"));
  assert.equal("private_state" in JSON.parse(prompt.body), false, "untouched, so the default applies");

  lock.click();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(lock.getAttribute("aria-pressed"), "false");
  assert.equal(page.byId("modify-private-note").hidden, true);
  const change = page.posts.find((call) => call.path.endsWith("/privacy"));
  assert.deepEqual([change.method, JSON.parse(change.body)], ["PUT", { private_state: false }]);
  assert.equal(page.services.privacy.choice, undefined, "confirmed, so later prompts carry nothing");
  page.services.dispose();
});

test("the lock shows what the server reports and keeps a press until it is confirmed", async () => {
  const page = await servicesPage({ noAgent: false });
  const { privacy } = page.services;
  const lock = page.byId("modify-private-toggle");

  privacy.confirm(true);
  assert.equal(lock.getAttribute("aria-pressed"), "true", "an untouched lock follows the server");
  lock.click();
  assert.equal(privacy.choice, false);
  privacy.confirm(true);
  assert.equal(lock.getAttribute("aria-pressed"), "false", "a report from before the press does not undo it");
  assert.equal(privacy.choice, false);
  privacy.confirm(false);
  assert.equal(privacy.choice, undefined);

  lock.click();
  privacy.adopt(false);
  assert.equal(lock.getAttribute("aria-pressed"), "false", "another conversation has its own choice");
  assert.equal(privacy.choice, undefined, "and the press made for the last one does not carry over");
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
