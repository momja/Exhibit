/* av-kmwj — the runtime network-permission prompt, end to end on the client.
 *
 * This is the acceptance test the first attempt at this feature did not have.
 * It drives the shipped detail.js through the whole loop the ticket specifies:
 * the artifact frame reports a CSP-blocked origin, the host prompts in app
 * chrome, the user answers, and the answer reaches the API and the frame. The
 * Go tests cover the two server halves (the route, and what the render surface
 * inlines); nothing but this covers the wiring between them.
 *
 * It loads internal/api/assets/gallery/detail.js — the built, embedded copy the
 * browser is actually served — so a change to web/gallery/detail.js that was
 * never rebuilt fails here rather than shipping.
 */
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { loadPageScript, recordingApi, permissionDialog, mockPreview } from "./testdom.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const ASSETS = path.join(here, "../../internal/api/assets/gallery");

const ID = "art-1";
const OPEN_URL = "/artifacts/art-1/open";

// Loads detail.js with the bootstrap globals its page template renders.
async function loadDetail({ readOnly = false, responses = [], headline = "", protectedPreview = false } = {}) {
  const api = recordingApi(responses);
  const capabilitiesChanged = [];
  const page = loadPageScript([], {
    TOKEN: "",
    READ_ONLY: readOnly,
    CONNECTION_PROTECTED: protectedPreview,
    STATE_WRITABLE: !readOnly,
    SHARED_STATE: false,
    ID,
    SOURCE_URL: "",
    OPEN_URL,
    downloadsApproved: false,
    clipboardApproved: false,
    linksApproved: false,
    cameraApproved: false,
    microphoneApproved: false,
    geolocationApproved: false,
    apiFetch: api.apiFetch,
    apiStateFetch: api.apiStateFetch,
    // The runtime prompt fires jigsmith:capabilities-changed on Allow so htmx
    // re-fetches the badge (av-mf1x); the harness's CustomEvent is the same
    // constructor the page's listener contract is asserted against below.
    CustomEvent
  }, {
    // What detail.tmpl renders: every capability dialog starts hidden.
    "net-modal": { open: false },
    "dl-modal": { hidden: true },
    "clip-modal": { hidden: true },
    "link-modal": { hidden: true },
    "media-modal": { hidden: true },
    // What detail.tmpl renders for the capability banner: hidden, with the
    // shared headline already in place.
    "capability-warning-banner": { hidden: true },
    "capability-warning-headline": { textContent: headline },
    "direct-open-banner": { hidden: false }
  });
  // htmx is not in the harness, so the refresh contract is the event itself:
  // the listener the #capability-cluster target stands in for here.
  page.document.body.addEventListener("jigsmith:capabilities-changed",
    (e) => capabilitiesChanged.push(e.type));
  permissionDialog(page, 'net-modal');
  permissionDialog(page, 'dl-modal');
  permissionDialog(page, 'clip-modal');
  permissionDialog(page, 'link-modal');
  permissionDialog(page, 'media-modal');
  permissionDialog(page, 'geo-modal');
  await page.loadModule(path.join(ASSETS, 'detail.js'));
  return { ...page, api, capabilitiesChanged };
}

const report = (origin, directive = "connect-src") => ({
  __avNetwork: true, artifactId: ID, origin, directive
});

const originCalls = (api) => api.calls.filter((c) => c.path.includes("/origins"));

// Found in a browser, not by a unit test: on a cold load the frame's document
// often finishes before detail.js runs, so its `load` event has already fired
// and a listener attached afterwards never hears it. Announcing only on `load`
// left the frame's buffered reports stranded and the prompt simply never
// appeared — intermittently, with cache state deciding.
test("the host announces itself immediately, not only on a future frame load", async () => {
  const { frame } = await loadDetail();

  assert.ok(frame.contentWindow.posted.some((m) => m.__avHostReady === true),
    "a frame that already loaded fires no second load event; the ping must not wait for one");

  // And still on load, for the frames that do load after this script runs.
  const count = frame.contentWindow.posted.length;
  frame.dispatchEvent({ type: "load" });
  assert.ok(frame.contentWindow.posted.length > count);
});

test("a blocked origin is prompted for in app chrome, not in the frame", async () => {
  const { byId, postFromFrame } = await loadDetail();

  assert.equal(byId("net-modal").open, false, "no prompt before anything is blocked");
  await postFromFrame(report("https://cdn.example.com", "script-src-elem"));

  assert.equal(byId("net-modal").open, true);
  assert.equal(byId("net-origin").textContent, "https://cdn.example.com",
    "the origin is set as text, never as markup");
  assert.equal(byId("net-directive").textContent, "Blocked by script-src-elem");
});

test("manual access review delays unknown sites and covers declared sites itself", async () => {
  const { byId, postFromFrame, api } = await loadDetail();
  const review = byId("access-review");
  review.dataset.opening = "true";
  const declared = { kind: "site", origin: "https://images.example.test", status: "deferred" };
  review.querySelectorAll = () => [{ dataset: declared }];
  await postFromFrame(report(declared.origin));
  await postFromFrame(report("https://dynamic.example.test"));
  assert.equal(byId("net-modal").open, false);
  review.open = true;
  delete review.dataset.opening;
  await postFromFrame(report("https://fonts.example.test"));
  assert.equal(byId("net-modal").open, false);

  declared.status = "approved";
  review.open = false;
  await review.dispatchEvent(new CustomEvent("modal:closed"));
  assert.equal(byId("net-modal").open, true);
  assert.equal(byId("net-origin").textContent, "https://dynamic.example.test");
  await byId("net-once").click();
  assert.equal(byId("net-origin").textContent, "https://fonts.example.test");
  await byId("net-once").click();
  assert.equal(byId("net-modal").open, false);
  assert.deepEqual(originCalls(api), []);
});

test("an interrupted review releases queued sites once the page is visible", async () => {
  const { byId, postFromFrame, document } = await loadDetail();
  const review = byId("access-review");
  review.dataset.opening = "true";
  await postFromFrame(report("https://dynamic.example.test"));
  assert.equal(byId("net-modal").open, false);
  document.visibilityState = "hidden";
  delete review.dataset.opening;
  await review.dispatchEvent(new CustomEvent("jigsmith:review-cancelled"));
  assert.equal(byId("net-modal").open, false);
  document.visibilityState = "visible";
  await document.dispatchEvent(new CustomEvent("visibilitychange"));
  assert.equal(byId("net-modal").open, true);
  assert.equal(byId("net-origin").textContent, "https://dynamic.example.test");
  await byId("net-once").click();
  assert.equal(byId("net-modal").open, false);
});

test("queued sites wait for the dialog that interrupted a review and keep their order", async () => {
  const { byId, postFromFrame, document } = await loadDetail();
  const review = byId("access-review");
  review.dataset.opening = "true";
  await postFromFrame(report("https://first.example.test"));
  delete review.dataset.opening;
  const query = document.querySelector;
  document.querySelector = selector => selector === "dialog[open]" ? byId("other-dialog") : query(selector);
  await review.dispatchEvent(new CustomEvent("jigsmith:review-cancelled"));
  await postFromFrame(report("https://second.example.test"));
  assert.equal(byId("net-modal").open, false);
  document.querySelector = query;
  await document.dispatchEvent(new CustomEvent("close"));
  assert.equal(byId("net-origin").textContent, "https://first.example.test");
  await byId("net-once").click();
  assert.equal(byId("net-origin").textContent, "https://second.example.test");
  await byId("net-once").click();
  assert.equal(byId("net-modal").open, false);
});

test("a running document's old CSP cannot prompt again for a manually approved site", async () => {
  const { byId, postFromFrame, api } = await loadDetail();
  const origin = "https://tasks.example.test";
  const review = byId("access-review");
  review.open = false;
  review.querySelectorAll = () => [{ dataset: { kind: "site", origin, status: "approved" } }];
  await postFromFrame(report(origin));
  assert.equal(byId("net-modal").open, false);
  assert.deepEqual(originCalls(api), []);
  await postFromFrame(report("https://other.example.test"));
  assert.equal(byId("net-origin").textContent, "https://other.example.test");
  assert.equal(byId("net-modal").open, true);
});

test("replacing the preview forgets site reports waiting behind access review", async () => {
  const { byId, postFromFrame, document } = await loadDetail();
  const review = byId("access-review");
  review.open = true;
  await postFromFrame(report("https://stale.example.test"));
  await document.dispatchEvent(new CustomEvent("jigsmith:preview-replacing"));
  review.open = false;
  await review.dispatchEvent(new CustomEvent("modal:closed"));
  assert.equal(byId("net-modal").open, false);
});

test("Allow records an allow decision and reloads the frame under the new CSP", async () => {
  const page = await loadDetail();
  const { byId, frame, api, postFromFrame, capabilitiesChanged } = page;
  const { preview, ready } = mockPreview(page, { autoLoad: false });
  const before = frame.src;

  await postFromFrame(report("https://cdn.example.com"));
  const applying = byId("net-allow").click();
  await new Promise(resolve => setImmediate(resolve));

  const [call] = originCalls(api);
  assert.ok(call, "Allow must write through the per-origin route");
  assert.equal(call.method, "POST");
  assert.equal(call.path, `/api/artifacts/${ID}/origins`);
  assert.deepEqual(JSON.parse(call.body), {
    origin: "https://cdn.example.com", decision: "allow", source: "runtime", expected_source_revision: "old-source"
  });

  // av-mf1x: the approval widens the allowlist the toolbar badge describes,
  // so the prompt fires the event the #capability-cluster htmx target
  // re-fetches on — alongside the frame reload, not instead of it.
  assert.deepEqual(capabilitiesChanged, ["jigsmith:capabilities-changed"]);

  assert.notEqual(frame.src, before, "the frame must refetch, or the widened CSP never applies");
  assert.equal(frame.src, preview.url);
  assert.equal(byId("net-modal").open, false, "the prompt closes once the answer is recorded");

  await frame.dispatchEvent({ type: "load" });
  assert.equal(byId("al-status").textContent, "Reloading artifact…");
  await postFromFrame(ready);
  await applying;
  assert.equal(byId("al-status").textContent, "");
});

test("a failed write leaves the prompt open rather than claiming success", async () => {
  const { byId, frame, postFromFrame, capabilitiesChanged } = await loadDetail({
    responses: [{ ok: false, status: 500, json: async () => ({}) }]
  });
  const before = frame.src;

  await postFromFrame(report("https://cdn.example.com"));
  await byId("net-allow").click();

  assert.equal(byId("net-modal").open, true, "the user must be able to try again");
  assert.equal(frame.src, before, "no reload: the CSP did not change");
  assert.match(byId("al-status").textContent, /Failed to save/);
  assert.deepEqual(capabilitiesChanged, [],
    "no write, no posture change: the badge must not re-fetch");
});

test("Don't ask again records a block decision and never an allow", async () => {
  const { byId, frame, api, postFromFrame, capabilitiesChanged } = await loadDetail();
  const before = frame.src;

  await postFromFrame(report("https://tracker.example.com"));
  await byId("net-never").click();

  const [call] = originCalls(api);
  assert.equal(JSON.parse(call.body).decision, "block");
  assert.equal(byId("net-modal").open, false);
  assert.equal(frame.src, before,
    "a block changes no policy, so there is nothing to reload for");
  assert.deepEqual(capabilitiesChanged, [],
    "a block widens nothing the badge reports, so there is nothing to re-fetch for");
});

test("Block once dismisses without writing anything", async () => {
  const { byId, api, postFromFrame } = await loadDetail();

  await postFromFrame(report("https://cdn.example.com"));
  byId("net-once").click();

  assert.equal(byId("net-modal").open, false);
  assert.deepEqual(originCalls(api), [], "dismissing decides nothing");
});

test("several blocked origins queue rather than overwrite each other", async () => {
  const { byId, api, postFromFrame } = await loadDetail();

  await postFromFrame(report("https://a.example.com"));
  await postFromFrame(report("https://b.example.com"));
  assert.equal(byId("net-origin").textContent, "https://a.example.com",
    "the second report must not steal the dialog out from under the first");

  await byId("net-never").click();
  assert.equal(byId("net-modal").open, true);
  assert.equal(byId("net-origin").textContent, "https://b.example.com");

  await byId("net-never").click();
  assert.equal(byId("net-modal").open, false);
  assert.deepEqual(
    originCalls(api).map((c) => JSON.parse(c.body).origin),
    ["https://a.example.com", "https://b.example.com"]
  );
});

test("a dismissal during the block write is not thrown away by the write finishing", async () => {
  // The dialog stays live while the block POST is in flight, so Escape (and
  // the backdrop, and Block once) can promote the next queued report out from
  // under it. If the settled write then advanced again it would drop that
  // report unseen, and the preamble reports each origin only once per load —
  // so the user would never be asked about b at all.
  const { byId, postFromFrame } = await loadDetail();

  await postFromFrame(report("https://a.example.com"));
  await postFromFrame(report("https://b.example.com"));

  const written = byId("net-never").click();
  byId("net-modal").dispatchEvent(new Event('cancel', { cancelable: true }));
  assert.equal(byId("net-origin").textContent, "https://b.example.com");
  await written;

  assert.equal(byId("net-modal").open, true, "b is still waiting on an answer");
  assert.equal(byId("net-origin").textContent, "https://b.example.com");
});

test("Allow drops the queue, because the reload re-reports whatever is still blocked", async () => {
  const { byId, postFromFrame } = await loadDetail();

  await postFromFrame(report("https://a.example.com"));
  await postFromFrame(report("https://b.example.com"));
  await byId("net-allow").click();

  assert.equal(byId("net-modal").open, false,
    "asking about b now would ask again the moment the fresh load reports it");
});

test("a message from anything but the artifact frame is ignored", async () => {
  const { byId, postFromFrame } = await loadDetail();

  await postFromFrame(report("https://evil.example.com"), { notTheFrame: true });
  assert.equal(byId("net-modal").open, false,
    "an opaque frame's origin is the string 'null', so identity is the source window");
});

test("a report for another artifact is ignored", async () => {
  const { byId, postFromFrame } = await loadDetail();

  await postFromFrame({ __avNetwork: true, artifactId: "someone-else", origin: "https://x.example.com" });
  assert.equal(byId("net-modal").open, false);
});

// av-kmwj: the redirect case does not prompt, it explains. The frame sends the
// capability-warning message instead, and the banner has to say something true
// about it — its shared headline offers "open it directly to run it", which is
// exactly wrong here: the top-level render enforces the same policy.
test("a blocked redirect replaces the banner headline rather than promising a fix", async () => {
  const { byId, postFromFrame } = await loadDetail();

  await postFromFrame({
    __avCapabilityWarning: true, artifactId: ID,
    capability: "redirected-origin",
    resource: "https://picsum.photos/id/0/400/300"
  });

  assert.equal(byId("capability-warning-banner").hidden, false);
  assert.match(byId("capability-warning-headline").textContent, /redirected to a site that is not allowed/);
  assert.match(byId("capability-warning-detail").textContent, /redirected this request to another site/);
  assert.match(byId("capability-warning-detail").textContent, /Network panel/,
    "the devtools Network panel is where a redirect chain is visible; the console is not");
  assert.equal(byId("net-modal").open, false, "the redirect case must never open the prompt");
  assert.equal(byId("direct-open-banner").hidden, true, "a new tab cannot resolve a blocked redirect");
});

// A capability that the sandbox itself causes keeps the shared headline, so the
// swap above is per-capability rather than a blanket replacement.
test("an ordinary sandbox capability keeps the shared headline", async () => {
  const { byId, postFromFrame } = await loadDetail({ headline: "SHARED" });

  await postFromFrame({
    __avCapabilityWarning: true, artifactId: ID,
    capability: "module-worker", resource: "https://x.test/w.js"
  });

  assert.equal(byId("capability-warning-banner").hidden, false);
  assert.equal(byId("capability-warning-headline").textContent, "SHARED");
  assert.equal(byId("direct-open-banner").hidden, false, "a new tab remains available for sandbox limitations");
});

test("a read-only visitor is not asked a question they cannot answer", async () => {
  const { byId, api, postFromFrame, capabilitiesChanged } = await loadDetail({ readOnly: true });

  await postFromFrame(report("https://cdn.example.com"));
  assert.equal(byId("net-modal").open, false);
  assert.deepEqual(originCalls(api), []);
  assert.deepEqual(capabilitiesChanged, [],
    "a visitor who cannot approve changes no posture");
});

for (const dismiss of [false, true]) for (const grant of [false, true]) {
  test(`clipboard request stays exclusive until the browser operation settles (dismiss=${dismiss}, grant=${grant})`, async () => {
    const page = await loadDetail({ responses: grant ? [] : [{ ok: false, status: 503 }] });
    let finish;
    let calls = 0;
    page.context.navigator = { clipboard: { writeText: () => {
      calls++;
      return new Promise(resolve => { finish = resolve; });
    } } };
    await page.postFromFrame({ __avClipboard: true, artifactId: ID, id: 'slow-clipboard', op: 'write', text: 'fixture' });
    const allowing = page.byId('clip-allow').click();
    assert.equal(calls, 1, 'clipboard starts in the click stack');
    await new Promise(resolve => setTimeout(resolve, 0));
    assert.equal(page.byId('clip-allow').disabled, true, 'a persisted grant is not a completed clipboard operation');
    await page.byId('clip-allow').click();
    assert.equal(calls, 1, 'duplicate Allow does not touch the clipboard twice');
    if (dismiss) await page.byId('clip-block').click();
    finish();
    await allowing;
    const replies = page.frame.contentWindow.posted.filter(message => message.__avClipboardResult && message.id === 'slow-clipboard');
    assert.equal(replies.length, dismiss || grant ? 1 : 0, 'completion and cancellation settle the request exactly once');
    if (replies.length) assert.equal(replies[0].ok, !dismiss);
    if (!dismiss && !grant) {
      assert.equal(page.byId('clip-modal').open, true, 'failed grant remains retryable');
      assert.equal(page.byId('clip-allow').disabled, false);
    }
  });
}


test("a connected preview explains unavailable features without prescribing a disabled new tab", async () => {
  for (const capability of ["camera", "geolocation", "module-worker", "future-feature"]) {
    const { byId, postFromFrame } = await loadDetail({ protectedPreview: true });
    await postFromFrame({ __avCapabilityWarning: true, artifactId: ID, capability });
    assert.match(byId("capability-warning-detail").textContent, /unavailable when the artifact uses connected accounts or private saved data/);
    assert.doesNotMatch(byId("capability-warning-detail").textContent, /new tab/);
  }
  const { byId, postFromFrame } = await loadDetail({ protectedPreview: true });
  await postFromFrame({ __avCapabilityWarning: true, artifactId: ID, capability: "redirected-origin" });
  assert.match(byId("capability-warning-detail").textContent, /redirected this request/);
});


for (const protectedPreview of [false, true]) {
  test(`a recipient's redirected request asks the owner to review access (connected=${protectedPreview})`, async () => {
    const { byId, postFromFrame, api } = await loadDetail({ readOnly: true, protectedPreview });
    await postFromFrame({ __avCapabilityWarning: true, artifactId: ID, capability: "redirected-origin" });
    const detail = byId("capability-warning-detail").textContent;
    assert.match(detail, /Only the owner can allow this destination/);
    assert.match(detail, /Ask them to review this request/);
    assert.match(detail, /new tab does not bypass these permissions/);
    assert.doesNotMatch(detail, /Edit → Permissions/);
    assert.equal(byId("direct-open-banner").hidden, true);
    assert.equal(byId("net-modal").open, false);
    assert.deepEqual(originCalls(api), []);
  });
}

test("a runtime decision belongs to the document that raised the prompt", async () => {
  const { byId, frame, api, postFromFrame, capabilitiesChanged, document } = await loadDetail({
    responses: [{ ok: false, status: 409 }]
  });
  frame.dataset.sourceRevision = "source-at-prompt";
  document.body.dataset.accessReviewSetupValue = "setup-at-prompt";
  await postFromFrame(report("https://calendar.example.test"));
  frame.dataset.sourceRevision = "another-source";
  document.body.dataset.accessReviewSetupValue = "another-setup";
  await byId("net-allow").click();
  const [call] = originCalls(api);
  assert.equal(JSON.parse(call.body).expected_source_revision, "source-at-prompt");
  assert.equal(JSON.parse(call.body).expected_setup_id, "setup-at-prompt");
  assert.match(byId("net-directive").textContent, /access changed/);
  assert.equal(byId("net-allow").disabled, true);
  assert.equal(byId("net-never").disabled, true);
  assert.deepEqual(capabilitiesChanged, []);
  await byId("net-once").click();
  assert.equal(byId("net-modal").open, false);
});

for (const source of ["Modify", "first use"]) {
  test(`a slow permission read cannot undo a later approval from ${source}`, async () => {
    const first = Promise.withResolvers();
    const snapshot = clipboard => ({ ok: true, json: async () => ({
      source_revision: "same", downloads_approved: true, clipboard_approved: clipboard
    }) });
    const responses = [first.promise];
    if (source === "first use") responses.push({ ok: true });
    responses.push(snapshot(true));
    const page = await loadDetail({ responses });
    page.frame.dataset.sourceRevision = "same";
    page.frame.isConnected = true;
    const saved = permission => page.document.dispatchEvent(new CustomEvent("jigsmith:permission-saved", {
      detail: { permission, approved: true }
    }));
    const earlier = saved("downloads");
    if (source === "Modify") {
      await saved("clipboard");
    } else {
      page.context.navigator = { clipboard: { writeText: async () => {} } };
      await page.postFromFrame({ __avClipboard: true, artifactId: ID, id: "copy", op: "write", text: "fixture" });
      await page.byId("clip-allow").click();
    }
    assert.equal(page.context.clipboardApproved, true);
    first.resolve(snapshot(false));
    await earlier;
    assert.equal(page.context.downloadsApproved, true);
    assert.equal(page.context.clipboardApproved, true);
  });
}

test("the owner’s browser permissions change only when the matching preview replaces the old one", async () => {
  const approvals = {
    downloads_approved: true, clipboard_approved: true, links_approved: true,
    camera_approved: true, microphone_approved: true, geolocation_approved: true
  };
  const page = await loadDetail({ responses: [{
    ok: true, json: async () => ({ ...approvals, source_revision: "new-source" })
  }] });
  const { preview } = mockPreview(page);
  const { document, context } = page;
  const check = expected => {
    for (const field of Object.keys(approvals)) {
      assert.equal(context[field.replace("_approved", "Approved")], expected, field);
    }
  };
  const refresh = async () => {
    const request = { kind: "source" };
    await document.dispatchEvent({ type: "jigsmith:modify-preview-request", detail: request });
    return request.response;
  };
  await document.dispatchEvent(new CustomEvent("jigsmith:permission-saved", { detail: { permission: "clipboard" } }));
  check(false);
  preview.approvals = approvals;
  const url = preview.url;
  preview.url = "https://another.test/preview";
  assert.equal(await refresh(), "new-tab-required");
  check(false);
  preview.url = url;
  assert.equal(await refresh(), "requested");
  check(true);
  preview.approvals = Object.fromEntries(Object.keys(approvals).map(field => [field, false]));
  assert.equal(await refresh(), "requested");
  check(false);
});

test("Modify leaves the live preview intact after consent, reconciliation and withdrawal", async () => {
  const page = await loadDetail();
  const original = page.frame.contentWindow;
  for (const permission of ['site', 'relay', 'ai']) {
    for (const approved of [true, false]) {
      await page.document.dispatchEvent(new CustomEvent('jigsmith:permission-saved', {
        detail: { permission, approved }
      }));
      assert.equal(page.frame.contentWindow, original);
    }
  }
  assert.equal(page.api.calls.length, 0, 'no preview or artifact fetch is necessary');
  assert.equal(page.capabilitiesChanged.length, 6);
});

test("a linked connection offers a page reload and never takes it", async () => {
  const page = await loadDetail();
  let reloads = 0;
  page.window.location.reload = () => reloads++;
  const banner = page.byId("site-reload-banner");

  await page.document.dispatchEvent(new CustomEvent("jigsmith:connection-linked"));
  assert.equal(banner.hidden, false);
  assert.equal(reloads, 0);
  await page.document.dispatchEvent(new CustomEvent("jigsmith:preview-replacing"));
  assert.equal(banner.hidden, false, "replacing the preview in place does not pick up the connection");

  await page.byId("site-reload").click();
  assert.equal(reloads, 1);
});
