# Jigsmith — API Reference

Companion to `product_requirement_doc.md` (the *what* and the boundaries) and
`architecture.md` (the *how* — see §3.1, the API surface as the single write
path). This document is the concrete HTTP API: every route, its auth, and the
ingest, state, sharing, and render flows a client uses.

Unless noted otherwise, API routes require an authenticated session or
`Authorization: Bearer <token>`. An agent's bearer token is accepted only within
its scope (see Agent grants and MCP, below). Share links, OAuth discovery,
registration and code exchange have their own access rules described here.

## Agent grants and MCP

External agents use owner-issued **library grants**. The core owns their
issuance, authorization and revocation; the optional `jigsmith-mcp` service
translates MCP tools into calls to the ordinary HTTP API. OAuth and pasted tokens
issue the same kind of grant, so neither connection method has a second set of
write rules (Exh-l2xj, Exh-q6xo, Exh-rhlq).

### Library grants

```
GET    /api/agent-grants             List the owner's connections: {"grants": [...]}
POST   /api/agent-grants             Issue {"label": "My agent"} → {"grant": {...}, "token": "exgrant_..."} (201)
DELETE /api/agent-grants/:grantID    Revoke a connection (204; foreign/missing id: 404)
GET    /api/agent/credential         Describe the authenticated agent credential
GET    /api/agent/connections        Library grant only, optional ?artifact_id=<uuid>
```

Management requires a signed-in session. On an instance with no configured login,
the operator may use the service token, or no credential when authentication is
off; public read-only visitors and agent credentials cannot manage connections.
Labels are trimmed and truncated to 100 Unicode characters, defaulting to
`External agent`. Each grant contains `id`, `label`, `client` (empty for a pasted
token), `created_at`, and nullable `last_used_at`. Last use is recorded at most
once per minute. Only the issue response returns the token; `agent_grants` stores
its SHA-256 digest. Grants have no expiry. Revocation and disabled owners cause
the next bearer request to return 401 (Exh-l2xj).

Issuance requires `MCP_URL` on the core. When it is unset,
`POST /api/agent-grants` returns 404, including for malformed bodies; `GET` and
`DELETE` remain available to list and revoke existing connections. The same
setting enables the OAuth routes below and the connection UI in **Settings →
Connected agents**. It never mounts an MCP transport in the core (Exh-uhvu).

A library grant can list/search/create artifacts, get/patch artifacts **owned by
its owner**, read and write their widgets, read their saved state, list and
call [approved actions](hosted-actions.md#synchronous-api), and read asset
metadata. Incoming shares and other owners' artifacts return 404. The route
allowlist also refuses direct state writes and erasure, artifact deletion,
shares/grants, origin-decision routes, versions/restore, tags/collections,
duplicate, refetch, imports/exports, account/admin, pages and partials. Only source and widget changes create restorable versions.

Ordinary API validation, quotas and revision preconditions still apply.
The core restricts both OAuth and manually issued library grants, including
older grants. A create may specify `title`, `tier`, `body`, `url`, `snapshot`
and `setup`. A PATCH may specify `title`, `tier`, `body`, `edits`,
`expected_source_revision`, `expected_setup_revision`, `source_url` and `setup`.
Direct clients that used to send approval fields must omit them. Supplying even an empty
`network_allowlist`, a false approval flag, or an unknown field rejects the
entire operation with 400. Pi retains its separate session policy. Versions take
`origin=agent`, the grant label as `message`, and `grant:<id>` as `session_id`
from the resolved grant, never from the caller's claimed provenance. See
[Conditional source and widget saves](#conditional-source-and-widget-saves-av-n0gl)
and `security.md` §5.

`GET /api/agent/credential` returns
`{"scope":"library","grant_id":"…","label":"…"}` for a library grant, or
`{"scope":"artifact","artifact_id":"…"}` for a Pi credential (empty artifact id
while creating). Ordinary owner credentials receive 403. Pi retains its
one-artifact scope and process lifetime. A library grant survives a core
restart until the owner revokes it (Exh-l2xj).

Background jobs cannot call actions or change saved data. Credentials identify
which document the job can update.

- `"widget_only":true` permits reading the app and saving only the requested
  gallery or Home Screen widget.
- `"theme_update_only":true` permits reading the source and asset inventory
  and submitting targeted source edits with the expected revision. It does
  not permit changing settings or widgets.

### Built-in OAuth authorization server

These routes belong to the core and exist only when `MCP_URL` is set; otherwise
they return 404 (Exh-rhlq):

```
GET  /.well-known/oauth-authorization-server    RFC 8414 metadata
POST /oauth/register                          Open dynamic client registration
GET  /oauth/authorize                         Sign in and review library access
POST /oauth/authorize                         Approve or deny the connection
POST /oauth/token                             Exchange an authorization code
```

Metadata names `APP_ORIGIN` as issuer and advertises the authorization-code grant,
PKCE `S256`, public clients (`token_endpoint_auth_method: none`) and the RFC 9207
`iss` authorization-response parameter. Registration accepts JSON with
`client_name` and one to five `redirect_uris`: HTTPS, loopback HTTP or native
private-use schemes, without fragments or credentials. The signed `exclient_…`
client id carries the registration; no client secret or client row is created.
Registration is open, so the displayed client name is its claim, not a verified
identity. Loopback redirects may vary their port. Hosts must be ASCII: register
valid punycode for an internationalized hostname. DNS hosts are checked with the
IDNA Registration profile; Unicode input and control/format characters (including
those encoded in punycode) are rejected. Consent displays the ASCII destination.
`client_name` rejects control and Unicode format characters; names are isolated
from surrounding text on consent and in Settings. Each redirect is limited to
2048 Unicode characters and 8192 bytes. Registration also rejects metadata whose
encoded client id exceeds 16 KiB (`400 invalid_client_metadata`); authorization
and exchange enforce the same client-id cap so registered IDs fit the core's
64 KiB request-line/header budget.

All three OAuth POST endpoints cap bodies at 64 KiB before JSON/form parsing,
including chunked bodies; an overrun returns `413`. A smaller configured
`MAX_REQUEST_BODY_BYTES` still applies.

Authorization requires `response_type=code`, the registered `client_id`,
`code_challenge`, `code_challenge_method=S256`, and exactly one `resource` equal
to `MCP_URL`. Send a registered `redirect_uri`; it may be omitted only when the
client registered exactly one. Optional `state` is returned unchanged. The
existing local, OIDC or Clerk login returns the person to the full consent URL.
A session may approve, or the operator on a no-login instance; public visitors
and agent credentials cannot. Consent names the client and redirect host and
approves the owner's whole library, with no artifact picker. Submit the same
parameters plus `decision=allow` to approve, or `decision=deny` to decline.
Only approval (an authorization code) and an explicit denial (`access_denied`)
redirect to the client. Validation errors, including unsupported response types,
missing PKCE, invalid resources and missing/unknown decisions, render locally
with `400`; open registration does not make an error redirect trustworthy.
Consent cannot be framed, and cross-origin submissions are refused.

The token endpoint accepts a URL-encoded form with `grant_type=authorization_code`,
`code`, `client_id` (also accepted as the Basic username), `redirect_uri`,
`code_verifier`, and the same `resource`. The code binds the approving owner,
client, redirect URI, PKCE challenge and resource. Codes are single-use, expire
after five minutes and are held in memory (at most 16 pending codes per owner
and 1024 globally); a restart discards them. Reaching the per-owner limit renders
a local `429` error page. Exchanging or expiring a code frees its slot. Exchange refuses a session-issued code if its approving account
has been deleted or disabled. A wrong or missing resource is refused with
`invalid_target`.

The response is `{"access_token":"exgrant_…","token_type":"Bearer"}`, with no
expiry or refresh token. It is an ordinary library grant with both `label` and
`client` set to the client name. List and revoke it through the grant routes or
**Settings → Connected agents**; there is no separate OAuth revocation route.

Screenshot: [Library consent](screenshots/Exh-rhlq/01-consent.png).

### MCP discovery and setup

`GET /api/agent/connections` returns `enabled` and a `providers` array of
named services with `id`, `name`, `origins`, `saved` and `needs_reconnect`.
An enabled instance can have an empty directory. Only library grants can
use this route. Adding `artifact_id` requires a canonical UUID owned by
the grant’s issuer. Missing, foreign and received artifacts return 404.
`connections` lists linked origins, the matching provider where known,
link status, missing origins and relay consent. An already linked custom
site can appear without a named provider. `pending_requests` contains
unfulfilled provider IDs. `setup_status` distinguishes outstanding new
items (`needs_review`) from previously deferred or denied requests.

A library create or source PATCH can include a complete declaration.

```json
{
  "setup": {
    "connections": [{"provider": "calendar", "reason": "Show upcoming meetings."}],
    "ai": {"reason": "Summarize the meeting you select.", "optional": true}
  }
}
```

Use the IDs returned by discovery. Up to eight different providers may be
requested. Reasons are required plain text of up to 1,000 characters.
Omit credentials, sign-in URLs, accounts and permission flags. Both request
kinds support `optional` and the owner may skip either. An empty object
withdraws the suggestions. Changing the source without a declaration also
retires them. A metadata-only change leaves the declaration alone. Jigsmith
still checks sites detected in the new document.

Library source reads and successful writes include `artifact_url`,
`theme_marker` and `setup_supported`. When confirmed, the response also includes
`setup`, `setup_status` and a top-level `setup_revision`. This opaque revision
tracks changes to the declaration even when the HTML stays the same. Owner
decisions leave it unchanged. The value `"none"` means no declaration exists.
An omitted revision means the server could not confirm setup after a save.
Keep the saved link and re-read before editing or reporting setup as saved.

For a library PATCH, send `expected_setup_revision` and
`expected_source_revision` from the same read. The MCP server does this
automatically. Include the current body to update only the declaration.
Repeating an identical save with current revisions preserves owner decisions
and creates no version. A stale revision returns 409 `source_conflict` and
leaves the entire edit unapplied. Re-read both the HTML and setup before
retrying.

Omitting `expected_setup_revision` returns 428 `precondition_required` with
`resource: "setup"` when a PATCH includes `setup` (even `{}`) or a source
change would retire an AI or connection request. Older clients can still
change source with only its revision when no such request exists. Creating
an artifact, renaming it and editing its widget need no setup revision.
See [the client workflow](agent.md#building-with-connections-and-ai)
for examples, version compatibility and recovery.

The owner’s page uses `GET` and `PUT /api/artifacts/:id/setup` with its
viewer-bound `X-Jigsmith-State-Channel`. A GET returns the current review
fragment, including pending suggestions from the built-in agent, or 204
when there is neither a declaration nor a suggestion. With `?check=1`
it returns the setup ID, revision and flags for pending and missed
suggestions without account details. A PUT applies only to the declared
setup. It submits the rendered `revision`, `item` and one `decision` (`allow`
or `decline`). With an empty item, `seen` records that a foreground dialog
opened and `defer` skips remaining unanswered requests. Neither grants access.
An unanswered request stays pending in **Review access** after the tab closes.
Account selection and linking use Connections. A stale choice returns 409.
Agents cannot call either method.

### Remote MCP service

The separate `jigsmith-mcp` process serves Streamable HTTP at the path of
`MCP_PUBLIC_URL`, normally `/mcp`. The core always returns 404 at `/mcp`. The
service holds no database or credential of its own: every MCP request supplies
`Authorization: Bearer <library grant>`, checked through the core's
`GET /api/agent/credential`, and tools call that same core with that same bearer
(Exh-uhvu). For the tool contract, see `agent.md`; for environment and proxy
routing, see [deployment.md §5.3](deployment.md#53-optional-remote-mcp-service).

```
POST, GET, DELETE /mcp                                  Streamable HTTP (bearer required)
GET               /.well-known/oauth-protected-resource/mcp
GET               /.well-known/oauth-protected-resource
GET               /healthz                              Process health, unauthenticated
```

Cookies, Pi credentials and `AUTH_TOKEN` cannot authenticate MCP. Sessions are
bound to the grant id; even a continuation checks the grant again, so revocation
applies to the next request. An unavailable core produces 503 rather than
admitting the request. A supplied `Origin` must match `MCP_PUBLIC_URL`'s origin
(otherwise 403); absent Origin is accepted. Bodies are bounded by
`MAX_REQUEST_BODY_BYTES` (32 MiB default). `/healthz` reports process health,
not core readiness.

Protected-resource metadata is public RFC 9728 discovery (Exh-354p). For a custom
endpoint path, append that path to `/.well-known/oauth-protected-resource` in
place of `/mcp`; the bare form also remains available. Both metadata routes
permit cross-origin GETs and answer OPTIONS with 204; other methods return 405.
Their JSON contains `resource: MCP_PUBLIC_URL`,
`authorization_servers: [JIGSMITH_PUBLIC_URL]`, `bearer_methods_supported: ["header"]`,
and `resource_name: "Jigsmith"`. `JIGSMITH_PUBLIC_URL` must name the core's public
`APP_ORIGIN`. It defaults to `JIGSMITH_URL`, so set it explicitly when the service
reaches the core at an internal address. `MCP_PUBLIC_URL` and the core's `MCP_URL`
must name the same endpoint: it is the resource the authorization code binds.

Every MCP 401 includes
`WWW-Authenticate: Bearer resource_metadata="<metadata URL>"`, using
`MCP_PUBLIC_URL`'s origin and the path-inserted metadata URL. A presented invalid
token also adds `error="invalid_token"`. A core outage returns 503 without that
challenge. Protected-resource discovery stays on this service;
authorization-server discovery and the OAuth flow stay on the core.

## Artifacts

```
POST   /api/artifacts              Ingest an artifact (inline body, or url to fetch once)
GET    /api/artifacts              List artifacts (?q=search&tags=a,b&collections=c)
GET    /api/artifacts/:id          Get artifact metadata (?body=true for source)
PATCH  /api/artifacts/:id          Update title, body, network_allowlist, etc.
                                   (network_allowlist is the whole approved set; it
                                   replaces the artifact's allow decisions and leaves
                                   any blocked origins untouched)

Every `network_allowlist` entry — on `POST` and on `PATCH` alike — must be an
**origin**: an absolute `https://host[:port]` (plaintext `http://` only for
loopback hosts). Scheme and host are lowercased, a trailing dot on the host is
stripped, a default port is dropped, and duplicates collapse. Anything else —
a URL with a path or query, credentials, a wildcard, a CSP keyword, a
`data:`/`blob:` source — is a `400` naming the offending value, not a silently
truncated row: a path-bearing entry approved as one file would otherwise grant
its whole origin (av-i7hd).
POST   /api/artifacts/:id/refetch  Re-fetch body from source_url (URL-ingested artifacts).
                                   400, artifact unchanged, when the source answers
                                   non-2xx, empty, or not HTML, or a saved asset
                                   cannot be refreshed. Body and assets commit
                                   atomically; storage failure leaves both unchanged.
                                   Never writes the allowlist; returns {artifact, updated,
                                   network_footprint, footprint_changed,
                                   undecided_origins, snapshot}
DELETE /api/artifacts/:id          Delete artifact, its associated rows, and its blobs
                                   (body + widget) — except a blob another artifact
                                   still references. 500 if a blob could not be removed:
                                   the row is already gone, but a delete that left bytes
                                   on disk must not report success
```

**Reclaiming bytes is automatic and invisible.** Rows and files live in two
stores that cannot commit together, so the transaction that removes the last
row naming a blob also records the intent to delete it (av-8gyd). The bytes go
immediately after that commit; anything a crash interrupts is finished by the
next startup. There is no sweep, no reconciler and no operator command — the
only thing a 500 above changes is when the file goes, not whether it does.

**Ingest flow** — two steps by design:

```bash
# Step 1: scan (no network_allowlist → returns footprint, saves anyway)
curl -X POST http://localhost:8080/api/artifacts \
  -H "Authorization: Bearer dev-token" \
  -H "Content-Type: application/json" \
  -d '{"title":"My Tool","body":"<html>...</html>"}'

# Response includes network_footprint (origins the artifact references)
# Approve them by patching the allowlist:
curl -X PATCH http://localhost:8080/api/artifacts/<id> \
  -H "Authorization: Bearer dev-token" \
  -H "Content-Type: application/json" \
  -d '{"network_allowlist":["https://cdn.jsdelivr.net"]}'
```

Or approve at ingest time:

```bash
curl -X POST http://localhost:8080/api/artifacts \
  -H "Authorization: Bearer dev-token" \
  -H "Content-Type: application/json" \
  -d '{"title":"My Tool","body":"<html>...</html>","network_allowlist":["https://cdn.jsdelivr.net"]}'
```

**Request size.** Every request body, on every route, is capped at
`MAX_REQUEST_BODY_BYTES`: 32 MiB unless the operator changed it
(`deployment.md` §2). A larger one gets a `413` before the server reads any of
it:

```json
{"error": "request body too large: this instance accepts at most 32.0 MiB per request",
 "limit_bytes": 33554432}
```

The cap counts the request as sent, JSON escaping included, so a pasted
document has a little less room than the figure. A body sent without a
`Content-Length` (chunked) is read up to the cap and then refused the same way.
A URL ingest is not bound by it: its request carries only the URL, and the page
the server fetches has its own 10 MiB cap, below.

**Storage quota.** When `ENTITLEMENTS_ENABLED` is on, artifact creates, body
rewrites, refetches and widget saves must fit the owner's resolved storage
allowance. Agent writes use the same gate. A refusal happens before storing
bytes and leaves the artifact, its metadata and its history unchanged:

```json
{"error":"storage quota exceeded: limit 100 bytes, current usage 90 bytes, refused write 20 bytes (20 additional bytes)",
 "code":"storage_quota_exceeded", "limit_bytes":100, "usage_bytes":90,
 "write_bytes":20, "additional_bytes":20}
```

The status is `413`. `write_bytes` counts the assembled content, including
snapshot assets; `additional_bytes` excludes assets the owner already stores.
The check uses current usage plus additional bytes. Historical versions retain
old bodies and widgets, so even a smaller rewrite adds its full byte length.
Snapshots are checked after vendoring; their request size cannot predict their
stored size. Saves that change no bytes and metadata-only edits need no space.
Reads, rendering, export and deletion remain available when over quota, and
lowering an entitlement never deletes artifacts. An unresolved entitlement or
unknown storage usage produces `500` and refuses the write. With enforcement
off, quota checks are bypassed.

**Ingest from a URL** — send `url` instead of `body` and the server fetches the
page (bounded to 10 MiB). The title falls back to the page's `<title>`. Because
the fetched page's relative references (`js/app.js`, `/assets/x.png`,
`url(bg.png)`) would otherwise resolve against the render origin and 404, a URL
ingest always injects a `<base href="<source-url>">` so they resolve against the
source site instead.

```bash
curl -X POST http://localhost:8080/api/artifacts \
  -H "Authorization: Bearer dev-token" \
  -H "Content-Type: application/json" \
  -d '{"url":"https://example.com/tool.html"}'
```

**Snapshot (self-contained vendoring)** — add `"snapshot": true` to a URL ingest
and the server fetches the page's own assets (images, styles, scripts, fonts,
including nested CSS `@import`/`url()` chains) and inlines them into the stored
document as `data:` URIs and inline `<script>`/`<style>`. The artifact becomes a
genuinely self-contained file that renders identically even if the source site
later disappears, and a fully vendored page collapses its network footprint
toward `connect-src 'none'`. Fetching is bounded (per-asset and total size caps,
an asset-count cap, timeouts, and an SSRF guard against non-public addresses).

Binary payloads the page fetches **from JavaScript** at runtime — a wasm module,
an Emscripten `.data` heap — are vendored too, under a larger per-asset cap. This
is what makes such tools work at all: once relocated to the render origin, a
fetch that was same-origin on the source site becomes cross-origin, and source
sites do not send CORS headers for requests that never needed them. CSP permits
the request; the browser refuses to *read* the response, so the failure looks
like a network error that **approving the origin cannot fix**. Inlining removes
the request. These assets are matched by extension (`.wasm`, `.data`, `.bin`,
`.mem`) and served through an injected `fetch` wrapper, so a URL the page builds
at runtime is still satisfied locally.

`snapshot` requires `url`; requesting it on a pasted `body` is a `400`. Partial
failure never aborts the ingest — assets that can't be inlined (404, over a
limit, runtime-constructed URLs) keep their original reference (still resolvable
via the injected `<base href>`) and are reported. The response carries a
`snapshot` report:

```jsonc
{
  "artifact": { "id": "…", "title": "…", … },
  "network_footprint": ["https://source.example.com"],  // residual origins to approve
  "snapshot": {
    "applied": true,
    "vendored_urls": ["https://source.example.com/app.js", …],
    "vendored_bytes": 151723,
    "residual_origins": ["https://source.example.com"], // couldn't be inlined
    "failures": [
      { "ref": "img/missing.png", "url": "https://source.example.com/img/missing.png",
        "kind": "http-status", "detail": "unexpected status 404 Not Found" }
    ]
  },
  "render_url": "https://artifacts.example.com/a/…"
}
```

A failure with `kind: "asset_store"` applies to the batch and has no file
reference. Jigsmith saved the page. The fetcher recorded `vendored_urls` and
`vendored_bytes` before storage, so neither confirms what was saved.

As with any ingest, residual origins surface in `network_footprint` for
**explicit** approval — the snapshot never seeds the `network_allowlist`, so a
snapshotted artifact stays network-inert until you approve its residual origins.

## Artifact and gallery appearance

Opt in to the shared stylesheet with the HTML class `jigsmith-ui-v1` on a document root or section. The artifact owner can set `look` to `"folio"`, `"studio"`, `"grove"`, `"tide"`, `"kiln"`, `"iris"`, `"nightshade"`, or `""` (inherit) with `PATCH /api/artifacts/:id`. Omitting the field preserves the current setting. `GET /api/library/look` returns the owner default as `{"look":"studio"}`, for example. `PUT /api/library/look` accepts the same shape. Empty selects the built-in Folio default. These are owner presentation settings outside source history.

The editor offers a theme override only when the saved HTML opts in. Otherwise, Appearance offers **Update Artifact** to add support through a background agent. An existing override stays saved but inactive until the HTML opts in again. In the meantime the viewer, editor, public share toolbar and bundle toolbar follow the owner's library theme.

`POST /api/artifacts/:id/themes/update` starts **Update Artifact** with no request body.
The server returns `409` if the saved HTML already supports themes or an update
of the artifact is already running. The job continues if the page that started
it closes, and the editor follows a running one when it is opened again. A `202`
response starts a [background job](#background-agent-jobs). After `agent_settled`,
check the saved source for the opt-in. Finishing a turn does not guarantee a change.

Shared artifacts resolve the owner's look. HTML downloads embed the selected CSS at export time. The viewer’s library theme applies across browsers to the gallery and account pages. The artifact toolbar, editor and version viewer use the artifact’s resolved theme, including when a grant recipient opens it. The app, previews and exported artifacts follow the system light or dark preference.

## Personal artifact preferences

Authenticated owners and grant recipients may update their own preferences for
an artifact they can currently read. Public links alone confer no access here.
Neither endpoint changes artifact content, saved data, or version history.

- `PUT /api/artifacts/:id/starred` with `{"starred": true}` or `false` sets the
  caller's Starred preference. The field is required and strictly boolean.
- `POST /api/artifacts/:id/opened` takes no body and records the caller's most
  recent opening. The app viewer sends it when an artifact is opened.

Both return 204, or 404 for an unknown or inaccessible artifact. Viewer and
artifact deletion cascade to these records. Agent-scoped credentials do not
have access to these personal endpoints.

## Stored-data imports

```
POST /api/artifacts/:id/state/import   Replace the owner's saved state from raw JSON
POST /api/artifacts/:id/assets/import Replace all current assets from an exported ZIP
```

Both routes are owner-only; recipients, anonymous visitors and scoped agent
credentials cannot import. State values must be strings, keys must be unique, and
an import may contain at most 10,000 keys. State replacement uses prepared inserts
under a five-second deadline. Asset ZIPs must belong to this artifact and include
`manifest.json` and exactly its listed payloads, retaining their asset IDs.

A nonempty target returns `409` with `confirmation_required: true` without
changing it. After the person confirms erasure, retry the same body with
`?replace=true`. Empty targets do not require confirmation. Success is `204`.
Replacement is atomic: omitted current entries disappear; an empty state object
or asset manifest clears the corresponding set. Invalid data and failed writes
preserve the original set. Other viewers' private state is untouched.

The global HTTP upload ceiling applies. ZIP limits are 200 assets, 96 MiB expanded
payloads, 48 MiB distinct payload bytes and a 1 MiB manifest. These limits cover
both markup and runtime rows for each fetched URL. Paths, metadata, CRCs and
payload sizes are validated before staging; archives are not extracted to disk.
An asset ID cannot change its bytes or MIME, even after deletion. Identical old
exports remain restorable. Blob quota checks measure the final replaced set,
retaining charges for payloads referenced elsewhere or by history. Invalid input
returns `400`; request, key-count, or storage limits return `413`.

See [the OWASP import review](stored-data-import-security-review.md) for security
coverage, durable identity records, and existing architecture/legacy limits.

## Versions

Jigsmith records a version when the artifact body, gallery tile or Home Screen
definition changes, including through refetch, agent edits and restore.
There is no separate route to create a version. Identical saves and
title-only changes leave the current version in place.

A version carries all three documents as they were and, once it has been
replaced, the saved data (`localStorage` state) the code had written by then —
snapshotted in the same transaction that created the next version.

`GET /api/artifacts/:id/versions` — newest first:

```json
{"versions": [
  {"artifact_id": "…", "seq": 3, "origin": "agent", "message": "make it count down",
   "session_id": "…", "has_state": false, "current": true, "created_at": "…"},
  {"artifact_id": "…", "seq": 2, "origin": "edit", "message": "", "session_id": "",
   "has_state": true, "current": false, "created_at": "…"}
]}
```

`origin` is `initial`, `edit`, `agent`, `refetch` or `restore`. `has_state` is
true for every version but the current one.

`POST /api/artifacts/:id/versions/:seq/restore` returns the artifact to that
version. Jigsmith snapshots the outgoing state before adding a **new** version
(`origin: restore`) with the selected body, gallery tile, Home Screen
definition and owner state. Earlier history remains available. The response
is `409` if `:seq` is already current or its source is no longer stored,
and `404` for an unknown version or an artifact outside your account.
The allowlist and capability approvals stay current.
Restoring a version never revives a revoked device binding. The restored
Home Screen definition can require a fresh review or remove the binding.

Both routes are owner-only and unavailable to Pi credentials or library grants.

## Network origin decisions

```
GET    /api/artifacts/:id/origins            List every decision (allow and block)
POST   /api/artifacts/:id/origins            Decide one origin
                                             {"origin":"…","decision":"allow"|"block","source":"…"}
DELETE /api/artifacts/:id/origins?origin=…   Forget one decision (back to undecided)
```

`PATCH /api/artifacts/:id` with `network_unrestricted: true` switches site
approval off altogether (Exh-rxbp): the render CSP then admits every
`http:`/`https:`/`ws:`/`wss:` request, and the allow and block rows are kept for
when it is switched back to `false`. It is a strict boolean, answered 400 for
any agent credential and 403 for a cross-site browser request, like
`inference_approved`.

`PATCH /api/artifacts/:id` with `network_allowlist` carries the whole approved
set and is what the edit page's Save uses. These routes decide a **single**
origin, and the difference is what they can express, not only how wide they are.
`PATCH` replaces the allow rows and deliberately leaves block rows alone, so it
can neither record a block nor return an origin to undecided; both are here.

- `decision: "allow"` widens the artifact's CSP on its next render.
- `decision: "block"` records a "don't ask again" answer. It **never** reaches
  the CSP; the render surface inlines it into the preamble purely so the runtime
  permission prompt stops raising that origin.
- `DELETE` is how a block is forgotten. Without it a block would be a permanent
  trap: a blocked origin never prompts again on its own.
- `source` defaults to `"user"`. A first-use prompt sends `"runtime"`,
  `expected_source_revision` from its frame and `expected_setup_id` if
  the owner’s page has a setup declaration. A missing or outdated revision,
  a changed declaration or a conflicting decision from another tab returns 409. Only an explicit
  change in the owner’s settings can replace a previous decision.

The origin goes through the same normalization and the same `400` as a
`network_allowlist` entry (above), for the same reason: an allow row is pasted
verbatim into a CSP header. On `DELETE` it travels as a query parameter rather
than a path segment, because an origin is arbitrary caller-supplied text and a
path segment is resolved by the URL parser before the request is sent.

Pi credentials and library grants cannot reach these origin-decision routes
or set `network_allowlist` on PATCH. Only the original empty array is
accepted on a Pi create. Library grants must omit the field entirely.
Owner clients can still revoke access with an empty list.

## Modify permission checks

`GET /api/artifacts/:id/agent-permissions` requires the exact live browser
Modify credential for the existing artifact. Supply one optional `origin`
or pass a recent `next_page` as `page` in the same session. The private,
uncached response lists up to 32 sites from the approved origins and
current setup requests. It also reports stored consent, effective
limitations and available manual reviews. It includes the saved source revision and version
for the extension's preflight. The extension omits them from model results.
Other grants, including an initially unbound Pi that later saved an artifact,
receive 403. There is no corresponding agent write route.

The owner reads and answers a `permission` card at
`/api/agent/sessions/:sessionID/interactions/:requestID`. POST accepts
`revision`, `channel`, `action` and `review`. Only `allow` with a matching
server-rendered review digest can approve the displayed target. A changed
disclosure returns 409 with `permission_changed`. The client refreshes the
card without repeating the submission. Actions `decline` and `continue`
make no changes. After a committed decision and failed delivery, `reconcile`
checks the current result without writing it again. See the
[permission inventory and Pi field compatibility](agent-permissions.md).

## Approved app actions

See the [synchronous contract](hosted-actions.md#synchronous-api) for
`GET` and `POST /api/artifacts/:id/actions` and the owner-only
`PUT /api/artifacts/:id/actions/approval`. A stale revision returns HTTP 409
with `code: "state_conflict"` and `committed: false`. Direct state writes and
deletes return 409 on protected apps. Enabling hosted actions disables raw
Modify writes even for legacy apps.

## State (cross-device sync)

Missing or inaccessible artifacts return 404. After the server checks
ownership or a named grant,
[`Artifact.StatePrincipal`](architecture.md#7-sharing) selects the viewer's
rows by default or the owner's in `shared` mode. Switching modes preserves
both sets. All devices for one account see the same rows.

- `GET /api/artifacts/:id/state` returns the selected key/value map.
  The host uses it to [refresh localStorage](architecture.md#6-render--state-data-flow).
  Frame refreshes send `X-Jigsmith-State-Channel`. A viewer mismatch returns
  403 and requires a reload. Framed `sessionStorage` stays in memory.
- `PUT /api/artifacts/:id/state` takes `{"key":"...","value":"..."}`.
  The string key is required but may be empty.
- `DELETE /api/artifacts/:id/state?key=K` removes one key idempotently.
  Percent-encode query values. Putting keys like `..` in the path would
  change the target of the delete during URL normalization. `?key=`
  removes the empty key. **Omit the parameter to clear all selected rows,
  including the owner's data in shared mode.** Permissions and
  source stay intact.

Successful writes return 204. Frame writes send `X-Jigsmith-Version: N`.
The store checks the sequence atomically and returns 409
(`version_changed`) for stale frames. Explicit API and inspector edits
can omit it. Browser writes also compare the exact original saved string.
See [conditional data edits](home-widgets.md#browser-concurrency) for the
`expected` object and clear semantics. A mismatch returns 409 with
`state_changed`. A client may resend an edit whose response it lost: a
conditional PUT or DELETE may carry `"write"`, a name of up to 64 bytes it
keeps for every send of that edit and never uses for another, such as a random
UUID. The server keeps the names of each person's committed edits for a week,
and their repeat under one of them succeeds without changing anything. Legacy edits without a precondition remain unconditional.

`GET /api/artifacts/:id/state/events` streams notices for the same rows
using authenticated `fetch` without an SSE ticket. Refetch on `ready`
(including reconnect) and `state`. Notices can coalesce and contain no
saved data. Each 20-second heartbeat rechecks recipient access and mode.
A mode change switches rows and sends `state`. Owner streams check for
deletion once a minute. Stop on `gone` (access lost). Otherwise reconnect
when the server ends the stream after five minutes to reauthenticate.

### Private saved data (Exh-uf6a)

`PATCH /api/artifacts/:id` with `agent_state_private: true` keeps the
artifact's saved data from agents by default. It is a strict boolean, answered
400 for any agent credential and 403 for a cross-site browser request, like
`network_unrestricted`. The artifact JSON reports it.

While it applies — the default, or a Modify conversation's own choice —
every agent credential gets 403 on `/api/artifacts/:id/state`,
`/api/artifacts/:id/actions` and `/api/artifacts/:id/agent-diagnostics`,
whatever the method. A credential whose scope
already excludes the route (a background job, say) keeps getting that plain
403; one that could otherwise reach it gets:

```json
{"error": "The owner keeps this artifact’s saved data private from agents. Nothing was read or changed.", "code": "agent_state_private"}
```

Only a Modify conversation makes its own choice: `PUT …/privacy` on a
background job is `404`, and on a native-app session `409` (as every browser
route to one is); both follow the artifact's setting.

Browser sessions and the artifact itself are unaffected.

## Home Screen widgets

The independent [Home Screen API](home-widgets.md) adds a versioned JSON
document at `/api/artifacts/:id/home-widget`, private previews, device review,
approval, projections, actions and operation receipts. See [mobile enrollment](mobile.md)
for the separate app and extension credentials. Gallery tiles remain read-only.

<a id="gallery-widget"></a>

## Gallery glance

A [glance](widgets.md) is the read-only HTML preview on a gallery card.
It shares the artifact’s saved data and network settings. The API keeps
`widget` in paths, fields and event names. Home Screen widgets use the
separate `home-widget` endpoints.

```
GET    /api/artifacts/:id/widget            Read the glance HTML (404 if none is saved)
PUT    /api/artifacts/:id/widget            Save or replace the glance
DELETE /api/artifacts/:id/widget            Restore the default glance
POST   /api/artifacts/:id/widget/generate   Ask the agent to generate a glance
```

A whole-document `PUT` returns the saved HTML and the sites it references.

```json
{
  "body": "<html>…",
  "network_footprint": ["https://cdn.example.com"],
  "unapproved_origins": ["https://cdn.example.com"],
  "widget_url": "https://artifacts.example.com/w/…"
}
```

`network_footprint` lists the sites the scan found. On both `GET` and `PUT`,
`unapproved_origins` lists the sites the artifact’s network settings block.
With **Allow any site** on, that list is empty even if the saved allowlist
omits some sites. The scan never changes permissions.

Changing or removing a glance creates a new artifact version. Saving unchanged
HTML creates no version. The glance URL stays the same across edits.

### Background agent jobs

`POST …/widget/generate` writes a glance. `POST …/home-widget/generate`
writes a Home Screen definition. Both use the same session protocol as
`POST …/themes/update`. Each endpoint takes no body and supplies its own
prompt and credential scope. A successful start returns `202` with the job
identifiers and a single-use ticket.

```json
{ "session_id": "…", "stream_id": "…", "sse_ticket": "…" }
```

Subscribe to `GET /api/agent/sessions/:id/events?stream_id=<stream_id>&ticket=<sse_ticket>`.
Watch for `jigsmith_widget_saved` for a glance or `jigsmith_home_widget_saved` for a Home Screen widget.
Close the finished job with `DELETE /api/agent/sessions/:id?stream_id=<stream_id>`.
Use the original stream ID for both requests because a resumed conversation
can reuse a session ID. Starting a job returns `503` when the `pi` binary is
absent and `412` when no provider key is configured.

## Collections & Tags

```
GET    /api/collections                              List collections
POST   /api/collections                              Create collection {"name":"..."}
POST   /api/artifacts/:id/collections/:collectionID  Add to collection
DELETE /api/artifacts/:id/collections/:collectionID  Remove from collection

GET    /api/tags                                     List tags
POST   /api/tags                                     Create tag {"name":"..."}
PATCH  /api/tags/:id                                 Rename or recolor a tag
DELETE /api/tags/:id                                 Delete tag (cascade)
POST   /api/artifacts/:id/tags/:tagID                Add tag
DELETE /api/artifacts/:id/tags/:tagID                Remove tag
```

## Agent (build/modify with AI, BYO key)

```
PUT    /api/agent/key                        Store provider settings {"provider","model","api_key","thinking_level"?} (key encrypted at rest)
GET    /api/agent/key                        Key status (masked hint only — the key is never returned)
DELETE /api/agent/key                        Remove the stored key
POST   /api/agent/sessions                   Start a session {"artifact_id"?: scope it to an existing artifact, "resume_session_id"?: continue a kept conversation of that artifact; omitted, the session is a new conversation} -> {"id","sse_ticket",…}
POST   /api/agent/sessions/:id/ticket        Mint a fresh SSE ticket for this session (the reconnect path)
POST   /api/agent/sessions/:id/prompt        Send a prompt {"message", "connection_id"?: string, "images"?: [{data, mime_type}], "snippets"?: [descriptor], "time_zone"?: IANA zone name for get_current_time, "expect_private_state"?: bool}
POST   /api/agent/sessions/:id/abort         Abort the current run
PUT    /api/agent/sessions/:id/privacy       Keep saved data from this conversation ?stream_id (required) {"private_state": bool} -> {"private_state", "privacy_revision"}
GET    /api/agent/sessions/:id/privacy       What the conversation is held to now ?stream_id (required) -> {"private_state", "privacy_revision"}
DELETE /api/agent/sessions/:id               End the session (and drops its tickets)
GET    /api/agent/sessions/:id/events        SSE event stream (?ticket= auth — EventSource can't set headers)
GET    /api/artifacts/:id/transcripts        Conversations kept with an artifact -> {"head_seq", "transcripts": [{session_id, title, version_seq, resumable, updated_at}]}
GET    /api/artifacts/:id/transcripts/:sid   One conversation as what was said in it -> {…summary, "head_seq", "messages": [{role, text}]}
```

An optional `connection_id` attaches a linked app to one message. The server
checks the owner's active grant and the artifact's approved sites at send
time. An unavailable connection returns `400` before the prompt reaches the
agent. The attachment identifies the configured app or approved custom
hostname. It grants no access and leaves the person's words unchanged in
conversation titles and transcripts. A nonblank `message` is still required.

`thinking_level` accepts `off`, `minimal`, `low`, `medium`, `high`, `xhigh`,
or `max`. Empty uses the environment baseline (`AGENT_THINKING_LEVEL`, default
`medium`); omitted leaves an existing preference unchanged. GET returns the
saved `thinking_level` alongside the provider, model, and masked key hint.
An empty `api_key` keeps the stored key for the same provider, so changing
thinking or model does not require re-entering it. Invalid thinking levels
return `400`. These settings are per owner and apply when chats or widget
sessions start or resume. In hosted/platform mode all key/settings methods
return `404`, stored personal preferences are ignored, and only the environment
baseline is used.

A conversation is kept as Pi's own session file and tied to the artifact
version it was last working against (`version_seq`, read against `head_seq`);
only a projection of what a person saw is ever returned, never the file. A
resumable one can be continued with `resume_session_id` above (200 when it is
already running and the call attaches to it; 404 when it is not the caller's or
not there; 409 when it was kept before conversations could be resumed, or its
preceding process is still finishing persistence). Resuming
never changes the artifact — rolling it back is a separate
`POST /api/artifacts/:id/versions/:seq/restore`. See `docs/agent.md`.

Every `sse_ticket` is session-bound, single-use, and valid for 30 seconds
(av-rgp1; full contract: `architecture.md` §3.7, `security.md` §6). A client
must mint a fresh one for each connect — including a reconnect — rather than
caching or reusing one.

Each session spawns a [Pi](https://github.com/badlogic/pi-mono) sidecar
(`pi --mode rpc`) whose only tools call back into this API, so agent output
enters the library through the same ingest path (scan + explicit allowlist
approval) as everything else. The sidecar authenticates with a **per-session
credential scoped to one artifact**. It may `POST /api/artifacts` until
it binds, then `GET`/`PATCH` that artifact and access the specific
sub-resources its tools need. Only a browser Modify process can read
[`agent-permissions`](#modify-permission-checks) and
[`agent-diagnostics`](#live-preview-diagnostics-exh-nyjz). Diagnostics
also require Private to be off. Routes outside the
[agent route policy](security.md#51-pi-a-per-session-credential-scoped-to-one-artifact)
return 403. Its owner comes from the
same credential, so the owner-scoped store calls bound it to one tenant on top
of that. `snippets` entries are element descriptors
captured inside the artifact — untrusted text the model reads as the result of
its `get_selection` tool rather than as part of `message`. See `docs/security.md` §5. The conversation is on the artifact page
(`/artifacts/:id?modify=1`, `designs/modify-mode.md`); the retired agent
workspace's address, `GET /agent`, is a 302 onto it. `prompt` also accepts
`images: [{data, mime_type}]` (PNG/JPEG/GIF/WebP; at most 8, 5 MiB each and
16 MiB decoded in total), which is how a mark's bounded raster travels — there
is no general file upload. See [Selection and images](agent.md#selection-and-images).

`PUT …/privacy` sets the conversation's private mode (Exh-uf6a). `true` keeps
the artifact's saved data from this session's agent; `false` lets it in even
when the artifact's default is private. Until it is set, the session follows
the artifact's current default. It applies at once, so a running turn's next
state or action request is refused or allowed accordingly; a missing value or
`stream_id` is `400`, a conversation whose process has ended, or a `stream_id`
naming a process other than the live one, is `404`, and a choice that could
not be kept is `500` and changes nothing. The conversation keeps its
choice, so continuing it with `resume_session_id` starts from the same one.

A prompt may say what the page's lock meant when the person sent it, as
`expect_private_state`. If the session is held to the other value, the prompt
is not sent: the answer is `409` with `"code": "privacy_changed"`,
`private_state` and `privacy_revision`. The check is made as the prompt is
written to the agent, so the same answer comes if the privacy changed while
the prompt waited. A conversation's own choice cannot change during that
write; a change to the artifact's default that lands in the same instant is
the owner's newer choice and applies from the turn's next request. Without the
field, nothing is checked.

`GET …/privacy` reports what the session is held to now, with the same `400`
and `404` rules as the change. A page uses it when a change got no answer or
a 5xx.

A live process started from the native app is the app's: continuing its
conversation from a browser, or calling any of its session routes there, is
`409`. That process follows the artifact's setting and has no lock.

Session starts, tickets and the change's answer report `private_state` (what
the session is held to now) and `privacy_revision`, which counts this process's
changes; every page on the stream also gets
`{"type": "jigsmith_privacy", "private_state", "privacy_revision"}`, including
when the owner changes the artifact's default and the conversation follows it.
Every stream opens with that event, without an `id:`, read after the stream
subscribed, so a page that missed events starts from the current value. A client shows the report
with the highest revision, so answers and events can arrive in any order. See **Private saved data** under State.

### Live preview diagnostics (Exh-nyjz)

`GET /api/artifacts/:id/agent-diagnostics` requires the exact live browser
Modify grant for this artifact. During a turn it emits
`jigsmith_diagnostics_requested` with `request_id` and `privacy_revision`
on the conversation stream. One request can wait at a time, for up to four
seconds. A missing reply, competing read or absent preview yields
`{"available":false}`. This also applies while a save of the artifact’s
privacy default is pending, even if overlapping saves already restored the
original value. A valid report yields `available: true`, `current` (whether
the preview version matches the head), and `preview` as below. Private mode
returns the saved-data refusal before a request or after a privacy change.

Only the owner page driving the turn answers. It sends
`POST /api/agent/sessions/:id/diagnostics?stream_id=…` with the viewer’s
`X-Jigsmith-State-Channel` and a JSON body of at most 8 KiB. The body carries
the pending `request_id` and a nullable `preview`. A snapshot contains
`version`, `width`, `height`, optional `truncated` and up to 20 `events`.
Each event has a fixed `kind` and `detail`, `count`, `age_ms` and optional
`line` and `column` (zero means unknown). A valid answer returns 204. A late
or duplicate answer returns 404. The opaque `preview_period` on a browser
Modify session start lets the page check whether the artifact privacy
default has changed since that page was drawn. An empty or missing period
excludes events from before the conversation.

## Artifact AI (experimental, Exh-zue3)

Made by the host page on behalf of an artifact frame; see
[inference.md](inference.md). All three refuse public visitors and agent/MCP
credentials, and answer 404 for an artifact the caller cannot read.
The host sends the rendered viewer's `X-Jigsmith-Inference-Channel` with these
requests and the first-use approval PATCH. A channel that belongs to a
different viewer or artifact is refused with 403. Browser requests to the
inference and consent endpoints also require the channel.

When the owner needs a first-use prompt, the inference state response
includes `X-Jigsmith-Prompt-Revision`. The host echoes it on the approval
PATCH and includes the frame’s `expected_source_revision`. A changed
source, declaration or decision returns 409. Open the latest artifact to
review the request. Settings can still change an approval independently.

- `GET /api/artifacts/:id/inference` → `{enabled, complete, decide, images, payer, reason, owner, approved, consented, review_required?}`. `images` says whether `complete` accepts image parts for this viewer (Exh-v81w). An authenticated owner’s host page receives `review_required: true` when an outstanding AI request belongs in **Review access**. In that case the host suppresses the first-use prompt, including in version previews. The response omits provider and model names.
- `POST /api/artifacts/:id/inference` `{kind: "complete"|"decide", payload}`. A `complete` message's `content` is a string or a list of `{type: "text", text}` and (user messages only) `{type: "image", mimeType, data}` parts, `data` being base64 or a base64 `data:` URL; limits and refusals are in [inference.md](inference.md). A body over `MAX_REQUEST_BODY_BYTES` is answered `413 {error: "<text>", limit_bytes}` by the body-limit middleware before this handler, in that shape rather than the inference error shape; the artifact page's bridge reports it to the artifact as `invalid_request`. Otherwise responds → `200 {value}` or `{error: {code, message, needs?, reset_at?, retry_after_ms?, limit?}}` with 503 unavailable, 403 not_approved (`needs`: `owner_approval` | `consent`) / no_key, 429 limit_reached / rate_limited, 400 invalid_request, 502 provider_error / invalid_output.
- `PUT` / `DELETE /api/artifacts/:id/inference/consent` → 204. A named recipient agrees to (or stops) spending their own allowance on this artifact. The owner uses `PATCH inference_approved` instead (PUT answers 400 for the owner).
- `inference_approved` is a strict-boolean `PATCH /api/artifacts/:id` field like the other approvals.

## Shares

Only owners manage shares. `POST /api/shares` requires `artifact_id`.
Shares last until revoked. Supplying `public` or `expires_at`, even as
`null`, returns 400.

- **Public link.** Omit `recipients` or send an empty list. Expect 201
  with `share` (`id`, `artifact_id`) and render-origin `share_url`. A second
  link returns 409. Send `"replace":true` to rotate it atomically.
- **Named grants.** Send `"recipients":["alice"]` with login names or
  email addresses. `"replace":true` returns 400. Expect 200 and one entry
  per name in `results` (`granted`, `already_shared`, `unknown`, `ambiguous`
  or `self`). Recipients sign in. Grants have no public ID.
- `GET /api/artifacts/:id/shares` returns `link` (null or `id`, `url`) and
  `grants` (`recipient_id`, `name`, `disabled`).
- `DELETE /api/shares/:shareID` revokes only the link.
  `DELETE /api/artifacts/:id/grants?recipient=:userID` revokes one grant.
  Supply exactly one positive recipient ID or receive 400. Both return
  204 on success and 404 for missing or foreign shares.

With login enabled, the panel offers app-origin `GET /s/:shareID`
(`no-store`). A signed-in owner or grantee following a live link gets
302 to `/artifacts/:id`. A lapsed session can renew or get a 200 choice
of sign-in or public view. Everyone else gets 302 to the render-origin
[public view](#render-surface). The artifact page never falls back to it.
Without login the panel uses the render URL directly.

## Your own account

```
DELETE /api/account                {"confirm":"delete my library"}   → 204
```

Erases the caller's account and everything this instance holds for it: every artifact and its file (bytes, not only rows), all saved state, tags, collections, share links, the stored agent key and its transcripts, and the `users` row itself. It is permanent — there is no soft delete, no trash and no snapshot — and it revokes every share link over that library at once, for holders who have no account here and are not notified.

The route takes **no id**. It acts on the account the request's own session resolved to and cannot name another, which is why a session is the whole authorization for it; `/api/admin/*` is where acting on somebody else lives. A request carrying the service token instead of a session is answered `404`: that credential is not a person, and would otherwise resolve to the single-user default owner. The exact `confirm` phrase is required (`400` otherwise), and the instance's last enabled admin is refused (`409`) — promote somebody else first.

For self-hosted OIDC, deletion leaves the identity provider untouched. The same person signing in again gets a **new, empty** account.

For hosted Clerk accounts, deletion also removes the Clerk user through the backend SDK. Sessions are revoked first, and the local transaction records the identity deletion before the provider call. A provider failure after local erasure returns `202` with a JSON `message` explaining that sign-in account deletion is pending; the server retries at startup and every minute. Deleted identities are permanently blocked from recreating a Jigsmith account. Deleting a Clerk user does not delete upstream Google, Apple, or other provider accounts. Clerk's own self-deletion control remains disabled so it cannot bypass Jigsmith cleanup and the last-administrator guard.

## Render surface

Render-origin GETs serve documents with `Cache-Control: no-store`, an
inlined state map and per-artifact CSP. The app embeds them with
`sandbox="allow-scripts"`. See [render credentials](security.md#13-the-render-origin-is-sessionless-signed-render-tokens).

- `/a/:artifactID` serves the live tool. `/w/:artifactID` serves its
  widget under the same policy, without capability bridges or persistence.
  A missing widget returns 404.
- `/a/:artifactID/versions/:seq` requires an owner token for that version
  from `/partials/version-viewer`. The current version and invalid tokens
  return 404. Preview uses the [restore snapshot](#versions).
  Attempts to save persist nothing and signal `__avVersionUnsaved` once
  per load without sending keys or values.
- `/s/:shareID` serves a read-only public view with owner data.
  `/s/:shareID/widget` serves its widget or a default tile.
  `/s/:shareID/og.png` serves its 1056×528 OpenGraph preview. Missing
  Chromium or a failed snapshot falls back to the logo card (`/og.png`).
  Invalid or revoked links return 404 with generic metadata.

## Conditional source and widget saves (av-n0gl)

Targeted edits may send `edits: [{"oldText":"unique existing text", "newText":"replacement"}]`
instead of `body` on artifact `PATCH` or widget `PUT`. These requests always
require the corresponding `expected_source_revision` or
`expected_widget_revision`, including for owner/API clients. Each match must be
exact and unique in the original document, and edits may not overlap or touch.
All replacements validate before any save. The normal scanning, versioning,
quota and atomic revision checks still apply. A widget patch returns confirmation
and its new revision without echoing the entire widget source. Full document
replacements continue to accept `body`; sending both forms is rejected.

Read `GET /api/artifacts/:id?body=true` for `body` and opaque
`source_revision` in the same response. Artifact JSON (including create and
metadata GET) also includes `source_revision` and `widget_revision`.
Read `GET /api/artifacts/:id/widget` for `body` and `widget_revision`.
An artifact with no widget still returns **404**, now with JSON
`{"error":"artifact has no widget","body":"","widget_revision":"…"}`.
An unknown artifact is a plain 404 with no revision; do not interpret it as an
empty widget. A missing/unreadable blob is also not an empty-widget snapshot.
Reads capture the pointer and token together; immutable version blobs keep
returned bytes paired with that token even when a save races the read.

Send the token from that read with the complete replacement document:

```json
{"body":"<html>…</html>","expected_source_revision":"…"}
```

on `PATCH /api/artifacts/:id`. Library grants should also send
[`expected_setup_revision`](#mcp-discovery-and-setup). For a widget, send

```json
{"body":"<html>…</html>","expected_widget_revision":"…"}
```

on `PUT /api/artifacts/:id/widget`. PATCH success returns the saved source token
as `artifact.source_revision`; PUT success returns `widget_revision` alongside
`body`. These tokens identify **this request's saved content**, even if another
write has already advanced the head before the response arrives. Cache the
submitted bytes with that token, never a later head token. An identical save
keeps the token and creates no version, but still checks the precondition.

A stale source token returns **409** JSON with `code: "source_conflict"` and
`resource: "source"`; a stale widget token returns `code: "widget_conflict"`
and `resource: "widget"`. Both carry `error` instructing the caller to re-read
and retry. No content, bundled metadata, state or version changes commit on a
conflict; unused staged blobs are reclaimed. Keep the local buffer, explicitly
re-read, reconcile against the new bytes, and retry deliberately. There is no
automatic retry. A present token must be a nonempty string (otherwise 400).

Agent grants **must** supply the applicable token for source body PATCH and
widget PUT; omission returns **428** JSON `code: "precondition_required"`,
`resource: "source" | "widget"` and an explanatory `error`. Unconditioned agent tools
therefore fail safely. Built-in agent tools bind read revisions and send them
with every full-body write, including rewrites and widget creation. Conflicts
become re-read-and-retry tool errors without an automatic retry. Legacy owner/browser
and service-token API clients may omit the token for compatibility; such a
request uses the handler's current read as its precondition, protecting the
server read/commit interval only. It cannot protect a client's earlier stale
read. Built-in browser writers send explicit tokens from their read snapshots.
Title-only PATCH does not require a source precondition, but an explicitly
supplied precondition is always checked, even with an empty/ignored body.

`POST /api/artifacts/:id/refetch` accepts optional JSON
`{"expected_source_revision":"…"}`; a bodyless legacy request captures the
revision before fetching. Refetch compares that revision atomically on commit
and also checks it on an unchanged result. Success includes
`artifact.source_revision`. The detail page sends its displayed revision.
`DELETE /api/artifacts/:id/widget` accepts the raw widget token in `If-Match`
and returns 204 with `X-Widget-Revision` for the empty content. Agent grants
require that header; the widget panel always supplies it. A stale removal is
409 even if the current widget is already absent.

Tokens are hashes of immutable content pointers, independently for source and
widget; they are neither aggregate history sequence numbers nor timestamps.
Widget/state/metadata changes leave an unchanged source's token valid, and
source edits leave an unchanged widget's token valid. Restores reuse the saved
pointers, so restoring the exact previous content identity makes its old token
valid again (ABA is intentionally content-based). A restore that only changes
state does not invalidate source. An identical rewrite preserves identity;
rewriting different bytes mints a fresh identity even within the same second.
Do not derive tokens from bytes, parse them or use them to order versions.

## Experimental relay and connections

Acquisition and relay routes require their operator feature flags plus a browser session or
service-token principal. Scoped agent tokens cannot configure connections,
submit credentials, edit grants, schedule work or directly spend relay authority.
Relay requests additionally need app-owned authority for the current render
policy; the artifact bridge supplies it without exposing it to artifact code.

```text
GET    /api/connections                         Safe connection metadata and providers
POST   /api/connections                         Acquire a native connection in app chrome
POST   /api/connections/:connectionID/reconnect Repair a native credential or decide a sign-in replacement
DELETE /api/connections/:connectionID           Revoke a connection
POST   /api/connections/:connectionID/remove-unavailable  Remove an unverified connection locally
POST   /api/connections/oauth/github/begin      Begin bound GitHub consent
GET    /api/connections/oauth/github/callback   Complete one-shot bound consent
POST   /api/connections/vendor/begin            Begin a reviewed managed connection
POST   /api/connections/vendor/complete         Poll and finish a browser-bound managed flow
GET    /api/artifacts/:id/connections           Current viewer's connection grants
POST   /api/artifacts/:id/connections           Grant a saved connection to this artifact
DELETE /api/artifacts/:id/connections/:id       Remove a connection grant
DELETE /api/artifacts/:id/connection-data       Clear saved data and obsolete provenance
POST   /api/artifacts/:id/connections/:id/standin  Obtain an inert short-lived handle
GET    /api/artifacts/:id/relay-grant            Read the viewer's relay consent
PUT    /api/artifacts/:id/relay-grant            Set {allowed} consent
POST   /api/artifacts/:id/relay                  Perform a checked request for this frame
GET    /api/artifacts/:id/preview                Renew the detail page's preview credentials
POST   /api/artifacts/:id/navigation-check       Validate a host-opened link against current policy
GET    /api/artifacts/:id/relay-schedules        List declarative refreshes
POST   /api/artifacts/:id/relay-schedules        Create a refresh
DELETE /api/artifacts/:id/relay-schedules/:id    Remove a refresh
GET    /api/artifacts/:id/relay-bundle           Download an owner-scoped runnable ZIP
GET    /api/artifacts/:id/agent-connections     Agent-safe connection metadata
POST   /api/artifacts/:id/agent-connections     Ask the person to connect a provider
PUT    /api/artifacts/:id/connection-requests/seen         Record suggestions shown to the owner
DELETE /api/artifacts/:id/connection-requests/:requestID   Dismiss a suggestion in the app
POST   /api/artifacts/:id/agent-api-proposals   Propose public advanced API setup metadata
```

A relay request is `{url, method, headers, body_base64}`; headers map strings to
strings. A completed exchange returns
`{status, status_text, headers, body_base64, url}`. The host returns those bytes
to the opaque frame as a `Response`, never as app-origin markup. Limits are one
MiB request bodies and four MiB decoded response bodies. Origin approval, relay
consent, connector grants and operator policy are checked independently.
The host supplies `X-Jigsmith-Relay-Policy` for relay, connection metadata,
stand-ins, link validation and state synchronization. A stale policy returns
409. Ordinary state API clients can omit this header.

For a first-use relay prompt the host includes the policy on both the GET
and PUT to `/relay-grant`. It echoes the GET response’s
`X-Jigsmith-Prompt-Revision` on approval. The server checks the viewer,
source, setup and current access in the same transaction as the grant.
A stale prompt returns 409. A recipient’s relay choice stays independent
of the owner’s setup.

The detail page renews the preview after a source edit, including when the
relay is disabled. It sends its viewer-bound `X-Jigsmith-State-Channel` to
`GET /api/artifacts/:id/preview`. The server checks access again and returns
`{url, policy, source_revision, version_seq, theme, chrome_light, chrome_dark}`
with `Cache-Control: no-store`. The viewer applies the resolved toolbar theme
and browser colors once the new document confirms its version.
The owner’s response also includes `approvals` for downloads, clipboard,
links, camera, microphone and location from the same artifact revision.
The host updates those flags after removing the old frame and before
loading the replacement. An active declaration adds `setup_id` for the
owner. Only the signed URL goes into the sandbox. Changing
the private document path or replacing or retiring a declaration requires
a fresh visit. Jigsmith offers a new tab so the current one keeps its work.

Native connection creation requires `CONNECTORS_CUSTOM_ENABLED=true` in addition
to the connector and relay switches. This advanced option accepts a reviewed
`recipe`: `api-key`, `bearer` or `basic`. Generic recipes use an exact HTTPS `origin`;
API keys additionally choose a permitted `header`. Acquisition fields are
accepted only in the trusted app interface and never appear in list responses.
Basic additionally accepts `access_url`, a pasted HTTPS URL with embedded
credentials, instead of `origin`/`username`/`password`. It separates the origin,
credentials and base path before encryption; public metadata exposes only a
virtual root endpoint. An artifact fetching `/accounts` at that origin reaches
`/accounts` beneath the private base path. There is no setup-token claim flow.
Optional `daily_limit` and `cache_minutes` cap daily provider requests and reuse
responses across all artifacts and devices; zero means unlimited requests or
no response reuse, respectively. An optional `artifact_id` preserves the setup
context and must name a tool readable by the caller. It does not grant access.
Browser `cache: "reload"` and `cache: "no-cache"` bypass connector cache lookup
and refresh the entry; `cache: "no-store"` bypasses both lookup and storage.
Equivalent `Cache-Control` directives apply to direct requests. Responses with
`no-store` or `no-cache` are not retained. Reuse is best-effort within the
per-connection and instance storage limits documented in
[relay-connectors.md](relay-connectors.md).

For a native repair, `POST /api/connections/:connectionID/reconnect` accepts
replacement `secret`, `username`, `password` or `access_url` fields according to
the saved recipe. It requires custom setup to be enabled and returns `200` with
the same connection ID. Name, origin, header, Basic base path and limits cannot
change through repair. A Basic credential URL must match the saved origin and
base path. Successful repairs preserve grants, schedules and spent request
quota and invalidate response caches and stand-ins.

Only an account with `recovery_required: true` can be removed locally. After
warning the owner that the provider may still authorize access, send
`{"confirm_local_removal":true}` to
`POST /api/connections/:connectionID/remove-unavailable`. Jigsmith rechecks
the owner and saved settings, then removes the connection and its artifact
grants without contacting a provider. Saved artifact data remains. Success
returns 204. Missing confirmation returns 400, another owner's or missing
connection returns 404, and a verifiable account returns 409. Use the normal
`DELETE` route for verifiable accounts, including expired sign-ins.

GitHub OAuth begins with `{name, artifact_id?, connection_id?}`. A
`connection_id` selects an existing owned account to repair. One-shot state
binds the flow to the authenticated browser. A new sign-in redirects to
`/connections?artifact=...&connection=...&connected=github`. For a repair,
GitHub's callback redirects to a replacement review. Jigsmith exchanges the
code only after confirmation. A verified flow can return a
`connection_error` of `cancelled`, `failed` or `stale`. The server generates
the local return path and rechecks tool readability and connection ownership.

Both GitHub and managed OAuth repairs require an explicit decision in the
same browser. The review shows which linked artifacts and scheduled requests
would use the new sign-in. Send `{replacement, confirm}` to
`POST /api/connections/:connectionID/reconnect`, using the opaque `replace`
value from the review URL and no credential fields. With `confirm: true`,
success returns `200` and `{status: "connected", return_url}`. With
`confirm: false`, it returns `200` and `{status: "cancelled"}` and leaves the
saved account and grants unchanged. The short-lived decision is bound to the
browser, owner, account and sign-in attempt.

Connections and relay consent do not distinguish reads from writes (Exh-cxzb).
An HTTP method says nothing reliable about what a request does: a GET can change
data and a GraphQL query is a POST. The relay accepts GET, HEAD, POST, PUT, PATCH
and DELETE under one consent, and a connection attaches its credential to all of
them. The provider's permissions for the credential are the only limit on what
a request can read or change; to restrict a connection, create a narrower
credential at the provider. Connection metadata carries no `capabilities`
field, and `allow_writes` is not accepted.

A grant accepts `connection_id` for a connection owned by the current viewer.
The artifact owner may include `approve_origins`, an array of the exact sites
reviewed for this account. The grant and site decisions commit together.
Omitting the array leaves existing site decisions unchanged. To approve sites
later, send `linked_only: true` with the reviewed sites. This requires an active
link and never creates or replaces a grant. A removed account or link returns
404, a conflicting account returns 409, and an unrelated site returns 400.
None of these failures changes access.

V1 has no shared-account grants: `share_with_recipients=true` is rejected,
legacy shared flags are cleared by migration 051, and recipients connect their
own accounts. The current viewer must own the selected connection even on a
shared-data tool; shared saved results confer no credential authority.
Grants are additive: artifact origin approvals remain the network boundary,
with credentials attached only at matching API origins. Multiple connections and
approved standalone APIs/CDNs work together. Legacy `permitted_egress` and bundle
`data_origins` fields are accepted only as inert compatibility metadata. A schedule
accepts `{url, state_key, interval_hours}` and stores a successful text response in the
viewer's artifact state without executing artifact code. See
[relay-connectors.md](relay-connectors.md) for exact boundaries and operator
configuration, and [the runnable examples](../examples/connectors/README.md).
Scheduled refreshes require an enabled account both before fetching and before
saving; disabling an account preserves previous data and records the refusal on
the schedule. Re-enabling the account allows future scheduled attempts.

Removing access or revoking a credential stops future credential use while saved
responses and unrelated origin approvals remain. Returned data can be sent to
other origins the artifact is approved to contact; a grant does not promise that
response data stays at its source. Saved-data visibility follows the tool's
separate/shared data mode and its public link, independently of connection
grants. A public link exposes the owner's saved data in either mode; a named
recipient sees the owner's state only in shared mode. The separate human-only
`DELETE connection-data` action optionally clears the viewer's effective state and owner version-state
snapshots when applicable, plus obsolete provenance owned by that viewer, in one
transaction. It does not change origin approvals or active connection grants.
Recipients cannot clear a shared board; the owner must do that. Cleanup remains
available with acquisition disabled. Previously open pages may retain copies of
data they already read.

When starting sign-in, Connections can pass a `handoff` marker with the
artifact. A UUID returns to a draft in Modify. The fixed value `review`
returns to **Review access** for a built-in suggestion. Neither marker
provides a redirect URL or grants access. Only verified setup state can
return the marker from the provider, including on GitHub cancellation or
failure. The draft and conversation ID stay in the originating tab.

When signing in from a built-in suggestion, the UI also sends the opaque
`request_id`. The app checks the pending request and service before
showing sign-in and again before contacting a provider. A stale request
at sign-in returns 409 and leaves accounts and grants unchanged.

When starting sign-in for a service declared by an MCP agent, the owner
UI sends `artifact_id` and `review: {id, provider, revision}` for the
displayed setup. Jigsmith checks
that the request still belongs to this owner, artifact and service before
using it. Signing in alone does not link a new account to the artifact.

Managed OAuth begins with `{provider, artifact_id?, connection_id?}` and returns
`{session_id,url,expires_at}`. Open the provider URL, then submit
`{session_id,name}` to `vendor/complete`. The server verifies the browser binding,
provider, owner, target connection and flow tags. Polling returns one of these
successful responses.

- `202` with `{status: "pending"}` while sign-in is incomplete.
- `201` with `{status: "connected", connection, return_url}` after saving an account.
- `200` with `{status: "review_replacement", return_url}` when a repair needs a
  decision. Stop polling and follow the generated URL to the replacement
  review described above. The saved account remains unchanged.

Repair keeps the original engine, reviewed policy and API origins. That
engine must remain configured. When replacing a managed authorization, Jigsmith
saves the new credential and queues retirement of the previous authorization
in one transaction. If the provider fails to retire it, the repair stays in
effect and Jigsmith retries cleanup across restarts. If the owner cancels or
the save fails, Jigsmith cleans up the unused replacement instead.

Configured managed services appear by name in the trusted connection UI.
Advanced API setup uses `POST /api/artifacts/:id/agent-api-proposals` with
`{name, origin, auth, header?, reason}` and no secret fields. It requires custom
connections and relay support and is allowed to the artifact-scoped agent.
Strict validation returns an immutable proposal, deduplicated per destination.
`propose_api_connector` waits on a typed interaction referencing that proposal.
Only the owner may POST `approve` with the reviewed revision, exact
`trusted_origin`, the card's `review` token and private `secret`, or `deny` without credential fields, to
`/api/agent/sessions/:sessionID/interactions/:requestID`. Approval and encrypted
connection creation, the artifact grant and the origin approval commit together.
`secret` is omitted when a saved account is reused. A `409` means the saved account or network mode changed since the card was drawn; read it again. Only a safe decision returns
to the agent. See [agent-api-connectors.md](agent-api-connectors.md).


`GET /api/artifacts/:id/agent-connections` returns owner-scoped `connections`,
`providers` and `pending_requests`. The `linked` flag is specific to the current
artifact. Check it separately from account `status` and site permission.
An empty `provider` means the saved account cannot be addressed through
the current catalog. This can happen when the configured service changes
or a managed app takes over the same ID as a built-in service. The account
retains its original destinations and its actual `linked` state.
The agent tool `list_connections` exposes only the provider IDs of pending
requests. Use an enabled provider ID with `request_connection`. A generic
`vendor` destination is unavailable. The POST accepts `provider` and `reason`.
It returns 202 for a pending request or 200 with `status` set to
`already_linked` for an existing active named service. It cannot approve
access. Only the app user can dismiss a suggestion. For custom accounts,
Connections passes the optional `request_id` with the reviewed grant.
This resolves that suggestion only for the matching person, artifact and
provider. Linking an unrelated account with the same authentication method
leaves the suggestion pending.

The owner’s app sends `{"requests":["<request ID>"]}` to
`PUT /api/artifacts/:id/connection-requests/seen` after presenting one to
eight suggestions. The request is idempotent and returns 204. It only
affects whether those suggestions open automatically on the next visit.
Reading a page or listing suggestions leaves that state unchanged. Neither
the artifact agent nor a library agent can record delivery.

Treat request IDs as opaque. Each new request records which service the
provider ID referred to, including its sign-in method, engine, toolkit and
destinations. Changing a display name or reordering sites preserves a
request. Reassigning the provider ID to another service retires the old
request. Older suggestions with no recorded service identity also expire
when the app next reconciles the list. The agent can suggest the app again.
These changes do not alter saved accounts or grants.

Operator-reviewed provider settings select Nango (`inject`) or
Composio (`forward`). Safe connection metadata includes `engine`,
`delivery_mode` and `reconnect_recommended`; external vendor references remain
server-only. The begin/complete API keeps its browser-bound session contract.
Managed errors include `code` with `needs_reconnect`, `rate_limited`, `refused`
or `upstream_error`. A changed provider engine affects new connections; existing
ones continue on their pinned engine, including through reconnection. Moving an
account to a different engine requires a separate connection and new grants.

`GET /api/admin/connector-usage` is operator-only and returns `period_start`,
`period_end` and `usage`: the current UTC month's aggregate `management_calls`,
`inject_calls` and `forward_calls`, plus `stored_connections`, grouped by
`engine` and `provider`. Failed attempts count; cache hits do not. The response
is `no-store` and remains available when acquisition engines are disabled.

Local relay throttling returns HTTP `429` with `code: relay_rate_limited` and a
numeric `Retry-After` header. The trusted browser host retries GET/HEAD requests
within a one-minute retry budget, rechecking current policy on every attempt.
Other methods, provider HTTP responses, daily connection quotas and permission
errors are returned without automatic retries. Frame abort or navigation cancels a
pending retry.
