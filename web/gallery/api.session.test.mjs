/* Exh-3qkq — a hosted session that lapsed while the app was put away.
 *
 * ClerkJS keeps a minute-long session cookie fresh on a timer, and a phone
 * freezes that timer while the app is in the background. The first requests
 * after reopening carry an expired cookie and get 401. api.js renews the token
 * and sends the same request once more, as the same user, so a save made the
 * moment the app comes back is not reported as a conflict.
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

const part = (value) => Buffer.from(JSON.stringify(value)).toString("base64url");
const token = (user) => [part({ alg: "RS256" }), part({ sub: user, sid: "sess_" + user }), "signature"].join(".");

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

// A started ClerkJS whose renewed token names `user` unless told otherwise.
function hostedSession(getToken = async () => token("user_a")) {
  const renewals = [];
  return {
    renewals,
    Clerk: { loaded: true, session: { getToken: (options) => { renewals.push(options); return getToken(); } } }
  };
}

// The cookie the page's requests go out with, as the user who loaded it.
function loadPage(globals, { cookie = "__session=" + token("user_a"), hosted = true } = {}) {
  const page = loadPageScript([API_JS], { TOKEN: "", READ_ONLY: false, STATE_WRITABLE: true, atob, DOMException, ...globals });
  page.document.cookie = cookie;
  page.document.querySelector = (selector) => (hosted && selector === 'meta[name="clerk-publishable-key"]' ? { content: "pk_test" } : null);
  return page;
}

const write = { method: "PUT", body: JSON.stringify({ key: "water", value: "4" }) };
const tick = () => new Promise(resolve => setTimeout(resolve, 0));

test("a request refused for an expired hosted session renews it and is sent once more", async () => {
  const net = network([401]);
  const session = hostedSession();
  const { window } = loadPage({ fetch: net.fetch, Clerk: session.Clerk });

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
  const { window } = loadPage({ fetch: net.fetch, Clerk: session.Clerk });

  const saving = window.apiStateFetch(STATE_URL, write);
  const reading = window.apiFetch(STATE_URL);
  await tick();
  assert.equal(session.renewals.length, 1);
  renewed(token("user_a"));

  assert.equal((await saving).status, 200);
  assert.equal((await reading).status, 200);
  assert.equal(net.sent.length, 4);
});

test("a request is sent again at most once", async () => {
  const net = network([401, 401]);
  const session = hostedSession();
  const { window } = loadPage({ fetch: net.fetch, Clerk: session.Clerk });

  const response = await window.apiStateFetch(STATE_URL, write);

  assert.equal(response.status, 401, "a refusal the renewal did not cure is the answer");
  assert.equal(net.sent.length, 2);
});

test("a request is never sent again as another user", async () => {
  const net = network([401]);
  const session = hostedSession(async () => token("user_b"));
  const { window } = loadPage({ fetch: net.fetch, Clerk: session.Clerk });

  const response = await window.apiFetch("/api/account", { method: "DELETE" });

  assert.equal(response.status, 401, "another account signed in while the request waited");
  assert.equal(net.sent.length, 1);
});

test("a session that has ended keeps its refusal", async () => {
  const net = network([401]);
  const session = hostedSession(async () => null);
  const { window } = loadPage({ fetch: net.fetch, Clerk: session.Clerk });

  assert.equal((await window.apiStateFetch(STATE_URL, write)).status, 401);
  assert.equal(net.sent.length, 1);

  const signedOut = network([401]);
  const page = loadPage({ fetch: signedOut.fetch, Clerk: { loaded: true, session: null } });
  assert.equal((await page.window.apiStateFetch(STATE_URL, write)).status, 401);
  assert.equal(signedOut.sent.length, 1);
});

test("a renewal that cannot reach Clerk fails like a dropped connection", async () => {
  const net = network([401]);
  const session = hostedSession(async () => { throw new TypeError("Load failed"); });
  const { window } = loadPage({ fetch: net.fetch, Clerk: session.Clerk });

  await assert.rejects(window.apiStateFetch(STATE_URL, write), { name: "TypeError" },
    "an unknown outcome, which a caller that retries dropped requests will send again");
  assert.equal(net.sent.length, 1);
});

test("a request refused before Clerk has started waits for it", async () => {
  const net = network([401]);
  const session = hostedSession();
  const page = loadPage({ fetch: net.fetch });

  const saving = page.window.apiStateFetch(STATE_URL, write);
  await tick();
  assert.equal(net.sent.length, 1);
  page.window.Clerk = session.Clerk;
  await page.dispatchOnWindow("exhibit:clerk-loaded");

  assert.equal((await saving).status, 200);
  assert.equal(net.sent.length, 2);
});

test("a Clerk that does not start in time fails like a dropped connection", async () => {
  const net = network([401]);
  const timers = [];
  const { window } = loadPage({
    fetch: net.fetch,
    setTimeout: (fn, ms) => timers.push({ fn, ms }),
    clearTimeout: () => {}
  });

  const saving = window.apiStateFetch(STATE_URL, write);
  await tick();
  timers.find(timer => timer.ms === 15000).fn();

  await assert.rejects(saving, { name: "TypeError" });
  assert.equal(net.sent.length, 1);
});

test("a page without a hosted session has nothing to renew", async () => {
  const net = network([401]);
  const { window } = loadPage({ fetch: net.fetch }, { cookie: "", hosted: false });

  const response = await window.apiStateFetch(STATE_URL, write);

  assert.equal(response.status, 401);
  assert.equal(net.sent.length, 1);
});

test("a request that gives up stops waiting without cancelling the renewal for others", async () => {
  const net = network([401, 401]);
  let renewed;
  const session = hostedSession(() => new Promise(resolve => { renewed = resolve; }));
  const { window } = loadPage({ fetch: net.fetch, Clerk: session.Clerk });
  const giveUp = new AbortController();

  const abandoned = window.apiStateFetch(STATE_URL, { ...write, signal: giveUp.signal });
  const reading = window.apiFetch(STATE_URL);
  await tick();
  giveUp.abort();
  await assert.rejects(abandoned, { name: "AbortError" });

  renewed(token("user_a"));
  assert.equal((await reading).status, 200);
  assert.equal(net.sent.length, 3, "the abandoned request is not sent again");
});

test("other refusals are not renewals", async () => {
  const net = network([403, 409]);
  const session = hostedSession();
  const { window } = loadPage({ fetch: net.fetch, Clerk: session.Clerk });

  assert.equal((await window.apiFetch(STATE_URL)).status, 403);
  assert.equal((await window.apiStateFetch(STATE_URL, write)).status, 409);
  assert.deepEqual(session.renewals, []);
  assert.equal(net.sent.length, 2);
});
