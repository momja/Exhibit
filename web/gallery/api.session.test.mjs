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
import { msg } from "./messages.js";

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

// clerk-client.js's start for a ClerkJS whose renewed token names user_a
// unless told otherwise.
function hostedSession(getToken = async () => token("user_a")) {
  const renewals = [];
  const Clerk = { session: { getToken: (options) => { renewals.push(options); return getToken(); } } };
  return { renewals, Clerk, ExhibitClerk: { start: async () => Clerk } };
}

// The cookie the page's requests go out with, as the user who loaded it.
function loadPage(globals, { cookie = "__session=" + token("user_a") } = {}) {
  return loadPageScript([API_JS], { TOKEN: "", READ_ONLY: false, STATE_WRITABLE: true, atob, DOMException, msg, Response, ...globals },
    {}, { cookie });
}
const SENDER = "X-Exhibit-Session-User";

const write = { method: "PUT", body: JSON.stringify({ key: "water", value: "4" }) };
const tick = () => new Promise(resolve => setTimeout(resolve, 0));

test("a request refused for an expired hosted session renews it and is sent once more", async () => {
  const net = network([401]);
  const session = hostedSession();
  const { window } = loadPage({ fetch: net.fetch, ExhibitClerk: session.ExhibitClerk });

  const response = await window.apiStateFetch(STATE_URL, write);

  assert.equal(response.status, 200);
  assert.deepEqual(session.renewals.map(options => options.skipCache), [true],
    "the cached token is the one the server refused, so a fresh one is fetched");
  assert.equal(net.sent.length, 2);
  const [first, again] = net.sent;
  assert.deepEqual([again.path, again.opts.method, again.opts.body], [first.path, first.opts.method, first.opts.body],
    "the same request, with the same body, goes again");
  assert.equal(first.opts.headers[SENDER], undefined);
  assert.equal(again.opts.headers[SENDER], "user_a", "naming its first sender, so the server refuses it as anyone else");
});

test("requests refused together share one renewal", async () => {
  const net = network([401, 401]);
  let renewed;
  const session = hostedSession(() => new Promise(resolve => { renewed = resolve; }));
  const { window } = loadPage({ fetch: net.fetch, ExhibitClerk: session.ExhibitClerk });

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
  const { window } = loadPage({ fetch: net.fetch, ExhibitClerk: session.ExhibitClerk });

  const response = await window.apiStateFetch(STATE_URL, write);

  assert.equal(response.status, 401, "a refusal the renewal did not cure is the answer");
  assert.equal(net.sent.length, 2);
});

test("a request is never sent again as another user", async () => {
  const net = network([401]);
  const session = hostedSession(async () => token("user_b"));
  const { window } = loadPage({ fetch: net.fetch, ExhibitClerk: session.ExhibitClerk });

  const response = await window.apiFetch("/api/account", { method: "DELETE" });

  assert.equal(response.status, 401, "another account signed in while the request waited");
  assert.equal(net.sent.length, 1);
});

test("a session that has ended keeps its refusal", async () => {
  const net = network([401]);
  const session = hostedSession(async () => null);
  const { window } = loadPage({ fetch: net.fetch, ExhibitClerk: session.ExhibitClerk });

  assert.equal((await window.apiStateFetch(STATE_URL, write)).status, 401);
  assert.equal(net.sent.length, 1);

  const signedOut = network([401]);
  const page = loadPage({ fetch: signedOut.fetch, ExhibitClerk: { start: async () => ({ session: null }) } });
  assert.equal((await page.window.apiStateFetch(STATE_URL, write)).status, 401);
  assert.equal(signedOut.sent.length, 1);
});

test("a renewal that cannot reach Clerk fails like a dropped connection", async () => {
  const net = network([401]);
  const session = hostedSession(async () => { throw new TypeError("Load failed"); });
  const { window } = loadPage({ fetch: net.fetch, ExhibitClerk: session.ExhibitClerk });

  await assert.rejects(window.apiStateFetch(STATE_URL, write),
    { name: "TypeError", message: msg("gallery.session.notRenewed") },
    "an unknown outcome, which a caller that retries dropped requests will send again");
  assert.equal(net.sent.length, 1);
});

test("a Clerk that stalled leaves the refusal standing, since only a reload restarts it", async () => {
  const net = network([401]);
  const stalled = Object.assign(new Error("stalled"), { stalled: true });
  const { window } = loadPage({ fetch: net.fetch, ExhibitClerk: { start: () => Promise.reject(stalled) } });

  assert.equal((await window.apiStateFetch(STATE_URL, write)).status, 401);
  assert.equal(net.sent.length, 1);
});

test("a request refused before Clerk has started starts it and waits", async () => {
  const net = network([401]);
  const session = hostedSession();
  let started;
  const { window } = loadPage({ fetch: net.fetch, ExhibitClerk: { start: () => new Promise(resolve => { started = resolve; }) } });

  const saving = window.apiStateFetch(STATE_URL, write);
  await tick();
  assert.equal(net.sent.length, 1);
  started(session.Clerk);

  assert.equal((await saving).status, 200);
  assert.equal(net.sent.length, 2);
});

test("a Clerk that cannot start fails like a dropped connection, and is started again next time", async () => {
  const net = network([401, 401]);
  const session = hostedSession();
  const starts = [Promise.reject(new Error("account service did not respond")), Promise.resolve(session.Clerk)];
  starts[0].catch(() => {});
  const { window } = loadPage({ fetch: net.fetch, ExhibitClerk: { start: () => starts.shift() } });

  await assert.rejects(window.apiStateFetch(STATE_URL, write), { name: "TypeError" });
  assert.equal((await window.apiStateFetch(STATE_URL, write)).status, 200);
  assert.equal(net.sent.length, 3);
});

test("a page of an instance without Clerk keeps its refusal", async () => {
  const net = network([401]);
  const { window } = loadPage({ fetch: net.fetch, ExhibitClerk: { start: async () => null } });

  assert.equal((await window.apiStateFetch(STATE_URL, write)).status, 401);
  assert.equal(net.sent.length, 1);
});

test("a page without a hosted session has nothing to renew", async () => {
  const net = network([401]);
  const session = hostedSession();
  const { window } = loadPage({ fetch: net.fetch, ExhibitClerk: session.ExhibitClerk }, { cookie: "" });

  const response = await window.apiStateFetch(STATE_URL, write);

  assert.equal(response.status, 401);
  assert.equal(net.sent.length, 1);
});

test("a request that gives up stops waiting without cancelling the renewal for others", async () => {
  const net = network([401, 401]);
  let renewed;
  const session = hostedSession(() => new Promise(resolve => { renewed = resolve; }));
  const { window } = loadPage({ fetch: net.fetch, ExhibitClerk: session.ExhibitClerk });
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
  const { window } = loadPage({ fetch: net.fetch, ExhibitClerk: session.ExhibitClerk });

  assert.equal((await window.apiFetch(STATE_URL)).status, 403);
  assert.equal((await window.apiStateFetch(STATE_URL, write)).status, 409);
  assert.deepEqual(session.renewals, []);
  assert.equal(net.sent.length, 2);
});

// A caller that sends one edit several times pins each attempt to the user
// who made it, so a retry after the account changed goes as nobody.
test("a request pinned to its user names that user on every attempt", async () => {
  const net = network([401]);
  const session = hostedSession();
  const { window } = loadPage({ fetch: net.fetch, ExhibitClerk: session.ExhibitClerk });
  const user = window.apiSessionUser();
  assert.equal(user, "user_a");

  assert.equal((await window.apiStateFetch(STATE_URL, { ...write, sessionUser: user })).status, 200);
  assert.deepEqual(net.sent.map(({ opts }) => opts.headers[SENDER]), ["user_a", "user_a"]);
  assert.ok(net.sent.every(({ opts }) => !("sessionUser" in opts)), "the pin is not a fetch option");
});

test("a request pinned to one user is not sent once another has signed in", async () => {
  const net = network();
  const page = loadPage({ fetch: net.fetch, ExhibitClerk: hostedSession().ExhibitClerk });
  const user = page.window.apiSessionUser();
  page.document.cookie = "__session=" + token("user_b");

  const response = await page.window.apiStateFetch(STATE_URL, { ...write, sessionUser: user });
  assert.equal(response.status, 401);
  assert.equal((await response.json()).error, msg("gallery.session.changed"));
  assert.equal(net.sent.length, 0);
});

// A phone that slept may come back with its cookie already gone, and an edit
// made then still belongs to the user the page was loaded as.
test("a request is pinned to the user the page was loaded as, even once the cookie has lapsed", async () => {
  const net = network([401]);
  const session = hostedSession();
  const page = loadPage({ fetch: net.fetch, ExhibitClerk: session.ExhibitClerk });
  page.document.cookie = "";
  const user = page.window.apiSessionUser();
  assert.equal(user, "user_a");

  assert.equal((await page.window.apiStateFetch(STATE_URL, { ...write, sessionUser: user })).status, 200);
  assert.deepEqual(net.sent.map(({ opts }) => opts.headers[SENDER]), ["user_a", "user_a"]);

  page.document.cookie = "__session=" + token("user_b");
  assert.equal(page.window.apiSessionUser(), "user_a");
  const refused = await page.window.apiStateFetch(STATE_URL, { ...write, sessionUser: page.window.apiSessionUser() });
  assert.equal(refused.status, 401);
  assert.equal(net.sent.length, 2, "nothing goes once the cookie names someone else");
});

test("a page without a hosted session pins nothing", async () => {
  const net = network();
  const page = loadPage({ fetch: net.fetch }, { cookie: "" });
  assert.equal(page.window.apiSessionUser(), "");
  assert.equal((await page.window.apiStateFetch(STATE_URL, { ...write, sessionUser: "" })).status, 200);
  assert.ok(!(SENDER in net.sent[0].opts.headers));
});

// A renewal that finished long after the refusal, on a phone put away
// mid-renewal, does not send the request: whether a request that old may
// still go is its caller's to decide.
for (const [name, asleep] of [["a phone asleep", true], ["a clock set back", false]]) {
  test(`a renewal that ends long after the refusal, with ${name}, sends nothing more`, async () => {
    let wall = Date.UTC(2026, 0, 1), monotonic = 0, renewed;
    class Clock extends Date { static now() { return wall; } }
    const net = network([401]);
    const session = hostedSession(() => new Promise(resolve => { renewed = resolve; }));
    const { window } = loadPage({ fetch: net.fetch, ExhibitClerk: session.ExhibitClerk,
      Date: Clock, performance: { now: () => monotonic } });

    const saving = window.apiStateFetch(STATE_URL, { ...write, sessionUser: "user_a" });
    await tick();
    if (asleep) wall += 25 * 60 * 60 * 1000;
    else { wall -= 60 * 60 * 1000; monotonic += 60 * 1000; }
    renewed(token("user_a"));
    await assert.rejects(saving, { name: "TypeError", message: msg("gallery.session.notRenewed") });
    assert.equal(net.sent.length, 1);
  });
}

test("a request is not resent once another user has signed in during its renewal", async () => {
  const net = network([401]);
  let renewed;
  const session = hostedSession(() => new Promise(resolve => { renewed = resolve; }));
  const page = loadPage({ fetch: net.fetch, ExhibitClerk: session.ExhibitClerk });

  const saving = page.window.apiStateFetch(STATE_URL, { ...write, sessionUser: "user_a" });
  await tick();
  page.document.cookie = "__session=" + token("user_b");
  renewed(token("user_a"));
  const response = await saving;
  assert.equal(response.status, 401);
  assert.equal((await response.json()).error, msg("gallery.session.changed"));
  assert.equal(net.sent.length, 1);
});
