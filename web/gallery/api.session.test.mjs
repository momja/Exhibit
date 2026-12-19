/* Exh-3qkq — a hosted session that lapsed while the app was put away.
 *
 * ClerkJS keeps a minute-long session cookie fresh on a timer, and a phone
 * freezes that timer while the app is in the background. The first requests
 * after reopening carry an expired cookie and get 401. api.js renews the token
 * and sends the same request once more, so a save made the moment the app
 * comes back is not reported as a conflict.
 *
 * Like its siblings this loads internal/api/assets/gallery/*.js, the built
 * copies the browser is served.
 */
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { loadPageScript } from "./testdom.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const API_JS = path.join(here, "../../internal/api/assets/gallery/api.js");
const STATE_URL = "/api/artifacts/art-1/state";

// fetch answers from a queue of statuses, then 200.
function network(statuses = []) {
  const sent = [];
  const queue = [...statuses];
  const fetch = (path, opts) => {
    sent.push({ path, opts });
    const status = queue.shift() ?? 200;
    return Promise.resolve({ ok: status < 300, status });
  };
  return { sent, fetch };
}

function hostedSession(getToken = async () => "fresh") {
  const renewals = [];
  return {
    renewals,
    Clerk: { session: { getToken: (options) => { renewals.push(options); return getToken(); } } }
  };
}

function loadPage(globals) {
  return loadPageScript([API_JS], { TOKEN: "", READ_ONLY: false, STATE_WRITABLE: true, ...globals }).window;
}

const write = { method: "PUT", body: JSON.stringify({ key: "water", value: "4" }) };

test("a request refused for an expired hosted session renews it and is sent once more", async () => {
  const net = network([401]);
  const session = hostedSession();
  const window = loadPage({ fetch: net.fetch, Clerk: session.Clerk });

  const response = await window.apiStateFetch(STATE_URL, write);

  assert.equal(response.status, 200);
  assert.deepEqual(session.renewals.map(options => options.skipCache), [true],
    "the cached token is the one the server refused, so a fresh one is fetched");
  assert.equal(net.sent.length, 2);
  assert.deepEqual(net.sent[1], net.sent[0], "the same request, with the same body, goes again");
});

test("requests refused together share one renewal", async () => {
  const net = network([401, 401]);
  let renewed;
  const session = hostedSession(() => new Promise(resolve => { renewed = resolve; }));
  const window = loadPage({ fetch: net.fetch, Clerk: session.Clerk });

  const saving = window.apiStateFetch(STATE_URL, write);
  const reading = window.apiFetch(STATE_URL);
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.equal(session.renewals.length, 1);
  renewed("fresh");

  assert.equal((await saving).status, 200);
  assert.equal((await reading).status, 200);
  assert.equal(net.sent.length, 4);
});

test("a request is sent again at most once", async () => {
  const net = network([401, 401]);
  const session = hostedSession();
  const window = loadPage({ fetch: net.fetch, Clerk: session.Clerk });

  const response = await window.apiStateFetch(STATE_URL, write);

  assert.equal(response.status, 401, "a session that has really ended keeps its refusal");
  assert.equal(net.sent.length, 2);
});

test("a renewal that fails leaves the original refusal", async () => {
  const net = network([401]);
  const session = hostedSession(async () => { throw new Error("signed out"); });
  const window = loadPage({ fetch: net.fetch, Clerk: session.Clerk });

  const response = await window.apiStateFetch(STATE_URL, write);

  assert.equal(response.status, 401);
  assert.equal(net.sent.length, 1);
});

test("a page without a hosted session has nothing to renew", async () => {
  const net = network([401]);
  const window = loadPage({ fetch: net.fetch });

  const response = await window.apiStateFetch(STATE_URL, write);

  assert.equal(response.status, 401);
  assert.equal(net.sent.length, 1);
});

test("other refusals are not renewals", async () => {
  const net = network([403, 409]);
  const session = hostedSession();
  const window = loadPage({ fetch: net.fetch, Clerk: session.Clerk });

  assert.equal((await window.apiFetch(STATE_URL)).status, 403);
  assert.equal((await window.apiStateFetch(STATE_URL, write)).status, 409);
  assert.deepEqual(session.renewals, []);
  assert.equal(net.sent.length, 2);
});
