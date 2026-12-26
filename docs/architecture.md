# Jigsmith architecture

## 1. Architectural principles

An artifact is a portable file. Its code runs in the visitor's browser.
Jigsmith stores untrusted bytes and adds policy and state when serving them.
Keep app markup out of the artifact's document. HTML export folds stored
assets back into the file.

## 2. System context

One Go server exposes two origins. `APP_ORIGIN` serves the gallery, sessions
and HTTP API. `RENDER_ORIGIN` serves executable documents and immutable assets
without an app session. Preserve this split even on [one listener](deployment.md#51-one-port-two-hostnames).

## 3. Components and responsibilities

### 3.1 API surface

Gallery and agent mutations go through [the HTTP API](api.md#artifacts).
Register routes in `internal/api/api.go`. The root limits request bodies.
API middleware resolves the principal and checks agent scope before handlers
validate the request. Asset removal is an explicit owner action. A missing
reference in source cannot prove an asset is unused.

### 3.2 Render surface

`internal/render` uses read-only `RenderStore`. For app renders, verify a
[short-lived signed token](security.md#13-the-render-origin-is-sessionless-signed-render-tokens)
bound to the artifact and owner. Preserve the viewer's identity for grants.
Version previews require a version-specific owner token. Documents carry
`no-store` because policy and data can change between loads.

Before artifact scripts run, the renderer injects storage (§6), capability
bridges and an asset manifest. An asset ID authorizes immutable bytes under
one artifact. Restrict CSP to that artifact's asset path. Never redirect
asset requests or allowlist the entire render origin.

### 3.3 Store interface

`internal/store` owns SQLite metadata and state. Filter by owner **in SQL**,
including child rows. Return the same 404 for missing and foreign resources
to avoid revealing existence. Use separate viewer queries for grants (§7).
Keep `Unscoped` reads inside the renderer, where the token, share link or
asset ID supplies authority.

The store has two connection pools. `db` is one connection for every write, and
for any read that decides a write inside the store. `reads` is a small
query-only pool for the reads people wait on, so a slow listing does not hold
up a session check, render or save. A read there sees every commit that
finished before it started. Put a new read on `reads` when a page, render or
poll waits on it; other reads may stay on `db`. Retaining connection data
policies is the one exception: `GetStateAsViewer` and
`RetainSharedConnectionDataPolicies` ask `reads` whether there is anything to
retain, then decide again inside a transaction on `db`.

Two separate reads can see different commits. When one read decides who may
see another's rows, run both in one transaction on `reads`, as
`GetRenderState` does.
Otherwise an owner can go private and save in between, and a recipient gets
the private value.

FTS5 indexes title, visible source text and tags. Update the search text
with each source change. Store one decision per artifact and normalized
origin. Only approved origins enter the default CSP. Blocks silence prompts.

Store the [theme](designs/portable-ui.md) separately from source and version history.
An artifact override takes precedence over its owner's library default, then
Folio. Shared views resolve the owner's theme. Only owners can change these
settings. The renderer and exports embed the resolved CSS for documents
that opt in with the HTML class `jigsmith-ui-v1`.

#### 3.3a Blob lifetime

Body, gallery tile, Home Screen definition and asset bytes live behind `internal/blob`. Route writes through
`internal/api/blobwrite.go` to record lengths. Add every new reference to
**both** the `blob_references` accounting view and `blobReferenceCount` in
`blobqueue.go`. Otherwise live bytes can go uncharged or be deleted.

Count each blob once per owner, including retained versions, so another
owner's deletions cannot change storage usage. When enforcing
[quotas](deployment.md#9-what-each-account-is-allowed), hold the owner's
storage lock from projection through commit.

Take `LockBlobs` before writing bytes or opening a transaction. Release
after commit, before draining, to avoid deadlock. In `DeleteArtifact`,
collect IDs before cascades and queue unreferenced blobs in the same
transaction. The drain takes the same locks and rechecks references before
deleting because a writer may have reused the bytes.

#### 3.3b Version history

`internal/store/versions.go` advances the head and snapshots the outgoing
owner state in one transaction. Source, gallery tile and Home Screen saves have
[independent revision checks](api.md#conditional-source-and-widget-saves-av-n0gl).
On conflict, reread and reconcile. Never retry blindly.

[Restore](api.md#versions) appends a version with the old body, gallery
tile, Home Screen definition, assets and owner state. Permissions, shares and recipient data stay current.
State writes alone create no version.

### 3.4 Ingest scanner

`networkFootprint` scans the bytes to be stored, excluding the render
origin. Use its findings for review only. The scan never grants access.

### 3.5 Gallery

Put library pages and partials under `ownerMiddleware` after `sessionGate`.
The [detail page](agent.md#the-conversation-on-the-artifact-page) keeps one
live frame across use and Modify. Keep [app controls](artifact-bar.md#8a-as-built) in
the host. [Gallery glances](widgets.md#what-a-widget-is) use read-only frames for live
documents and isolated SVG images for supported static HTML. Both come from
the render origin.

### 3.6 Optional services

[Share previews](security.md#110-link-previews-what-a-share-says-about-itself-and-the-one-browser-on-our-side-av-rclm)
load the widget in isolated Chromium contexts with requests confined to
the render origin. Optional [hosted actions](hosted-actions.md) run a separate
handler script in a fresh QuickJS/Wasm instance in a shared child process.
Core verifies the approved effect and commits the record and receipt together.
The optional [MCP service](api.md#remote-mcp-service) delegates authorization
and tool operations to the core API.

### 3.7 Agents

[Pi](agent.md#pi-scope-one-session-one-artifact) runs one subprocess per
session. Its credential binds to one artifact.
[External agents](agent.md#external-agents-mcp) get revocable grants over
one owner's library, excluding incoming shares. They cannot write raw state.
When hosted actions are enabled both use named operations approved by the owner.
Otherwise Pi retains its legacy state tools on unprotected apps.
Both pass through `agentScopeAllows` and SQL owner checks. Present artifact text
only as tool results. For [agent streams](agent.md#sessions-streaming-transcripts)
use session cookies or short-lived, single-use tickets. Keep bearer tokens out of URLs.

### 3.8 Login

Hosted Clerk and self-hosted local or OIDC login resolve to Jigsmith user IDs.
Without login, the operator uses the default owner. Keep account administration
behind `adminOnly`. See [login configuration](deployment.md#3-logging-in-optional).
**Sign-in descent** uses `playsDescent` in `internal/api/auth.go` to mark the
first visit and the first after sign-out.

## 4. Trust boundaries

Treat every artifact as untrusted. App frames omit `allow-same-origin`,
giving scripts an opaque origin. Browser [sandbox and CSP rules](security.md#1-isolation-two-origins-and-an-opaque-sandbox)
enforce isolation independently of the injected scripts. The network policy
defaults to approved origins. Owner-enabled unrestricted networking relaxes
the document CSP only.

### 4.1 Host authority

Keep API credentials and writes in the host. Validate the message and match
`event.source` to the live frame's `contentWindow`. Opaque frames all report
`event.origin` as `"null"`. The frame targets the exact app origin and checks
both parent window and origin on replies.

The host mediates downloads, clipboard and links. Device and location access
require a top-level render under per-artifact Permissions Policy. See [capabilities](security.md#4-local-io-defaults-clipboard-files-capture-devices-and-location).

## 5. Ingest data flow

Accept source or fetch a URL. URL imports can [snapshot dependencies](security.md#3-vendoring-snapshot-on-import-never-live-linked)
through `internal/snapshot` and add a fallback base for relative URLs. Report
partial failures and the scan (§3.4). Refetch stages changes and switches
source and assets atomically. A payload-only change still creates a version.

## 6. Render + state data flow

1. Inline saved state before scripts so synchronous `localStorage` reads work.
   `sessionStorage` lasts only for the frame.
2. For ordinary storage, the shim updates its cache and messages the host. The host writes via the
   [state API](api.md#state-cross-device-sync). Frame writes carry a version
   so a superseded document cannot overwrite restored data. The current
   browser also compares the original value or clear snapshot. Older
   callers without that condition retain last-write-wins semantics.
   HTML gallery tiles and version previews never persist changes.
   Protected apps use a separate request and reply port. Execute the handler
   outside the transaction and compare the saved-data revision at commit.
   Return a conflict to the caller when the revision has changed.
   Native Home Screen controls pause writes when the artifact has a hosted
   action policy. The widget can still read its approved projection.
3. After commit, `internal/statefeed` sends a notice without data to viewers
   of the affected rows. Recheck grants and mode with `StatePrincipalAsViewer`.
   Refetch on reconnect or return to the tab.
4. A frame window survives navigation. [Deliver snapshots](../web/gallery/detail.js)
   only over the requesting document's `MessagePort`, after the server checks
   the viewer channel. The shim emits `storage` events. Discard snapshots
   overtaken by local writes and resync after saving.

### Native Home Screen flow

The [app](../ios/README.md) uses the app origin for discovery and
[device authorization](mobile.md). Only the web renderer runs the HTML
tool. The server validates a separate [native definition](home-widgets.md)
and reads its declared keys under the same viewer and state mode as the
browser. The extension receives bounded display values and opaque
references. A control uses a fresh operation ID. The store rechecks the
device, grant, approved scope, head and command, applies the operation and
saves the receipt in one transaction. Notifications to open browsers use
the same post-commit feed. The intent saves the confirmed projection
before WidgetKit requests a timeline. Every placement has its own
selection. Copies of the same selection share the protected record.

## 7. Sharing

- **Named grant** — The recipient can read the artifact and write saved
  data. `Artifact.StatePrincipal` selects the viewer's rows by default or
  the owner's in shared mode for rendering, API reads, writes and notices.
- **Anonymous link** — A [live link ID](api.md#shares) grants read-only
  access with owner state in either mode. Rotation or revocation invalidates
  the URL. Artifact IDs and named grants confer no public access.
- **Public library** — Anonymous public-mode renders omit all saved state.

## 8. Optional integrations

[Relay and schedules](relay-connectors.md#request-boundary) make bounded
requests. Origin approval and permission to use a viewer's credentials are
separate. Sharing the artifact never grants the owner's connection.
[Artifact AI](inference.md#who-may-call-and-who-pays) uses a separate worker
and charges the viewer.

## 9. Deployment constraints

Run one server per SQLite database. Blob locks, live Pi sessions and change
notices are process-local. [Back up](deployment.md#6-backups-optional) blobs
separately from SQLite.
