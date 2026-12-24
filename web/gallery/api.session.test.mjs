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
const STATE_API_JS = path.join(here, "../../internal/api/assets/gallery/state-api.js");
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
  return { renewals, Clerk, JigsmithClerk: { start: async () => Clerk } };
}

// A page the server rendered for user (clerk.tmpl's clerk-session-user), whose
// requests go out with cookie.
function loadPage(globals, { cookie = "__session=" + token("user_a"), user = "user_a" } = {}) {
  const pageUser = { content: user };
  return loadPageScript([API_JS, STATE_API_JS], { TOKEN: "", READ_ONLY: false, STATE_WRITABLE: true, atob, DOMException, msg, Response, ...globals },
    {}, { cookie, querySelector: (selector) => selector === 'meta[name="clerk-session-user"]' ? pageUser : null });
}
const SENDER = "X-Jigsmith-Session-User";

const write = { method: "PUT", body: JSON.stringify({ key: "water", value: "4" }) };
const tick = () => new Promise(resolve => setTimeout(resolve, 0));

test("a request refused for an expired hosted session renews it and is sent once more", async () => {
  const net = network([401]);
  const session = hostedSession();
  const { window } = loadPage({ fetch: net.fetch, JigsmithClerk: session.JigsmithClerk });

  const response = await window.apiStateFetch(STATE_URL, write);

  assert.equal(response.status, 200);
  assert.deepEqual(session.renewals.map(options => options.skipCache), [true],
    "the cached token is the one the server refused, so a fresh one is fetched");
  assert.equal(net.sent.length, 2);
  const [first, again] = net.sent;
  assert.deepEqual([again.path, again.opts.method, again.opts.body], [first.path, first.opts.method, first.opts.body],
    "the same request, with the same body, goes again");
  assert.deepEqual([first.opts.headers[SENDER], again.opts.headers[SENDER]], ["user_a", "user_a"],
    "naming the page's user, so the server refuses it as anyone else");
});

test("a conditional delete names its headers both ways, for a server rolled back past the rename", async () => {
  const net = network([401]);
  const session = hostedSession();
  const { window } = loadPage({ fetch: net.fetch, JigsmithClerk: session.JigsmithClerk });
  const remove = { method: "DELETE", headers: { "X-Jigsmith-State-Match": "1" }, body: '{"expected":{"value":"3"}}' };

  await window.JigsmithState.write(window.apiStateFetch, window.JigsmithState.deleteURL("art-1", "water"), remove, 2);

  assert.equal(net.sent.length, 2, "the resend after a renewal carries them as well");
  for (const { opts } of net.sent) {
    for (const [name, value] of [["State-Match", "1"], ["Version", "2"], ["Session-User", "user_a"]]) {
      assert.equal(opts.headers["X-Jigsmith-" + name], value);
      assert.equal(opts.headers["X-Exhibit-" + name], value);
    }
  }
});

test("requests refused together share one renewal", async () => {
  const net = network([401, 401]);
  let renewed;
  const session = hostedSession(() => new Promise(resolve => { renewed = resolve; }));
  const { window } = loadPage({ fetch: net.fetch, JigsmithClerk: session.JigsmithClerk });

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
  const { window } = loadPage({ fetch: net.fetch, JigsmithClerk: session.JigsmithClerk });

  const response = await window.apiStateFetch(STATE_URL, write);

  assert.equal(response.status, 401, "a refusal the renewal did not cure is the answer");
  assert.equal(net.sent.length, 2);
});

test("a request is never sent again as another user", async () => {
  const net = network([401]);
  const session = hostedSession(async () => token("user_b"));
  const { window } = loadPage({ fetch: net.fetch, JigsmithClerk: session.JigsmithClerk });

  const response = await window.apiFetch("/api/account", { method: "DELETE" });

  assert.equal(response.status, 401, "another account signed in while the request waited");
  assert.equal(net.sent.length, 1);
});

test("a session that has ended keeps its refusal", async () => {
  const net = network([401]);
  const session = hostedSession(async () => null);
  const { window } = loadPage({ fetch: net.fetch, JigsmithClerk: session.JigsmithClerk });

  assert.equal((await window.apiStateFetch(STATE_URL, write)).status, 401);
  assert.equal(net.sent.length, 1);

  const signedOut = network([401]);
  const page = loadPage({ fetch: signedOut.fetch, JigsmithClerk: { start: async () => ({ session: null }) } });
  assert.equal((await page.window.apiStateFetch(STATE_URL, write)).status, 401);
  assert.equal(signedOut.sent.length, 1);
});

test("a renewal that cannot reach Clerk fails like a dropped connection", async () => {
  const net = network([401]);
  const session = hostedSession(async () => { throw new TypeError("Load failed"); });
  const { window } = loadPage({ fetch: net.fetch, JigsmithClerk: session.JigsmithClerk });

  await assert.rejects(window.apiStateFetch(STATE_URL, write),
    { name: "TypeError", message: msg("gallery.session.notRenewed") },
    "an unknown outcome, which a caller that retries dropped requests will send again");
  assert.equal(net.sent.length, 1);
});

test("a Clerk that stalled leaves the refusal standing, since only a reload restarts it", async () => {
  const net = network([401]);
  const stalled = Object.assign(new Error("stalled"), { stalled: true });
  const { window } = loadPage({ fetch: net.fetch, JigsmithClerk: { start: () => Promise.reject(stalled) } });

  assert.equal((await window.apiStateFetch(STATE_URL, write)).status, 401);
  assert.equal(net.sent.length, 1);
});

test("a request refused before Clerk has started starts it and waits", async () => {
  const net = network([401]);
  const session = hostedSession();
  let started;
  const { window } = loadPage({ fetch: net.fetch, JigsmithClerk: { start: () => new Promise(resolve => { started = resolve; }) } });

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
  const { window } = loadPage({ fetch: net.fetch, JigsmithClerk: { start: () => starts.shift() } });

  await assert.rejects(window.apiStateFetch(STATE_URL, write), { name: "TypeError" });
  assert.equal((await window.apiStateFetch(STATE_URL, write)).status, 200);
  assert.equal(net.sent.length, 3);
});

test("a page of an instance without Clerk keeps its refusal", async () => {
  const net = network([401]);
  const { window } = loadPage({ fetch: net.fetch, JigsmithClerk: { start: async () => null } });

  assert.equal((await window.apiStateFetch(STATE_URL, write)).status, 401);
  assert.equal(net.sent.length, 1);
});

test("a page without a hosted session has nothing to renew", async () => {
  const net = network([401]);
  const session = hostedSession();
  const { window } = loadPage({ fetch: net.fetch, JigsmithClerk: session.JigsmithClerk }, { cookie: "", user: "" });

  const response = await window.apiStateFetch(STATE_URL, write);

  assert.equal(response.status, 401);
  assert.equal(net.sent.length, 1);
});

test("a request that gives up stops waiting without cancelling the renewal for others", async () => {
  const net = network([401, 401]);
  let renewed;
  const session = hostedSession(() => new Promise(resolve => { renewed = resolve; }));
  const { window } = loadPage({ fetch: net.fetch, JigsmithClerk: session.JigsmithClerk });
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
  const { window } = loadPage({ fetch: net.fetch, JigsmithClerk: session.JigsmithClerk });

  assert.equal((await window.apiFetch(STATE_URL)).status, 403);
  assert.equal((await window.apiStateFetch(STATE_URL, write)).status, 409);
  assert.deepEqual(session.renewals, []);
  assert.equal(net.sent.length, 2);
});

// Another tab may sign out or switch accounts while this page is open, or
// before its script has even run.
test("a page sends nothing once the cookie names someone other than the user it was rendered for", async () => {
  const net = network();
  const page = loadPage({ fetch: net.fetch, JigsmithClerk: hostedSession().JigsmithClerk },
    { cookie: "__session=" + token("user_b") });

  const response = await page.window.apiStateFetch(STATE_URL, write);
  assert.equal(response.status, 401);
  assert.equal((await response.json()).error, msg("gallery.session.changed"));
  assert.equal(net.sent.length, 0);

  page.document.cookie = "__session=" + token("user_a");
  assert.equal((await page.window.apiStateFetch(STATE_URL, write)).status, 200, "its own user's cookie goes again");
  assert.equal(net.sent[0].opts.headers[SENDER], "user_a");
});

// A phone that slept may come back with the cookie gone. The resync read and
// the change stream, as much as an edit, renew it as the page's user.
test("a page whose cookie has gone renews it as the user it was rendered for", async () => {
  const net = network([401, 200, 401, 200, 401]);
  const session = hostedSession();
  const page = loadPage({ fetch: net.fetch, JigsmithClerk: session.JigsmithClerk }, { cookie: "" });

  assert.equal((await page.window.apiFetch(STATE_URL)).status, 200);
  assert.equal((await page.window.apiStateStream(STATE_URL + "/stream", {})).status, 200);
  assert.equal((await page.window.apiStateFetch(STATE_URL, write)).status, 200);
  assert.equal(net.sent.length, 6);
  assert.ok(net.sent.every(({ opts }) => opts.headers[SENDER] === "user_a"));
});

test("a page rendered for nobody resends only as the cookie's user, and pins nothing", async () => {
  const net = network([401]);
  const page = loadPage({ fetch: net.fetch, JigsmithClerk: hostedSession().JigsmithClerk }, { user: "" });
  assert.equal((await page.window.apiStateFetch(STATE_URL, write)).status, 200);
  assert.deepEqual(net.sent.map(({ opts }) => opts.headers[SENDER]), [undefined, "user_a"]);

  const plain = network();
  const local = loadPage({ fetch: plain.fetch }, { cookie: "", user: "" });
  assert.equal((await local.window.apiStateFetch(STATE_URL, write)).status, 200);
  assert.ok(!(SENDER in plain.sent[0].opts.headers));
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
    const { window } = loadPage({ fetch: net.fetch, JigsmithClerk: session.JigsmithClerk,
      Date: Clock, performance: { now: () => monotonic } });

    const saving = window.apiStateFetch(STATE_URL, write);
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
  const page = loadPage({ fetch: net.fetch, JigsmithClerk: session.JigsmithClerk });

  const saving = page.window.apiStateFetch(STATE_URL, write);
  await tick();
  page.document.cookie = "__session=" + token("user_b");
  renewed(token("user_a"));
  const response = await saving;
  assert.equal(response.status, 401);
  assert.equal((await response.json()).error, msg("gallery.session.changed"));
  assert.equal(net.sent.length, 1);
});
test("a multipart body keeps the browser's boundary through a renewal and resend", async () => {
  const net = network([401]);
  const session = hostedSession();
  const { window } = loadPage({ fetch: net.fetch, JigsmithClerk: session.JigsmithClerk, FormData });
  const form = new FormData();
  form.append("request", JSON.stringify({ message: "Use these files" }));
  form.append("files", new Blob(["a,b\n1,2\n"], { type: "text/csv" }), "rows.csv");

  const response = await window.apiFetch(STATE_URL + "/prompt?idle_only=1", {
    method: "POST",
    headers: { "X-Jigsmith-Submission-ID": "sub-1" },
    body: form
  });

  assert.equal(response.status, 200);
  assert.equal(net.sent.length, 2);
  for (const { opts } of net.sent) {
    assert.equal(opts.headers["Content-Type"], undefined,
      "the browser sets the multipart Content-Type and boundary itself");
    assert.equal(opts.headers["X-Jigsmith-Submission-ID"], "sub-1");
    assert.equal(opts.body, form, "a renewal resends the same multipart body");
  }
});
