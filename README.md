# Jigsmith

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/brand/jigsmith-logo-dark.svg">
    <img src="docs/brand/jigsmith-logo.svg" alt="Jigsmith" width="360">
  </picture>
</p>

> [!WARNING]
> This is in very early development and there will be future breaking changes.
> If you want to start using now, beware there are risks. Do not trust it to persist your data.

Jigsmith is a personal gallery for your self-contained web tools. The little HTML micro-apps that can make your life a little better.

Save, organize, search, and re-run single-file HTML+JS tools. Each artifact runs in a sandboxed iframe on an isolated origin with a per-artifact Content Security Policy. State written to `localStorage` syncs through the server, so simple 'serverless' tools share one data state across all your devices (`sessionStorage` stays ephemeral, as it should be).

<p>
  <img src="docs/screenshots/readme/gallery-light.webp" width="49%" alt="The Starred gallery in light mode: three artifacts on a shelf, each with a live widget or tile">
  <img src="docs/screenshots/readme/gallery-dark.webp" width="49%" alt="The Starred gallery in dark mode">
</p>

<p>
  <img src="docs/screenshots/readme/artifact-detail.webp" width="49%" alt="An artifact running in its sandboxed frame, with the artifact toolbar below it">
  <img src="docs/screenshots/readme/public-share.webp" width="49%" alt="A public share of an artifact, with the made with Jigsmith bar above it">
</p>

## iPhone and iPad

[Jigsmith for iOS](ios/README.md) connects to an HTTPS Jigsmith server.
Start with a template or ask the agent for a tool. Review what its native
Home Screen widget can read and change before allowing it on each device.
A tap uses the same saved data as the full tool in the browser. The
[server upgrade guide](docs/mobile.md) covers deployment and revocation.

## Quick start

### Set up with an agent

Copy this into a coding agent with terminal access:

```text
Clone https://github.com/momja/Jigsmith.git (or reuse an existing checkout), read
README.md and docs/deployment.md, then ask me how and where I want to deploy:
Docker Compose or running from source. Wait for my choice before
installing dependencies or deploying. Then follow the relevant instructions,
carry out the setup, verify it works, and show me how to open Jigsmith and start
using it.

Use docs/deployment.md as the reference for environment variables. Explain which
settings I need and help me save them in a local configuration file that the
chosen deployment actually loads. Have me enter any values you need from me in a
local editor or the deployment's secret settings, never in chat. Keep secrets
out of Git and preserve any existing configuration and data.
```

### Set up manually

The fastest way to run Jigsmith is Docker Compose. Read **[docs/deployment.md](./docs/deployment.md)**.

The rest of this section is for building and running **from source** for
development.

### Prerequisites

Building and running from source needs three tools that aren't installed by default
on most systems:

| Tool | Version | Why |
|------|---------|-----|
| [Go](https://go.dev/dl/) | 1.25+ | Compiles the server. |
| [Node.js](https://nodejs.org/) + npm | 22+ | Bundles assets (such as [CodeMirror](https://codemirror.net/), [Phosphor](https://phosphoricons.com/)) at build time via `make assets`. |
| [Pi Bolt](https://github.com/opensec-git/Pi-Bolt) | see `PI_BOLT_VERSION` in the `Dockerfile` | Native Pi agent spawned per chat session; no Node runtime required. Install the matching release and set `PI_BIN=pi-bolt` if it is not named `pi`. The Docker image supplies both names. Without it the server starts but every agent feature fails. |

`make` is also required.

The image pins Pi Bolt **1.6.0** (Pi **1.10.0**) and verifies its release archive.
For source installs and the agent integration tests, follow
[Pi runtime compatibility](docs/agent.md#pi-runtime-compatibility).

Optional:

- [`golangci-lint`](https://golangci-lint.run) — only for `make lint` (see [Linting](#linting)).

```bash
# Build and run (first build bundles CodeMirror and Phosphor assets)
make build && ./bin/server

# Or for development:
make assets && go run ./cmd/server

# Open the gallery
open http://localhost:8080
```

With no env vars set it defaults to `localhost` origins and a `dev-token` auth
token, which is fine locally. Set `AUTH_TOKEN` and the origins before exposing it
to a network — see [docs/deployment.md](./docs/deployment.md) for the full
configuration reference.

## Use your own agent

When your operator enables MCP, you can connect an external agent to your own
library from **Settings → Connected agents**. The panel shows the endpoint address
and a ready-to-run Claude Code command before you issue any token. Copy the
command, or replace `<MCP_URL>` below with the address shown there:

```bash
claude mcp add --transport http jigsmith <MCP_URL>
```

Then run `/mcp` in Claude Code, choose **Authenticate**, and approve the connection
in your browser. Other MCP clients connect to the same URL and sign in the same
way. You approve access to your whole library; revoke the connection any time in
Settings. As a fallback, use **For clients without browser sign-in** in Connected
agents to issue a copy-once token and configure an `Authorization: Bearer` header
(Exh-17a5).

See [External agents (MCP)](./docs/agent.md#external-agents-mcp) for tools and
limits. Operators enable the optional service using
[the deployment guide](./docs/deployment.md#53-optional-remote-mcp-service).

## Building

```bash
make build       # produces bin/server
make test        # go test ./...
make run         # go run ./cmd/server
make lint        # golangci-lint run ./...
```

### Linting

`make lint` runs [golangci-lint](https://golangci-lint.run) (config in
`.golangci.yml`). The linter is **not** vendored or embedded, so install it
yourself once:

```bash
go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.6.0
# ensure $(go env GOPATH)/bin is on your PATH, then:
make lint
```

See the [official install guide](https://golangci-lint.run/welcome/install/) for
alternatives (Homebrew, the install script, CI setup).

## API

The full HTTP API reference — every route plus the ingest, network-allowlist,
state (cross-device sync), collection/tag, agent, sharing, and render-surface
flows — lives in [docs/api.md](./docs/api.md).

## Security model

Full stance — CSP, vendoring, clipboard/file defaults — in [docs/security.md](./docs/security.md). In brief:

- Artifacts run in the visitor's browser, never on the server. The server stores and serves a file.
- The render origin is separate from the app origin — artifact code cannot read app cookies, real-origin storage, or make authenticated same-origin requests.
- Each artifact has a `network_allowlist` (JSON array of origins). The render surface generates a `Content-Security-Policy` from this list. Everything else is blocked by the browser.
- The static scan at ingest time is transparency, not enforcement — it surfaces the network footprint for approval. The CSP is the wall.

## Storage

- **Metadata, search, state, shares:** SQLite (`data/app.db`), WAL mode, FTS5 for full-text search. Migrations run automatically on startup via goose.
- **Artifact bodies:** filesystem (`data/blobs/`). The `Blob` interface (`internal/blob/blob.go`) is designed to swap in S3/MinIO later without touching callers.

## Debug mode

Set `DEBUG=1` (or `LOG_LEVEL=debug`) to enable verbose, leveled logging for test
environments. In debug mode every HTTP request is logged with the remote
address, response size, query string, and request id, and the ingest/render/
store/blob/scanner/snapshot seams emit trace-level detail — artifact creates,
state writes, CSP built per artifact, scanned origins, and snapshot asset
fetches. At the default `info` level the service stays quiet except for a one
line per request (promoted to `warn` on 4xx and `error` on 5xx) and lifecycle
events. Logs are structured text via `log/slog` to stdout.

## Project layout

```
cmd/
  server/        main entry point
  jigsmith-mcp/  Optional remote MCP service
  mockllm/       serves internal/mockllm as a standalone process
internal/
  agent/         Pi sidecar session manager + jigsmith tools extension (ext/jigsmith.ts)
  agentguidance/ Artifact and widget instructions shared by Pi and MCP
  agentscope/    Pi session credentials and persisted library-grant token helpers
  api/           HTTP handlers, router, middleware, gallery + agent chat pages
  blob/          Blob store interface + filesystem implementation
  color/         Brand color constants
  mcpserver/     MCP tools and Streamable HTTP transport; writes use the core API
  mockllm/       Deterministic OpenAI-compatible stand-in LLM for agent tests
  render/        Render surface handler (CSP, state inlining, render preamble + snippet injection)
  scanner/       Ingest scanner (extracts network origins from HTML, base-aware)
  secrets/       AES-GCM sealing for BYO agent API keys
  snapshot/      URL-ingest asset vendoring (bounded fetch, HTML/CSS inlining, <base href>)
  store/         Store interface, SQLite implementation, migrations
web/          Build-time asset workspaces (see docs/build_assets.md)
  editor/        CodeMirror editor bundle (esbuild)
  icons/         Phosphor Icons vendoring
scripts/
  build-assets.sh  Builds web/* workspaces into internal/api/assets/
```
