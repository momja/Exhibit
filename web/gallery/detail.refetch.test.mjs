/* av-reo3, av-b17a — "Update from source" on the detail page.
 *
 * The refetch response reports new origins and never approves them, so the
 * page is the only place a user learns what the new content contacts. These
 * tests drive the shipped detail.js through one refetch each and check what
 * the status line says, and whether the page reloads out from under it.
 */
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { loadPageScript, recordingApi, permissionDialog, mockPreview } from "./testdom.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const ASSETS = path.join(here, "../../internal/api/assets/gallery");
const DETAIL_JS = [
];

// Runs one refetch against a queued response and returns what the page did.
async function refetchWith(...responses) {
  const api = recordingApi(responses.map(body => ({ ok: true, status: 200, json: async () => body })));
  let warning;
  const page = loadPageScript(DETAIL_JS, {
    TOKEN: "",
    READ_ONLY: false,
    STATE_WRITABLE: true,
    SHARED_STATE: false,
    ID: "art-1",
    SOURCE_URL: "https://source.example.com/tool.html",
    OPEN_URL: "/artifacts/art-1/open",
    downloadsApproved: false,
    clipboardApproved: false,
    linksApproved: false,
    cameraApproved: false,
    microphoneApproved: false,
    apiFetch: api.apiFetch,
    apiStateFetch: api.apiStateFetch,
    confirm: text => { warning = text; return true; },
    CustomEvent
  });
  const { calls } = mockPreview(page);
  page.frame.dataset.sourceRevision = "source-v1";
  page.window.location.reload = () => assert.fail('The host page must stay in place');
  const netDialog = permissionDialog(page, 'net-modal');
  permissionDialog(page, 'dl-modal');
  permissionDialog(page, 'clip-modal');
  permissionDialog(page, 'link-modal');
  permissionDialog(page, 'media-modal');
  permissionDialog(page, 'geo-modal');
  await page.loadModule(path.join(ASSETS, 'detail.js'));
  await page.window.refetchSource();
  const status = page.byId("al-status");
  return { api, status, warning, frame: page.frame, refetch: page.window.refetchSource, reloads: () => calls.length };
}

const artifact = { id: "art-1", source_revision: "source-v2", network_unrestricted: false };

test("a deferred refetch never gives the running frame the saved revision", async () => {
  const changed = { artifact, updated: true, footprint_changed: true, undecided_origins: ["https://new.example.com"] };
  const { api, status, frame, refetch } = await refetchWith(changed, { updated: false }, { updated: false });
  assert.equal(frame.dataset.sourceRevision, "source-v1");
  await refetch();
  assert.equal(JSON.parse(api.calls[1].body).expected_source_revision, "source-v2");
  assert.equal(frame.dataset.sourceRevision, "source-v1");
  assert.match(status.textContent, /new.example.com/);
  await status.children.at(-1).click();
  assert.equal(frame.dataset.sourceRevision, "new-source");
  await refetch();
  assert.equal(JSON.parse(api.calls[2].body).expected_source_revision, "new-source");
});

test("an unchanged source says so and does not reload", async () => {
  const { api, status, reloads } = await refetchWith({
    artifact, updated: false, network_footprint: [], footprint_changed: false,
    undecided_origins: []
  });

  assert.equal(api.calls[0].path, "/api/artifacts/art-1/refetch");
  assert.deepEqual(JSON.parse(api.calls[0].body), {expected_source_revision:"source-v1"});
  assert.equal(status.textContent, "Already up to date.");
  assert.equal(reloads(), 0);
});

test("an update with nothing to report reloads straight away", async () => {
  const { status, reloads } = await refetchWith({
    artifact,
    updated: true,
    network_footprint: ["https://api.example.com"],
    footprint_changed: true,
    undecided_origins: []
  });

  assert.equal(reloads(), 1, "every new origin is already decided, so there is nothing to read");
  assert.equal(status.textContent, '');
});

test("only undecided origins are named, and the reload waits for the user", async () => {
  const { status, reloads } = await refetchWith({
    artifact,
    updated: true,
    network_footprint: ["https://approved.example.com", "https://new.example.com"],
    footprint_changed: true,
    undecided_origins: ["https://new.example.com"]
  });

  assert.match(status.textContent, /https:\/\/new\.example\.com/);
  assert.match(status.textContent, /needs your approval/);
  assert.doesNotMatch(status.textContent, /approved\.example\.com/,
    "an origin already decided needs no approval");
  assert.equal(reloads(), 0, "the page must not reload while the user is reading");

  const [button] = status.children;
  assert.equal(button.textContent, "Reload artifact");
  await button.click();
  assert.equal(reloads(), 1);
});

for (const unrestricted of [true, false]) {
  for (const failedFiles of [0, 1, 2]) {
    test(`new sites after update with unrestricted access ${unrestricted} and ${failedFiles} failed files`, async () => {
      const { status, warning, reloads } = await refetchWith({
        artifact: { ...artifact, network_unrestricted: unrestricted },
        updated: true,
        footprint_changed: true,
        undecided_origins: ["https://new.example.com"],
        snapshot: { applied: true, failures: Array.from({ length: failedFiles }, () => ({ kind: "network" })) },
      });
      assert.match(warning, /If “Allow any site” is on, the page can contact new sites without asking/);
      assert.match(status.textContent, /https:\/\/new\.example\.com/);
      assert.equal(status.textContent.includes("without asking"), unrestricted);
      assert.equal(status.textContent.includes("needs your approval"), !unrestricted);
      assert.equal(status.textContent.includes("couldn’t be saved"), failedFiles > 0);
      assert.equal(reloads(), 0);
    });
  }
}

test("assets that could not be vendored are reported", async () => {
  const { status, reloads } = await refetchWith({
    artifact,
    updated: true,
    network_footprint: [],
    footprint_changed: false,
    undecided_origins: [],
    snapshot: { applied: true, failures: [{ ref: "img/a.png", kind: "status" }] }
  });

  assert.match(status.textContent, /1 file couldn’t be saved with the artifact/);
  assert.equal(reloads(), 0);
});
