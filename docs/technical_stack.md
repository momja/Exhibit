# Exhibit — Technology Specification (Supplemental)

Companion to `product_requirement_doc.md`. That document defines *what* to build and the
boundaries; this one recommends *how* — concrete technologies, with the reasoning and
one credible alternative per choice so the decisions are yours, not assumed.

The through-line for every recommendation is the product's deployment promise: a
**single, easy-to-self-host service** that ships as a small Docker image, stores
everything in one place, and degrades gracefully from "one command" to "replicated for
safety" (§12).

## 1. Stack at a glance

| Layer | Recommendation | Main alternative |
|-------|---------------|------------------|
| Service language | Go | Python + FastAPI |
| HTTP routing | stdlib `net/http` (1.22+) + `chi` middleware | Echo / Fiber |
| Metadata DB | SQLite | — (keep it) |
| SQLite driver | `modernc.org/sqlite` (pure Go, no CGO) | `mattn/go-sqlite3` (CGO) |
| Search | SQLite FTS5 | Bleve / external (avoid) |
| Migrations | `goose` | `golang-migrate` |
| Blob store | Local FS **or** S3-compatible bucket behind the `Blob` interface, selected by config (§3) | — |
| S3 client | `minio/minio-go/v7` | AWS SDK v2 (more modules, AWS-shaped) |
| Source view/edit | **CodeMirror 6** | Monaco (heavier) |
| Artifact renderer | Sandboxed `<iframe>` + per-artifact CSP | — |
| Tier-2 transpile | Babel standalone (in-iframe) → `esbuild` later | SWC |
| Storage shim | Vanilla JS, bundled with `esbuild` | — |
| Ingest scan | `x/net/html` parser (+ JS heuristic) | — |
| Thumbnails / link previews | Headless Chromium sidecar driven by `chromedp` over CDP — optional (§8) | client `html2canvas` |
| Gallery UI | Server-rendered stdlib `html/template` + static CSS/JS assets (§9) | templ (codegen — rejected) |
| Partial re-render | **htmx** — self-hosted / embedded on app origin, no CDN (§9) | hand-rolled fetch-and-swap helper |
| Reusable UI behavior | **Stimulus** — self-hosted ES module, Go partials own markup (§9) | explicit component initialization in vanilla JS |
| Response compression | `chi` `middleware.Compress` — gzip, explicit type allowlist | brotli (better ratio, new dependency) |
| Agent harness | **Pi Bolt 1.3.1 / Pi 1.6.0** (native `pi --mode rpc` sidecar per session; runtime-loaded TS tools extension; keys AES-GCM at rest; per-session scoped API credentials; `internal/mockllm` for tests) | Claude Agent SDK (heavier, vendor-tied) |
| Fonts | **Schibsted Grotesk** (text) and **Fraunces** (one headline per page), SIL OFL, self-hosted from the app origin by `web/fonts` (woff2, Fraunces a static instance), `display=swap`, system-ui / Georgia fallbacks (§9) | Google Fonts CDN (rejected, see §9) |
| Icons | **Phosphor Icons** — self-hosted / embedded on app origin, no CDN (§9) | Lucide / Heroicons |
| Hosted login | Clerk Go SDK + ClerkJS / Clerk UI from the application Frontend API domain; enabled only by Clerk configuration | Replacing self-hosted login |
| Login (optional) | Generic OIDC via discovery — `coreos/go-oidc/v3` + `golang.org/x/oauth2`, exchanged once for our own session (§10) | auth at the operator's proxy (also supported); vendor SDK (rejected) |
| TLS / proxy | **Operator's choice** — app serves plain HTTP, takes origin config | (not shipped) |
| Backup/replication | Litestream sidecar (Compose profile) | Turso/libSQL (HA) |

## 2. Service language & framework

**Decided: Go.** The product's entire value rests on being trivially self-hostable, and
Go fits that goal precisely: it compiles to one static binary with no runtime, which
becomes a ~15–25 MB `scratch`/`distroless` image; its concurrency model handles the
frequent small state write-through calls without an async framework; and the SQLite +
FTS5 + blob design has mature, dependency-light Go support. (Python + FastAPI would have
ported the architecture cleanly too, at the cost of a heavier image and a process
manager — noted only to record the road not taken.)

Routing: with Go 1.22+ the stdlib mux covers method+path routing; add `chi` only for
clean middleware chaining (auth, logging, the single-write-path guard). Avoid heavier
frameworks — there's not enough surface area to justify them.

## 3. Data layer

**SQLite, kept as-is.** It is the correct primary store for this product, not a
placeholder: one file, embedded, no separate service, and the on-ramp to every later
durability option (§12).

**Driver: `modernc.org/sqlite` (pure Go).** No CGO means trivial cross-compilation and
the smallest possible Docker image. It supports FTS5, which you need. Switch to the CGO
`mattn/go-sqlite3` only if you later measure search/write performance that demands it —
unlikely at this product's scale.

**Search: SQLite FTS5.** A single external-content FTS5 table delivers the gallery's
search with zero extra infrastructure. It indexes artifact title, the visible text
of the artifact source (markup/script/style excluded), and tag names — a single
search box query matches any of the three.

**Migrations: `goose`.** Embed migration files in the binary (`go:embed`) and run them on
startup so a fresh container self-initializes. **NOTE: ** if you are working on a feature
with a migration, make sure to rebase off main before creating a PR, and ensure there are
not conflicts on the migration number.

**The version number is the dangerous part.** goose identifies a migration by
its number alone, and that produces two distinct failures this repo has met
both of. A number reused is applied once and forever, so the second migration
wearing it is *silently skipped* on every database that took the first — four
outages, catalogued in `internal/store/migration_repair.go`. And a number
*below* the ledger's high-water mark stops goose before it runs anything, so
the instance does not start at all: `found N missing migrations before current
version`.

The second is the one branch work walks into, because a number is chosen while
the branch is young and the file lands after main has shipped several more.
Reserving a low number for work in flight does not survive it — the
reservation holds only if that branch merges before anything above it deploys.
So a new migration takes the next number above **every** version already in a
ledger, `.sql` files and the Go migrations in `migration_repair.go` /
`migration_origins.go` alike. `internal/store/migration_order_test.go` walks
both rules, and an end-to-end test opens a database left at the previous
release to prove the upgrade still starts.

**Blob store: two implementations behind the `Blob` interface, chosen by
configuration (av-52ll).** Artifact bodies go either to a mounted volume
(`blob.FSStore`, the default) or to an S3-compatible bucket (`blob.S3Store`).
`BLOB_S3_BUCKET` is the selector and unset is the filesystem, in the
`OIDC_ISSUER` shape: absent means the feature does not exist, and a self-hoster
gains no required configuration. For self-hosters who *do* want object storage,
the MinIO container in the Compose file (§12) is the natural local S3, and is
also what the suite is tested against.

**S3 client: `minio-go`, not the AWS SDK.** The target is S3-*compatible* rather
than AWS — MinIO is the reference — and minio-go is the client shaped for that:
one module, an endpoint as a first-class parameter, path-style addressing
handled for you. AWS SDK v2 would have worked and costs five modules plus
`BaseEndpoint`/`UsePathStyle` ceremony to reach the same place, which is the
wrong trade for a service whose whole pitch is one small image. No AWS-specific
feature is used, so a swap stays a change inside `internal/blob`.

Three properties the implementation must not lose, all pinned by the shared
contract suite that runs against **both** backends: **the backend buffers no
more than one 5 MiB part** in either direction (scope matters — callers above
`Blob` still `io.ReadAll` a body, so this is a promise about the storage layer
and not about the service); **a missing blob fails at `Get`**, forced by a
one-byte read rather than a `Stat` that would cost a second round trip on every
read, with an error satisfying `errors.Is(err, fs.ErrNotExist)` on both backends;
and **`Delete` does no existence check**, the interface's idempotent
contract existing precisely because `DeleteObject` already succeeds for a
missing key. `architecture.md` §3.3 carries the reasoning, including why a
partially-read reader is deliberately treated as unknown-length.

WAL mode on from day one (`PRAGMA journal_mode=WAL`) — better concurrency and the
prerequisite for Litestream.

## 4. The renderer

This is the core of the product and it is **not** CodeMirror — keep the two ideas
separate:

- **Running the tool** = a sandboxed `<iframe>` that executes the artifact's HTML/JS.
- **Showing the code** = CodeMirror (§5).

Renderer construction:

- Serve the artifact document from the isolated render origin and point the iframe's
  `src` at it (`RENDER_ORIGIN/a/:id`; §12 covers the origin/TLS implications).
- `sandbox="allow-scripts"` — and deliberately **omit `allow-same-origin`**, putting the
  iframe in an opaque origin. This is what prevents an artifact from touching the app's
  cookies/storage and what lets two artifacts coexist without reading each other, even on
  a shared render origin.
- The embedding page adds **no** `allow=` delegation. For the camera and the
  clipboard it would do nothing (measured — Chrome refuses `allow="camera"` on a
  sandboxed frame even with its auto-accept flag set). Clipboard is re-granted
  by the render preamble's capability bridge instead; camera and microphone
  cannot be re-granted by anyone here (a `MediaStreamTrack` is not transferable
  in any shipping engine), so they are gated and spent on the top-level render.
  Location is the exception that proves the rule is a choice: Chromium 149 does
  honor `allow="geolocation"` on the opaque frame, but the frame then spends the
  *app origin's* location grant (WebKit 26.5 refuses it either way). So location
  is gated and spent on the top-level render too (av-f446, `security.md` §4).
- Inject a generated **per-artifact CSP** (`connect-src`/`script-src`/`worker-src`/
  `style-src`/`img-src`/`font-src`/`media-src` built from the artifact's allowlist) into
  the served document. The browser enforces the network boundary; this is the wall behind
  §6 of the main spec. Inlined/local sources are exempt from the allowlist since they
  carry no network egress: `style-src` always carries `'unsafe-inline'`,
  `img-src`/`font-src` always carry `data:`, `media-src` always carries `blob:`, and
  `script-src`/`worker-src` always carry `blob:`/`data:` — so inline styles, inlined
  `data:` images/fonts, a locally imported file played back via
  `<video>`/`<audio src=blob:...>` (`URL.createObjectURL` on a picked `File`), and a
  script or Worker the artifact constructs at runtime (ffmpeg.wasm and friends) all
  run without approval. `worker-src` is emitted explicitly rather than inherited from
  `script-src`: when it is missing the worker fails silently, constructing fine but
  never executing its body.
- Set a per-artifact **`Permissions-Policy`** naming `camera`, `microphone` and
  `geolocation` only, built from the artifact's two device approvals and its
  location approval. This is what makes those grants per-artifact rather than
  per-render-origin: browser permissions are granted to an origin, and one
  render origin serves the whole library, so without it the first artifact
  allowed the camera would have allowed it for all of them. See
  `architecture.md` §3.2.
- Inject the **render preamble** — the **storage shim** (§6 here) with the artifact's
  current state inlined, plus the out-of-line **asset manifest** (av-20fk) that
  redirects the page's own `fetch` of a vendored payload to that artifact's asset
  route, and (framed only) the capability bridges plus the **network permission
  reporter**, a `securitypolicyviolation` listener that hands CSP-blocked origins
  to the host frame to prompt about, and the **bar script** that reports scrolling
  and the `exhibit-bar` opt-in to the artifact bar and receives its height as
  `--exhibit-bar` (`artifact-bar.md`) — into `<head>` *before* any artifact script
  runs.
  Serve the document `Cache-Control:
  no-store` — it's dynamic (inlined state + per-artifact CSP) and must not be cached.

**Tier 2 (React via CDN), when demand arrives:** start with Babel standalone loaded
inside the iframe and `type="text/babel"` scripts — zero build infrastructure, matches
how claude.ai renders React. Move to a build step (`esbuild`, or `esbuild-wasm` in the
browser) only if first-render latency from in-iframe Babel becomes a real complaint. CDN
imports (`esm.sh`, `jsDelivr`) are governed by the same `script-src` allowlist — decide
whether tier-2 artifacts ship with those CDN origins pre-seeded or surfaced for approval
at ingest.

## 5. CodeMirror — source view and editing

**CodeMirror 6** is the right call for displaying and editing artifact source. To be
precise about its role: CodeMirror renders the *code* (syntax-highlighted, editable
HTML/CSS/JS), while the iframe renders the *running tool*. A typical artifact detail view
shows both side by side — CodeMirror on one side, live iframe on the other — which also
gives you a clean edit→re-render loop.

Modules to pull in:

- `codemirror` (the meta-package) or assemble from `@codemirror/state` + `@codemirror/view`
- `@codemirror/lang-html`, `@codemirror/lang-javascript`, `@codemirror/lang-css`
- `@codemirror/commands`, `@codemirror/search` for editor UX
- a theme (e.g. `@codemirror/theme-one-dark`)

CodeMirror 6 is modular and tree-shakeable, so it stays light. Prefer it over Monaco
here: Monaco is excellent but ships a much larger bundle and a VS Code-grade feature set
you don't need for viewing/lightly editing self-contained files.

Bundle CodeMirror (and the gallery's JS) with `esbuild` into a static asset the Go binary
serves via `go:embed`. No Node runtime in production — Node is a build-time-only
dependency.

Lint the editor source with ESLint (flat config, `@eslint/js` recommended rules) before
it's bundled: `cd web/editor && npm run lint`. The config mirrors the esbuild target
(es2020, ES-module, browser globals).

## 6. The storage shim

Plain **vanilla JavaScript**, no framework — it must run before anything else in the
iframe and stay tiny. Bundle it with `esbuild` and inject it as the first `<head>`
script.

Responsibilities (per the main spec §5):

- Replace `localStorage` and `sessionStorage` with **two** objects implementing the
  `Storage` interface, each over its **own** in-memory cache — one factory, two calls.
  They are separate namespaces in the standard and must stay separate here: a key
  written to one is not readable from the other.
- `localStorage` is the persisted one. Its cache is **inlined into the storage shim by
  the render surface** at request time, so `getItem` is correct on the first
  *synchronous* read (a load-time `fetch` would race the artifact's startup reads and
  lose).
- On `localStorage.setItem`, update the cache synchronously, then **`postMessage` the
  change to the host frame** (pinned to the app origin). The host — same origin as the
  API and authenticated — performs the `PUT /api/artifacts/:id/state`. The storage shim
  itself makes **no network calls**: the sandbox's opaque origin can't reach the API
  cross-origin, so it never has to, and `connect-src` need not include the app origin.
- `sessionStorage` gets the second object with **no persist callback**: memory only,
  no `postMessage`, no stored state. It is installed **only when framed**, alongside the
  capability bridges under the same `window.parent !== window` guard. In the sandbox
  that is exactly native behavior — a sandboxed context is assigned a fresh opaque
  origin per navigation, and storage is keyed by origin — and installing *something* is
  forced, because an opaque origin has no storage key and the native getter throws a
  `SecurityError` on property access. Top-level the document has a real origin where
  native `sessionStorage` is correct and reload-surviving, so it is left in place.
- The `localStorage` cache is also **written from the outside**: the host frame posts
  the server's current map in, and the shim diffs it, applies the difference to that
  same cache **in place** and dispatches one `storage` event per changed key. Two
  details are load-bearing rather than incidental — `clear()` must delete the cache's
  keys instead of rebinding its local (a rebind orphans the object the resync writes
  into), and `StorageEvent` must be constructed **without** `storageArea`, which
  WebIDL types as `Storage?` and which therefore throws a `TypeError` when handed a
  plain object (measured in Chromium; listeners read `key`/`newValue` and essentially
  never `storageArea`).
- `IndexedDB` interception and the `window.storage`-style async API are **deferred**
  (build-order step 2 remaining). v1 ships `localStorage` and `sessionStorage` only.
- Last-write-wins on conflicts (`localStorage`; nothing is stored for `sessionStorage`).
  Liveness shrinks the window in which that loses a write; it does not merge, and the
  shim is the wrong layer to try.

Keep this as a single audited file — it's security-sensitive (it sits between untrusted
artifact code and your API) and should be easy to read end to end.

## 7. Ingest scan

Purpose is **transparency, not enforcement** (the CSP is the wall). On ingest, extract
the outbound network footprint to show the user for approval.

- Parse HTML with `golang.org/x/net/html` (a real tokenizer, never regex) to collect
  origins from `src`, `href`, `action`, `<link>`, and ESM import URLs.
- For JS `fetch` targets, accept that full static analysis is impossible — as built,
  `scanner.LiteralRefs` runs two regexes over the raw document for `fetch("…")` and
  `import`/`from "…"` literals, and anything they find is a hint, not analysis. Only a
  literal adjacent to the call is seen: a URL assembled at runtime is missed, as are
  `XMLHttpRequest`, `new Worker`, and `WebSocket` targets. Whatever it misses is caught
  at runtime by the CSP allowlist.
- The snapshot vendorer's runtime-asset pass shares the fetch half of that definition
  (`scanner.FetchRefs`), so the payloads it vendors cannot drift from the fetch targets
  the footprint reports; ESM import refs stay with the scanner only, because the
  module loader never consults `window.fetch` and those origins are governed by
  `script-src` instead. It compensates for the heuristic's blind spot differently:
  rather than rewriting the literals it found, the render surface installs a `fetch`
  wrapper that matches on the resolved URL at call time — so a runtime-constructed URL
  is served when that same absolute URL also appears as a literal fetch ref, and only
  then. Since av-20fk the payloads themselves live outside the artifact body, as blobs
  served from a per-artifact, immutable, cacheable route; the body keeps the literals
  it was ingested with, so nothing an agent does to the document can break the
  redirect.

Present the deduplicated origin list at the approval step; write approved origins as
the artifact's `decision='allow'` rows in `artifact_network_origins`.

## 8. Thumbnails (optional, defer if needed)

For the gallery grid, the high-fidelity approach is a **headless Chromium worker** that
loads the artifact and screenshots it. In Go, `chromedp` drives Chromium over CDP; run it
as a separate worker/sidecar so the main service image stays slim, since bundling
Chromium adds ~several hundred MB.

Lighter alternative: render the artifact in a hidden iframe client-side and capture with
`html2canvas` — no Chromium, but imperfect fidelity (it re-rasterizes the DOM rather than
truly rendering). 

This is a nice-to-have; a v1 can ship with a generated placeholder (favicon/title card)
and add real thumbnails later without schema changes.

**As built (av-rclm).** The browser is shared: `internal/chromium` connects
to the Chromium the operator runs as a sidecar (`chromedp/headless-shell` in
the Compose `chromium` profile), named by `CHROMIUM_CDP_URL`, and gives each
use a tab in a browser context of its own. It does its own endpoint
discovery, because `chromedp`'s remote allocator always discovers over plain
HTTP and needs an explicit port. A plaintext or TLS endpoint both work. The
image never carries a browser.

The first consumer is not the gallery but the OpenGraph image of a share link.
`internal/ogsnap` holds what is particular to it: the share's widget is
snapshotted at the card tile's 264x132 at scale 4, in a context that may reach
`RENDER_ORIGIN` and nothing else (`chromium.ReachOnly`, `security.md` §1.10).
With no browser, the placeholder is the logo card `web/pwa-icons` rasterizes
beside the PWA icons.

## 9. Gallery UI

**As built: server-rendered pages via the stdlib `html/template`** — templates in
`internal/api/templates/` (committed source, `go:embed`-ed), handlers and view models
in `internal/api/gallery.go` (epi-q0u2). Each page's CSS and JS are static assets
authored in the `web/gallery/` workspace, copied into the embedded assets at build
time (§13), and served under `/assets/gallery/`; per-request values reach the page
scripts through a small inline bootstrap `<script>` that html/template JSON-encodes.
The gallery is CRUD-shaped — a paged grid, search (eager htmx requests swapping the
server-rendered grid), tag/collection filters, a detail view, and an add-artifact
page at `/new` (av-qo0j) — and full-page server
renders cover it, keeping everything inside the one Go binary with no client-side
rendering framework and no template codegen. (templ — the codegen engine an early scaffold
used — was considered for the extraction and rejected: the stdlib engine adds zero
dependencies and no generate step, and its contextual auto-escaping replaces the
hand-rolled HTML escaping the old string-concatenated pages needed.)

CodeMirror and the renderer iframe are islands of client JS inside these
server-rendered pages.

**The logo is two artworks** (Exh-bv8l). `internal/api/logo.svg` is the flat mark:
the frame alone in a tight viewBox, with no wire, nail or shadow, and no ids. It is
the header, sign-in, Clerk and admin mark, the app and render-origin favicon, and the
source `web/pwa-icons` rasterizes into the PWA, maskable and link-preview icons (those
PNGs are generated into `internal/api/assets/icons` and never committed; the maskable
safe zone is computed from the viewBox). `internal/api/logo-hanging.svg` adds the nail,
wire and a single down-right shadow, and only the 404 hero uses it, as an `<img>` data
URI. `TestHangingLogoGeometry` (`internal/api/logo_test.go`) verifies that its nail, wire apex and frame
centre share one axis and that the wire's legs land symmetrically. The wire and nail
lighten under `prefers-color-scheme: dark`; their paint is a presentation attribute,
because an inline `style` would outrank that rule (a test pins it). Per-artifact favicons
(`internal/artifacticon`) are separate.

**Logo pigments (Exh-d5ku).** Both artworks are painted in the hero painting's
pigments, named in `internal/color/brand.go`: blue `#2f6fc4`, red `#d9432b`, yellow
`#f2b63c`, the cream cell `#f6efdc`, and ink `#1f2a1c` for the frame and strokes.
`TestLogoArtworkUsesBrandPigments` holds each SVG to those constants (the wire's dark-mode paint and the shadow are allowed in the hanging mark only). The frame stroke is 1.5 units so the cream cell keeps an edge at 16-18px. The flat mark
needs no dark-mode lightening: on dusk the ink frame sinks into the ground, but the
pigment blocks and the cream cell still define the edge. The hanging wire and nail
sit on the bare page, so they keep their lighter dark-mode paint. The manifest's
`theme_color` and `background_color` and the PWA/OG canvases take paper
(`#f1e9d6`), the ground the app opens on, because a manifest cannot follow the
colour scheme; the old logo blue is no longer an app surface colour (artifact fixtures and samples may still use it, being artifact content). The `theme-color` metas in `pwaHead` give the browser chrome paper in light and dusk in dark; a test pins them, the manifest and `web/pwa-icons` to `--color-ground`.

Artifact viewer tabs and direct render documents share a generated SVG favicon
from `internal/artifacticon`: an asymmetric Mondrian grid inspired by the logo,
with up to three tag-colored panels in gallery tag order. The panels have similar
areas, with one smaller panel always cream. Untagged artifacts use the logo pigments
(red, blue, yellow) on an ink ground; unused tag panels and the fixed panel use the
logo's cream. Render-time icon links replace
stored favicon links without changing the saved source; widgets retain their
existing rendering. Other app pages and the automatic `/favicon.ico` routes keep
the full Exhibit logo.

**Page scripts are ES modules.** A new page script, or one being substantially
rewritten, loads as `<script type="module" src="/assets/gallery/<name>.js">`
and imports what it uses by relative path. A classic script finds its
dependencies as globals, and the only thing guaranteeing they exist is the
order of the `<script>` tags in its template. That is why most of a page's
behavior has ended up in one file. A module names its dependencies, so it can
hold one component or one concern, and the page script becomes the list of
modules it imports.

**Asset URLs name the build (Exh-hl64).** Templates write
`{{asset "gallery/index.js"}}`, never a literal `/assets/` path. It yields
`/assets/v/<version>/gallery/index.js`, where the version hashes every embedded
file, and that response is `Cache-Control: immutable`: a relaunched page reuses
its scripts and styles without a round trip each, which on a phone is most of
the wait. Versioning the whole tree rather than each file is what lets modules
stay unbundled: a relative import resolves inside the same prefix, so it is
versioned too. The unversioned paths still serve, revalidating by content
ETag, for files named directly (manifest icons, a stylesheet's absolute
`url()`). `TestPagesReferenceOnlyVersionedAssets` fails on a template that
spells a path out.

The browser resolves the imports, so the build doesn't change.
`web/gallery/build.mjs` still copies each file verbatim, and the Go tests that
assert on served bytes still read the source as written. Its `node --check`
accepts module syntax, and the app origin serves `.js` as `text/javascript`,
which a module script requires. The rules for getting there:

- Split along a component or a concern, not a line count. A flow that repeats
  with different parameters becomes one module that takes those parameters. A
  cohesive 600-line file stays one file.
- Shared scripts convert last. A file containing `export` is a syntax error
  when loaded as a classic script, so `api.js`, `components.js`, and
  `state-api.js` stay classic while any classic page
  still loads them. Until then a module can use them as globals, or import
  `api-module.js` to call the shared credential client through its compatibility
  bridge. Module scripts are deferred, so they run after every classic script
  on the page and those globals already exist.
- A classic page can use a new module by loading it with its own
  `<script type="module">` tag, as long as the module binds itself to the
  markup instead of waiting to be called. Nothing classic can import it.
- Per-request values keep arriving through the inline bootstrap `<script>`
  described above.
- `testdom.mjs` loads classic scripts with `vm.runInContext` and native modules
  with `loadModule()` through `vm.SourceTextModule`, including relative imports.
  Run the Node suite with `node --experimental-vm-modules --test`; the Go test
  runner supplies the same flag.

**Reusable interactions use Stimulus.** A component combines a named Go partial,
shared CSS over the design tokens, and a controller registered explicitly in
`web/gallery/controllers.js`. Full pages include `componentScripts` once;
htmx fragments carry only `data-controller`, targets, values, and actions.
Stimulus connects inserted components and disconnects removed ones. Browser
state belongs to the controller, and its root stays stable when a partial
update must preserve that state. Feature code still owns authenticated API
calls and the change events that request server-rendered refreshes.

`web/stimulus/` pins and vendors the upstream ES module and MIT license onto
the app origin. Native imports need no gallery bundler or production Node
runtime. The first consumer is the shared `actionMenu` partial and controller:
gallery cards supply links and named feature events, and duplication listens
for `exhibit:duplicate`. [UI component conventions](ui-components.md) cover
defining action menus and adopting the shared modal controller.

Controller integration uses the existing Chromium test helper, rather than
emulating DOM observation in `testdom.mjs`. `TestActionMenuBrowser` exercises
multiple instances, keyboard/focus, actual htmx swaps, and disconnect/reconnect;
`TestGalleryActionMenuDuplicationBrowser` covers the feature event and modal
focus boundary. The shared modal migration suites cover tags, sharing, keys,
filters, entitlements, editor leave, runtime permissions and direct-open, including
native nesting and reconnect. `network-prompt.js` is imported by the artifact
page's ES module rather than loaded as a classic global (the conversation it was
also shared with now lives on that page, Exh-xj41). CI requires these
browser suites to execute. Set `CHROMIUM_TEST_BINARY` if the helper cannot find a locally
installed browser. The existing Node suites continue covering feature logic.

**Page scripts are tested by running them (av-kmwj).** `web/gallery/testdom.mjs`
is a small DOM — element lookup, listeners, `hidden`, `textContent`, and a
`postMessage` boundary between the host and the artifact frame — that a
`node --test` file loads a *built* page script into and drives through a whole
interaction. `internal/api`'s `TestGalleryPageScriptSuite` runs those files, so
`go test ./...` covers both halves of a feature. This exists because the Go
tests can assert that an id is in the rendered markup and that a substring is in
the shipped asset, and cannot assert that clicking Allow writes a decision and
reloads the frame — the gap that let a whole feature reach a merged PR without
reaching main. It is deliberately not jsdom: these scripts do a narrow set of
DOM things, and a full DOM implementation is a large dependency for a workspace
whose entire build step is copying files. The cost is that elements are created
on demand rather than parsed from the template, so an id the template spells
differently is the Go template tests' half to catch.

**Product copy comes from message catalogs (mct-r71q).** Templates, handlers,
embedded scripts, the CLI and page scripts read English (US) from
the JSON catalogs in `internal/messages` and `web/gallery/messages-en.json`,
one whole message per sentence with named placeholders and a description for
its translator, CLDR plural entries, and locale-aware
numbers, sizes, dates and lists (`golang.org/x/text` on the server, `Intl` in
the browser). Every page renders its locale into `<html lang>`. Rules and the
tests that enforce them: `messages.md`.

**Partial re-render: htmx 4 (av-6m3e, av-3cdp).** This is how a page changes after
load. When a change alters what a region shows, the page re-fetches that region
as one server-rendered fragment and swaps it in rather than reloading (a reload drops live iframes, editor buffers, and SSE streams)
or rebuilding the markup in JS (a second definition of the same component, in a
second language). htmx buys the attribute vocabulary that keeps that wiring in
the markup — trigger, target, swap — for ~15 KB and no build step, which is why
it won over a hand-rolled fetch-and-swap helper. The rules it must follow:

- Fragments render the **same named `html/template` partial** as the full page,
  so a component has exactly one definition. The fragment routes live under
  `/partials/*` next to the page routes.
- A mutation ends by dispatching a named event on `<body>`, such as
  `exhibit:shares-changed` or `exhibit:capabilities-changed`, and the region's
  `hx-trigger` listens for it `from:body`. The script that made the change
  knows the event name and nothing about the markup it changes.
- htmx is **self-hosted on the app origin, never a CDN** — vendored at build
  time by the `web/htmx/` workspace into the embedded assets, exactly like the
  Phosphor icons below, and loaded from `/assets/htmx/htmx.min.js`.
- Page JS keeps no cached references into a swappable region: after a swap the
  old nodes are gone. Resolve elements on use.
- Bind shared component behavior with Stimulus actions and scoped targets.
  Inserted component roots connect automatically. Existing page behavior can
  use delegation from a stable ancestor, matching `data-*` attributes, so
  swapped-in markup works with no rebinding after `htmx:after:swap`.
- State that lives only in the browser stays in page JS. Whether a panel is
  open, a form's unsaved working copy such as the state inspector's, and
  anything that changes per keystroke are examples. The server cannot render
  what it does not hold.
- A missing artifact is a user-facing error, not a silent no-op: every
  `/partials/*` route answers an unknown id with 404 carrying the shared
  `fragmentError` partial, and a store/render failure with 500 carrying the
  same partial's generic message — htmx 4 swaps error responses, so the pane
  shows the notice in place of the stale view. An expired session answers
  401 with `HX-Refresh`, reloading the page into the login flow instead of
  swapping. No `htmx-config` override: with every error status designed
  content, the v4 defaults stand. Page JS listens for `htmx:after:swap`
  (the v4 event name).

Shipped consumers: the artifact edit page's widget panel, which swaps
`/partials/card-widget` after a save so the tile refreshes without a reload that
would drop the CodeMirror buffer beside it (`docs/widgets.md`); and the detail
page's posture mark and receipt, which
swap `/partials/capability-cluster` when the runtime network prompt fires
`exhibit:capabilities-changed` after an origin approval (av-mf1x) — the frame
reloads transparently under the widened CSP, and the controls follow without
a page reload. That fragment carries both halves and each region takes its
own with `hx-select`, so one definition of each serves two places on the page
(Exh-ghuv). The gallery (av-kyhl) also uses htmx to append 24-card pages and
replace search results through shared gallery partials. Its native module owns
typing and query revisions; the server supplies each gallery's selection and
routes (`architecture.md` §3.5). The gallery's `gallery-widgets.js` module unloads
widget documents beyond a 400px viewport buffer and remounts their existing
server-created iframe nodes on return (av-1a9m). Reloads go through an
owner-scoped app-origin redirect to obtain a fresh render token; initial loads
keep their direct render URL. The artifact page's own frame keeps its own
lifecycle: it is refreshed through the Modify preview adapter, never swapped
(Exh-64uv). Gallery duplication dispatches the scoped,
bubbling `exhibit:artifacts-changed` event; the gallery controller retains its
query and resets paging before firing the form's existing htmx search trigger.
The modal and card markup remain server templates (`artifact-duplication.md`).
Space navigation uses the same htmx model: page URLs serve `gallerySpaceContent`
and an out-of-band search/header-controls region for fragment requests. The app
header and Clerk mount stay connected. Registered `gallery` and `gallery-space`
controllers own request invalidation and per-space cleanup; browser Back/Forward
refetches this content region rather than replacing the document. `api.js` reads
its live server-rendered read-only flag instead of retaining the initial space's
bootstrap decision. See `architecture.md` §3.5 and `ui-components.md` for the
region boundary, history handling, component lifecycle and browser checks.

**Gallery tabs (Exh-77m9).** Starred, Search, Shared, and Activity use the same
rail on desktop and tab bar on phones. Search is the browse-all destination;
Starred stores personal shortcuts and opening history. Shared combines incoming
and outgoing shares. Activity reads version metadata and running sessions, with
conversation deep links and an explicit placeholder for missing data audit events.
See `architecture.md` §3.5 for persistence and lifecycle details.

**Home-screen app shell (av-fdcx).** Every app-origin page head includes the shared
`pwaHead` partial: the `manifest.json` link plus the `apple-*` tags iOS reads instead
of the manifest's display mode. It is markup only — no script, and nothing that
touches the viewport meta. None of it reaches the render origin: an artifact is a
visitor-authored file and sets its own viewport, or doesn't.

**Form fields are 16px on touch (av-3qmf).** iOS Safari zooms the page in whenever it
focuses a field whose text is under 16px, and does not zoom back out on blur — the
page is left wider than the screen, with the submit button beside the field pushed
off it. The whole fix is in the type scale: `tokens.css` defines
`--field-font-size` / `--field-code-font-size` (14px / 12px), a single
`@media (pointer:coarse)` block raises both to 16px, and every input, select,
textarea, and CodeMirror instance sizes itself from those tokens — plus an
element-level floor in `components.css` for controls no rule names, since an unstyled
input inherits the UA's ~13px. 16px is the exact threshold WebKit uses, so removing
the *reason* for the zoom leaves zooming itself fully available: no
`user-scalable=no`, no gesture handlers, no WCAG 1.4.4 exposure. The query is on
pointer type rather than width, because a narrow desktop window has no on-screen
keyboard and a landscape tablet is wide and still touched. The standing rule when
adding a control: size it from the token, never a literal `px` — a hardcoded size
opts it out of the bump silently, and the symptom only shows up on a phone.

**Palette (Exh-plvh).** Light is a paper ground (`#f1e9d6`) and dark is dusk
(`#14182e`). The UI accent, `--brand-blue`, is ink (cream in the dark) and fills
every button and accent mark; the logo's pigments live in `internal/color` and
no longer feed it. Inline text links alone use `--color-link` (slate, light blue
in the dark): an anchor inside a sentence or note, never a button, banner
action or text-only control, which stay ink. Slate sits only ~1.9:1 from ink, so
colour is never the cue: every `--color-link` consumer keeps its underline and
takes `--color-link-hover` on hover. Text-only controls with no icon or button
shape underline on `:hover` and `:focus-visible`. Panels, dialogs, the sign-in
box and Clerk float on `--shadow-panel`; `--shadow-card` is the tiles' ring.
Primary hover is a perceptibly lighter ink (darker cream), and a disabled
accent button is repainted at 3:1 or better rather than faded. Danger, warning and success
are separate hues: success is a green kept out of the accent's role.
`internal/api/palette_contrast_test.go` parses `tokens.css` and holds every
text/surface pair to WCAG AA in both modes, so a changed value fails without a
browser. Clerk panels take the same tokens through `clerk-appearance.js`.

**Dark mode follows the system (av-xie4).** There is no in-app toggle: every
app-origin page reads `prefers-color-scheme`. `tokens.css` declares
`color-scheme: light dark` on `:root`, so native controls, scrollbars and form
fields follow, and it holds the whole dark palette in one
`@media (prefers-color-scheme: dark)` block that redefines the same tokens. A
page sheet takes every color from a token and never writes a literal, which is
what makes a new component dark-ready for free; a color the palette lacks is a
new token with a value in both places. In the dark the accent is cream
with dark text on its fills (`--color-on-accent`), mirroring ink with cream
text in the light. The
CodeMirror bundle swaps One Dark in and out through a `Compartment` on the
media query's `change` event, so the editor follows a live setting change
without losing its buffer. The render origin is untouched: an artifact owns
its colors. A frame whose color-scheme differs from the page's is drawn on an
opaque canvas, so an artifact or widget that declares no scheme keeps a light
background on a dark page. The widget base stylesheet therefore leaves
`color-scheme` to the widget, and the agent's prompt asks artifacts and
widgets to declare `light dark` themselves (`docs/widgets.md`).

**Fonts: self-hosted, like icons and htmx (Exh-wjqh).** The brand typefaces
are vendored by the `web/fonts` asset workspace from exact-pinned
`@fontsource-variable` packages (lockfile integrity; SIL OFL, licence files
shipped beside the fonts) into `assets/fonts`, and loaded through the shared
`fontsHead` partial that every app-origin page head includes (a preload of the
text face plus `fonts.css`, served at a versioned asset URL). The first
version loaded them from Google Fonts and was reversed: that stylesheet is
render-blocking, so a network that silently drops packets to Google left every
page blank for tens of seconds, and every page view sent the visitor's IP and
the instance's hostname to a third party. Schibsted Grotesk ships as one
variable woff2 narrowed to wght 400-800 (the weights the gallery CSS uses).
Fraunces ships as two static instances, upright and italic (the sign-in
headline's "small", Exh-90b2), each pinned at opsz 72, wght 600, SOFT 100,
WONK 0, made with fontTools' instancer (python3 + fonttools/brotli, the same
build dependency as the Phosphor subset; the build fails without it). It has
no variation axes, so `font-variation-settings` cannot change it, and
`web/fonts/build.mjs` is the single source for those settings. Any other
Fraunces weight or setting means widening that build. `.font-headline` sets the
family, weight 600 and `font-synthesis:none`. `--font-sans` falls back to
`system-ui` and `--font-display` to Georgia. CodeMirror and code stay monospace.

**One headline per page (Exh-odyv).** Each app page carries exactly one
`.font-headline` element, on its natural top heading and never on a decorative
one: the gallery tabs' `h1.gallery-heading` (inside `#gallery-content`, so a
space switch swaps it), the edit title, the Settings, admin and Add-to-Gallery
lede headings, the 404 headline and the artifact bar's `pip-info-title`. A page
rule must not set `font-weight` or `font-variation-settings` on it. Gallery
cards have no outline: the tile is full-bleed inside `--radius-lg` with only
`--shadow-card` (a hairline ring and a soft lift, both modes) around it, and
buttons take `--radius-md`.

**Icons: Phosphor Icons — the required icon set for all new UI.** Standardize on
[Phosphor Icons](https://phosphoricons.com) so every future story inherits one consistent
icon vocabulary without re-deciding. Load it **self-hosted on the app origin, never from a
third-party CDN** — consistent with this project's self-contained, `go:embed`-ed static
asset stance (§12–§13) and the two-origin security model (icons ship with the app surface,
not the render origin). Vendor the `@phosphor-icons/web` package at build time, bundle its
CSS + webfont into the embedded assets, and serve them from the app origin. Icons are then
plain markup the server-rendered pages emit directly — no client JS, no runtime fetch:

```html
<!-- Load once in the app shell's <head>, from our own origin: -->
<link rel="stylesheet" href="/assets/phosphor/regular.css">

<!-- weight = the class family: ph (regular), ph-bold, ph-fill, ph-duotone, ph-thin, ph-light -->
<i class="ph ph-magnifying-glass"></i>   <!-- search -->
<i class="ph-bold ph-trash"></i>          <!-- delete, bold weight -->
```

If you prefer inline SVG (crisper sizing control, no webfont), vendor the same icons as an
embedded SVG sprite and reference symbols by id — still served from the app origin, still
no CDN:

```html
<svg class="icon" width="20" height="20" aria-hidden="true"><use href="/assets/phosphor.svg#magnifying-glass"></use></svg>
```

Either path, the rule is fixed: **Phosphor Icons, self-hosted, no external icon CDN.**

Clerk's embedded panels use the same pinned Phosphor package. The icon build
exports a small explicit SVG mask set from its regular-weight paths; the shared
`clerk-appearance.js` applies these through Clerk's named appearance elements.
Masks inherit `currentColor`, retaining Clerk's labels and click handlers. Password
visibility follows the input type. Provider logos retain their original branding.
When upgrading Clerk UI, verify the named icon slots and password toggle in the
sign-in form, user menu, and account/security panels.


**Anything that rotates is a path, not a glyph (av-c7hu).** Browsers snap a
glyph's baseline to whole device pixels, so a spinning webfont icon turns about
a point a fraction of a pixel off its own center and wobbles; the agent
workspace's ring sat 0.13-0.21px above its pivot. A rotating indicator is
therefore an inlined SVG path, centered in its viewBox at any pixel ratio. A
static icon is unaffected and stays a glyph. The details caret in
`components.css` dodges the same offset by swapping two glyphs instead of
rotating one.

**The agent's working indicator boils (Exh-s8yu).** Nothing rotates there:
while a run is sending or working, Modify's brush (paint-brush-household) is
redrawn three slightly different ways and cycled at 8 fps, the hand-drawn line
boil. It is the icon beside the conversation's status and in the **Working…**
notice in Use. Otherwise (idle, waiting on an answer, or an outcome in the
notice) the same places show the ordinary Phosphor glyph, so the hand-drawn
brush only ever means "working". The frames are baked
by the icon build (`web/icons/boil.mjs`) from the pinned `@phosphor-icons/core`
drawing with seeded noise, so every build writes the same bytes, into
`phosphor/paint-brush-household-boil.svg`: the three frames side by side as a
filmstrip, one 256-unit cell apart, behind a viewBox that shows one cell.
`modify.tmpl` inlines it with `{{inlineSVG …}}`, so no script holds path data
and the icon takes `currentColor`. `modify-shell.css` slides the strip a whole
cell at a time with one `steps(3)` animation, and swaps it with the glyph,
both keyed on `#modify-mode[data-run]`.
One animation is what makes "exactly one frame shows" hold at every instant;
three per-frame visibility animations leave a gap at each hand-off that WebKit
renders as a blank frame. This is the only boiling icon; a new one is another
`bakeBoil` call in `web/icons/build.mjs`, never frames drawn in the browser or
shipped as raster.

## 10. Auth

Two credentials, checked in that order by one `chi` middleware:

- **A session cookie**, when the deployment has a login (below). Browser requests
  carry it automatically, and the session is looked up per request.
- **A static bearer token** (`AUTH_TOKEN`) otherwise — the API/CLI credential, and
  the only credential a single-user instance has. With no login configured this is
  exactly the check it has always been, with `owner_id` fixed at `1`.

A server-rendered page embeds whichever of these the *request* earned, never the
process's token unconditionally: with a session, none — the cookie authenticates
the page's own fetches, and an embedded token would survive the logout that
deletes the session; with no identity provider, the static token as before. See
`security.md` §1.5.

**Login is optional (av-30rj, av-q30x, av-rzvf).** Three supported ways to put one
in front of an instance, and none is more official than the others:

- **At the operator's reverse proxy.** Authelia, Tailscale, oauth2-proxy, or plain
  basic auth gate the request before it reaches the app. Nothing is configured in
  Exhibit — consistent with TLS and proxying already being the operator's (§12).
  Gate the *app* origin; the render origin serves shares to people with no account.
- **Exhibit's own accounts** — the path that needs nothing else running, and the
  reason a self-hoster no longer has to stand up an identity server to close
  their instance or to give a second person a library.
  `golang.org/x/crypto/bcrypt` is the only dependency it adds. Accounts are rows
  in `users` with a nullable `password_hash`, provisioned by the operator
  (`server user add` / `user passwd`) rather than by self-registration, so there
  is nothing to verify and no reset mail — and therefore no SMTP in the config
  surface. `LOGIN_USERNAME` / `LOGIN_PASSWORD_HASH` remain as the bootstrap and
  break-glass credential. Either way the operator supplies a bcrypt hash rather
  than a password the service hashes for itself, because hashing a plaintext the
  environment already holds beside it protects nothing.
- **An OIDC provider**, via three env vars (`OIDC_ISSUER`, `OIDC_CLIENT_ID`,
  `OIDC_CLIENT_SECRET`). Authorization Code + PKCE, with every endpoint and signing
  key discovered from the issuer's `/.well-known/openid-configuration` — discovery
  is what makes "any provider" configuration rather than code. Libraries are
  `coreos/go-oidc/v3` + `golang.org/x/oauth2`, the conventional Go pairing and both
  generic; **no vendor SDK is in `go.mod`**, and a different provider is a
  constructor implementing `auth.IdentityProvider`'s two methods.

The provider is exchanged **exactly once**, at `/auth/callback`, for a session of
our own: an opaque random id in an `HttpOnly`, `SameSite=Lax`, app-origin-only
cookie, looked up per request against a `sessions` row. Per-request verification of
a provider-signed token is the API-token pattern and the wrong default here — it
puts a network check in the request path and makes logout impossible, since a
signed token outlives any decision to revoke it. `/auth/logout` deletes the row, so
the credential dies on the next request. Full rationale and the cookie's origin
constraint: `architecture.md` §3.8.

The local credential ends at the same session, through the same call — it is a
second login *path*, not a second session mechanism, and deliberately not an
`IdentityProvider` implementation (that interface is redirect-based; a form post
has no authority to redirect to and no code to exchange). What keeps it small
enough to justify owning passwords at all is that accounts are
operator-provisioned: no self-registration, so nothing to verify; no
self-service reset, so no reset mail and therefore no SMTP; and an admin who
can always reset a forgotten password, so nobody is locked out. bcrypt's cost is
also the rate limiting.

## 11. Future: Chrome extension

For importing artifacts that live inside chat UIs (claude.ai, ChatGPT) rather than on
disk: a Manifest V3 extension with a content script that reads the rendered artifact's
HTML from the page DOM and `POST`s it to `/api/artifacts`. The service API must allow the
extension's origin via CORS. This is the eventual answer to the browser-chat ingest gap
and replaces any need for a CLI tool.

## 12. Deployment

**Image:** multi-stage Docker build — build with the Go toolchain (and Node only to
bundle frontend assets), then copy the server and the checksum-pinned Pi Bolt
release into Debian bookworm-slim. Pi Bolt requires glibc; the final image has
CA certificates and no Node/npm. Each agent conversation runs a native Pi
subprocess with Exhibit's runtime-loaded TypeScript extensions.

**TLS / reverse proxy: the operator's, not ours.** We don't ship or require a proxy.
The service serves plain HTTP on a bound port; whatever sits in front (Caddy, Traefik,
nginx, a cloud load balancer) terminates TLS and routes hostnames. The product's only
requirement here is an origin-separation one, expressed as config:

- The app reads `APP_ORIGIN` and `RENDER_ORIGIN` (e.g. `https://artifacts.example.com`)
  and builds all artifact URLs, share links, and per-artifact CSP from `RENDER_ORIGIN`.
  Serving artifacts from a **different origin** than the app is what the security model
  needs (§4); how that origin resolves to a host and cert is the deployer's setup.
- *Baseline (simple):* point two hostnames at the container — the app and one render
  origin. Combined with opaque-origin sandboxed iframes (§4), this already isolates
  artifacts from the app and from each other. No wildcard cert needed.
- *Hardened (optional):* per-artifact subdomains `<id>.artifacts.example.com` for
  defense-in-depth. The service routes them if the operator points wildcard DNS + a
  wildcard cert at it — but provisioning that wildcard is the operator's job, not part of
  any release. Baseline is enough for single-user/trusted use.

Document the *requirement* ("serve the app and render origin as two hostnames; terminate
TLS however you like") and include a sample proxy snippet or two as a convenience clearly
labeled as examples — not as a shipped component.

**Backup / replication via Compose (the §earlier discussion):** the app always opens the
same plain SQLite file; replication is a sidecar, selected at deploy time.

```yaml
services:
  app:
    image: exhibit
    volumes: [ data:/data ]            # opens /data/app.db in both modes
    environment:
      - REPLICATION=${REPLICATION:-off}

  litestream:
    image: litestream/litestream
    profiles: ["replication"]          # only with --profile replication
    volumes:
      - data:/data
      - ./litestream.yml:/etc/litestream.yml
    environment: [ LITESTREAM_ACCESS_KEY_ID, LITESTREAM_SECRET_ACCESS_KEY ]
    command: replicate

  minio:                               # OPTIONAL convenience only — not shipped as part
    image: minio/minio                 # of the product; a deployer's local S3 target.
    profiles: ["replication-local"]    # Any S3-compatible bucket works just as well.
    command: server /data --console-address ":9001"
    volumes: [ minio:/data ]

volumes: { data: {}, minio: {} }
```

- `docker compose up` → app only, single SQLite file, nothing else. *Easy setup.*
- `docker compose --profile replication up` → adds Litestream streaming the WAL to the
  configured bucket. *Safety.* Make this profile run Litestream as the **supervisor** of
  the app (`litestream replicate -exec`) so a fresh/empty volume auto-restores from the
  last backup before the app starts — backup without auto-restore is only half the safety
  story.
- `--profile replication-local` adds MinIO so the whole thing is self-contained for
  homelab use — purely a convenience for operators without an existing bucket.

This Compose file is a **documented example**, not a shipped product surface. What you
release is the image and its config contract (origins, data volume, optional Litestream
env); operators compose it into their own infrastructure.

Set expectations in docs: Litestream is single-writer **async backup / point-in-time
restore**, not live high availability. If a deployer truly needs hot failover, that's
Turso/libSQL territory and a larger commitment — out of scope for the default product.

## 13. Build-time vs runtime dependencies

- **Runtime (shipped):** the Go binary + embedded assets, SQLite (embedded), the
  pinned native Pi Bolt release and glibc (§1 "Agent harness"), CA certificates, and a
  mounted data volume. That's the whole product surface.
- **Runtime (operator-supplied, optional):** a TLS-terminating proxy of their choice,
  Litestream + an S3-compatible bucket (or MinIO) for backup, a Chromium thumbnail
  worker. None of these are part of a release — they're things a deployer adds around
  the image.
- **Build-time only:** Go toolchain, Node + esbuild (to bundle CodeMirror and vendor
  the Phosphor icon, brand font and htmx assets — see `build_assets.md`), python3 +
  fonttools/brotli (to subset the Phosphor font to the `web/icons/icons.txt`
  registry — see `build_assets.md` §6 — and to instance the self-hosted Fraunces
  font, `web/fonts`, `build_assets.md` §8), `goose` (migrations are embedded
  and run from the binary). Dev-only: golangci-lint (`make lint`, not vendored) and
  ESLint for the editor workspace (§5).

The deliberate outcome: in production it's one small image and one process by default,
with safety and richness added as opt-in Compose profiles — matching the spec's promise
that the easy path and the serious path share almost all of the same system.

One workspace commits its encoded output: `web/hero-art/images/` holds the responsive
sign-in hero paintings (WebP/AVIF) and a manifest. `design_files/` is dockerignored and
the Node stage has neither the lossless masters nor the matting dependencies, so the
build cannot re-encode them; `web/hero-art/build.mjs` copies the files and fails when
any size differs from the manifest. The encoder (`sharp`) lives outside `web/` in
`design_files/brand-refresh/tools/hero-export`, whose `npm run check` guards against
byte drift. See `build_assets.md`.

The Node-built assets (CodeMirror bundle, Phosphor Icons, htmx) are generated into
`internal/api/assets/` at build time and **not** committed to git. See `build_assets.md`
for the workspace layout, the `scripts/build-assets.sh` entrypoint, and how the
Dockerfile's Node stage feeds `go:embed`.
