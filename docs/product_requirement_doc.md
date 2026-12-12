# Exhibit — Specification

A read-it-later library for self-contained web tools.

## 1. Objective

Provide the easiest way to **save, organize, find, share, and use** small,
self-standing HTML + JavaScript tools — the kind people generate with AI tools –
for a general audience.

The target artifact is a single-file tool that either:

- requires no persistence at all, or
- persists state through the browser's standard storage APIs (`localStorage`,
  `sessionStorage`, etc.).

Everything in this spec is in service of that objective. Anything that pulls the
product away from "it's just a file you can store forever and render anywhere" is
explicitly out of scope. This is like the user's home library. They have full control
over their artifacts.

## 2. Reference points

### Simon Willison's `tools.simonwillison.net`

The closest existing thing in spirit. It is a flat, statically-served collection of
self-contained HTML+JS tools, each its own page, with a colophon listing the build
transcript for every tool. It proves the core thesis: these tools are *files*, they
are durable, and they render identically years later because they carry their own
dependencies. Notable details that inform this spec:

- Tools are plain static pages — no backend, no per-tool server.
- Some tools persist state purely in `localStorage` (e.g. the event planner).
- He maintains tools that deal with exactly our security surface, including a
  CSP allowlist helper and an SVG sandbox for displaying untrusted markup safely.

What Simon's site *doesn't* do — and what this product adds — is the **library
layer**: collections, categories, full-text search, a rendered gallery,
and cross-device state for the tools themselves. His site
is a curated folder; this is the shelf, the index, and the sync.

### How the major providers handle it

- **Anthropic (Claude Artifacts):** dual-pane live rendering of HTML/CSS/JS/React in
  a sandboxed iframe, a version slider, and an injected async `window.storage` API
  that proxies persistence to a backend (per-artifact scope). Sharing exists and 
  share URLs are auth-gated.
- **OpenAI (ChatGPT Canvas):** side-panel document/code editor focused on inline
  editing and selection-scoped revisions, with a back-button version history. More
  editorial than rendering-oriented; weaker as a "build interactive thing" surface and
  no portable public artifact file.
- **Google (Gemini Canvas):** interactive previews plus deep Google Workspace / Docs
  integration. State and sharing are tied to the Google ecosystem.

The pattern across all three: the artifact lives *inside the assistant's walled
product*, its state lives on *that vendor's* backend, and getting the thing out as a
portable, re-runnable file ranges from awkward to impossible. This product's wedge is
that it treats the artifact as a portable file the user owns, decoupled from whoever
generated it.

## 3. Scope tiers

Three tiers exist. We build 1, add 2 if demand requires, and never build 3.

| Tier | What it is | Runs where | Portable as a file? | Decision |
|------|-----------|-----------|--------------------|----------|
| 1 | Static HTML/CSS/JS, optional `localStorage` | Visitor's browser | Yes | **Build now** |
| 2 | React/JSX via CDN imports (esm.sh, jsDelivr) | Visitor's browser | Yes | **Add on demand** |
| 3 | Backends, SSR, databases, server processes | A live server/sandbox | No | **Never** |

The line is drawn at "is it still just a file?" Tiers 1 and 2 are files: cheap to
store by the thousand, identical to render in five years. Tier 3 is a deployment — it
rots when a dependency or key expires, costs continuous compute, and breaks the
permanent-storage promise. Tier 3 artifacts are *apps* and belong on a deploy platform
(v0, Bolt, Replit, E2B-backed sandboxes), not in a library.

### Tier 2 specifics

React doesn't need a server; it needs a transform. Two options:

- **In-browser transpile** (Babel standalone, `type="text/babel"`): zero build infra,
  larger payload, slower first render. Matches how claude.ai renders React.
- **Build at ingest** (esbuild/Vite server-side, store the bundle): faster render, but
  adds a build pipeline so ingest is no longer a plain file copy.

External libraries come from CDNs via ESM imports (`import x from 'https://esm.sh/...'`),
not npm. The cost of tier 2 is that allowing CDN imports means the iframe must reach
the network — which is governed entirely by the security model in §6.

## 4. Architecture

### 4.1 Service-first, API as the single write path

Even though the product is local-first in feel, it is built as a hostable service from
day one to support later cross-device and multi-user use. The defining rule:

> **There is exactly one write path: the HTTP API.** Every ingest route — web upload,
> paste-in-browser — calls the API. Nothing writes the datastore directly.

This keeps every future feature (sync, sharing, multi-user) flowing through one
auditable mutation surface.

### 4.2 Components

```
┌─────────────┐     HTTP      ┌──────────────────────────┐
│  Web UI /   │ ────────────► │         Service          │
│  gallery    │               │  ┌────────────────────┐  │
│ (upload,    │               │  │  API (single write)│  │
│  paste)     │               │  └─────────┬──────────┘  │
└─────────────┘               │            │             │
┌─────────────┐               │  ┌─────────▼──────────┐  │
│  Chrome ext │ ────────────► │  │  Store interface   │  │
│  (future)   │               │  │  - metadata: SQLite│  │
└─────────────┘               │  │  - blobs: FS now,  │  │
                              │  │    S3-compatible   │  │
                              │  │    later           │  │
                              │  └────────────────────┘  │
                              │  ┌────────────────────┐  │
                              │  │ Render origin      │  │
                              │  │ (isolated host)    │  │
                              │  └────────────────────┘  │
                              └──────────────────────────┘
```

### 4.3 Storage abstraction

Define a backend-agnostic interface so the storage engine can evolve without touching
callers:

```
Store.put(artifact)        Store.get(id)
Store.search(query)        Store.list(collection)
Blob.put(id, bytes)        Blob.get(id)
```

- **Metadata / search / collections:** SQLite for v1. This is the deliberate on-ramp
  to later server-side durability and availability options (libSQL/Turso, rqlite,
  Litestream all build on SQLite without a data-layer rewrite). Note this is distinct
  from cross-device state, which is already solved by storing state on the server (§5).
- **Artifact bodies:** a blob interface with two implementations, chosen by
  configuration (av-52ll) — the local filesystem, or an S3-compatible bucket.
  Unset means filesystem, so the bucket is what a hosted or multi-machine
  deployment opts into and costs a single-machine one nothing.

### 4.4 Schema (v1)

Carry forward-looking columns now even while single-user, because retrofitting them
is painful:

```sql
artifacts(
  id, owner_id,            -- resolves to 1 for now, but every query filters on it
  title, source_blob_id,
  source_url,              -- set when ingested by URL; enables re-fetch (§8.1)
  tier,                    -- 1 | 2
  created_at, updated_at,
  downloads_approved,      -- first-use approval for the host-mediated download bridge
  camera_approved,         -- likewise for the camera; also builds the render
  microphone_approved,     --   document's Permissions-Policy (§6.3)
  geolocation_approved,    -- likewise for location, and the same header
  widget_blob_id,          -- the card's widget document; empty = default tile (§5.5)
  network_unrestricted,    -- owner switched site approval off: the render
                           --   CSP admits every network request (§6.2)
  share_state_mode         -- whose state a recipient writes: their own, or the
                           -- owner's shared board. One answer per ARTIFACT, not
                           -- per grant, which would admit one recipient on their
                           -- own rows while another writes the owner's.
)
-- one decision per (artifact, origin), cascading with the artifact (§6)
artifact_network_origins(
  artifact_id, origin,
  decision,                -- 'allow' drives the render CSP; 'block' never does
  source,                  -- provenance: user | legacy | runtime
  created_at, updated_at
)
-- the artifact's history (§8.5): one row per version, never rewritten. The head
-- is a version too; artifacts.source_blob_id / widget_blob_id mirror it. Blobs
-- are never overwritten, so an older version's bytes are exactly what they were.
-- state_json is the saved data the version LEFT BEHIND, snapshotted in the same
-- transaction that created the next version (NULL only for the head).
artifact_versions(
  artifact_id, seq,
  origin,                  -- initial | edit | agent | refetch | restore
  message, session_id,     -- what produced it: a prompt, a URL, the agent chat
  body_blob_id, widget_blob_id,
  state_json, created_at
)
-- what each stored blob weighs, and who references it (av-fw1b). The length
-- is a fact about the bytes, so it carries no owner; ownership comes from the
-- rows that name the blob, and a shared one is charged in full to each owner
-- referencing it. An owner's total is the join, derived on read — there is no
-- counter to drift.
blob_sizes(blob_id, bytes, updated_at)
collections(id, owner_id, name)
artifact_collections(artifact_id, collection_id)
tags(id, owner_id, name, color)  -- name unique per owner
artifact_tags(artifact_id, tag_id)
-- the storage shim, §5. user_id is the *viewer*, deliberately not owner_id: on
-- a shared artifact they are different people, and state belongs to whoever
-- wrote it. One user across any number of devices is still one set of rows —
-- that is §5.3's whole promise, and nothing here is keyed by device.
artifact_state(artifact_id, user_id, key, value, updated_at)
-- Links are capability URLs; grants name accounts (Exh-grj9, §7).
-- Links keep their ids through migration 039, preserving /s/:id URLs.
share_links(id, artifact_id UNIQUE)
-- Composite primary key, WITHOUT ROWID; recipient-leading covering index
-- share_grants_by_recipient supports lookup by account.
share_grants(artifact_id, recipient_id, created_at, PRIMARY KEY (artifact_id, recipient_id))
-- Both cascade with the artifact; grants also cascade with the recipient.
-- Card sharing indicators are computed by COUNT / EXISTS, not stored rollups.
-- Connected agents act across one owner's own library (§8.7, Exh-l2xj).
-- Only the digest is stored; a token is shown once and lives until revoked.
-- No users FK: a no-login owner need not have a users row. Account deletion
-- removes these grants explicitly.
agent_grants(id, token_hash UNIQUE, owner_id, label, client, created_at, last_used_at)
```

### 4.5 Identity & auth

- **Default:** a single static token checked by middleware on every API call.
  `owner_id` is `1`, and an instance configured this way is single-user. The owner is
  a *real predicate*, not a dormant column: every store query that names an artifact
  filters on it, and one owner's id reads back to another exactly as a nonexistent id
  does (404, never 403 — a permission error would confirm the row exists). The render
  and share paths are the two deliberate, explicitly named exceptions; see
  `architecture.md` §3.3.
- **Optional login, three ways in:** an operator authenticates at their own reverse
  proxy (Authelia, Tailscale, basic auth) — Exhibit configures nothing for that —
  or sets a local username and password, or points `OIDC_ISSUER` at an identity
  provider. The latter two are *login paths* onto one session layer: each ends by
  creating the same opaque, server-side-revocable session cookie, and the same
  middleware seam resolves it to `owner_id`, so the API contract is unchanged
  whichever was used. The provider's vendor surface is a two-method interface
  (`architecture.md` §3.8) and no vendor SDK is a dependency.
- **The local credential is deliberately minimal:** one username and password set
  at deploy as a bcrypt hash. No registration, no reset flow, no SMTP, no MFA —
  those are what make owning passwords expensive, and a credential set once by the
  operator pays none of them. It exists because the alternative for one person with
  one library on a public network was to stand up an identity server.

## 5. Cross-device artifact state (the storage shim)

The hard problem isn't storing the artifact file — that's trivial and static. It's the
artifact's *own runtime state*: a todo list, saved config, typed notes. By default
that goes to `localStorage`, which is per-device and per-origin, so state set on iPhone
is invisible on Mac.

### 5.1 Principle: observe, don't predict

We do **not** analyze artifacts ahead of time to decide whether they use storage. No
static scan for this purpose, no LLM/agent inspection. Both are unreliable guesses at
something the runtime reports with certainty. Instead:

> Install a storage shim **unconditionally** before the artifact's scripts run. If the
> artifact uses storage, the shim captures it. If it doesn't, the shim sits idle at
> zero cost. There is no branch to decide.

### 5.2 What the storage shim intercepts

Before any artifact script executes, the iframe is initialized with **storage
adapters** — replacements for the standard storage surfaces that keep the
artifact-facing API identical and swap the backing to our server:

- `localStorage` (synchronous) — **shipped in v1**, backed by the server and
  therefore cross-device
- `sessionStorage` (synchronous) — **shipped in v1**, replaced by a *separate,
  purely in-memory* namespace and never persisted (below)
- `IndexedDB` (async/structured) — **deferred** (build-order step 2 remaining)
- `window.storage`-style async API (for artifacts written to the Claude contract) —
  **deferred** (build-order step 2 remaining)

The artifact uses whichever it was written for; we don't need to know which.

The two Web Storage namespaces are **separate objects over separate caches** —
a key written to one is not readable from the other, as the standard requires.
Only `localStorage` reaches the server. `sessionStorage` is frame-local, lives
in memory, and produces no stored state at all.

That is not a lossy approximation of `sessionStorage`; it is exactly its native
behavior in this frame. Storage is keyed by origin, and a sandboxed browsing
context is assigned a **fresh opaque origin on every navigation**, so native
`sessionStorage` would also start empty after each (re)load and would be shared
with no other frame. Nor can the native one simply be left in place: an opaque
origin gets no storage key at all, so the getter throws a `SecurityError` on
property *access* — an artifact that reads storage at the top of its script
would die before it runs. Something must be installed; in-memory is what
matches the semantics.

The replacement is therefore **framed-only**. Opened top-level at
`RENDER_ORIGIN/a/:id` (a direct visit or a share) the document has a real,
stable origin where native `sessionStorage` works correctly, is tab-scoped, and
survives a reload — so it is left alone there.

State written before the two namespaces were split is **not migrated**. Nothing
recorded which surface a given row came from, so no rule can sort them after the
fact; every existing row therefore stays `localStorage` state, and any of it that
was really ephemeral is the user's to delete.

IndexedDB is a storage adapter by goal but **not** "the localStorage shim again."
The localStorage shim's defining trick is inlining all state synchronously at render
— necessary because `localStorage` is synchronous and read at startup before any
`await`, so an async fetch would lose the race (§5.3). IndexedDB is already
asynchronous and can hold large structured stores, so inlining neither applies nor
scales; it needs its own adapter design (likely lazy/bridged, not inlined).

### 5.3 Bridging sync APIs to a remote store

Two facts shape the solution: `localStorage` is **synchronous** and artifacts read it at
**startup** (before any `await`), while the network is async; and the artifact runs in a
**sandboxed, opaque-origin iframe** that cannot call the app API directly (its origin is
`null`, so every network call is cross-origin and CORS-blocked). Resolve each direction
separately:

1. **Reads — inline at render.** The render surface serializes this artifact's current
   state into the storage shim's in-memory cache **at request time**, embedded in the served
   document. So `getItem` is correct on the very first *synchronous* read, with no
   load-time fetch. (An async fetch-on-load instead races the artifact's own startup
   reads and loses — the artifact reads an empty cache before hydration lands.)
2. **Writes — bridge through the host frame.** `setItem` updates the cache synchronously,
   then posts the change to the **host frame** (the app-origin page embedding the iframe)
   via `postMessage`, pinned to the app origin. The host — same origin as the API and
   already authenticated — performs the write-through `PUT /api/artifacts/:id/state`. The
   sandbox never touches the network, so there is no CORS surface and the state endpoint
   stays authenticated (the single write path, §4.1, is preserved: the host calls the API).
3. **Resync — the same bridge, backwards.** An inlined cache is a snapshot, and a page
   left open goes stale. So the host refetches the state on the app origin with its own
   credential and posts the map *into* the frame; the shim diffs it against the live
   cache, applies adds, changes and deletes in place, and dispatches one `storage` event
   per changed key. That is the platform's own "another tab wrote this" contract, so an
   artifact written against the standard updates itself with no new API and no
   cooperation from its author. The host groups nearby notices about the rows
   this viewer reads into a single refresh (Exh-1axc, Exh-i6jd). Changes can
   come from the built-in agent, another device or another person on a shared
   board. The host also checks when the tab becomes visible, since a hidden
   tab holds no connection. A shared-state artifact
   (§7) falls back to asking every few seconds while that notice is unavailable.
   Artifacts the agent writes are told to redraw on `storage`, using only standard
   APIs, so the exported file behaves the same between two of its own tabs. An artifact that
   ignores `storage` cannot be re-rendered by the shim, so it is offered a reload in the
   app's own chrome; never in the artifact's DOM, which the artifact could forge, and
   never silently, because a reload discards `sessionStorage` and everything the
   artifact holds in a variable, including a half-typed input.
4. Conflict policy: last-write-wins (adequate for this use case).

Result: iPhone writes land on the server; Mac reads them back — the second device's render
inlines the same state. Cross-device state with no skill, no special artifact format, and
no cooperation from the artifact's author.

**The ceiling, stated so no surface exceeds it.** Merge is *not* solved and cannot be at
this layer: a list kept as one JSON blob under one key loses an item whenever two people
add at once, however fast the channel — CRDTs are the real answer and are far outside this
product. What resync buys is that the window shrinks from "until somebody reloads" to
about a second while the change stream is connected. Without it, a shared board polls
every five seconds and a private artifact catches up when the stream reconnects, retrying
at most 30 seconds apart, or when the tab is shown again. Either is enough for two people taking coarse turns. Nothing in the UI may imply
collaborative editing.

### 5.4 Boundary

The storage shim only captures state crossing standard storage APIs. An artifact that persists
by `fetch`-ing its *own external* backend (Firebase, a private API) manages its state
elsewhere by definition — that's outside tiers 1/2 and we don't attempt to capture it.
Those network calls are instead governed by §6.

### 5.5 Widgets: state made glanceable

Server-side state has a second payoff beyond cross-device sync: the library can
*show* it. Every artifact may carry a **widget** — a second self-contained HTML
document that renders inside its gallery card, reading the same keys the tool
writes. A run tracker's card shows the last thirty days' distance; a training
plan's shows the next scheduled run. This is the library layer §2 promised, made
legible: a shelf of live tools rather than a list of filenames.

The rules follow from what a tile is:

- **A view, never an editor.** State writes stop at the widget's own in-memory
  cache; the tile cannot change the library it sits in.
- **Not interactive.** Clicks pass through to the card and open the artifact.
- **No authority of its own.** Same sandbox, same per-artifact CSP allowlist, no
  download or clipboard bridge — strictly a subset of the artifact's.
- **Optional, and free to skip.** No widget renders a default tile; a stateless
  tool can instead ship a *static* widget, which is simply a widget with no
  script. There is no separate mechanism for either case.

Because the widget is another self-contained file under the artifact's own
envelope, it costs the "it's just a file" thesis nothing. Full design:
`docs/widgets.md`.

## 6. Security model

For tiers 1 and 2 the artifact runs **in the visitor's browser, not on the server** —
the service only stores and serves a file. So the model protects the visitor and, above
all, **controls and surfaces what the artifact may reach over the network.**

### 6.1 Isolation

- Serve artifacts from a **separate origin** (e.g. `artifacts.example.com`, ideally a
  per-artifact subdomain), never the app's own origin.
- Render in a sandboxed iframe. **Omit `allow-same-origin`** so artifact code cannot
  read the app's cookies, real-origin storage, or make authenticated same-origin
  requests. Add back only the minimum capabilities a tier needs.

### 6.2 Network control: scan, approve, allowlist, prompt

We do **not** report CSP violations to a server — no `report-uri`/`report-to`
endpoint, no aggregation pipeline, nothing retained. (The frame does listen for
its own `securitypolicyviolation` events, which is what step 4 below is built
on; that never leaves the browser except as the one decision the user makes.)
Instead, a simpler explicit-consent flow, with a per-artifact allowlist as the
source of truth:

1. **Scan at ingest.** On `push`, statically parse the artifact for outbound
   references — `fetch(`/`XMLHttpRequest`, ESM/`import` URLs, `<script src>`,
   `<img src>`, `<link href>`, form actions — and extract the distinct origins.
2. **Show the footprint.** Present the user the list of origins the artifact will try
   to contact (fetch/post/import). Nothing is rendered with network access until they
   decide.
3. **Approve → allowlist.** Approved origins are written to the artifact's
   `artifact_network_origins` rows as `decision='allow'`. The render-time CSP `connect-src` / `script-src` /
   `worker-src` / `style-src` / `img-src` / `font-src` / `media-src` are generated from this list;
   everything else is blocked by the browser. Default for a no-network tool is effectively
   `connect-src 'none'`. Inlined or locally constructed, no-egress sources are exempt from
   allowlist approval: `style-src 'unsafe-inline'` always permits inline `<style>`/`style=""`,
   `img-src`/`font-src` always permit `data:` URIs, `media-src` always permits `blob:`, and
   `script-src`/`worker-src` always permit `blob:`/`data:` (an inlined image, an `@font-face`
   font, a locally picked file, or a Worker the artifact builds at runtime is not a network
   request). Sorting each new CSP source into one of those two buckets — network-reaching
   (allowlist-gated) or local/no-egress (unconditional) — is the standing rule.
4. **Runtime escape → blocked, then prompted.** If a rendered artifact attempts an
   origin **not** on its allowlist, the attempt is blocked by the browser's CSP. The
   render preamble reports the blocked origin to the host frame, which prompts in the
   app's own chrome — never inside the artifact's DOM, which the artifact could forge:
   **Allow** approves the origin and transparently reloads the artifact so the request
   retries under the new CSP; **Block once** dismisses; **Don't ask again** stores a
   `decision='block'` row, which suppresses future prompts for that origin and
   **never** affects the CSP. Each origin is prompted at most once per load, and only
   where approving it would actually help: not for a directive the allowlist does not
   build, and not for an origin the policy already permits — a request to an allowed
   host that redirects elsewhere is blocked at the second hop, and the browser hides
   the destination, so the prompt would offer a grant that is already given. That
   case is explained rather than asked about. The top-level and share views have no
   trusted chrome to host a prompt, so violations there stay silently blocked.
5. **Per-artifact settings.** Decisions are visible and editable in each artifact's
   settings — the user can review, add, or revoke approved origins at any time, and
   blocked origins are listed separately so an earlier "don't ask again" stays visible
   and can be overridden (Allow) or dropped entirely (Forget) rather than reading as
   merely undecided.

6. **Switching approval off.** For a tool they trust, the owner may set the
   artifact's network access to **Any site** under Edit → Permissions. It asks
   first, in the app's own chrome, saying what it means: the tool can send and
   load data from any site, saved data included. While it is on, the render
   CSP admits every network request and nothing is prompted; the allowlist is
   kept and comes back when approval is turned on again. Only the owner can
   make this choice, in Exhibit itself — never an agent. The edit page hides the
   site lists while it is on, since they change nothing. The gallery card and
   posture receipt show a world-map globe with no count, and the popover says
   "any site" (Exh-rxbp).

The static scan is **transparency, not a wall** (it's evadable). The enforced boundary
is the browser-level CSP generated from the allowlist; the scan just front-loads the
"approve these domains" decision so the common case needs no runtime interruption.

### 6.3 Local capabilities: approve per capability, at first use

Network egress is the allowlist's business (§6.2). The capabilities the sandbox
*denies outright* — downloads, clipboard, opening external links, the camera
and microphone, and location — are a second, smaller decision, made the first time an artifact
reaches for one: the host frame prompts, naming the artifact and what it asked
for, and the answer is stored per artifact and revocable from its security
settings. Denial never breaks the artifact; it sees the same failure a blocked
call has always produced.

Capture devices differ in two ways worth stating. First, no browser can give a
camera or microphone to the embedded preview at all — the sandbox that isolates
artifacts leaves the frame without the stable origin a device permission is
granted to — so an approved artifact uses its camera in its own tab, and the
prompt says so rather than appearing to enable something it can't. Second, the
approval is enforced *there*: a browser permission belongs to an origin and every
artifact in a library shares one render origin, so allowing the camera once would
otherwise allow it for every artifact forever, with no per-artifact decision
anywhere. An artifact that was never approved reaches no device, in the preview
or opened directly. That is the promise §6.2 makes about the network, applied to
hardware — nothing is reachable until the user says so, about *this* tool.

Location follows the same two rules for a slightly different reason. One
browser could pass a location into the preview, but only on the library's own
permission, which would make Exhibit itself the thing holding where you are on
behalf of a tool you may have pasted in a minute ago. So an approved artifact
reads your location in its own tab too, and an unapproved one reads it nowhere.

**AI** (Exh-zue3) is a capability of the same kind with one difference: it
spends money. An artifact may call an AI model through `window.exhibit.ai`
without any key of its own, and the person *viewing* it pays. So it takes two
consents rather than one. The owner allows the tool to use AI at all — the
prompt names the tool, says that what it sends can include saved data and
images, which leave the device, and says who pays — and that is also their
consent to spend their own allowance.
Each person the tool is shared with agrees, once, to spend *theirs*; nobody's
use is ever charged to the owner. A recipient of a tool its owner never
allowed is told so and offered nothing. Public links, anonymous visitors,
widgets, directly opened tabs and exports never use AI. See `inference.md`.

### 6.4 Residual risk

This controls what an artifact *reaches out to*. It does not stop a malicious artifact
from, e.g., rendering a convincing fake login form. The isolated-origin + no-
`allow-same-origin` setup contains the blast radius (it can't steal the real session).
If artifact sharing ever goes public/untrusted, inherit standard user-generated-content
hygiene. For single-user or trusted-circle use, not yet a concern — but the line is
known.

## 7. Sharing

Sharing is a first-class resource, not an export-to-file action.

- `share_links(id, artifact_id)` holds each artifact's single anonymous link;
  `share_grants(artifact_id, recipient_id, created_at)` holds one grant per account, with no
  grant id (Exh-grj9). The panel lists the link first, then grants by millisecond
  creation time, with recipient id breaking ties. Legacy grants retain their
  old rowid order through synthetic timestamps; duplicates retain grant order.
  A recipient opens the ordinary artifact URL after signing in.
- `GET /s/:shareId` serves only a `share_links` id, with no auth, from the isolated
  render origin under the artifact's CSP. Holding the link authorizes access;
  grants require the named account. Migration 039 preserves existing link ids.
- **The share ID is the public credential, never the artifact ID** (mct-r8if).
  The artifact ID is printed in every page an artifact serves, cannot be
  changed, and therefore cannot be revoked; `/artifacts/:id` opens only for the
  owner and grantees whatever Public view says. When the instance has a login,
  the link handed out is `APP_ORIGIN/s/:shareId`: it sends someone signed in
  with access to their own artifact page, asks someone whose sign-in has lapsed
  whether to sign in first, and sends everyone else to the public view. Without
  a login there are no grants to route and the app origin may sit behind the
  operator's proxy, so the link is the render-origin view itself.
- **A grantee gets the ordinary artifact page, in a read-only mode** (av-awr4).
  Same URL, same template: what a grant buys is running the tool, not a second
  surface. The page withholds everything a grant does not carry — the source,
  the edit and agent routes, the export, refetch, tag and collection controls —
  and, less obviously and more importantly, raises none of the host-frame
  prompts that write per-artifact authority. Only an owner changes an
  artifact's allowlist or spends a capability approval, so a recipient offered
  one would click Allow and watch nothing happen. The refusals are explained
  instead: a blocked origin is named in the page's own chrome, with no button,
  because the only way to change it is to ask the owner. A shared artifact is
  frozen at whatever its owner approved, and the failure worth designing
  against is that being true *silently*.
- **A grantee writes the artifact's state, and `artifacts.share_state_mode`
  says whose rows that is** (av-v991). `own`, the default, gives each viewer
  their own — §5's per-viewer isolation, so somebody invited to use your tool
  gets their own saved config. `shared` puts every viewer on the owner's rows:
  one board, which is what a two-player artifact means, and what makes the
  owner's own card show the position the other player left. One answer per
  artifact rather than per grant, because "whose board am I on" has to be
  answerable on the page, and one resolution point in the code, so the render
  and the write can never disagree about it.

  This is the one thing a grant widens beyond reading, and it is deliberate: a
  tool whose saved data evaporates on every reload is not one a recipient can
  use. It widens nothing else — the body, the title, the allowlist and the
  capability approvals stay refused exactly as they are for a stranger.
- **The owner's surface is a panel on the artifact's own page** (av-6xjd), with
  three independent halves: the people currently granted, the public link, and
  whose data everybody writes. Granting is a **bulk** action — one field taking
  several names, one submit — because "gave friends access, dropped the link in
  the group chat" is one gesture; each name is reported back individually, so a
  typo neither refuses the others nor passes unmentioned. The field confirms
  existence on purpose: answering "added" for a name nobody holds leaves the
  owner believing their friend has access when the friend has none, which is
  worse than leaking one bit per guessed name. The panel shows **one link** to
  copy or hand to the device's share sheet: the artifact URL while Public view
  is off, the public link while it is on. Public view is a **toggle** rather
  than a create button — an artifact has exactly one public link — plus a
  "replace link" that rotates it in one step and says outright that the old URL
  and its embeds stop working, because a leaked link wants rotating and
  toggling off-then-on leaves the user unsure it worked. Revoking a person
  while Public view is on says that they can still open the public link.
- **Enumeration is not optional.** You cannot audit what you cannot list, and a
  grant carrying live state makes that worse rather than better. Every gallery
  card shows **one glyph naming the strongest thing true** — a shared data
  board, a public link, or named people — and a private artifact shows *none*,
  because the absence is the signal and forty badges on forty cards is a marker
  people learn to ignore. It is ambient rather than hover-only: the failure to
  design against is the share made months ago that nobody has thought about
  since, and a marker you have to go looking for does not help somebody who has
  forgotten. The glyph sits beside the card's sandbox-posture glyphs and opens
  the same popover, whose Sharing section says in words everything that is
  true (av-uvc6).
- **A share lives until it is deleted.** There is no expiring link: revocation is
  deleting the row, and that is the only lifetime the product promises. An expiry
  column existed unused from the first migration and was removed (av-8ipt) rather
  than left as a dial nothing turns; if forgotten shares become a real problem, the
  answer is to make what is shared visible in the library, not to add a timer.
- A one-file self-contained `.html` export is **shipped** (av-vnkt) — the portable
  fallback for email/Slack/offline that needs no service at all. It is also what
  keeps §1's promise intact now that large payloads are stored outside the
  artifact body: inside the service those are URLs, and this is the boundary
  where they become bytes again.

Because the artifact is already a portable file, sharing is nearly free; this is much
of what justifies hosting the service.

## 8. User flows

### 8.1 Capture (file from a CLI session)

The artifact is already a file on disk after a Claude Code / Gemini CLI session. No
skill or special output format is needed — the file *is* the artifact. It enters the
library through the web UI: drag/drop or paste the HTML, or paste a **URL** — the
service fetches the page once and stores it as an owned file (the URL is recorded as
`source_url`, and the user can later re-fetch it on demand as a snapshot update,
recorded as a new version — the page it replaces is kept and one restore away, §8.5.
An error status, an empty response, or one that is not HTML leaves the artifact
as it was). A URL
ingest can also **vendor** the page's assets into the stored file — images, styles,
scripts, fonts, and the binary payloads it fetches from JavaScript at runtime — so the
artifact stays "just a file" after the source site rots. On ingest the service scans the
file, surfaces its network footprint for approval (§6.2), stores it, and returns the
rendered/share URL.

### 8.2 Rediscover

Open the web gallery, search "bar chart" (matches indexed title, the visible text of the source, or tags),
click the card, the tool renders live in its sandboxed iframe with its state
inlined from the service. No regeneration, no digging through chat logs. Cards
that carry a widget (§5.5) are often answer enough on their own — the number you
opened the library for is already on the shelf.

### 8.3 Use across devices

Set state on iPhone → the storage shim posts to the host, which writes through to
the service → open the same artifact on Mac → the render inlines the state back
into the storage shim. Transparent to the artifact.

### 8.4 Share

Open the artifact, open its share panel, and take one of two routes. Type the
names of people with accounts here and submit once — they open the same
`/artifacts/:id` you do, because a grant is not a link. Or switch Public view
on and hand out the link the panel now shows, openable by anyone in any browser
with no account and no dependency on the originating assistant; the people you
added who open it while signed in still land on their own artifact page. Either way the artifact
grows a sharing glyph on its gallery card, so a month later the library itself is the
answer to "what have I shared". Export to a single self-contained `.html` is
the third route, and needs no service at all.

### 8.5 Return to an earlier version

An artifact keeps its history. Every change to its source or widget — a manual
save, an agent edit, a refetch, a restore — is a version, and the edit page lists
them with what produced each one. Each version also remembers the data the tool had
saved by the time the next version replaced it, so **restoring puts back a pair that
belongs together**: the code as it was and the data as that code left it, not old
code over data shaped for newer code.

Restoring asks first, because it changes both at once, and says what it keeps:
what you restore over becomes a version of its own, so the restore can be undone.

You can look before you decide. Any earlier version can be **viewed** — running, with
the data it left behind, which is exactly what restoring it would put back — without
changing anything. A view is a preview: you can click around in it and the tool works,
but nothing you do there is saved, and it never touches the artifact's real data, so
looking is always safe and "this is what I will get" is something you have seen rather
than been told.
The moment the tool tries to save something in a preview, you are told: a warning, in
the same style as the one for a request the sandbox cannot complete, says that changes
are not saved while you preview that version, and that they will be once it is the
active one — restore it, or roll back to it. What you did in the preview is discarded,
never carried into the version when you restore it, so a restore still puts back
exactly what the version left.
Nothing in the history is ever discarded, and the artifact's network allowlist and
capability approvals are not part of it — returning to an old version never widens
what the artifact may reach.

### 8.6 Pick a conversation back up

The conversations you had with the agent about an artifact are kept with it, each
tied to the version of the artifact it was last working against (§8.5). They are part
of the artifact, not a separate window you go to: **History**, in the conversation on
the artifact's own page, lists them and shows any one as it went. There is no
separate agent page to open, and opening an artifact never starts a conversation.

**The default is a new conversation.** The conversation opens as one, on an artifact
with any number of conversations kept: nothing is picked back up on its own, and
neither is anything resumed by looking — reading a conversation in History starts
nothing, and a link to one is a link to read it. An earlier conversation is continued
only by choosing it there and saying so.

Continuing one is a decision about the artifact, so it is put to you as one — and you
can look at the version it would return to first (§8.5), in the live preview beside the
conversation, before choosing. If the artifact has moved on since, you choose: **restore that version and continue** —
the artifact's code and saved data return as that version left them, recorded as a
new version so nothing is lost — or **continue with the current version**, which leaves
the artifact alone. Restoring is what the conversation was about, so it is the primary
choice; leaving the artifact as it is is the way out of it, and never the primary one.
Either way the agent is told the artifact may have changed and reads it again before it
changes anything.

A conversation about a running change can also be watched rather than joined, from
Activity: the page follows the turn and shows when Exhibit needs an answer, without
taking the run over.

### 8.7 Use your own agent

Connect the agent you already use to Exhibit through MCP, when the operator has
enabled it (Exh-17a5). **Settings → Connected agents** shows the MCP address and
Claude Code command up front. Copy the address or command, sign in and approve
access to your library. For clients without browser sign-in, that panel offers
fallback token issuance; copy the token once. Ask for “my water tracker”:
the agent searches your library, finds the tool, and changes it through the same
API as the built-in agent. Every source or widget change is a version you can
restore.

The connection covers **your own library**, not artifacts shared with you. It
can read saved data to understand a tool, but cannot write or erase it: a saved
note has no independently restorable version of its own. Sharing and deletion
remain yours. Treat the connected agent like a device you leave signed in;
Settings lists every connection and its last use, and revoking one stops its
next request. Securing that agent and where it keeps the token is your job.
Connection steps: `agent.md`.

## 9. Explicit non-goals

- **No tier-3 backends / no PaaS.** No running servers, SSR, or databases per artifact.
- **No live-linked imports.** URL-paste ingest exists (§8.1) but is a one-time
  vendoring fetch — after ingest the file is owned and served locally, never hot-linked
  or auto-synced.
- **No pre-render analysis step / no agent inspection** to detect storage usage — the
  runtime storage shim observes instead.
- **No CSP violation-report pipeline** — replaced by scan + explicit per-artifact
  allowlist with runtime permission prompts. The prompt reads
  `securitypolicyviolation` in the frame and asks the user; nothing is reported
  to a server endpoint, aggregated, or retained beyond the one decision row.
- **No interactive widgets.** A card's widget (§5.5) reports; it never acts. Making
  tiles clickable would put a second, unaudited control surface in the library and
  would need per-tile capability grants the artifact's own approvals never covered.

## 10. Build order

1. **Static core (tier 1):** service + single-write API, SQLite + blob store behind the
   Store interface, sandboxed iframe renderer on an isolated origin, ingest scan +
   allowlist + CSP generation, web gallery with search/tags/collections (upload + paste
   ingest).
2. **Storage shim:** `localStorage` interception — installed unconditionally, never
   gated on analyzing the artifact — with render-time state inlining for reads and a
   `postMessage`-to-host bridge for writes (host performs the authenticated
   `PUT /api/artifacts/:id/state`), plus a separate in-memory `sessionStorage`
   namespace in the framed case; extend to IndexedDB and `window.storage`. Unlocks
   cross-device use.
3. **Sharing:** `share_links` and `share_grants`, public `/s/:id`, self-contained `.html` export.
4. **Tier 2 (only if demand):** in-browser Babel transpile first; CDN allowlist for
   `script-src`; ingest-time bundling only if render performance demands it.
5. **Multi-user (only if demand):** activate real identity behind the existing auth
   seam and `owner_id`. (Note: cross-*device* use needs nothing here — it is already
   handled in step 2 because all state lives on the server. SQLite replication is a
   separate, optional server-durability/availability concern; see §4.3.)

The static core and the eventual multi-user service share ~90% of the code; the only
real additions later are the auth middleware, a storage backend swap, and shares —
each made cheap by decisions taken in step 1.

## Experimental external APIs and connections

Opt-in relay access lets an artifact call approved HTTPS APIs with ordinary
browser `fetch`, including providers without CORS support. Reviewed connectors
keep account credentials outside artifacts, agents, state and exports; a person
configures and grants each connection in Exhibit. Relay access is one consent
per artifact; Exhibit does not classify requests as reads or writes, because an
HTTP method cannot say what a request does — the provider's permissions for the
credential decide that. Grants identify the API origins that may receive credentials;
connections belong only to the current viewer. Recipients connect their own
accounts; sharing a tool never lets them act through the owner's account.
Connector grants are additive: the artifact's origin approvals remain its network
boundary, so multiple connectors and approved standalone APIs/CDNs work together.
A connector does not restrict unrelated traffic or guarantee where response data
goes after artifact code receives it. Revoking or disabling a connection preserves
other network approvals and saved state; optional data cleanup is never required
to approve another origin. Saved results are separate from account access:
shared-data mode, public links and saved-data exports can include connected
results. Their interfaces explain this before sharing or downloading. A shared
result never gives a recipient permission to use the original account.

Artifacts continue executing only in browsers. Declarative scheduled fetches
can update saved data for widgets without executing an artifact backend. A
portable ZIP contains the app, saved state and a local relay, with credentials
re-entered locally. A plain HTML export identifies origins that need a relay.
All phases are experimental and off by default; the implemented behavior and
examples are specified in [relay-connectors.md](relay-connectors.md).

Custom API key, Bearer and Basic connections are an advanced experimental
option, enabled separately with `CONNECTORS_CUSTOM_ENABLED`, and include
user-set daily request limits and response reuse. Ordinary setup should present
named accounts without requiring API or authentication knowledge. A broad
service catalog and future third-party provider integration are outside this epic.
Basic accepts a pasted HTTPS credential URL in the trusted connect UI. Credentials are sent only to the matching API origin;
other approved requests continue without that credential.
