/* Exh-rxbp — switching an artifact's network allowlist off.
 *
 * "Any site" is the widest network grant an artifact can hold, so the edit
 * page never takes it from a select change alone: the change opens the shared
 * confirmation dialog, the select stays where it was until the owner confirms,
 * and only a confirmed answer reaches Save's PATCH. Narrowing back needs no
 * confirmation.
 *
 * Loads the built, embedded copy of edit.js — the bytes the browser is served.
 */
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { loadPageScript, nativeDialog, recordingApi } from "./testdom.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const EDIT_JS = path.join(here, "../../internal/api/assets/gallery/edit.js");

async function loadEdit({ networkUnrestricted = false, agentStatePrivate = false, responses = [] } = {}) {
  const api = recordingApi(responses);
  const page = loadPageScript([], {
    TOKEN: "", READ_ONLY: false, ID: "art-1", INITIAL_SOURCE_FOOTPRINT: [],
    allowlist: ["https://cdn.example.com"], unapproved: [], blocked: [],
    downloadsApproved: false, clipboardApproved: false, linksApproved: false,
    cameraApproved: false, microphoneApproved: false, geolocationApproved: false, inferenceApproved: false,
    networkUnrestricted, agentStatePrivate,
    apiFetch: api.apiFetch,
    alert: () => {}, confirm: () => true, CustomEvent: class { constructor(type) { this.type = type; } }
  }, {
    "title": { value: "A tool" },
    "body": { value: "<html><body>hi</body></html>" },
    "scan-result": { style: {} }
  });
  const controls = [page.byId("network-unrestricted-cancel"), page.byId("network-unrestricted-confirm")];
  const dialog = nativeDialog(page, page.byId("network-unrestricted-modal"), controls);
  const session = await page.loadModule(new URL('../../internal/api/assets/gallery/editor-session.js', import.meta.url).pathname);
  const module = await page.loadModule(EDIT_JS, ["artifactDirty", "discardArtifact"]);
  Object.assign(page.context, module, { saveEditorChanges: session.saveEditorChanges });
  const choose = (value) => {
    const select = page.byId("net-mode-select");
    select.value = value;
    return select.dispatchEvent({ type: "change", target: select });
  };
  return { ...page, api, dialog, choose, session };
}

const patches = (api) => api.calls.filter((c) => c.method === "PATCH").map((c) => JSON.parse(c.body));

test("choosing Any site asks first and changes nothing until confirmed", async () => {
  const page = await loadEdit();
  await page.choose("true");

  assert.equal(page.dialog.open, true, "the confirmation dialog opens");
  assert.equal(page.byId("net-mode-select").value, "false", "the select holds its value while asking");
  assert.equal(page.context.artifactDirty(), false);
  assert.equal(page.byId("net-mode-hint").hidden, true);
  assert.equal(page.byId("origin-decisions").hidden, false, "the site lists stay while asking");
});

test("cancelling leaves the allowlist on and sends nothing", async () => {
  const page = await loadEdit();
  await page.choose("true");
  page.dialog.dispatchEvent(new Event("cancel", { cancelable: true }));

  assert.equal(page.dialog.open, false);
  assert.equal(page.byId("net-mode-select").value, "false");
  assert.equal(page.byId("origin-decisions").hidden, false);
  assert.equal(page.context.artifactDirty(), false);
  assert.deepEqual(page.api.calls, []);
});

const savedArtifact = (fields = {}) => ({ ok: true, status: 200, json: async () => ({ artifact: fields }) });

test("confirming marks the draft and Save ships network_unrestricted", async () => {
  const page = await loadEdit({ responses: [savedArtifact({ network_unrestricted: true })] });
  await page.choose("true");
  await page.byId("network-unrestricted-confirm").dispatchEvent({ type: "click" });

  assert.equal(page.dialog.open, false);
  assert.equal(page.byId("net-mode-select").value, "true");
  assert.equal(page.byId("net-mode-hint").hidden, false, "the warning note shows while approval is off");
  assert.equal(page.byId("origin-decisions").hidden, true, "the site lists change nothing, so they are hidden");
  assert.equal(page.context.artifactDirty(), true);

  assert.equal(await page.context.saveEditorChanges(), true);
  const [patch] = patches(page.api);
  assert.equal(patch.network_unrestricted, true);
  assert.equal("network_allowlist" in patch, false, "changing modes must not overwrite newer site approvals");
  assert.deepEqual(Array.from(page.context.allowlist), ["https://cdn.example.com"],
    "the allowlist is kept for when approval is turned back on");
  assert.equal(page.context.artifactDirty(), false);
});

test("turning approval back on needs no confirmation", async () => {
  const page = await loadEdit({ networkUnrestricted: true, responses: [savedArtifact({ network_unrestricted: false })] });
  assert.equal(page.byId("net-mode-select").value, "true");
  assert.equal(page.byId("origin-decisions").hidden, true);
  await page.choose("false");

  assert.equal(page.dialog.open, false);
  assert.equal(page.byId("origin-decisions").hidden, false, "the kept site lists come back");
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.equal(patches(page.api)[0].network_unrestricted, false);
});

test("an untouched switch is not sent", async () => {
  const page = await loadEdit({ networkUnrestricted: true, responses: [savedArtifact({})] });
  page.byId("title").value = "Renamed";
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.equal("network_unrestricted" in patches(page.api)[0], false);
});

test("discard returns a confirmed switch to its saved value", async () => {
  const page = await loadEdit();
  await page.choose("true");
  await page.byId("network-unrestricted-confirm").dispatchEvent({ type: "click" });
  page.context.discardArtifact();

  assert.equal(page.byId("net-mode-select").value, "false");
  assert.equal(page.byId("origin-decisions").hidden, false);
  assert.equal(page.context.artifactDirty(), false);
});

// The Agents row beside it (Exh-uf6a): the artifact's default for keeping its
// saved data from agents. No confirmation, since it only takes access away.
test("the Agents row ships agent_state_private only when it changes, and discard restores it", async () => {
  const holds = (agentStatePrivate) => ({ ok: true, status: 200,
    json: async () => ({ artifact: { title: "Renamed", agent_state_private: agentStatePrivate } }) });
  const page = await loadEdit({ agentStatePrivate: true, responses: [holds(true), holds(false)] });
  const select = page.byId("agent-state-select");
  assert.equal(select.value, "true", "the row starts at the saved default");

  select.value = "false";
  await select.dispatchEvent({ type: "change", target: select });
  assert.equal(page.context.artifactDirty(), true);
  page.context.discardArtifact();
  assert.equal(select.value, "true");
  assert.equal(page.context.artifactDirty(), false);

  page.byId("title").value = "Renamed";
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.equal("agent_state_private" in patches(page.api)[0], false, "an untouched default is not sent");

  select.value = "false";
  await select.dispatchEvent({ type: "change", target: select });
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.equal(patches(page.api)[1].agent_state_private, false);
  assert.equal(page.context.artifactDirty(), false);
});

test("the Agents row is sent again after a save whose answer was lost, and shows what the server holds", async () => {
  const lost = { ok: false, status: 504, statusText: "Gateway Timeout", json: async () => ({}) };
  const holds = (agentStatePrivate) => ({ ok: true, status: 200,
    json: async () => ({ artifact: { title: "Renamed", agent_state_private: agentStatePrivate } }) });
  // The deciding read is the flat metadata GET, not the PATCH shape.
  const reads = (agentStatePrivate) => ({ ok: true, status: 200,
    json: async () => ({ title: "A tool", agent_state_private: agentStatePrivate }) });
  const page = await loadEdit({ agentStatePrivate: true, responses: [lost, reads(true), holds(false), holds(false)] });
  const select = page.byId("agent-state-select");

  select.value = "false";
  await select.dispatchEvent({ type: "change", target: select });
  assert.equal(await page.context.saveEditorChanges(), false, "the answer was lost, though the server may have saved it");
  select.value = "true";
  await select.dispatchEvent({ type: "change", target: select });
  assert.equal(page.context.artifactDirty(), true, "back at the old default, the row is still unconfirmed");
  page.byId("title").value = "Renamed";
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.equal(patches(page.api)[1].agent_state_private, true,
    "the choice is sent, since the lost save may have made the artifact Allowed");

  page.byId("title").value = "Renamed again";
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.equal("agent_state_private" in patches(page.api)[2], false, "an untouched row is not sent");
  assert.equal(select.value, "false", "another tab made it Allowed, and the row says so");
  assert.equal(page.context.artifactDirty(), false);
});

test("a choice made while a save is on its way stands, even one that ends where it began", async () => {
  let answer;
  const pending = new Promise((resolve) => { answer = resolve; });
  const held = { ok: true, status: 200, json: async () => ({ artifact: { title: "Renamed", agent_state_private: true } }) };
  const page = await loadEdit({ agentStatePrivate: true, responses: [pending, held] });
  const select = page.byId("agent-state-select");
  page.byId("title").value = "Renamed";
  const saving = page.context.saveEditorChanges();
  while (!page.api.calls.some((call) => call.method === "PATCH")) await new Promise((resolve) => setTimeout(resolve, 0));
  for (const value of ["false", "true"]) {
    select.value = value;
    await select.dispatchEvent({ type: "change", target: select });
  }
  answer({ ok: true, status: 200, json: async () => ({ artifact: { title: "Renamed", agent_state_private: false } }) });
  await saving;
  assert.equal(select.value, "true", "another tab made it Allowed, but the owner chose Private since");
  assert.equal(page.context.artifactDirty(), true, "and that choice is still to be saved");
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.equal(patches(page.api)[1].agent_state_private, true);
});

test("a save whose answer does not confirm the Agents row is unreadable and decided by the next read", async () => {
  const unreadable = { ok: true, status: 200, json: async () => ({ artifact: { title: "A tool" } }) };
  const decided = { ok: true, status: 200, json: async () => ({ agent_state_private: true }) };
  const held = { ok: true, status: 200, json: async () => ({ artifact: { title: "A tool", agent_state_private: false } }) };
  const page = await loadEdit({ agentStatePrivate: true, responses: [unreadable, decided, held] });
  page.byId("body").dataset.revision = "rev-1";
  const select = page.byId("agent-state-select");
  select.value = "false";
  await select.dispatchEvent({ type: "change", target: select });
  assert.equal(await page.context.saveEditorChanges(), false, "nothing confirmed the change");
  assert.equal(page.context.artifactDirty(), true, "the unconfirmed Agents choice stays unsaved");
  assert.equal(await page.context.saveEditorChanges(), true, "the deciding read shows it never landed, so the same press sends it again");
  assert.equal(patches(page.api)[1].agent_state_private, false, "so the next save sends it again");
  assert.equal(patches(page.api)[1].expected_source_revision, "rev-1",
    "a permissions save is fenced by the reviewed source revision, though the source itself is unchanged");
  assert.equal(page.context.artifactDirty(), false);
});

test("a permission answer omitting a submitted field is unreadable, never Saved", async () => {
  const page = await loadEdit({ responses: [
    savedArtifact({ title: "A tool" }),
    { ok: true, status: 200, json: async () => ({ downloads_approved: false, network_allowlist: ["https://cdn.example.com"] }) },
    savedArtifact({ downloads_approved: true }),
  ]});
  const select = page.byId("dl-select");
  select.checked = true;
  await select.dispatchEvent({ type: "change", target: select });
  assert.equal(await page.context.saveEditorChanges(), false, "the answer never confirmed downloads_approved");
  assert.equal(page.context.artifactDirty(), true, "and the choice stays unsaved until a read decides it");
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.equal(patches(page.api)[1].downloads_approved, true, "the deciding read showed it never landed, so the retry sends it");
  assert.equal(page.context.artifactDirty(), false);
});

test("a permission answer carrying a submitted field with the wrong type is unreadable", async () => {
  const page = await loadEdit({ responses: [
    savedArtifact({ network_allowlist: "https://new.example.com" }),
    { ok: true, status: 200, json: async () => ({ network_allowlist: ["https://cdn.example.com"] }) },
    savedArtifact({ network_allowlist: ["https://cdn.example.com", "https://new.example.com"] }),
  ]});
  page.byId("al-add-input").value = "https://new.example.com";
  await page.byId("al-add-btn").click();
  assert.equal(await page.context.saveEditorChanges(), false, "a string is not a confirmed allowlist");
  assert.equal(page.context.artifactDirty(), true);
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.deepEqual(patches(page.api)[1].network_allowlist, ["https://cdn.example.com", "https://new.example.com"]);
  assert.equal(page.context.artifactDirty(), false);
});
