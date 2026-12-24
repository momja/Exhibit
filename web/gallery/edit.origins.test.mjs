/* av-kmwj — "Forget" on the edit page's blocked-origins list.
 *
 * The other half of the ticket's revocability requirement: a "don't ask again"
 * answer must have a way out, and PATCH cannot express one (it replaces the
 * allow set and deliberately leaves block rows alone), so Save has to reach the
 * per-origin DELETE. That split between two write paths is exactly the kind of
 * thing a substring assertion on the file would not notice going wrong.
 *
 * The last test covers a neighbour on the same Save: the location select
 * (av-f446), which must ship only when it was touched.
 *
 * Loads the built, embedded copy of edit.js — the bytes the browser is served.
 */
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { loadPageScript, recordingApi } from "./testdom.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const EDIT_JS = path.join(here, "../../internal/api/assets/gallery/edit.js");
const EDITOR_SESSION_JS = path.join(path.dirname(EDIT_JS), "editor-session.js");

const ID = "art-1";
const BLOCKED = "https://tracker.example.com";

// Loads edit.js with the bootstrap globals its page template renders, plus the
// one delegated container the blocked-origins section needs. Rows are looked up
// through `closest`, which is what the real handler calls on the click target.
async function loadEdit({ blocked = [BLOCKED], allowlist = [], footprint = [], responses = [] } = {}) {
  const api = recordingApi(responses);
  const page = loadPageScript([], {
    TOKEN: "", READ_ONLY: false, ID, INITIAL_SOURCE_FOOTPRINT: footprint,
    allowlist, unapproved: footprint.filter(origin => !allowlist.includes(origin) && !blocked.includes(origin)), blocked,
    downloadsApproved: false, clipboardApproved: false, linksApproved: false,
    cameraApproved: false, microphoneApproved: false, geolocationApproved: false, inferenceApproved: false, networkUnrestricted: false, agentStatePrivate: false,
    apiFetch: api.apiFetch,
    alert: () => {}, confirm: () => true, CustomEvent: class { constructor(type) { this.type = type; } }
  }, {
    // save() refuses an empty body before it reaches anything else, so the
    // fields it reads have to hold what the page would have rendered.
    "title": { value: "A tool" },
    "body": { value: "<html><body>hi</body></html>" },
    "scan-result": { style: {} }
  });

  const session = await page.loadModule(EDITOR_SESSION_JS);
  const { saveEditorChanges } = session;
  const module = await page.loadModule(EDIT_JS, ['save', 'artifactDirty', 'artifactDraft', 'approveOrigins', 'finishEdit', 'discardArtifact']);
  Object.assign(page.context, module, { saveEditorChanges });

  // Stands in for one server-rendered .allowlist-row: the button the user
  // clicks, and the row element it resolves to.
  const clickRow = (action, origin) => {
    const row = page.byId("row-" + origin);
    row.dataset.origin = origin;
    const btn = page.byId("btn-" + action + "-" + origin);
    btn.dataset.action = action;
    btn.closest = selector => selector === '.allowlist-row' || selector === '#blocked-rows' ? row : null;
    return page.byId("security-panel").dispatchEvent({ type: "click", target: {
      closest: (sel) => (sel === 'button[data-action]' ? btn : null)
    } });
  };

  return { ...page, api, clickRow, session };
}

const originCalls = (api) => api.calls.filter((c) => c.path.includes("/origins"));
const saveButton = (page) => page.context.save;

test("Forget deletes the decision through the per-origin route", async () => {
  const page = await loadEdit();
  page.clickRow("forget", BLOCKED);
  await saveButton(page)();

  const [call] = originCalls(page.api);
  assert.ok(call, "Save must apply the forget; PATCH cannot express it");
  assert.equal(call.method, "DELETE");
  assert.equal(call.path,
    `/api/artifacts/${ID}/origins?origin=${encodeURIComponent(BLOCKED)}`);
});

const approvals = [
  ['dl-select', 'downloads_approved'], ['clip-select', 'clipboard_approved'], ['link-select', 'links_approved'],
  ['cam-select', 'camera_approved'], ['mic-select', 'microphone_approved'], ['geo-select', 'geolocation_approved'],
  ['ai-select', 'inference_approved'],
];

test('an unrelated save preserves and displays newer approvals from Modify', async () => {
  const site = 'https://approved.example.com';
  const granted = Object.fromEntries(approvals.map(([, field]) => [field, true]));
  const page = await loadEdit({blocked: [], responses: [
    {ok: true, json: async () => ({artifact: {...granted, network_allowlist: [site]}})},
    {ok: true, json: async () => ({artifact: {downloads_approved: false, network_allowlist: []}})},
  ]});
  page.byId('title').value = 'New title';
  assert.equal(await page.context.saveEditorChanges(), true);
  const first = JSON.parse(page.api.calls[0].body);
  assert.equal('network_allowlist' in first, false);
  for (const [id, field] of approvals) {
    assert.equal(field in first, false, field);
    assert.equal(page.byId(id).checked, true, field);
  }
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), [site]);
  assert.equal(page.context.artifactDirty(), false);

  // A deliberate revocation is still a decision, including the last site.
  await page.byId('dl-select').dispatchEvent({type: 'change', target: {checked: false}});
  await page.clickRow('remove', site);
  assert.equal(await page.context.saveEditorChanges(), true);
  const next = JSON.parse(page.api.calls[1].body);
  assert.equal(next.downloads_approved, false);
  assert.equal('clipboard_approved' in next, false);
  assert.deepEqual(next.network_allowlist, []);
});

test('a save refreshes untouched grants without losing later local choices', async () => {
  let finish;
  const response = new Promise(resolve => { finish = resolve; });
  const page = await loadEdit({blocked: [], responses: [response]});
  page.byId('body').value += '<p>New text</p>';
  const saving = page.context.saveEditorChanges();
  await new Promise(resolve => setImmediate(resolve));
  for (const checked of [true, false]) {
    await page.byId('clip-select').dispatchEvent({type: 'change', target: {checked}});
  }
  page.byId('al-add-input').value = 'https://draft.example';
  await page.byId('al-add-btn').click();
  finish({ok: true, json: async () => ({artifact: {
    source_revision: 'r2',
    clipboard_approved: true, downloads_approved: true, network_allowlist: ['https://approved.example'],
  }})});
  assert.equal(await saving, false);
  assert.equal(page.byId('dl-select').checked, true);
  assert.equal(page.byId('clip-select').checked, false);
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), ['https://approved.example', 'https://draft.example']);
  assert.equal(page.context.artifactDirty(), true);
  page.context.discardArtifact();
  assert.equal(page.byId('clip-select').checked, true);
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), ['https://approved.example']);
  assert.equal(page.context.artifactDirty(), false);
});

for (const [selectID, field] of approvals) {
  test(`Save persists an explicit ${field} revocation after toggling back`, async () => {
    const page = await loadEdit({blocked: [], responses: [
      {ok: true, json: async () => ({artifact: {[field]: false}})}
    ]});
    for (const value of [true, false]) {
      await page.byId(selectID).dispatchEvent({type: 'change', target: {checked: value}});
    }
    assert.equal(page.context.artifactDirty(), true);
    assert.equal(await page.context.saveEditorChanges(), true);
    const [request] = page.api.calls.filter(call => call.method === 'PATCH');
    assert.equal(JSON.parse(request.body)[field], false);
    assert.equal(page.context.artifactDirty(), false);
  });
}

test('approving source origins reconciles the blocked and undecided groups', async () => {
  const fresh = 'https://new.example.com';
  const page = await loadEdit({footprint: [BLOCKED], responses: [
    {ok: true, json: async () => ({artifact: {source_revision: 'source-v2', network_allowlist: []}, footprint_changed: true, network_footprint: [BLOCKED, fresh]})},
    // approveOrigins reads the current allowlist (flat metadata GET) before writing.
    {ok: true, json: async () => ({network_allowlist: []})},
    {ok: true, json: async () => ({artifact: {network_allowlist: [BLOCKED, fresh]}})}
  ]});
  page.byId('body').value += '<script src="' + fresh + '/lib.js"></script>';
  assert.equal(await page.context.saveEditorChanges(), false);
  page.document.querySelectorAll = selector => selector === '.al-origin:checked' ? [{value: BLOCKED}, {value: fresh}] : [];
  await page.context.approveOrigins();
  const draft = page.context.artifactDraft();
  assert.deepEqual(Array.from(draft.allowlist), [BLOCKED, fresh]);
  assert.deepEqual(Array.from(draft.blocked), []);
  assert.deepEqual(Array.from(draft.unapproved), []);
  assert.equal(page.context.artifactDirty(), false);
});

test('keeping new origins blocked leaves them available as undecided after saving', async () => {
  const fresh = 'https://new.example.com';
  const page = await loadEdit({blocked: [], responses: [
    {ok: true, json: async () => ({artifact: {source_revision: 'source-v2', network_allowlist: []}, footprint_changed: true, network_footprint: [fresh]})}
  ]});
  page.byId('body').value += '<script src="' + fresh + '/lib.js"></script>';
  assert.equal(await page.context.saveEditorChanges(), false);
  page.context.finishEdit();
  assert.deepEqual(Array.from(page.context.artifactDraft().unapproved), [fresh]);
  assert.equal(page.context.artifactDirty(), false);
});

test('forgetting a referenced block returns it to undecided after saving', async () => {
  const page = await loadEdit({footprint: [BLOCKED]});
  await page.clickRow('forget', BLOCKED);
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.deepEqual(Array.from(page.context.artifactDraft().blocked), []);
  assert.deepEqual(Array.from(page.context.artifactDraft().unapproved), [BLOCKED]);
  assert.equal(page.context.artifactDirty(), false);
});

test('discard after a failed Forget restores the last confirmed block', async () => {
  const page = await loadEdit({footprint: [BLOCKED], responses: [
    {ok: false, status: 500} // the Forget DELETE (no PATCH is sent for a forget alone)
  ]});
  await page.clickRow('forget', BLOCKED);
  assert.equal(await page.context.saveEditorChanges(), false);
  page.context.discardArtifact();
  assert.deepEqual(Array.from(page.context.artifactDraft().blocked), [BLOCKED]);
  assert.deepEqual(Array.from(page.context.artifactDraft().unapproved), []);
  assert.equal(page.context.artifactDirty(), false);
});

test('origin button changes immediately update the saved status', async () => {
  const page = await loadEdit({blocked: []});
  const {default: Controller} = await page.loadModule(path.join(here, '../../internal/api/assets/gallery/unsaved-changes-controller.js'));
  const controller = Object.create(Controller.prototype);
  Object.defineProperty(controller, 'statusTarget', {value: page.byId('dirty-status')});
  Object.defineProperty(controller, 'saveButtonTarget', {value: page.byId('save-button')});
  Object.defineProperty(controller, 'saveMessageTarget', {value: page.byId('save-message')});
  Object.defineProperty(controller, 'saveMessageTextTarget', {value: page.byId('save-message-text')});
  Object.defineProperty(controller, 'element', {value: page.document.body});
  page.document.body.addEventListener('jigsmith:editor-changed', () => controller.refresh());
  controller.refresh();
  assert.equal(page.byId('dirty-status').textContent, 'Saved');
  assert.equal(page.byId('save-button').disabled, true);
  page.byId('al-add-input').value = 'https://cdn.example.com';
  await page.byId('al-add-btn').click();
  assert.equal(page.byId('dirty-status').textContent, 'Unsaved');
  assert.equal(page.byId('save-button').disabled, false);
  assert.equal(page.api.calls.length, 0, 'button changes are still local until Save');
});

for (const [failure, landed] of [['timeout', true], ['timeout', false], ['disconnect', true], ['disconnect', false]]) {
  test(`a site removed during a save survives a ${failure} (${landed ? 'landed' : 'lost'}) and retry`, async () => {
    const site = 'https://draft.example';
    let fail;
    const pending = new Promise((resolve, reject) => {
      fail = () => failure === 'timeout'
        ? resolve({ok: false, status: 504, json: async () => ({})})
        : reject(new Error('Lost response'));
    });
    const saved = {ok: true, json: async () => ({artifact: {network_allowlist: []}})};
    // Save reads the server before it writes again.
    const held = {ok: true, status: 200, json: async () => ({network_allowlist: landed ? [site] : []})};
    const page = await loadEdit({blocked: [], responses: [pending, held, saved, saved]});
    page.byId('al-add-input').value = site;
    await page.byId('al-add-btn').click();
    const saving = page.context.saveEditorChanges();
    await new Promise(resolve => setImmediate(resolve));
    assert.deepEqual(JSON.parse(page.api.calls[0].body).network_allowlist, [site]);

    await page.clickRow('remove', site);
    fail();
    assert.equal(await saving, false);
    assert.equal(page.context.artifactDirty(), true, 'the lost save may have granted this site');
    page.byId('title').value = 'New title';
    assert.equal(await page.context.saveEditorChanges(), true);
    const retried = JSON.parse(page.api.calls[2].body);
    assert.deepEqual(retried.network_allowlist, landed ? [] : undefined, 'only a site the server holds needs removing');
    assert.equal(page.context.artifactDirty(), false);
    page.byId('title').value = 'Another title';
    assert.equal(await page.context.saveEditorChanges(), true);
    assert.equal('network_allowlist' in JSON.parse(page.api.calls[3].body), false);
  });
}

test('a rejected site edit does not overwrite newer approvals on a later title save', async () => {
  const page = await loadEdit({blocked: [], responses: [
    {ok: false, status: 400, json: async () => ({error: 'Invalid origin'})},
    {ok: true, json: async () => ({artifact: {network_allowlist: ['https://approved.example']}})},
  ]});
  page.byId('al-add-input').value = 'bad site';
  await page.byId('al-add-btn').click();
  assert.equal(await page.context.saveEditorChanges(), false);
  await page.clickRow('remove', 'bad site');
  assert.equal(page.context.artifactDirty(), false);
  page.byId('title').value = 'New title';
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.equal('network_allowlist' in JSON.parse(page.api.calls[1].body), false);
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), ['https://approved.example']);
});

test('a permission edit made while source saves remains unsaved', async () => {
  let finish;
  const response = new Promise(resolve => {finish = resolve;});
  const page = await loadEdit({blocked: [], responses: [response]});
  page.byId('title').value = 'Submitted title';
  const saving = page.context.saveEditorChanges();
  await new Promise(resolve => setImmediate(resolve));
  page.byId('al-add-input').value = 'https://later.example.com';
  await page.byId('al-add-btn').click();
  finish({ok: true, json: async () => ({})});
  assert.equal(await saving, false);
  assert.equal('network_allowlist' in JSON.parse(page.api.calls[0].body), false);
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), ['https://later.example.com']);
  assert.equal(page.context.artifactDirty(), true);
});

test('reversing an unsaved Allow restores the existing block decision', async () => {
  const page = await loadEdit({footprint: [BLOCKED]});
  await page.clickRow('allow', BLOCKED);
  await page.clickRow('remove', BLOCKED);
  assert.deepEqual(Array.from(page.context.artifactDraft().blocked), [BLOCKED]);
  assert.equal(page.context.artifactDirty(), false);
});

test('an unchanged source save retains the known network footprint', async () => {
  const page = await loadEdit({blocked: [], allowlist: [BLOCKED], footprint: [BLOCKED], responses: [
    {ok: true, json: async () => ({artifact: {network_allowlist: []}, network_footprint: [], footprint_changed: false})}
  ]});
  await page.clickRow('remove', BLOCKED);
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.deepEqual(Array.from(page.context.artifactDraft().unapproved), [BLOCKED]);
  assert.equal(page.context.artifactDirty(), false);
});

test('normalized origin saves keep later local additions unsaved', async () => {
  let finish;
  const response = new Promise(resolve => {finish = resolve;});
  const page = await loadEdit({blocked: [], responses: [response]});
  page.byId('al-add-input').value = 'https://CDN.example.com/';
  await page.byId('al-add-btn').click();
  const saving = page.context.saveEditorChanges();
  await new Promise(resolve => setImmediate(resolve));
  page.byId('al-add-input').value = 'https://later.example.com';
  await page.byId('al-add-btn').click();
  finish({ok: true, json: async () => ({artifact: {network_allowlist: ['https://cdn.example.com']}})});
  assert.equal(await saving, false);
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), ['https://CDN.example.com/', 'https://later.example.com']);
  page.context.discardArtifact();
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), ['https://cdn.example.com']);
  assert.equal(page.context.artifactDirty(), false);
});

test('a forgotten block re-allowed with a normalized spelling keeps its new grant', async () => {
  const page = await loadEdit({footprint: [BLOCKED], responses: [
    {ok: true, json: async () => ({artifact: {network_allowlist: [BLOCKED]}})}
  ]});
  await page.clickRow('forget', BLOCKED);
  page.byId('al-add-input').value = 'https://TRACKER.example.com/';
  await page.byId('al-add-btn').click();
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.deepEqual(originCalls(page.api), []);
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), [BLOCKED]);
  assert.equal(page.context.artifactDirty(), false);
});

test("the forget lands after the PATCH, so a failed save changes nothing", async () => {
  const page = await loadEdit({
    responses: [{ ok: false, status: 400, json: async () => ({ error: "nope" }) }]
  });
  page.byId("title").value = "Renamed";
  page.clickRow("forget", BLOCKED);
  await saveButton(page)();

  assert.deepEqual(originCalls(page.api), [],
    "a rejected PATCH must leave every origin decision as it was");
});

test("a failed forget is reported rather than passed off as a clean save", async () => {
  const page = await loadEdit({
    responses: [
      { ok: false, status: 500, json: async () => ({}) }               // the DELETE (a forget alone sends no PATCH)
    ]
  });
  page.clickRow("forget", BLOCKED);
  const outcome = await saveButton(page)();

  assert.match(outcome.message, /Couldn't reset the block on https:\/\/tracker\.example\.com\. Try again\./,
    "the row is already gone from the panel; the outcome must say so, not pass as a clean save");
});

test("an origin forgotten and then re-allowed keeps the allow", async () => {
  // Forget moves it out of `blocked`; Allow puts it into the allowlist, which
  // the PATCH writes as an allow decision. Deleting it afterwards would undo
  // the newer of the two answers.
  const page = await loadEdit();
  page.clickRow("forget", BLOCKED);
  page.context.allowlist.push(BLOCKED);
  await saveButton(page)();

  assert.deepEqual(originCalls(page.api), []);
});

// The bootstrap value goes stale the moment the viewer approves location in
// another tab, so an untouched select must not ship it: a Save that wrote it
// back would revoke a newer approval nobody asked to revoke.
test("the location select ships only when it was touched", async () => {
  const untouched = await loadEdit({ blocked: [] });
  untouched.byId("title").value = "Renamed";
  await saveButton(untouched)();
  const [first] = untouched.api.calls.filter((c) => c.method === "PATCH");
  assert.equal("geolocation_approved" in JSON.parse(first.body), false);

  const touched = await loadEdit({ blocked: [] });
  await touched.byId("geo-select").dispatchEvent({ type: "change", target: { checked: true } });
  await saveButton(touched)();
  const [second] = touched.api.calls.filter((c) => c.method === "PATCH");
  assert.equal(JSON.parse(second.body).geolocation_approved, true);
});

test('approving source sites keeps pending Permissions removals and additions', async () => {
  const A = 'https://a.example.com', B = 'https://b.example.com', C = 'https://c.example.com', D = 'https://d.example.com';
  let finishPatch;
  const patchAnswer = new Promise(resolve => { finishPatch = resolve; });
  const page = await loadEdit({allowlist: [A], footprint: [A, B], responses: [
    {ok: true, json: async () => ({network_allowlist: [A]})},
    patchAnswer
  ]});
  page.document.querySelectorAll = selector => selector === '.al-origin:checked' ? [{value: B}] : [];
  // Pending Permissions work: A removed, C added, neither saved.
  await page.clickRow('remove', A);
  page.byId('al-add-input').value = C;
  await page.byId('al-add-btn').click();
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), [C]);
  const approving = page.context.approveOrigins();
  while (page.api.calls.filter(c => c.method === 'PATCH').length === 0)
    await new Promise(resolve => setImmediate(resolve));
  // A further addition made while the approval PATCH is in flight.
  page.byId('al-add-input').value = D;
  await page.byId('al-add-btn').click();
  finishPatch({ok: true, json: async () => ({artifact: {network_allowlist: [A, B]}})});
  await approving;
  const patch = JSON.parse(page.api.calls.find(c => c.method === 'PATCH').body);
  assert.deepEqual(patch.network_allowlist, [A, B], 'the approval itself submits the server list plus the new site');
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), [B, C, D],
    'the confirmed result is rebased under the pending removal and both additions');
  assert.equal(page.context.artifactDirty(), true, 'the pending Permissions edits are still unsaved');
});

test('approving sites unions with the allowlist the server holds now, not the page copy', async () => {
  const fresh = 'https://new.example.com';
  const current = 'https://current.example.com';
  const page = await loadEdit({responses: [
    {ok: true, json: async () => ({network_allowlist: [current]})},
    {ok: true, json: async () => ({artifact: {network_allowlist: [current, fresh]}})}
  ]});
  page.document.querySelectorAll = selector => selector === '.al-origin:checked' ? [{value: fresh}] : [];
  await page.context.approveOrigins();
  const patch = JSON.parse(page.api.calls.find(c => c.method === 'PATCH').body);
  assert.deepEqual(patch.network_allowlist, [current, fresh],
    'a site revoked in another tab is not restored from this page\'s stale working copy');
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), [current, fresh]);
  assert.equal(page.context.artifactDirty(), false);
});

test('approving sites writes nothing when the current allowlist cannot be read', async () => {
  const page = await loadEdit({responses: [
    {ok: false, status: 503, json: async () => ({error: 'down'})}
  ]});
  page.document.querySelectorAll = selector => selector === '.al-origin:checked' ? [{value: 'https://new.example.com'}] : [];
  await page.context.approveOrigins();
  assert.equal(page.api.calls.filter(c => c.method === 'PATCH').length, 0, 'no write follows a failed read');
  assert.match(page.byId('network-approval-status').textContent, /Couldn't confirm which sites were allowed/);
});

const SITE_A = 'https://a.example.com', SITE_B = 'https://b.example.com', SITE_C = 'https://c.example.com';

// Saves a source referencing B so the network review is open, with the
// reviewed source at rev-2. Further responses belong to the approval.
async function loadReview(approvalResponses, { blocked = [] } = {}) {
  const page = await loadEdit({ blocked, allowlist: [SITE_A], footprint: [SITE_A, SITE_B], responses: [
    { ok: true, json: async () => ({ artifact: { source_revision: 'rev-2', network_allowlist: [SITE_A] }, footprint_changed: true, network_footprint: [SITE_A, SITE_B] }) },
    ...approvalResponses,
  ]});
  page.byId('body').dataset.revision = 'rev-1';
  page.byId('body').value += '<script src="' + SITE_B + '/lib.js"></script>';
  assert.equal(await page.context.saveEditorChanges(), false, 'the new site opens the review');
  assert.equal(page.byId('body').dataset.revision, 'rev-2');
  page.document.querySelectorAll = selector => selector === '.al-origin:checked' ? [{ value: SITE_B }] : [];
  return page;
}

const approvalPatch = (page) => JSON.parse(page.api.calls.filter(c => c.method === 'PATCH')[1].body);

test('an approval answer that never arrived records the write; Continue then Save removes the landed site', async () => {
  let dropPatch;
  const patchLost = new Promise((_, reject) => { dropPatch = reject; });
  const page = await loadReview([
    { ok: true, json: async () => ({ network_allowlist: [SITE_A] }) },
    patchLost,
    { ok: true, json: async () => ({ network_allowlist: [SITE_A, SITE_B] }) },
    { ok: true, json: async () => ({ artifact: { network_allowlist: [SITE_A] } }) },
  ]);
  const approving = page.context.approveOrigins();
  while (page.api.calls.filter(c => c.method === 'PATCH').length < 2)
    await new Promise(resolve => setImmediate(resolve));
  assert.equal(approvalPatch(page).expected_source_revision, 'rev-2', 'the approval is fenced by the reviewed source');
  assert.deepEqual(approvalPatch(page).network_allowlist, [SITE_A, SITE_B]);
  dropPatch(new TypeError('Failed to fetch'));
  await approving;
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), [SITE_A], 'nothing is shown allowed on an unconfirmed answer');
  page.context.finishEdit();
  assert.equal(page.context.artifactDirty(), true, 'the unconfirmed approval keeps the page unsaved through Continue');
  assert.equal(await page.context.saveEditorChanges(), true, 'the next save reads first, then sends the draft');
  assert.deepEqual(approvalPatch(page) && JSON.parse(page.api.calls.filter(c => c.method === 'PATCH')[2].body).network_allowlist, [SITE_A],
    'the landed site is removed again');
  assert.equal(page.context.artifactDirty(), false);
});

test('an approval that never arrived grants nothing on the next save', async () => {
  const page = await loadReview([
    { ok: true, json: async () => ({ network_allowlist: [SITE_A] }) },
    { ok: false, status: 503, json: async () => ({}) },
    { ok: true, json: async () => ({ network_allowlist: [SITE_A] }) },
  ]);
  await page.context.approveOrigins();
  assert.match(page.byId('network-approval-status').textContent, /Couldn't confirm which sites were allowed/);
  page.context.finishEdit();
  assert.equal(page.context.artifactDirty(), true);
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.equal(page.api.calls.filter(c => c.method === 'PATCH').length, 2, 'no second write once the read shows nothing landed');
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), [SITE_A]);
  assert.equal(page.context.artifactDirty(), false);
});

test('a 5xx approval answer is decided by the next read, and pending Permissions edits survive', async () => {
  const page = await loadReview([
    { ok: true, json: async () => ({ network_allowlist: [SITE_A] }) },
    { ok: false, status: 503, json: async () => ({}) },
    { ok: true, json: async () => ({ network_allowlist: [SITE_A, SITE_B] }) },
    { ok: true, json: async () => ({ artifact: { network_allowlist: [SITE_C] } }) },
  ]);
  await page.clickRow('remove', SITE_A);
  page.byId('al-add-input').value = SITE_C;
  await page.byId('al-add-btn').click();
  await page.context.approveOrigins();
  page.context.finishEdit();
  assert.equal(page.context.artifactDirty(), true, 'still unsaved: the 5xx approval is undecided');
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.deepEqual(JSON.parse(page.api.calls.filter(c => c.method === 'PATCH')[2].body).network_allowlist, [SITE_C],
    'the landed site is removed again while the pending removal and addition stand');
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), [SITE_C]);
  assert.equal(page.context.artifactDirty(), false);
});

test('a {} approval answer is unreadable, then decided by the next read', async () => {
  const page = await loadReview([
    { ok: true, json: async () => ({ network_allowlist: [SITE_A] }) },
    { ok: true, json: async () => ({}) },
    { ok: true, json: async () => ({ network_allowlist: [SITE_A, SITE_B] }) },
    { ok: true, json: async () => ({ artifact: { network_allowlist: [SITE_A] } }) },
  ]);
  await page.context.approveOrigins();
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), [SITE_A], 'an empty answer confirms no grant');
  page.context.finishEdit();
  assert.equal(page.context.artifactDirty(), true);
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.deepEqual(JSON.parse(page.api.calls.filter(c => c.method === 'PATCH')[2].body).network_allowlist, [SITE_A]);
  assert.equal(page.context.artifactDirty(), false);
});

test('a stale-source approval keeps the review and grants nothing', async () => {
  const page = await loadReview([
    { ok: true, json: async () => ({ network_allowlist: [SITE_A] }) },
    { ok: false, status: 409, json: async () => ({ error: 'conflict' }) },
  ]);
  page.byId('scan-result').style.display = 'block';
  await page.context.approveOrigins();
  assert.equal(approvalPatch(page).expected_source_revision, 'rev-2');
  assert.match(page.byId('network-approval-status').textContent, /source changed elsewhere/);
  assert.equal(page.byId('scan-result').style.display, 'block', 'the review stays open');
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), [SITE_A], 'nothing was granted on screen');
  assert.equal(page.context.artifactDirty(), true, 'the pending review itself is still unsaved work');
});

test('header Save waits out an approval, which stays bound to the source it reviewed', async () => {
  let finishRead;
  const page = await loadReview([
    new Promise(resolve => { finishRead = resolve; }),
    { ok: true, json: async () => ({ artifact: { network_allowlist: [SITE_A, SITE_B] } }) },
  ]);
  const approving = page.context.approveOrigins();
  page.byId('body').value += '<p>newer</p>';
  assert.equal(await page.context.saveEditorChanges(), false, 'Save is locked while the approval is away');
  assert.equal(page.api.calls.filter(c => c.method === 'PATCH').length, 1, 'no source save slips in between');
  page.byId('body').dataset.revision = 'rev-3';
  finishRead({ ok: true, json: async () => ({ network_allowlist: [SITE_A] }) });
  await approving;
  assert.equal(approvalPatch(page).expected_source_revision, 'rev-2', 'the revision is the one on screen at the press');
  assert.equal(page.session.editorSaveStatus().locked, false, 'the lock is released');
});

test('an approval does nothing while a header Save is running', async () => {
  let finishSave;
  const page = await loadReview([new Promise(resolve => { finishSave = resolve; })]);
  page.byId('title').value = 'Renamed';
  const saving = page.context.saveEditorChanges();
  await page.context.approveOrigins();
  finishSave({ ok: true, json: async () => ({ artifact: { title: 'Renamed', network_allowlist: [SITE_A] } }) });
  await saving;
  assert.deepEqual(page.api.calls.slice(1).map(c => c.method), ['PATCH'], 'only the title save was sent');
});

test('a new source review removes the previous one before its own arrives', async () => {
  const page = await loadReview([
    { ok: true, json: async () => ({ artifact: { source_revision: 'rev-3', network_allowlist: [SITE_A] }, footprint_changed: true, network_footprint: [SITE_A, SITE_C] }) },
  ]);
  let cleared = 0;
  page.byId('scan-result').replaceChildren = () => { cleared++; };
  page.byId('body').value += '<script src="' + SITE_C + '/lib.js"></script>';
  assert.equal(await page.context.saveEditorChanges(), false);
  assert.equal(cleared, 1, 'the old sites can no longer be approved against the new source');
});

test('taking back a landed approval of a blocked site leaves it undecided, not blocked', async () => {
  const page = await loadReview([
    { ok: true, json: async () => ({ network_allowlist: [SITE_A] }) },
    { ok: false, status: 503, json: async () => ({}) },
    { ok: true, json: async () => ({ network_allowlist: [SITE_A, SITE_B] }) },
    { ok: true, json: async () => ({ artifact: { network_allowlist: [SITE_A] } }) },
  ], { blocked: [SITE_B] });
  assert.deepEqual(Array.from(page.context.artifactDraft().blocked), [SITE_B]);
  await page.context.approveOrigins();
  page.context.finishEdit();
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.deepEqual(Array.from(page.context.artifactDraft().blocked), [], 'approving it replaced the block on the server');
  assert.deepEqual(Array.from(page.context.artifactDraft().unapproved), [SITE_B]);
  assert.equal(page.context.artifactDirty(), false);
});

for (const landed of [true, false]) {
  test(`retrying an unconfirmed approval with fewer sites grants only those (first ${landed ? 'landed' : 'lost'})`, async () => {
    const page = await loadReview([
      { ok: true, json: async () => ({ network_allowlist: [SITE_A] }) },
      { ok: false, status: 503, json: async () => ({}) },
      { ok: true, json: async () => ({ network_allowlist: landed ? [SITE_A, SITE_B, SITE_C] : [SITE_A] }) },
      { ok: true, json: async () => ({ artifact: { network_allowlist: [SITE_A, SITE_C] } }) },
      { ok: true, json: async () => ({ artifact: { title: 'Renamed', network_allowlist: [SITE_A, SITE_C] } }) },
    ]);
    const select = (...sites) => { page.document.querySelectorAll = selector =>
      selector === '.al-origin:checked' ? sites.map(value => ({ value })) : []; };
    select(SITE_B, SITE_C);
    await page.context.approveOrigins();
    select(SITE_C);
    await page.context.approveOrigins();
    assert.deepEqual(JSON.parse(page.api.calls.filter(c => c.method === 'PATCH')[2].body).network_allowlist, [SITE_A, SITE_C]);
    assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), [SITE_A, SITE_C]);
    assert.equal(page.context.artifactDirty(), false);
    page.byId('title').value = 'Renamed';
    assert.equal(await page.context.saveEditorChanges(), true, 'the spent first attempt is no conflict');
  });
}

test('retrying a landed approval with the same sites keeps them allowed', async () => {
  const both = { network_allowlist: [SITE_A, SITE_B] };
  const page = await loadReview([
    { ok: true, json: async () => ({ network_allowlist: [SITE_A] }) },
    { ok: false, status: 503, json: async () => ({}) },
    { ok: true, json: async () => both },
    { ok: true, json: async () => ({ artifact: both }) },
  ]);
  await page.context.approveOrigins();
  await page.context.approveOrigins();
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), [SITE_A, SITE_B]);
  assert.equal(page.context.artifactDirty(), false);
});

test('an unconfirmed approval never restores a site revoked in another tab', async () => {
  const page = await loadReview([
    { ok: true, json: async () => ({ network_allowlist: [] }) },
    { ok: false, status: 503, json: async () => ({}) },
    { ok: true, json: async () => ({ network_allowlist: [SITE_B] }) },
    { ok: true, json: async () => ({ artifact: { network_allowlist: [] } }) },
  ]);
  await page.context.approveOrigins();
  page.context.finishEdit();
  assert.equal(await page.context.saveEditorChanges(), true);
  assert.deepEqual(JSON.parse(page.api.calls.filter(c => c.method === 'PATCH')[2].body).network_allowlist, []);
});

for (const second of [503, 401]) {
  test(`a site unticked after two unconfirmed approvals is withdrawn by the third (second answer ${second})`, async () => {
    const lost = { ok: false, status: 503, json: async () => ({}) };
    const holds = (...sites) => ({ ok: true, json: async () => ({ network_allowlist: sites }) });
    const page = await loadReview([
      holds(SITE_A), lost,
      holds(SITE_A, SITE_B), { ...lost, status: second },
      holds(SITE_A, SITE_B), { ok: true, json: async () => ({ artifact: { network_allowlist: [SITE_A] } }) },
    ]);
    await page.context.approveOrigins();
    await page.context.approveOrigins();
    page.document.querySelectorAll = () => [];
    await page.context.approveOrigins();
    assert.deepEqual(JSON.parse(page.api.calls.filter(c => c.method === 'PATCH')[3].body).network_allowlist, [SITE_A]);
    assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), [SITE_A]);
    assert.equal(page.context.artifactDirty(), false);
  });
}

test('the page is frozen while an approval is away, so no newer decision can be overwritten', async () => {
  let finishPatch;
  const page = await loadReview([
    { ok: true, json: async () => ({ network_allowlist: [SITE_A, SITE_B] }) },
    new Promise(resolve => { finishPatch = resolve; }),
  ]);
  const main = { inert: false };
  page.document.querySelector = selector => selector === 'main' ? main : null;
  const approving = page.context.approveOrigins();
  while (page.api.calls.filter(c => c.method === 'PATCH').length < 2)
    await new Promise(resolve => setImmediate(resolve));
  assert.equal(main.inert, true, 'neither decision button nor Permissions can be used');
  assert.equal(page.session.editorSaveStatus().frozen, true);
  assert.equal(page.session.editorSaveStatus().shown, 'Applying…');
  finishPatch({ ok: true, json: async () => ({ artifact: { network_allowlist: [SITE_A, SITE_B] } }) });
  await approving;
  assert.equal(page.session.editorSaveStatus().frozen, false);
  assert.equal(main.inert, false);
});

test('once a retry confirms a site, removing it later is an ordinary unsaved edit', async () => {
  const holds = (...sites) => ({ ok: true, json: async () => ({ network_allowlist: sites }) });
  const confirms = (...sites) => ({ ok: true, json: async () => ({ artifact: { network_allowlist: sites } }) });
  const page = await loadReview([
    holds(SITE_A), { ok: false, status: 503, json: async () => ({}) },
    holds(SITE_A, SITE_B), confirms(SITE_A, SITE_B),
    holds(SITE_A, SITE_B), confirms(SITE_A, SITE_B, SITE_C),
  ]);
  await page.context.approveOrigins();
  await page.context.approveOrigins();
  await page.clickRow('remove', SITE_B);
  page.document.querySelectorAll = selector => selector === '.al-origin:checked' ? [{ value: SITE_C }] : [];
  await page.context.approveOrigins();
  assert.deepEqual(JSON.parse(page.api.calls.filter(c => c.method === 'PATCH')[3].body).network_allowlist, [SITE_A, SITE_B, SITE_C],
    'the unsaved removal is not applied by an approval');
  assert.deepEqual(Array.from(page.context.artifactDraft().allowlist), [SITE_A, SITE_C]);
  assert.equal(page.context.artifactDirty(), true);
});
