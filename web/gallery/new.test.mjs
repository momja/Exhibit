/* The add-artifact page's build half, driven through the shipped source
 * (web/gallery/new.js) over testdom.
 *
 * Two things on this page are decided by a fact about the server, and both are
 * about a control the person cannot use: a browser that refuses sessionStorage
 * leaves the brief with nowhere to travel, and an instance with no agent has no
 * build to run. Neither may turn the brief into text nobody can select — the
 * recovery is to copy it by hand (Exh-xj41).
 */
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { loadPageScript } from "./testdom.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const NEW_JS = path.join(here, "new.js");

const DESCRIPTION = "Keep my session time";
const TITLE = "Session timer";

// The agent panel's own elements, with the selectors new.js asks for answered the
// way the markup answers them. Anything else the page looks up (the ingest panel
// it also wires) is a stand-in with the same listener surface.
function element(id, tag = "div") {
  return {
    id, nodeType: 1, tagName: tag.toUpperCase(), type: tag === "button" ? "submit" : undefined,
    value: "", textContent: "", hidden: false, disabled: false, readOnly: false,
    attributes: {}, children: [], focused: false, listeners: {},
    classList: { set: new Set(), add(...names) { names.forEach(name => this.set.add(name)); }, remove(...names) { names.forEach(name => this.set.delete(name)); }, toggle(name, on) { if (on) this.set.add(name); else this.set.delete(name); }, contains(name) { return this.set.has(name); } },
    dataset: {},
    setAttribute(name, value) { this.attributes[name] = String(value); },
    getAttribute(name) { return this.attributes[name] ?? null; },
    appendChild(child) { this.children.push(child); return child; },
    // A message with a link in it arrives as one fragment; its text is the
    // whole sentence, as a browser would report it.
    replaceChildren(...nodes) {
      this.children = nodes.flatMap(node => node.nodeType === 11 ? node.children : [node]);
      this.textContent = this.children.map(child => child.textContent).join("");
    },
    addEventListener(type, handler) { (this.listeners[type] ||= []).push(handler); },
    async dispatchEvent(event) {
      event.preventDefault ??= () => { event.defaultPrevented = true; };
      return Promise.all((this.listeners[event.type] || []).map(handler => handler(event)));
    },
    focus() { this.focused = true; },
    querySelectorAll() { return []; }
  };
}

function agentPanel() {
  const title = element("agent-title", "input");
  const description = element("agent-description", "textarea");
  const submit = element("agent-build", "button");
  const panel = element("agent-panel", "form");
  panel.querySelectorAll = selector => {
    const found = [];
    if (selector.includes(".ingest-field input")) found.push(title, description);
    if (selector.includes(".ingest-foot button")) found.push(submit);
    return found;
  };
  title.value = TITLE;
  description.value = DESCRIPTION;
  return { panel, title, description, submit };
}

// `briefStored` false models the one case the recovery is for: the probe write
// succeeds, and the brief — written later, after the artifact exists — does not.
async function newPage({ briefStored = true, agentAvailable = true } = {}) {
  const { panel, title, description, submit } = agentPanel();
  const status = element("agent-status");
  const elements = new Map([
    ["agent-panel", panel],
    ["agent-title", title],
    ["agent-description", description],
    ["agent-status", status]
  ]);
  const posted = [];
  const page = loadPageScript([], {
    // A browser that refuses site data throws from the first write; that is the
    // check the page makes before it creates anything.
    sessionStorage: {
      stored: new Map(),
      setItem(key, value) {
        if (!briefStored && key === "exhibit:modify-build-brief") throw new Error("quota");
        this.stored.set(key, String(value));
      },
      getItem(key) { return this.stored.get(key) ?? null; },
      removeItem(key) { this.stored.delete(key); }
    },
    apiFetch: async (apiPath, options = {}) => {
      posted.push({ path: apiPath, method: options.method || "GET", body: options.body });
      return { ok: true, status: 201, json: async () => ({ artifact: { id: "new-build" } }) };
    }
  });
  page.document.getElementById = id => {
    if (!elements.has(id)) elements.set(id, element(id));
    return elements.get(id);
  };
  page.document.querySelectorAll = () => [];
  page.document.createElement = tag => element(tag, tag);
  if (!agentAvailable) panel.dataset.agentAvailable = "false";

  await page.loadModule(NEW_JS);
  const submitForm = () => panel.dispatchEvent({ type: "submit" });
  return { ...page, panel, title, description, submit, status, posted, submitForm };
}

test("blocked site data leaves the description editable and creates no artifact", async () => {
  const page = await newPage();
  page.window.sessionStorage.setItem = () => { throw new Error("storage denied"); };

  await page.submitForm();

  assert.equal(page.posted.length, 0);
  assert.equal(page.description.value, DESCRIPTION);
  assert.equal(page.description.readOnly, false);
  assert.equal(page.status.textContent, "Your browser couldn’t save the description. Allow site data for Jigsmith and try again.");
});

// Created, but the browser would not store the brief: the artifact is saved and
// there is no second create. What the person needs is their own words, which is
// why the field is read-only rather than disabled — a disabled input cannot be
// selected or copied in some browsers.
test("a brief the browser would not store stays selectable instead of disabled", async () => {
  const page = await newPage({ briefStored: false });

  await page.submitForm();

  assert.equal(page.posted.length, 1, "the artifact was created");
  assert.equal(page.description.value, DESCRIPTION);
  assert.equal(page.description.disabled, false, "the text can still be selected and copied");
  assert.equal(page.description.readOnly, true, "and it is locked against edits, because the brief has left the form");
  assert.equal(page.title.readOnly, true);
  assert.equal(page.submit.disabled, true, "no second create");

  assert.match(page.status.textContent, /Copy your description, then open it in Modify\.$/);
  const link = page.status.children.find((child) => child.href);
  assert.equal(link.textContent, "open it in Modify");
  assert.equal(link.href, "/artifacts/new-build?modify=1");
});

test("a browser that keeps the brief hands it over instead of recovering", async () => {
  const page = await newPage();

  await page.submitForm();

  assert.equal(page.posted.length, 1);
  assert.doesNotMatch(page.status.textContent, /Copy your description/);
  assert.equal(page.window.location.href, "/artifacts/new-build?modify=1&build=1",
    "the brief travelled in storage and the page went to the artifact");
  assert.equal(JSON.parse(page.window.sessionStorage.getItem("exhibit:modify-build-brief")).artifactId, "new-build");
});

// An instance with no agent says so on the form, and the page turns Build off
// with a reason: a disabled control that explains nothing reads as a broken page,
// and the two import routes still work.
test("a server the page says has no agent turns Build off and says why", async () => {
  const page = await newPage({ agentAvailable: false });

  assert.equal(page.submit.disabled, true);
  assert.equal(page.submit.getAttribute("aria-disabled"), "true");
  assert.match(page.status.textContent, /not available here/);
  assert.equal(page.description.disabled, false, "the brief is still the person's to edit for another route");

  await page.submitForm();
  assert.equal(page.posted.length, 0, "a page with no agent creates nothing");
});
