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
async function servicesPage({ noAgent = true } = {}) {
  const posts = [];
  const streams = [];
  const page = loadPageScript([], {
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    requestAnimationFrame: () => 1,
    cancelAnimationFrame: () => {},
    visualViewport: null,
    navigator: {},
    AbortController,
    apiFetch: async (apiPath, options = {}) => {
      posts.push({ path: apiPath, method: options.method || "GET" });
      // The artifact read is the version preflight every send makes; a created
      // session needs an id. Everything else only has to answer.
      const body = apiPath === "/api/agent/sessions"
        ? { id: "session-1", artifact_id: "art-1", sse_ticket: "ticket-1" }
        : { version_seq: 1, id: "art-1" };
      return { ok: true, status: 200, json: async () => body };
    },
    // A send opens the run's stream. Tests that need a save before the settle
    // deliver it to the latest one.
    apiEventSource: () => {
      const named = {};
      const source = {
        closed: false,
        close() { source.closed = true; },
        addEventListener(type, fn) { named[type] = fn; },
        deliver(event) {
          const record = { data: JSON.stringify(event), lastEventId: "", type: "message" };
          source.onmessage?.(record);
        }
      };
      streams.push(source);
      return source;
    }
  });
  const root = page.byId("modify-mode");
  // What gallery.go writes for an owner's conversation link on an instance with
  // no agent.
  if (noAgent) root.dataset.modifyHistory = "true";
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
  return { ...page, root, services, send, posts, shellCalls, noAgentRefusal, shell, streams };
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

// The defining Modify scenario of mct-ioe4: a real session stream reports a
// committed source save while its turn is held open, and the shipped wiring
// loads the new body into the frame before anything settles.
test("a held-open turn's source save reaches the preview through the real session", async () => {
  const page = await servicesPage({ noAgent: false });
  // The shell writes this on entering Modify; it is what makes a save reload
  // the frame automatically instead of waiting for a tap.
  page.root.dataset.intent = "modify";
  const requests = [];
  page.document.addEventListener("exhibit:modify-preview-request", event => {
    requests.push({ kind: event.detail.kind, artifactId: event.detail.artifactId });
    event.detail.response = Promise.resolve("requested");
  });

  const sent = await page.send("Show the chart in miles");
  assert.equal(sent.kind, "accepted");
  const stream = page.streams.at(-1);
  assert.ok(stream, "the send opened the run's stream");
  stream.deliver({
    type: "message_end",
    message: { role: "user", content: [{ type: "text", text: "Show the chart in miles" }], timestamp: 1 }
  });
  stream.deliver({ type: "agent_start" });

  // The agent's edit tool result is what the session reports as a save. The
  // turn stays open: no agent_settled follows.
  page.byId("modify-request").value = "Half-typed next change";
  stream.deliver({ type: "exhibit_artifact_saved", artifactId: "art-1", action: "updated" });
  await Promise.resolve();

  assert.deepEqual(requests, [{ kind: "source", artifactId: "art-1" }],
    "the committed body is loaded before the turn settles");
  assert.equal(page.byId("modify-request").value, "Half-typed next change",
    "the reload leaves the chat's draft alone");
  // One prompt is in flight and nothing settled it: the preview moved on its
  // own, not because a finished turn asked it to.
  assert.equal(page.posts.filter(call => call.path.includes("/prompt")).length, 1);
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
