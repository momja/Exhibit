# Technical stack

## 1. Stack at a glance

Jigsmith runs as one Go service with embedded assets, SQLite and gzip
response compression. Keep the default install self-contained.
[Architecture](architecture.md) explains ownership and data flow.
[go.mod](../go.mod) pins Go dependencies.

When [hosted actions](hosted-actions.md) are enabled, the server starts a
worker subprocess on demand. The pinned QuickJS reactor runs in wazero.
Only the worker instantiates it. Core validates the single record effect.

The optional [iPhone and iPad companion](../ios/README.md) uses Swift 6,
SwiftUI, WidgetKit and App Intents. Xcode builds both products from the
checked-in project. No Swift tooling is needed for the Go service. Go owns
[Home Screen definitions and projections](home-widgets.md). Both clients
consume the same fixtures.

## 2. HTTP

Both [routers](../internal/api/api.go) use chi with `net/http` handlers.
The compressor checks an explicit content-type list. Preserve
`Accept-Encoding` preferences (including `gzip;q=0`) and streaming flushes.

## 3. Data layer

[SQLite](../internal/store/sqlite.go) uses the pure Go `modernc.org/sqlite`
driver, WAL, foreign keys and FTS5.

Goose runs embedded migrations at startup. **Before a migration PR**,
fetch and rebase on `origin/main`, then recheck the number. Choose the next
three-digit version above all upstream and deployed versions. Check
[SQL files](../internal/store/migrations/) and Go registrations in
[migration_repair.go](../internal/store/migration_repair.go) and
[migration_origins.go](../internal/store/migration_origins.go). Reusing a
number silently skips the new migration. Filling a gap below the latest
version can block startup. Record how account deletion handles each new
table in [accountTables](../internal/store/sqlite_account_test.go).
Test fresh installs and upgrades with
`go test ./internal/store`.

Mobile uses 066 for device grants, 067 for Home Screen history, consent,
receipts and state generations, and 068 for the last successful scheduled
refresh. See [deployment and recovery](mobile.md#rollout-and-rollback).

[Portable themes](designs/portable-ui.md) use 069–071, after mobile.
Keep 059–061 and 063–065 free for existing preview databases.

[blob.Store](../internal/blob/blob.go) defaults to disk. `BLOB_S3_BUCKET`
selects [S3 via minio-go](../internal/blob/s3.go). Keep buffering bounded
to one 5 MiB part, report missing objects at `Get` with `fs.ErrNotExist`,
and make deletion idempotent on both backends.

## 4. Renderer

[Render](../internal/render/render.go) serves dynamic HTML with
`Cache-Control: no-store` on a separate origin. Preserve the opaque
`sandbox="allow-scripts"` frame, per-artifact CSP and Permissions Policy.
Inject storage, asset redirects and applicable bridges before artifact
scripts. See [isolation rules](security.md#1-isolation-two-origins-and-an-opaque-sandbox)
for browser restrictions.

## 5. Source editor

[CodeMirror 6](../web/editor/editor.js) is bundled by esbuild. Use
`ArtifactEditor.mount(textarea)` and its handle for focus, validation,
content and read-only state. Lint with `npm --prefix web/editor run lint`.

## 6. Web Storage

Keep the [storage shim](architecture.md#6-render--state-data-flow) in
`internal/render/render.go`. Apply remote changes and `clear()` to the
original cache object so future syncs reach the same `localStorage` map.
Omit `storageArea` from synthetic events because the shim is a plain object.
Only framed renders replace `sessionStorage`.

## 7. Ingest

[ScanDoc](../internal/scanner/scanner.go) parses HTML with `x/net/html`.
JavaScript fetch and import literals give incomplete hints. Reuse
`scanner.FetchRefs` for [snapshot](../internal/snapshot/) payload discovery.
The renderer redirects fetches by resolved URL. Module imports bypass
`window.fetch`, so the same redirect cannot handle them.

## 8. Link previews

Optional `CHROMIUM_CDP_URL` connects chromedp to an external Chromium.
[Share snapshots](../internal/ogsnap/) need an isolated browser context
restricted to the render origin. Fall back to the logo card.

## 9. Gallery UI

Follow [UI components](ui-components.md) for Go templates, native modules,
htmx, Stimulus, self-hosted Phosphor icons and browser tests. Product copy
comes from JSON [message catalogs](messages.md), with locale-aware plurals,
numbers, dates and lists (`golang.org/x/text` on the server, `Intl` in the
browser).

[Portable themes](designs/portable-ui.md) use the gallery token palette and a
scoped stylesheet for artifacts. Render both light and dark browser theme
colors for the resolved theme and update them when a theme is saved.

## 10. Authentication

Local bcrypt accounts and OIDC use Jigsmith sessions. Hosted deployments can
use Clerk. Derive page authority from [pageCredentials](../internal/api/pagecredential.go).
Only the single-user setup without login embeds the static token.

## 11. Agent runtime

[Pi](agent.md#how-pi-fits-the-architecture) runs as a native RPC subprocess
per session with runtime-loaded TypeScript extensions. Update its version
and archive checksums together in the [Dockerfile](../Dockerfile) after
running the real-Pi compatibility suites.

## 12. Deployment

The operator terminates TLS and routes distinct `APP_ORIGIN` and
`RENDER_ORIGIN` hostnames. Preserve a single SQLite writer; only [reads run
concurrently](architecture.md#33-store-interface). Litestream
provides optional asynchronous backup. See [deployment](deployment.md)
§§5–7 for proxy, backup and blob setup.

## 13. Build and runtime dependencies

Run `make build` to generate assets before Go embeds them. Node and Python
with fontTools and Brotli are build dependencies. The runtime image includes
Go binaries, Pi Bolt, glibc and CA certificates. Keep generated
`internal/api/assets/` out of Git. See [asset builds](build_assets.md)
for workspaces and the committed hero images.
