/* The Permissions row value, recomputed live in edit.js, must agree
 * case for case with the server's permissionsValue on first paint.
 * Both read the one shared table in internal/api/testdata, so a rule
 * change on either side fails here. */
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { loadPageScript, recordingApi } from "./testdom.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const EDIT_JS = path.join(here, "../../internal/api/assets/gallery/edit.js");
const cases = JSON.parse(readFileSync(path.join(here, "../../internal/api/testdata/permissions-cases.json"), "utf8"));
const FEATURES = ["downloadsApproved", "clipboardApproved", "linksApproved", "cameraApproved", "microphoneApproved", "geolocationApproved"];

async function loadSummary({ unrestricted, sites, awaiting, features, ai, priv }) {
  const api = recordingApi([]);
  const page = loadPageScript([], {
    TOKEN: "", READ_ONLY: false, ID: "art-1",
    INITIAL_SOURCE_FOOTPRINT: [
      ...Array.from({ length: sites }, (_, i) => `https://site${i}.example.com`),
      ...Array.from({ length: awaiting }, (_, i) => `https://await${i}.example.com`),
    ],
    allowlist: Array.from({ length: sites }, (_, i) => `https://site${i}.example.com`),
    unapproved: Array.from({ length: awaiting }, (_, i) => `https://await${i}.example.com`),
    blocked: [],
    ...Object.fromEntries(FEATURES.map(key => [key, features.includes(key)])),
    inferenceApproved: ai, networkUnrestricted: unrestricted, agentStatePrivate: priv,
    apiFetch: api.apiFetch,
    alert: () => {}, confirm: () => true, CustomEvent: class { constructor(type) { this.type = type; } },
  }, {
    title: { value: "A tool" },
    body: { value: "<html><body>hi</body></html>" },
    "scan-result": { style: {} },
  });
  const row = { attention: null, classList: { toggle: (_name, on) => { row.attention = on; } }, querySelector: () => null };
  const query = page.document.querySelector;
  page.document.querySelector = sel =>
    sel === '[data-settings-row="security-panel"] .settings-nav-value' ? page.byId("security-summary-text")
    : sel === '[data-settings-row="security-panel"]' ? row
    : query.call(page.document, sel);
  await page.loadModule(EDIT_JS);
  return { value: page.byId("security-summary-text").textContent, attention: row.attention };
}

test("the live Permissions value matches the server's shared case table", async () => {
  for (const tc of cases) {
    const { value, attention } = await loadSummary({
      unrestricted: tc.unrestricted, sites: tc.sites, awaiting: tc.awaiting,
      features: tc.features, ai: tc.ai, priv: tc.private,
    });
    assert.equal(value, tc.value, tc.name);
    assert.equal(attention, tc.attention, `${tc.name} (attention)`);
  }
});

test("every feature subset counts toward the value", async () => {
  for (let mask = 0; mask < 64; mask++) {
    const features = FEATURES.filter((_, i) => mask & (1 << i));
    const { value, attention } = await loadSummary({
      unrestricted: false, sites: 0, awaiting: 0, features, ai: false, priv: false,
    });
    assert.equal(value, features.length === 0 ? "Asks first" : `${features.length} feature${features.length === 1 ? "" : "s"}`, features.join(",") || "none");
    assert.equal(attention, false);
  }
});
