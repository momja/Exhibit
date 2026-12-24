# Jigsmith — Deployment

> [!WARNING]
> Jigsmith is in very early development. Breaking changes are likely, and there
> is no guarantee of upgrade compatibility. Use at your own risk.

## 1. Run it

Clone the repo:

```bash
git clone https://github.com/momja/Jigsmith.git
cd Jigsmith
```

Then run it with Compose:

```bash
docker compose up
```

or configure your origins (auth token is currently a placeholder. It's required but does not actually authenticate):

```bash
AUTH_TOKEN=changeme \
APP_ORIGIN=https://app.example.com \
RENDER_ORIGIN=https://artifacts.example.com \
docker compose up
```

Open `APP_ORIGIN`. Two ports: `8080` is the gallery/API, `8081` is where artifacts
render — they must be different origins (put them on different hostnames behind
your proxy; see [Reverse proxy / TLS](#5-reverse-proxy--tls)). Any of the env vars
below can be set the same way; omit them all and it defaults to `localhost`
origins and a `dev-token` auth token, which is fine for trying it out locally.

## 2. Configuration

Env vars, all optional except `AUTH_TOKEN`.

> [!NOTE]
> **Self-hosted authentication is the default; Clerk is opt-in.** A fresh instance
> with no authentication configuration creates a local `admin` account with
> password `changeme`; change it after first login. You can use local accounts or
> configure your own OIDC provider without a Clerk account, keys, or service.
> See [Logging in](#3-logging-in-optional). `AUTH_TOKEN` is a separate API credential.


| Variable | Default | Meaning |
|----------|---------|---------|
| `AUTH_TOKEN` | `dev-token` | API bearer token — **change this** |
| `APP_ORIGIN` | `http://localhost:8080` | Public URL of the gallery/API |
| `RENDER_ORIGIN` | `http://localhost:8081` | Public URL of the artifact renderer (must differ from `APP_ORIGIN` — see [why](./architecture.md#4-trust-boundaries)) |
| `HOSTED_ACTIONS` | `0` | Set to `1` for [approved actions](hosted-actions.md). Uses a lazy worker and disables direct Modify state writes instance-wide. Each app and agent needs approval in Edit. |
| `MCP_URL` | *(unset)* | Public URL of the optional MCP service; enables the core OAuth authorization server and shows the copyable address and Claude Code command in Settings → Connected agents, with token issuance as the fallback for clients without browser sign-in. Unset disables OAuth and issuance and hides the section unless grants remain for revocation. This does not start the MCP service; see [§5.3](#53-optional-remote-mcp-service) |
| `MOBILE_DISABLE_ENROLLMENT` | `false` | Stop new [mobile enrollments](mobile.md) without interrupting existing grants |
| `MOBILE_DISABLE_WRITES` | `false` | Pause new Home Screen actions. Reads and receipt checks remain available |
| `MOBILE_LEGACY_PAIRING` | `false` | Permit short-lived operator codes on a private legacy instance without login |
| `MODIFY_ATTACHMENTS_ENABLED` | `false` | Opt in to new Modify conversation file staging and sends (private PNG/JPEG/WebP and TXT/Markdown/CSV/JSON references). Fail-closed boolean; off hides the picker and refuses new file sends while History reading and removal remain available. Set only after deciding the image-screening policy in [§4.2](#42-screening-agent-messages-usage-policy-guardrail) |
| `JIGSMITH_LEGACY_NO_LOGIN` | unset | Set to `1` only to suppress local account bootstrap for a protected, no-login legacy server. Everyone reaching it has owner access |
| `DATA_DIR` | `./data` | Where the SQLite DB lives, and the artifact bodies too unless `BLOB_S3_BUCKET` is set |
| `ADDR` | `:8080` | App listen address |
| `RENDER_ADDR` | `:8081` | Render listen address |
| `SINGLE_LISTENER` | `false` | Serve both origins from `ADDR` alone, choosing between them by the request's `Host` header. For platforms whose proxy routes by port and cannot map two hostnames to two ports (Fly.io); see [§5.1](#51-one-port-two-hostnames). Accepts `true`/`1`/`yes`/`on`. `RENDER_ADDR` is unused when it is on |
| `MAX_REQUEST_BODY_BYTES` | `33554432` (32 MiB) | The global request-body ceiling, in bytes. OAuth POST endpoints additionally cap bodies at 64 KiB before parsing. A bigger one is refused `413` before it is read. The default fits a snapshot that vendored a wasm runtime, exported and pasted back, with room to spare. A write peaks at about ten times its size in memory, so lower it on a small machine. Anything but a positive number is a **startup failure**; there is no value that turns the limit off |
| `LOG_LEVEL` / `DEBUG` | `info` | `debug`/`info`/`warn`/`error`; `DEBUG=1` forces debug |
| `PI_BIN` | `pi` | Path to the AI agent executable. The Docker image ships pinned Pi Bolt under `pi` and `pi-bolt`; source installs may set an absolute path or `pi-bolt` |
| `AGENT_THINKING_LEVEL` | `medium` | Thinking baseline: `off`, `minimal`, `low`, `medium`, `high`, `xhigh`, or `max`. Hosted/platform sessions use only this setting. BYOK owners may override it in Settings → Agent. Invalid values fail startup; Pi adjusts valid levels to the model's capabilities |
| `JIGSMITH_SECRET` | auto without connectors | Stable server secret for agent keys, connector keys, OAuth client IDs and Home Screen references. With connectors enabled, supply at least 16 random bytes or use the file setting below. |
| `JIGSMITH_SECRET_FILE` | unset | Alternative to `JIGSMITH_SECRET`. Path to a separate, existing 32-byte binary key file outside `DATA_DIR`. |
| `AGENT_API_KEY` | *(unset)* | The instance's **own** provider key for the AI agent. Unset = bring-your-own-key, the default and what every existing instance does. Set = platform mode; read [§4.1](#41-letting-the-instance-supply-the-agent-key-platform-mode) before you set it |
| `AGENT_PROVIDER` | *(unset)* | Which provider `AGENT_API_KEY` belongs to — `anthropic`, `openai`, `google`, `openrouter`, `opencode-go`. **Required** when the key is set; missing or unrecognized is a startup failure, not a surprise at the first session |
| `AGENT_MODEL` | *(unset)* | Model for platform-mode sessions. Optional — empty lets Pi select its authenticated default using the configured credential. Your choice, and never shown to users |
| `GUARDRAIL_PROVIDER` | *(unset)* | Pi provider id of the model that screens agent messages for usage-policy violations. Unset (all three `GUARDRAIL_*`) = no guardrail; see [§4.2](#42-screening-agent-messages-usage-policy-guardrail) |
| `GUARDRAIL_MODEL` | *(unset)* | That model's id: a classifier such as `jev-latest` or any chat model. Required with the other two |
| `GUARDRAIL_API_KEY` | *(unset)* | Key for the guardrail's provider, separate from the agent's. Setting only some of the three is a startup failure |
| `AGENT_SPEND_CAP_OWNER_CENTS` | *(unset)* | Per-owner agent budget, calendar month (UTC). See [§4.1](#41-letting-the-instance-supply-the-agent-key-platform-mode) — platform mode requires at least one cap |
| `AGENT_SPEND_CAP_SESSION_CENTS` | *(unset)* | Per-conversation agent ceiling (its whole lifetime) |
| `AGENT_SPEND_CAP_INSTANCE_CENTS` | *(unset)* | Everything the instance pays for per calendar month — the backstop; guardrail spend included |
| `INFERENCE_ENABLED` | `false` | Lets artifacts call AI through `window.jigsmith.ai` (experimental). Uses the agent's provider configuration and, in platform mode, its owner/instance spend caps — one of which is then required. See [inference.md](inference.md) |
| `INFERENCE_MODEL` | *(unset)* | Chat model for artifact `complete()` calls; required in platform mode with inference on |
| `INFERENCE_DECISION_MODEL` | *(unset)* | Classifier model for artifact `decide()` calls; unset makes `decide()` unavailable |
| `INFERENCE_MOCK_URL` | *(unset)* | Tests and demos only: every artifact-AI provider request goes to this mock server |
| `AGENT_SPEND_CAP_TURN_SECONDS` | *(0)* | Wall-clock ceiling on one agent turn; the fallback for a response that never reports usage until it ends |
| `LOGIN_USERNAME` | *(unset)* | Names an account for the bootstrap / break-glass login — how you get in on an empty instance, or after losing a password. Accounts themselves are created with the `user add` subcommand, not here; see [§3.2](#32-log-in-with-a-username-and-password) |
| `LOGIN_PASSWORD_HASH` | *(unset)* | The **bcrypt hash** of that password, not the password. Produce it with the `hash-password` subcommand. Set with `LOGIN_USERNAME`; it stays accepted for that account for as long as both are set (§3.2) |
| `OIDC_ISSUER` | *(unset)* | Identity provider to delegate login to. Unset = no OIDC |
| `OIDC_CLIENT_ID` | *(unset)* | Client id registered at that provider — required when `OIDC_ISSUER` is set |
| `OIDC_CLIENT_SECRET` | *(unset)* | Client secret, if your provider issues one |
| `PUBLIC_MODE_ENABLED` | `false` | Publishes this instance's library for reading without a credential. Accepts `true`/`1`/`yes`/`on`; anything unrecognized is read as off |
| `PUBLIC_INSTANCE_NAME` | *(unset)* | What this instance calls itself |
| `PUBLIC_INSTANCE_DESCRIPTION` | *(unset)* | One line about it |
| `PUBLIC_OWNER_ID` | `1` | Whose library the instance publishes — every artifact query filters on an owner, so a public instance has to name one. `1` is the owner a single-user library is already filed under |
| `EMBED_ORIGINS` | *(unset)* | Restricts who may put a **share** in an iframe to `APP_ORIGIN` plus these. Origins separated by commas or spaces; an entry that is not an origin is a startup failure rather than a silent drop. Unset = any site may frame a share, which is what a public link is for; `/a/:id` and `/w/:id` are framed by your gallery alone either way |
| `SHARE_ATTRIBUTION_ENABLED` | `false` | Opt-in top bar on anonymous `/s/:shareID` artifact pages. Fail-closed boolean (`true/1/yes/on` enable; unset, false or invalid values disable). Owners override per artifact with `share_attribution`: `inherit`, `show`, `hide` in the share panel or PATCH API. |
| `CHROMIUM_CDP_URL` | *(unset)* | DevTools endpoint of a headless Chromium (`ws://chrome:9222`, or `https://`/`wss://` behind a TLS proxy) that server features share. Today it draws each share link's preview image from its widget. Unset = no browser, and every link preview shows the Jigsmith logo card. A value that is not a `ws(s)://` or `http(s)://` URL is a startup failure (below) |
| `BLOB_S3_BUCKET` | *(unset)* | Store artifact bodies in this S3-compatible bucket instead of on disk. Unset = filesystem under `DATA_DIR`, exactly as before (§7) |
| `BLOB_S3_ENDPOINT` | AWS S3 | The bucket's API host, with an optional scheme: `http://localhost:9000`, `https://minio.example.com`, or a bare host. **Without a scheme, TLS is assumed** |
| `BLOB_S3_REGION` | *(unset)* | Region, when your provider needs one. MinIO does not |
| `BLOB_S3_ACCESS_KEY_ID` | *(unset)* | Access key. Leave both keys unset to use the ambient AWS credential chain (env vars, `~/.aws/credentials`, instance role) |
| `BLOB_S3_SECRET_ACCESS_KEY` | *(unset)* | Secret key |
| `BLOB_S3_PREFIX` | *(unset)* | Key prefix, if the bucket holds something else too |
| `ENTITLEMENTS_ENABLED` | `false` | Whether per-owner limits are in use on this instance. Unset = off, and every account is unlimited exactly as before (§9). Accepts `true`/`1`/`yes`/`on` and their opposites; anything else is a **startup failure** rather than a guess, because guessing "off" here means no limits at all |
| `ENTITLEMENTS_DEFAULT_STORAGE_BYTES` | *(unset)* | The storage ceiling for an account with no entitlement of its own, in bytes. **Required** when limits are on — the server refuses to start without it rather than boot with every account unlimited |
| `ENTITLEMENTS_DEFAULT_PLAN` | *(unset)* | A label for accounts on that default. Display only; no limit is ever read out of a plan name |

The four `PUBLIC_*` variables are read at startup and surfaced at
`GET /api/settings/public`, which answers `{"name", "description"}` with no
authentication when `PUBLIC_MODE_ENABLED` is on, and `404`s when it is off — an
instance that has not opted in does not name itself to a stranger.

**What turning it on actually opens.** Exactly two reads, to a request carrying
no credential at all: `GET /api/artifacts` and `GET /api/artifacts/:id`, scoped
to `PUBLIC_OWNER_ID`'s library. Nothing else changes. Every mutating method
still requires the token or a session — a visitor cannot create, edit, or delete
anything — and so does every other read, including artifact state, agent
transcripts, tags, collections, shares, and the agent's provider key.

**What a visitor does not get: your data inside the tools.** An artifact opened
by an unauthenticated visitor renders with **no state inlined and no state
saved** — it boots empty, and anything it stores lives only until they close the
tab. A tool of yours that tracks runs shows a stranger an empty tracker, not
your runs, and its gallery tile shows its empty state. This is the conservative
default, not a per-artifact choice: publishing a library is one environment
variable, and it should not also publish everything the library's tools hold.
If you *want* a link that carries your data with it, that is what a share
(`/s/:id`) is — a decision you make one artifact at a time, and it still renders
as you see it.

**Restricting who may frame a share (`EMBED_ORIGINS`).** A share is a public
link, so by default any site may put one in an iframe — your landing page can
show a real, running artifact from your instance with nothing configured here.
Set this when you want that narrowed to sites you name:

```
EMBED_ORIGINS=https://example.com,https://blog.example.com
```

With it set, a share may be framed by your app origin and those two, and every
other site gets a browser refusal and a broken frame. Commas or spaces,
whichever you prefer. Each entry must be a bare origin — scheme, host, and a
port only when it is not the default — because the values go straight into a CSP
directive, where a trailing path would be path-matched and mean something
narrower than it reads as. `https://example.com/embed`, `example.com` and
`https://*.example.com` are all refused **at startup**, named in the error,
rather than dropped: a dropped entry would leave you looking at a broken frame
on a site you believe you configured.

It reaches **shares only** — `/s/:shareID`, the render document that carries no
credential and no viewer, and is already readable by anyone holding the link.
`/a/:id` and `/w/:id` inline a specific person's state and are framed by your
gallery alone, whether or not you set this.

**What the open default does not give away.** Framing a share grants the
framing site nothing beyond what the link already gave it. The artifact's
messages to its host are addressed to `APP_ORIGIN`, so a page on another origin
receives nothing from the frame — and a share embedded there cannot even save
state, because its write-through is addressed to a parent that is not the
framer. There is no session cookie on the render origin to be clickjacked, and
a share render holds no privileged control a stolen click could spend. This
header is the second lock on that door, not the first, which is why refusing
every framer by default would have cost every operator a lookup and bought
close to nothing.

**A headless browser (`CHROMIUM_CDP_URL`), and link previews of shares.**
Paste a share link into Slack, Discord, iMessage or anything else that unfurls
links, and the preview shows the artifact's title and a picture. With nothing
configured the picture is the Jigsmith logo card. To show the artifact's own
gallery tile instead, run a headless Chromium beside the service and point
`CHROMIUM_CDP_URL` at its DevTools port. Link previews are the first feature to
use that browser; any later one that needs a browser uses the same setting.

```
docker compose --profile chromium up -d chrome
CHROMIUM_CDP_URL=ws://chrome:9222
```

The value is the browser's address: `ws://` or `http://` for a plaintext
DevTools port, `wss://` or `https://` when a TLS proxy sits in front of it, or
a full `…/devtools/browser/…` address. A missing port means the scheme's
default. Over plaintext the host name is resolved to an IP address, since
Chromium answers DevTools requests only for an IP address or `localhost`.
Behind a TLS proxy, have the proxy send one of those as the `Host` header.

Each use of the browser runs in a browser context of its own, so features
share nothing inside it, restrictions included. Still, give Jigsmith a browser
of its own rather than one other software drives.

The browser loads the share's widget at `RENDER_ORIGIN/s/<id>/widget`, so it
must be able to reach `RENDER_ORIGIN` by that name. It is allowed to load
nothing else: every request the widget makes to another origin, from any page
or worker it starts, is refused by the browser's network stack, whatever the
artifact's allowlist says, so a widget that
fetches its numbers from elsewhere previews without them. This browser is
inside your network and its screenshots are public, which is why. Still, give
it no route to anything it does not need; that is a better wall than any check
in the service. Snapshots are drawn at most two at a time, and each one is
reused for ten minutes, so a link pasted into a busy channel costs one render.

What a preview carries is the artifact's **title** and its tile. Nothing else
from inside the artifact leaves. A link that is not live, whether revoked, a
grant's id, or never issued, previews as Jigsmith's name and logo and is
indistinguishable from any other dead link. A chat app that already unfurled a
link keeps its copy after you revoke it; that is outside any server's reach.

### Mobile deployment

Read the [upgrade and rollback procedure](mobile.md#rollout-and-rollback)
before upgrading an existing database. The website works with no mobile
clients. A phone needs a canonical HTTPS app origin, separate from the render
host, and a route to the app API that does not redirect it to a proxy login.
No MCP service, notification service or model is needed to use templates.

## 3. Logging in (optional)

Three supported ways to put a login in front of an instance. None is more
"official" than the others; pick whichever fits what you already run. Setting
none of them leaves the instance as it has always been: no login, no gate,
`AUTH_TOKEN` and a single owner.

Proxy auth ([§3.1](#31-authenticate-at-your-proxy)) secures a **single-user**
library — it is one door in front of one owner. The other two each give you as
many people with separate libraries as you like: accounts Jigsmith issues itself
([§3.2](#32-log-in-with-a-username-and-password)) or identities from your
provider ([§3.3](#33-delegate-login-to-an-oidc-provider)). Read
[§3.4](#34-running-it-for-more-than-one-person) before you offer anyone an
account either way — the pieces Jigsmith does not have yet are the ones that
matter operationally.

### 3.1 Authenticate at your proxy

Jigsmith already expects you to bring your own reverse proxy and TLS (§5), and
the same proxy is a perfectly good place to put authentication: Authelia,
Tailscale (or `tailscale serve`), oauth2-proxy, or plain HTTP basic auth all
work, because they gate the request before it ever reaches the app. Nothing
needs configuring in Jigsmith for this — leave `OIDC_ISSUER` unset and the
instance stays a single-user library behind whatever door you put on it.

Gate the **app origin**. The render origin serves artifacts and share links,
which are meant to be openable by people who have no account. With no login in
Jigsmith itself, the share panel hands out the render-origin link
(`RENDER_ORIGIN/s/<id>`), so public sharing works through this setup unchanged.
If you also turn on a Jigsmith login behind the same proxy, the panel hands
out `APP_ORIGIN/s/<id>` instead (mct-r8if); leave `/s/*` on the app origin
outside the proxy's login so visitors without an account can follow it.

### 3.2 Log in with a username and password

The path that needs nothing else running. Accounts live in Jigsmith's own
database, so you can have one or several, and you create them yourself — there
is no registration form and no email anywhere in this.

![The login page](screenshots/av-q30x/01-login.png)

**You already have an account.** An instance with no other way in creates one on
startup, so there is nothing to run before you can sign in:

```text
username: admin
password: changeme
```

> [!IMPORTANT]
> Change it immediately. Until you do, anyone who can reach this instance can
> sign in as its admin — and an instance on a public hostname is reachable from
> the moment it boots. The server repeats this warning in its log on **every**
> startup for as long as the default is still in place.

> [!WARNING]
> **This also happens when you upgrade an instance that never had a login.**
> "No other way in" means no `OIDC_ISSUER`, no `LOGIN_USERNAME` pair, and no
> account in the database — which is exactly the state of every single-user
> library from before this feature existed. So the first boot on the new image
> seeds `admin` / `changeme` and starts sending your gallery pages to
> `/auth/login`, where they were previously open. Nothing is lost: the seeded
> account is user 1, the id your library is already filed under, so it *is*
> your library and your artifacts, state and shares are all still there.
> Two things to know before you upgrade:
>
> - **Change the password in the same sitting.** Your instance is reachable now,
>   and between that boot and your `user passwd` the default is the admin
>   password.
> - **If you authenticate at your proxy (§3.1), you now have a second login
>   behind it** — one you did not ask for and whose password is public.
>   Set `LOGIN_USERNAME`/`LOGIN_PASSWORD_HASH` to a credential of your own
>   before upgrading and no account is seeded at all, or change the seeded
>   password afterwards like anyone else. Either is fine; leaving it is not.

```bash
docker compose exec app /server user passwd admin
# Enter a password for admin, then press Enter and ctrl-D:
```

**Add more people.** From the app, at **Accounts** in the gallery header — the
screen an admin creates accounts, resets passwords and switches accounts off
from (§3.5). Or at the CLI, one subcommand per person:

```bash
docker compose exec app /server user add partner@example.com
docker compose exec app /server user list
```

The `user` subcommands read the password from **stdin rather than an argument**,
so it never lands in your shell history or a process list. Run them
interactively and type at the prompt — piping a password in (`echo … |`) works,
but puts it straight back into your history, which is the thing this avoids.

`exec` runs inside the container that is already up, which is why `/server` is
spelled out: it replaces the command rather than appending to the image's
entrypoint. If the instance is **not** running, use `run` instead — it starts a
throwaway container and does append, so the binary is implied:

```bash
docker compose run --rm app user list
```

The login name is the account's key. It is folded to lowercase and trimmed, so
`Curator@Example.com` and `curator@example.com` are one account, not two.
Anything works as a name; an email address is the convention because it is what
the surrounding UI labels it as.

The seeded admin appears only when the instance has **no other way in**. If
`OIDC_ISSUER` or the `LOGIN_USERNAME` pair is set you have already chosen how you
sign in, and no default account is created — adding a guessable second door to a
configured instance would be a backdoor, not a convenience.

That is all. `/auth/login` now serves a login page, every gallery page redirects
there until you sign in, and `/auth/logout` revokes the session server-side.

**The first account on an instance is its admin.** That is the same rule as
§3.4's callout below, seen from the other side: user ids start at 1, which is
the id everything in an existing single-user library is already filed under, so
the first account adopts that library. Create yours first. The admin flag is
what the **Accounts** screen checks (§3.5), so the first account is the one that
can create the rest.

#### The bootstrap and break-glass credential

`LOGIN_USERNAME` / `LOGIN_PASSWORD_HASH` still work, and are worth
understanding rather than skipping: they are how you get in when the database
cannot help you — an empty instance with no account yet, or an account whose
password you have lost.

```bash
docker compose run --rm app hash-password
# Enter the password, then press Enter and ctrl-D:
#
# Set this as LOGIN_PASSWORD_HASH (with LOGIN_USERNAME):
# $2a$10$N9qo8uLOickgx2ZMRZoMy...
```

```bash
LOGIN_USERNAME=curator@example.com \
LOGIN_PASSWORD_HASH='$2a$10$N9qo8uLOickgx2ZMRZoMy...' \
APP_ORIGIN=https://app.example.com \
docker compose up
```

Single-quote the hash: it contains `$`, which your shell will otherwise eat.

- **It names an account.** `LOGIN_USERNAME` is a login name like any other, and
  `LOGIN_PASSWORD_HASH` is an *additional* password accepted for it. On an empty
  instance that creates the account (and by the rule above, makes it the admin).
  On a populated one it lets you into the existing account of that name — your
  own library, not a separate rescue account. The stored password keeps working
  alongside it, so you can log in, run `user passwd`, and be back to normal
  without another restart.
- **It stays live for as long as it is set** — it does not stop working once
  accounts exist. That is deliberate, and it is a trade: it means anyone who can
  read your process environment can log in as that account, and disabling the
  account in the database will not stop them. The alternative — expiring it at
  the first account — would remove exactly the case it exists for, leaving a
  locked-out operator with no way in short of editing SQLite by hand. It is also
  a bypass you already grant: `AUTH_TOKEN` sits in the same environment and is
  full access to every API route.
- **Turn it off by unsetting both variables and restarting.** Accounts you
  created with `user add` keep working, so this is a safe thing to do once
  you are in. Startup logs a warning while it is enabled, so it cannot be left
  on unnoticed.
- **Why a hash and not the password.** Hashing a plaintext that is sitting in
  the process environment right beside it would protect nothing. Supplying the
  hash means the password exists only in your head — the value in your
  environment, your compose file, and `docker inspect` is useless anywhere
  else. That matters more here than for `AUTH_TOKEN`, because a password is the
  kind of secret people reuse across services.
- Setting one variable of the pair without the other **fails at startup**,
  rather than quietly leaving the instance with no login. So does a
  `LOGIN_PASSWORD_HASH` that is not a bcrypt hash — which is what a pasted-in
  plaintext password looks like.

#### Either way

- The session is the same one §3.3 describes — the same cookie with the same
  attributes, the same `sessions` row, the same expiry. There is one session
  layer; a username and password is just a second way to reach it.
- `AUTH_TOKEN` keeps working for API and CLI clients.
- There is no self-registration, no password reset flow and no email. You create
  accounts and you reset passwords, from the CLI. That is what keeps this small
  enough to be worth having: no SMTP to configure and nothing to verify, because
  you vouched for the account by creating it.

To combine it with §3.3, set both: the login page then offers the password form
and a button through to your provider.

### Verify a deployment without Clerk

The same built server supports both deployment modes; no separate build or
source changes are needed. Leave both `CLERK_PUBLISHABLE_KEY` and
`CLERK_SECRET_KEY` unset for self-hosting. The server does not automatically load
`.env.local`; only explicitly passing it to a process launcher loads those keys.

Run this smoke test after building the server and its assets:

```bash
python3 scripts/smoke-self-hosted.py /absolute/path/to/server
```

It starts the binary with an explicit clean environment and temporary database,
then verifies default local login, rejection of wrong passwords and anonymous
API access, authenticated API access, and immediate session revocation at logout.
It also checks that login and gallery HTML contain no Clerk bootstrap. Its
process and temporary database are cleaned up afterwards. OIDC discovery,
exchange, and token validation are covered by `go test ./internal/auth`.

### Hosted Jigsmith: Clerk

Set `CLERK_PUBLISHABLE_KEY` and `CLERK_SECRET_KEY` to enable hosted login.
Both are required; partial configuration fails startup. Set `APP_ORIGIN` to the
exact public origin, including scheme and port, because session tokens are
restricted to that origin. The secret key is used only by the Go backend.
`RENDER_ORIGIN` must use a different hostname from `APP_ORIGIN`, even during
development: Clerk's short-lived cookie is readable by JavaScript, and cookies
are not isolated by port. Startup rejects a shared hostname so artifact code
cannot read the hosted session cookie.

Clerk mode takes precedence over local-password and OIDC configuration. It does
not register those login routes, accept old Jigsmith session cookies, or seed the
default `admin` account. Without Clerk keys, self-hosted authentication continues
as described below, including password and OIDC support. Existing accounts and
credentials are not removed when changing modes.

Hosted mode disables the implicit service credential and refuses startup if
`AUTH_TOKEN=dev-token`, including when Compose supplies that default. To enable
operator API access, explicitly configure a strong `AUTH_TOKEN`; otherwise only
browser sessions and scoped agent credentials authenticate private API requests.

The project uses Clerk's Go SDK and the JavaScript SDK, without introducing a
frontend bundler. `/auth/login` and `/auth/signup` mount Clerk's account controls;
the library header adds the signed-in user menu. Clerk's scripts load from the
application's Frontend API domain only in hosted mode. Self-hosters do not load
Clerk scripts or contact Clerk.

Clerk's appearance settings map to Jigsmith tokens in
`web/gallery/clerk-appearance.js`, so account components share the app's
light/dark colors, typography, field borders, and button styling. The browser
SDK and UI bundle versions are pinned in `clerk-client.js` for predictable
component styling.

Passkeys are enabled on the selected development instance, including autofill
and the sign-in button. After signing up with email or a social provider, open
the profile menu, **Manage account → Security**, and add a passkey. Enrollment
requires a secure browser context; use the HTTPS preview. Passkeys are scoped
to their registration domain, so enroll separately on the eventual production
domain. Production configuration remains a separate deployment step.

[Desktop sign-in](screenshots/Exh-wi2y/01-signin-desktop.png) ·
[Mobile sign-up](screenshots/Exh-wi2y/02-signup-mobile.png)

Clerk verifies browser sessions and refreshes its short-lived `__session` cookie.
The backend validates signatures, expiry, issuer, authorized party, and session
status, then maps `clerk:<user-id>` to Jigsmith's local user ID. Emails do not link
identities. Jigsmith still owns library access, administrator roles, entitlements,
and disabled-account checks. Local disabling takes effect on the next request;
Clerk session revocation takes effect within the short-lived JWT/cache window
(the profile/session cache lasts at most 30 seconds).
A page names the Clerk user the server rendered it for
(`<meta name="clerk-session-user">`), and every request made through its API
client's transport (`web/gallery/api.js`: `apiFetch`, `apiStateFetch`,
`apiStateStream`, `apiNavigationCheck`) carries that user in
`X-Jigsmith-Session-User`; the server refuses one whose session belongs to
anyone else, and the client sends nothing once the cookie names another user.
Requests made another way (`apiEventSource`'s native EventSource,
`viewerFetch`, htmx, plain forms) carry the cookie alone and are not renewed.
A page brought back after its cookie lapsed or went (a phone that put the app
away stops ClerkJS's renewal timer) renews it once when a request is refused
with 401 and sends that request again, if the renewed session is still that
user's. A renewal that finishes more than 30 seconds after the request was
first sent, on a phone put away mid-renewal say, sends nothing, and the
request fails as if the connection had dropped. ClerkJS that has not started after four 15-second waits in a row is reported
as stalled until its load finishes after all; a save held for that reason, or
for a session that ended, reloads the whole page.
No long-lived Jigsmith session is issued for a Clerk login. Provider profiles and
session creation times are refreshed through Clerk with a bounded cache; share
recipients are resolved against current verified primary emails at grant time,
never historical email labels in the local database.

As with the existing identity-provider path, the first local user becomes the
instance administrator. Complete that first sign-up before opening registration
to other people. Library deletion removes Jigsmith data, not the Clerk identity;
all provider sessions are revoked before erasure. A durable deletion fence rejects
sessions created at or before deletion, including after a restart or a subsequent
fresh login. The fence includes the latest provider session timestamp to tolerate
clock skew. A fresh login starts an empty library.

Jigsmith disables Clerk self-deletion for each user before admitting them, enforcing
it through the Backend API so the account panel cannot bypass library cleanup or
last-admin protection. Use Jigsmith's profile page to erase a library. Hosted admin
screens cannot create local accounts, reset their passwords, or promote non-Clerk
identities; admin succession counts only enabled Clerk identities. Operators who
delete identities directly in the Clerk Dashboard remain responsible for local
data cleanup and administrator recovery.

For this project's selected application, authenticate the CLI on the development
machine with `npx -y clerk@latest auth login`. Link the existing application
`app_3L7s3OLDRhgo3j6lkYE3xOwfS19` and pull development keys using the CLI. Never
create an accountless replacement. Go does not automatically load `.env` files;
provide these variables through the process launcher or deployment secret store.
Use the selected application's production instance and configure its domain
before production deployment.

### 3.3 Delegate login to an OIDC provider

Set the three `OIDC_*` variables and Jigsmith gains its own login: `/auth/login`
sends the browser to your provider (Authorization Code + PKCE — or offers the
button that does, if §3.2 is configured too), `/auth/callback` exchanges the
code once for a session of Jigsmith's own, and `/auth/logout` revokes that
session server-side.

```bash
OIDC_ISSUER=https://auth.example.com/application/o/jigsmith/ \
OIDC_CLIENT_ID=jigsmith \
OIDC_CLIENT_SECRET=... \
APP_ORIGIN=https://app.example.com \
docker compose up
```

- Register `APP_ORIGIN + /auth/callback` as the redirect URI at your provider.
- Everything else is read from the issuer's
  `/.well-known/openid-configuration`, so any spec-compliant provider —
  Authentik, Keycloak, Zitadel, Dex, Ory, or a hosted one — is configuration
  rather than code. The issuer is contacted once at startup; an unreachable or
  misconfigured one fails the boot rather than the first login.
- The session lives in an `HttpOnly`, `SameSite=Lax` cookie on the app origin
  only, never on `RENDER_ORIGIN` — a cookie readable there would be readable by
  artifact code. It is marked `Secure` when `APP_ORIGIN` is `https://`.
- `AUTH_TOKEN` keeps working for API and CLI clients, which have no browser to
  log in with. It stops being handed to browsers: once a provider is configured,
  the gallery pages embed no bearer token at all and authenticate on the session
  cookie, so logging out really does end that browser's API access
  (`security.md` §1.5).

> [!IMPORTANT]
> A user row is created the first time an identity logs in, and user ids start
> at 1 — the same id everything in an existing single-user library is already
> filed under. So on an instance you are upgrading, **complete the first login
> yourself** before letting anyone else in: that first identity adopts the
> existing library, and is also the instance's admin. The same is true of §3.2's
> accounts — the two kinds of user share one table and one id space, and
> whichever arrives first is first.

When both this and §3.2 are configured, `/auth/login` presents both and either
lands the same kind of session. They are two identities, so they are two owners:
sign in the way you intend to keep using before you fill the library.

### 3.4 Running it for more than one person

**Two of the three give you multiple users**, and they are not exclusive — an
instance can run both at once, and a person who signs in each way is two
accounts, not one. Proxy auth (§3.1) is the exception: it is one door in front
of one library.

- **§3.2, accounts Jigsmith issues.** You are the user directory. You create
  accounts and reset passwords from the **Accounts** screen (§3.5) or the `user`
  subcommands; there is no self-registration, so there is nothing to verify and
  no mail to send. This is the household and small-team path — nothing else to
  run.
- **§3.3, identities from your provider.** Your provider is the user directory.
  Granting someone access to the Jigsmith application there is the whole of
  provisioning; Jigsmith only records that it has met them. This is the path for
  people already running Authentik, Keycloak or similar.

Both write to the same `users` table and the same `owner_id` space. An account
with a password and an identity without one are the same kind of row — that is
what keeps them one directory rather than two, and it is why the first account
of *either* kind is the instance's admin.

**How people get accounts.** Either an admin creates one (§3.5), or they
complete their first login at your provider. In both cases a `users` row is
written and that person's library starts empty.

**What each person gets.** Their own library, isolated in the database rather
than in the interface: listing, reading, editing, deleting, artifact state,
widgets, tags, collections and shares are all scoped to the owner behind the
session. Another user's artifact id answers exactly as an id that never existed
does — `404`, never `403` — so the API cannot be used to find out what other
people have.

**What multi-user does not include.** None of these are hidden behind a
setting, so read them before offering accounts to anyone:

- **No sharing between accounts.** A share link (§7 of `architecture.md`) is the
  only path from one library to another, and it is anonymous by design: anyone
  holding the link can open it, account or not. There is no "share with this
  user".
- **No per-user quotas, and no window into anyone else's library.** An admin
  administers *accounts* (§3.5) — who exists, who may sign in, who is an admin.
  There is nothing that shows what another person holds, and nothing that limits
  how much of it they hold.
- **Account deletion is the person's own, and nobody else's.** Anyone signed in
  can erase their account and everything in it from `/profile` — rows and
  artifact files both. What there is *no* interface for is doing it to somebody
  else: an admin can disable an account (§3.5), which stops the person signing
  in and signs them out at once, but their artifacts remain in the database
  under their owner id with no way to reassign or delete them from the product.
  Erasing a departed user's library still means SQL. Plan for that before you
  depend on it.
- **Deleting here does not delete the identity.** Jigsmith erases what it holds;
  it has no authority over the identity provider that issued the login. The same
  person signing in again is a *new* account with an empty library, because
  `users.external_id` is unique and the row is created at first login. The
  confirmation on `/profile` says so, and anyone offering accounts to other
  people should know it before they are asked.
- **No self-service password change.** Nobody can change their own password; an
  admin resets it for them. That is the trade that keeps mail out of the product
  entirely — no SMTP to configure, no reset links, nothing to verify.

**Upgrading an existing single-user instance.** User ids start at 1, which is
the id a single-user library is already filed under, so the first account in
adopts everything already there: **create your own account first, or complete
the first login yourself**, before anyone else. Everyone after starts empty.
(Same caution as §3.3's callout, same reason.)

**Trying it before you commit to a provider.** Any spec-compliant one works, so
you don't need a hosted service to see the flow end to end — Dex or Authentik in
a container is enough. The entire contract is a discovery document, an authorize
endpoint, a token endpoint and a JWKS URL; if a provider satisfies
`/.well-known/openid-configuration`, Jigsmith will talk to it.

### 3.5 Managing accounts

Once Jigsmith issues credentials, Jigsmith *is* the user directory — so somebody
has to create accounts and reset the passwords people forget. That somebody is
an admin, at **Accounts** in the gallery header (`/admin/users`). The link
appears only for an admin, and the page refuses everyone else with the same
`404` an address that does not exist gets.

| Action | What it does |
|---|---|
| **Create account** | A login name and a password of at least 8 characters. Optionally an admin. Tell them the password out of band — nothing is emailed. |
| **Reset password** | Sets a new one immediately. Only for accounts Jigsmith issued; an identity from your provider has no password here to reset. |
| **Make admin / Demote** | An admin may manage accounts. Everything else about the two is identical. |
| **Disable / Enable** | Disable signs the account out **everywhere, at once**, and refuses any further sign-in. Nothing is deleted; enabling restores access with the same password. |

**Password reset is by an admin, not by email.** That is the specific choice
that keeps SMTP out of the product — no mail server to run, no reset links to
expire, no addresses to verify. On a household or small-team instance the admin
is reachable by other means anyway. It is what Immich does, for the same reason.

**Disabling really is a sign-out.** Sessions are rows in the database rather
than signed tokens, so disabling an account deletes them: the person's next
request — on any device already signed in — lands back at the login page. That
holds for an identity from your provider too, and it holds against the
`LOGIN_USERNAME` break-glass pair, which is the one place a database value is
otherwise allowed to be ignored.

**You cannot lock the instance out of itself.** Demoting or disabling the last
admin who can still sign in is refused. A disabled admin does not count as the
one remaining, so you cannot get there in two steps either.

The same operations exist at the CLI, which is what you have when nobody can
sign in at all:

```bash
docker compose exec app /server user list
docker compose exec app /server user add partner@example.com
docker compose exec app /server user passwd partner@example.com
docker compose exec app /server user disable partner@example.com
docker compose exec app /server user enable partner@example.com
```

`user disable` revokes that account's sessions exactly as the screen does, and
refuses the last admin for the same reason.

**What is not here.** Managing your own account is `/settings` (`/profile` alias), not this CLI and
not the admin screen: deleting your account and the library it owns lives there
(and only there — nothing lets an admin delete somebody else's). Self-service
password change and "sign out my other devices" do not exist yet on either
surface.

Hosted Clerk accounts use one account button. Its Profile and Security controls
remain Clerk's own; a Settings menu item opens `/settings`, where storage usage
and deletion of both the Jigsmith library and Clerk sign-in account live.
The server owns that operation through Clerk's backend
SDK; direct Clerk self-deletion remains disabled. If Clerk cannot finish removal,
Jigsmith reports that deletion is pending and retries on startup and every minute.
The deleted identity cannot reopen its library while that work is pending. This
removes the Clerk account, not an upstream Google, Apple, or other provider account.
Self-hosted OIDC deletion still leaves the external identity untouched.

`/profile`'s deletion refuses the instance's last enabled admin, with the reason
on the disabled control rather than as a surprise after the confirmation. If
that account is the one you want gone, promote somebody else first.

## 4. AI agent

The agent is how most artifacts get built and changed, and the Docker image
ships everything it needs. Nothing to configure for the default: each user
brings their own provider key, entered in the UI and
encrypted at rest under `JIGSMITH_SECRET`. That is the right shape for a
self-hosted library, where the operator is the user and the key is theirs.

Set `AGENT_THINKING_LEVEL` for the instance's thinking baseline, for example
`AGENT_THINKING_LEVEL=high docker compose up -d`. The default is `medium`.
In non-hosted BYOK mode, owners can choose a thinking level alongside their
provider, model, and API key. **Use server default** follows the environment
baseline; choosing a level overrides it for that owner's sessions.

Hosted/platform mode uses only the environment baseline: it has no thinking
control or personal-settings API and ignores previously stored personal levels.
The resolved setting applies to new chats, widget generation, and resumed
conversations, replacing any level recorded in the conversation. Restart the
service after changing the environment. Pi adjusts the requested level to what
the selected model supports; models without reasoning use `off`.

### 4.1 Letting the instance supply the agent key (platform mode)

Set `AGENT_API_KEY` and `AGENT_PROVIDER` and the instance runs *every* agent
session on that one credential:

```bash
AGENT_API_KEY=sk-ant-...        # your provider key
AGENT_PROVIDER=anthropic        # required; unknown values fail at startup
AGENT_MODEL=claude-sonnet-4-5   # optional
```

This is for a deployment where the people using it are not the people paying
for it. Nobody is asked for a key, because there is nowhere to put one: the
key screen is gone, the per-owner key API answers `404`, and neither the
provider nor the model is reported anywhere — not in a response, not in the
page, not in the agent's event stream. If you want to *choose* your model, do
not use this mode; bring your own key, which gives you that choice in full.

Existing per-user keys are left alone: they are not read while platform mode is
on, not deleted, and unsetting the variable restores each user's own key exactly
as it was.

**Platform mode requires a spend cap.** At least one `AGENT_SPEND_CAP_*` must be
set or the server refuses to start (av-99f4): absence of the feature is
unlimited, absence of a limit the feature requires is a refusal to boot.

```bash
AGENT_SPEND_CAP_OWNER_CENTS=2000       # per-user budget, calendar month (UTC)
AGENT_SPEND_CAP_SESSION_CENTS=500      # one conversation's lifetime
AGENT_SPEND_CAP_INSTANCE_CENTS=100000  # everything you pay for, per month
AGENT_SPEND_CAP_TURN_SECONDS=600       # optional: bound one runaway turn
```

> [!IMPORTANT]
> **What the cap does and does not promise.** Enforcement is between runs:
> a run in progress when the budget crosses finishes, and the next prompt is
> refused with the limit and its reset. The honest bound is **at most one
> full run per open session — so at most ten runs — past the budget**; a run
> is one prompt through settle, including every tool call inside it.
> `AGENT_SPEND_CAP_TURN_SECONDS` and the instance ceiling are the two hard
> stops that can still interrupt a run, as failure backstops.
>
> Usage is metered per user in the `agent_usage` table — exact tokens, and a
> cost estimate beside them that is Pi's price table, **not a bill**. BYO-key
> sessions on any instance are never limited by these values; they spend their
> owner's own tokens.
>
> An exhausted budget refuses new sessions and stops running ones with a
> message naming the limit and its reset, leaving the artifact on its last
> saved state. Enforcement is local sums over local rows — it holds with every
> external service unreachable.

The startup log names the mode so the instance says it out loud every time it
boots.

### 4.2 Screening agent messages (usage-policy guardrail)

In platform mode every agent message is sent on your provider account, and a
provider that sees repeated usage-policy violations can suspend it, taking the
agent away from every user. Set all three `GUARDRAIL_*` variables and each
message a user sends is screened on a model you choose *before* the agent sees
it:

```bash
GUARDRAIL_PROVIDER=typesafe     # any Pi provider id
GUARDRAIL_MODEL=jev-latest      # a classifier model, or any chat model
GUARDRAIL_API_KEY=...           # this provider's key; never the agent's
```

A classifier model (TypeSafe's Jev, also served by `openrouter`,
`cloudflare-workers-ai`, `vercel-ai-gateway` and `opencode`) answers one yes/no
question with a probability and is the cheap, fast choice. Any chat model works
too; it is asked to answer ALLOW or BLOCK.

A blocked message never reaches the agent, and the user sees one fixed reply.
If the screen fails (the provider is down, or the model answers something
unparseable), the message is blocked the same way, because a guardrail that
lets messages through when it breaks is not one. The log records why.

What it screens: each message's own words and the contents of attached text
files (TXT, Markdown, CSV, JSON), not the artifact source attached to it, and
not images. It screens against a built-in policy drafted from Anthropic's and
OpenAI's prohibited uses (`internal/agent/ext/guard.ts`). Off-topic use is
allowed; only prohibited content is blocked. It does not screen what the agent
writes back, or what it saves into an artifact. Image attachments are format,
dimension, model-capability and context-budget validated but not usage-policy
screened. Before enabling `MODIFY_ATTACHMENTS_ENABLED` on a hosted instance,
make an explicit policy decision about unscreened image input; Private
saved-data mode does not change this.

### 4.3 If `pi` is missing

The image ships Pi Bolt 1.6.0 (Pi 1.10.0), with the unchanged Jigsmith extensions
loaded at runtime. It needs no Node installation. Linux amd64 and arm64 archive
hashes are pinned in the Dockerfile. For source installation, pin updates and
rollback, see [Pi runtime compatibility](agent.md#pi-runtime-compatibility).

The server still starts without `pi` on `PATH`, logs
`pi binary not found; agent support disabled`, and answers every agent call
with `503`. The pages still offer the agent, so users meet a disabled banner
and refused requests. Treat that log line as a broken install and fix the
image or `PI_BIN`. Running without the agent is not a supported configuration.

## 5. Reverse proxy / TLS

Bring your own (Caddy, nginx, Traefik, a cloud LB). Jigsmith speaks plain HTTP;
point your proxy's two hostnames at `APP_ORIGIN`/`RENDER_ORIGIN` and terminate
TLS there. They must be different hostnames — that's the artifact sandbox
boundary, not just cosmetics.

**Let request bodies through.** Jigsmith caps a request body at
`MAX_REQUEST_BODY_BYTES` (32 MiB by default) itself, so the proxy does not need
a cap of its own, and a smaller one becomes the real limit. nginx is the case to
check: its `client_max_body_size` defaults to `1m`, which refuses any artifact
over a megabyte before Jigsmith sees it, with nginx's own error page in place of
Jigsmith's message. Set it to at least Jigsmith's limit:

```nginx
client_max_body_size 32m;
```

Jigsmith also bounds the connection itself: 10 seconds to send the request
headers, 64 KiB for the request line and headers together, and 5 minutes to send
the whole request. OAuth client ids are capped at 16 KiB at registration and use
to leave room for authorization parameters in that header budget; configure the
proxy to accept the authorization URLs your clients use. OAuth registration,
token and consent POSTs also enforce a 64 KiB body cap (`413` on overrun), even
when the global upload limit is higher. The 5-minute timeout is what a 32 MiB
upload needs on a slow (~1 Mbit/s) uplink. Responses have
no time limit, because the AI agent streams its replies over a connection that
stays open as long as the artifact page's conversation does.

### 5.1 One port, two hostnames

Some platforms route by **port**, not by `Host` header — Fly.io is the common
case. Every hostname they terminate arrives on one internal port, so the two
listeners above cannot each be given a hostname of their own.

Set `SINGLE_LISTENER=1` and Jigsmith serves both surfaces from `ADDR`, picking
between them by the `Host` header: requests for `RENDER_ORIGIN`'s hostname get
the render surface, everything else gets the app. `RENDER_ADDR` is unused.

```bash
ADDR=:8080
SINGLE_LISTENER=1
APP_ORIGIN=https://jigsmith.example.com
RENDER_ORIGIN=https://artifacts.example.com   # must be a different hostname
```

Both hostnames must resolve to the instance and both need a certificate. What
does not change is the requirement itself: the two origins stay two origins,
because that split is the artifact sandbox boundary and not a routing detail.
Jigsmith **refuses to start** if `SINGLE_LISTENER` is set and the two origins
share a hostname — with one listener there is nothing left to tell them apart,
and serving artifacts from the app's own origin would put the API inside the
sandbox.

Anything arriving under an unrecognized hostname — the platform's own
`*.fly.dev` name, a health check by IP — gets the app surface, which is
authenticated. Only the exact `RENDER_ORIGIN` hostname reaches the renderer.

### 5.2 Fly.io

`fly.toml` at the repo root deploys a single machine with a volume at `/data`.
It sets `SINGLE_LISTENER=1`, so one internal port serves both origins and the
server picks between them by `Host` (§5.1). Fly's proxy routes by port and
cannot map two hostnames to two ports, which is the whole reason that flag
exists.

The committed file carries nothing specific to any one deployment: no app name,
no region, no hostnames. Pass the app name to every command with `-a`, and set
everything else with `fly secrets set`. That way you deploy from a clean clone
without editing a tracked file, and `git status` stays empty.

Pick your two hostnames first. They have to differ, and the server exits at
startup if they are missing or the same.

```bash
APP=jigsmith                           # your app name
fly apps create "$APP"
fly volumes create exhibit_data --size 1 --region sea -a "$APP"

fly certs add jigsmith.example.com  -a "$APP"    # the app
fly certs add artifacts.example.com -a "$APP"    # the renderer
# add the DNS records fly prints for each, then wait for both to go green:
fly certs list -a "$APP"

fly secrets set -a "$APP" \
  APP_ORIGIN="https://jigsmith.example.com" \
  RENDER_ORIGIN="https://artifacts.example.com" \
  AUTH_TOKEN="$(openssl rand -hex 32)" \
  JIGSMITH_SECRET="$(openssl rand -hex 32)"

fly deploy -a "$APP"
fly scale count 1 -a "$APP"            # confirm; never raise this
```

The first boot creates an `admin` account with a default password and logs a
warning about it. Change it before you put anything in the library:

```bash
fly ssh console -a "$APP" -C "/server user passwd admin"
```

#### Why the origins are secrets

They are not secret. `fly secrets set` is simply the only per-deployment
mechanism Fly persists. `fly deploy -e APP_ORIGIN=...` applies to that one
deploy, so the next `fly deploy` without the same flags drops it and the
instance comes back up on its localhost defaults, serving links that point
nowhere.

To avoid that failure being quiet, `SINGLE_LISTENER` requires both origins to
be set explicitly. Miss one and the machine refuses to boot, and the log says
which:

```
level=ERROR msg="single listener" err="RENDER_ORIGIN: is not set"
```

Read them back any time with `fly secrets list` for the names, or
`fly ssh console -C env` for the values.

#### Set JIGSMITH_SECRET yourself

Use a stable Fly secret for `JIGSMITH_SECRET` on a new deployment. With
`CONNECTORS_ENABLED=true` the server requires this or `JIGSMITH_SECRET_FILE`,
even for a Composio-only setup. Preserve the original key and follow
[the connector upgrade steps](relay-connectors.md#upgrading-saved-connections)
before restarting. A previously accepted short secret needs a
[one-time offline conversion](relay-connectors.md#replacing-a-short-server-secret)
of both saved connections and personal agent keys.

With connectors disabled and both variables unset, Jigsmith generates
`/data/secret.key` on first boot.
That survives deploys and restarts, so most of the time you will not notice.
It does not survive the volume. Destroy and recreate the volume and the new
secret cannot decrypt anything the old one sealed, which means every stored
agent provider key is gone with no way to recover it.

Setting it as a Fly secret moves it off the volume, so a rebuilt volume is an
empty library rather than a broken one. Rotate it and you invalidate stored
agent keys, so treat it as permanent once the instance holds anything.

#### One machine, and only one

SQLite in WAL mode is a single writer against a local volume, and a Fly volume
attaches to one machine. A second machine would get its own volume and its own
database, so you would have two libraries that never converge, and each would
serve half your requests. Keep `fly scale count 1` and do not add a second
volume.

`fly.toml` keeps the machine running while idle (`auto_stop_machines = "off"`).
This avoids cold starts for shared links and keeps in-memory agent sessions
available between requests. The machine still incurs compute charges while
idle. With `auto_start_machines = true`, Fly Proxy can start a stopped machine
when a request arrives.

#### Backups

Fly volume snapshots are the zero-effort baseline and cover the machine dying.
They do not cover deleting the volume, and they are not point-in-time. §6 covers
Litestream, which streams the database to a bucket. Note it backs up the
database only. Artifact bodies live on the same volume unless you set
`BLOB_S3_BUCKET` (§7), so a restore from Litestream alone gives you every row
and none of the files.

#### Upgrading from Exhibit

Jigsmith was called Exhibit. An existing deployment, its library and its saved
artifacts keep working after the upgrade without edits. New names win when
both are present.

| Old name | What happens |
|---|---|
| `EXHIBIT_*` variables | Read when the `JIGSMITH_*` variable is unset or empty |
| `/exhibit-mcp` in the image | Links to `/jigsmith-mcp` |
| Sign-in cookies | Accepted until they expire or you sign out |
| `exhibit-ui-v1`, `exhibit-actions`, `exhibit-handlers`, `exhibitActions`, `exhibit-bar`, `--exhibit-bar` and `window.exhibit` in artifacts | Work like the new names, with no planned end |
| Exported bundles with `exhibit.json` | Run with `jigsmith-run`. Their own `serve.mjs` still reads only `EXHIBIT_*` variables |

Four things need care:

- **The secret.** To rename `EXHIBIT_SECRET`, set `JIGSMITH_SECRET` to exactly
  the same value before removing the old one. A different value cannot decrypt
  the saved connections and agent keys.
- **Volumes.** Keep the volume you have, including a Fly volume named
  `exhibit_data`. Docker Compose names volumes after the checkout directory, so
  renaming that directory starts an empty library beside the old one. Set
  `COMPOSE_PROJECT_NAME` to the old directory name (in lower case) to keep
  using the same volume.
- **Open tabs.** Reload tabs that were open during the upgrade. Until then,
  agent question and permission cards do not appear, connections fail in a
  refreshed preview, and Duplicate and Star do nothing on newly loaded cards.
  Nothing saved is lost. A question or permission request made in such a tab
  after the upgrade appears on reload while the agent is still waiting. The
  restart itself ends any that was already waiting, so ask the agent again.
  A change the agent makes, such as a generated widget, may be saved but look
  unconfirmed or timed out in such a tab. Reload and check before trying again.
- **The iOS app.** The old app keeps working while `APP_ORIGIN` stays the same;
  if it changes, connect the app again and choose each widget's tool again in
  [**Edit Widget**](mobile.md). The new app has a new bundle identifier, so it
  installs beside the old one. To move to it, sign in and add widgets again,
  then revoke the old device in Settings.

### 5.3 Optional remote MCP service

`jigsmith-mcp` connects a person's own agent to their library over Streamable
HTTP. It is an optional satellite, with no database, operator token or secrets
of its own. Every request carries the caller's library grant and is checked
with the core; revocation takes effect on the next request. The core never
serves `/mcp`, even with `MCP_URL` set (Exh-uhvu).

The release image contains both `/server` and `/jigsmith-mcp` from the same
revision. Compose's `mcp` profile runs the second entrypoint as a separate
process, without Pi or the core's data volume. Outside Compose, run
`jigsmith-mcp` without arguments with the environment below.

#### Configure and start it

Configure the service separately from the core:

| Variable | Default | Meaning |
|----------|---------|---------|
| `JIGSMITH_URL` | **required** | How the service reaches the core API; Compose uses `http://app:8080`. This may be an internal address |
| `JIGSMITH_PUBLIC_URL` | See below | The core's public `APP_ORIGIN` for OAuth discovery and the private **Open in Jigsmith** links returned after a build or edit. Use an HTTP(S) origin without a path. Include any public port |
| `JIGSMITH_AI_KINDS` | *(unset)* | Comma-separated artifact AI methods the service teaches agents. Use `complete`, `decide` or both. Add `images` only with `complete` when it accepts image input. Unsupported values fail startup |
| `MCP_PUBLIC_URL` | `http://localhost:8090/mcp` | The service's public URL, including the endpoint path. An omitted path means `/mcp`. Its origin is the only accepted browser `Origin` for MCP requests; non-browser clients may omit Origin. Discovery metadata allows cross-origin reads |
| `MCP_ADDR` | `:8090` | Service listen address |
| `MAX_REQUEST_BODY_BYTES` | `33554432` (32 MiB) | Maximum MCP request body, a positive integer; invalid values fail startup |

Set `MCP_URL` on the **core** to the same public endpoint as `MCP_PUBLIC_URL`
on the **service**. These URLs name what clients reach, independently of the
internal `JIGSMITH_URL`. Set `JIGSMITH_PUBLIC_URL` to the core's public
`APP_ORIGIN`, with no endpoint path. When calling the core at an internal address,
leaving the service default would send clients to that internal address for OAuth.
Compose supplies `APP_ORIGIN` (or its local default) unless explicitly overridden.
Outside Compose, an omitted `JIGSMITH_PUBLIC_URL` leaves OAuth discovery using
`JIGSMITH_URL`. For artifact links the service then relies on the current core’s
`artifact_url` from `APP_ORIGIN`. If neither supplies a public address, clients
must open the library. Artifact links always use the app route
`/artifacts/{id}` and contain no grant or share token.

Without `MCP_URL`, the instance offers no MCP connection:
`POST /api/agent-grants`, `/oauth/*`, and
`/.well-known/oauth-authorization-server` return 404, and Connected agents is hidden for owners
with no live grants. Existing grants remain visible for revocation only, with
a note that MCP is not enabled; listing and revoking grants continue to work.
To take the endpoint offline too, stop the `mcp` service and remove its proxy
route. Unsetting the core's URL does not revoke existing grants (Exh-uhvu).

For example, set these in Compose's `.env`:

```bash
APP_ORIGIN=https://jigsmith.example.com
RENDER_ORIGIN=https://artifacts.example.com
JIGSMITH_PUBLIC_URL=https://jigsmith.example.com
MCP_URL=https://jigsmith.example.com/mcp
MCP_PUBLIC_URL=https://jigsmith.example.com/mcp
```

Then start or update both processes:

```bash
docker compose --profile mcp up -d --build app mcp
```

`GET /healthz` on port 8090 is the service's process-health check, used by
Compose. It does not contact the core or require a credential. MCP sessions live
in memory and expire after 30 minutes idle; restarting the service requires
clients to reconnect.

With `MCP_URL` set, **Settings → Connected agents** shows the endpoint address and
Claude Code command up front, along with browser sign-in instructions. Other
MCP clients use that same URL and sign-in flow.

#### Artifact setup and upgrades

Deploy the same revision of the core and the MCP service. Reconnect clients
to pick up tool schemas and instructions. The updated service reports
`setup_supported: false` when paired with an older core that saved the
source but ignored the requests. Check `get_artifact` before resubmitting.
An older MCP service cannot send the setup revision. The new core replies
with HTTP 428 and leaves the artifact unchanged if a source edit would
remove an AI or connection request. Upgrade the MCP service, reconnect
and read the artifact again before retrying. Older clients can still
change source when there are no AI or connection requests to lose.
Requests are stored in the core database and survive an MCP service restart.

Existing OAuth and manually issued library grants gain the same read-only
service discovery as new grants. Connected agents can check saved-account
availability, linked origins and coarse access status. Raw library clients
must remove permission fields from creates and updates, including empty
allowlists and false approval values. A request mixing them with a source
edit is rejected in full. Owners review requests in Jigsmith. See
[the MCP workflow](agent.md#building-with-connections-and-ai).

Enable [relay and connectors](relay-connectors.md#operator-setup) on the
core to make account-backed services available. Configure each named
provider there. Keep keys, provider credentials and all connector storage
on the core. If connections are off, discovery reports `enabled: false`.
An enabled instance with no named services may have an empty provider list.

For artifact AI, configure [inference on the core](inference.md#configuration)
first. Match `JIGSMITH_AI_KINDS` on the MCP service to the available methods,
for example `complete,decide`. Leave it empty to omit AI method guidance.
This variable alone cannot enable inference or authorize spending.
The Compose profile forwards `JIGSMITH_AI_KINDS` to the MCP service.
Use a Compose override for optional connector and inference settings on
the `app` service. The built-in chat can stay off throughout artifact setup.

#### Authorization

The core supplies OAuth for local, OIDC and Clerk logins; no separate
authorization server is needed. Clients register without operator setup, then
the person signs in and approves their whole library. Authorization uses PKCE
S256 and binds the request to `MCP_URL`. The result is a library grant named
after the client, with no expiry or refresh token, listed and revocable in
**Settings → Connected agents**. Clients without browser sign-in can issue a
copy-once token under **For clients without browser sign-in** in that same panel;
issuing it reveals header-based remote configurations (Exh-rhlq).

There is no new OAuth secret to configure. Client registrations are signed with
a key derived from the core's `JIGSMITH_SECRET`; keep that secret stable so clients
can reuse their registrations after a restart. Rotating it requires clients to
register again, but does not revoke grants already issued. Pending authorization
codes live in memory and must be requested again after a core restart (Exh-rhlq).

#### Route a public path to the service

The reverse proxy must send `/mcp` and
`/.well-known/oauth-protected-resource/mcp` to port 8090 **without stripping the
path**, and keep the remaining app routes on port 8080. Route the bare discovery
path there too if you want to expose that fallback. The examples include both
forms. Keep `/oauth/*` and `/.well-known/oauth-authorization-server` routed to
the **core**, including when MCP uses a separate hostname. Discovery, registration
and token exchange must be reachable without proxy authentication or an existing
browser session; consent uses the instance's login. The MCP endpoint must accept
the client's bearer without a proxy login too. Preserve Authorization and allow
streamed responses (Exh-354p, Exh-rhlq). For Caddy, with the proxy running on the
same host:

```caddyfile
jigsmith.example.com {
    @mcp path /mcp /.well-known/oauth-protected-resource/mcp /.well-known/oauth-protected-resource
    handle @mcp {
        reverse_proxy 127.0.0.1:8090 {
            flush_interval -1
        }
    }
    handle {
        reverse_proxy 127.0.0.1:8080
    }
}
artifacts.example.com {
    reverse_proxy 127.0.0.1:8081
}
```

For nginx, add this to the app hostname's existing TLS `server` block:

```nginx
location = /mcp {
    client_max_body_size 32m;
    proxy_pass http://127.0.0.1:8090;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header Authorization $http_authorization;
    proxy_buffering off;
    proxy_read_timeout 3600s;
}
location = /.well-known/oauth-protected-resource/mcp {
    proxy_pass http://127.0.0.1:8090;
    proxy_set_header Host $host;
}
location = /.well-known/oauth-protected-resource {
    proxy_pass http://127.0.0.1:8090;
    proxy_set_header Host $host;
}
```

Keep the app's other locations and artifact hostname routing as in §5. If the
proxy is itself on the Compose network, use `mcp:8090` and `app:8080`/`app:8081`
as the upstreams. Match any proxy body cap to the configured service limit.
For a custom endpoint path, change both the MCP route and its path-inserted
metadata route: `/agents/jigsmith` uses
`/.well-known/oauth-protected-resource/agents/jigsmith`. The bare metadata route
stays the same. Discovery routes must be reachable without proxy authentication.

Alternatively, dedicate a hostname such as `mcp.example.com` to port 8090 and
set `MCP_URL` and `MCP_PUBLIC_URL` to `https://mcp.example.com/mcp`; keep
`JIGSMITH_PUBLIC_URL` equal to the core's public `APP_ORIGIN`. A whole-host reverse
proxy then handles `/mcp` and discovery paths together. Keep this hostname separate
from the artifact renderer.

#### Verify the public endpoint

For the same-host example above, run these checks from a machine that can reach
the public URLs:

```bash
curl -fsS https://jigsmith.example.com/.well-known/oauth-protected-resource/mcp
curl -fsS https://jigsmith.example.com/.well-known/oauth-authorization-server
curl -i https://jigsmith.example.com/mcp
```

The first document must name `https://jigsmith.example.com/mcp` as `resource`
and `https://jigsmith.example.com` in `authorization_servers`. The second must
name the core's public `/oauth/register`, `/oauth/authorize` and `/oauth/token`
endpoints. The last request must return **401**, with `WWW-Authenticate` pointing
to the first document. A 404 means the proxy sent the request to the wrong
process or path; a login page means a proxy is intercepting it.

To check the path through to the core, issue a temporary token in Connected
agents and run this in Bash, pasting it at the hidden prompt:

```bash
read -rsp 'Agent token: ' JIGSMITH_AGENT_TOKEN
curl -i https://jigsmith.example.com/mcp \
  -H "Authorization: Bearer $JIGSMITH_AGENT_TOKEN" \
  -H 'Content-Type: application/json' \
  -H 'Accept: application/json, text/event-stream' \
  --data '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"deployment-check","version":"1"}}}'
unset JIGSMITH_AGENT_TOKEN
```

Expect **200** and an MCP initialization result. Revoke the temporary connection
after checking. A rejected grant returns 401 with `error="invalid_token"` in the
challenge; cookies, Pi credentials and `AUTH_TOKEN` are never accepted. A core
outage returns 503, not an authentication challenge. The process-health check
alone cannot verify this path (Exh-354p).

Users can now follow [External agents (MCP)](./agent.md#external-agents-mcp) to
connect through OAuth or a pasted token. The
[API reference](./api.md#agent-grants-and-mcp) records the discovery and endpoint
contracts.

## 6. Backups (optional)

`docker-compose.yml` includes a `replication` profile that runs Litestream
(streams the SQLite WAL to S3). You'll need your own `litestream.yml` (not
included) and `LITESTREAM_ACCESS_KEY_ID`/`LITESTREAM_SECRET_ACCESS_KEY`/
`LITESTREAM_BUCKET_URL`. Skip this to start — plain SQLite on a mounted volume
is fine until you need it.

> [!IMPORTANT]
> **Litestream backs up the database, and nothing else.** It streams the SQLite
> WAL, which holds your titles, tags, collections, shares, state and the *ids*
> of your artifact bodies — not the bodies. Restoring from Litestream alone
> gives you a library whose every row survives and whose files do not, which is
> not a recovered library. Back up your blobs too: the `blobs/` directory under
> `DATA_DIR`, or (if you moved them to a bucket, §7) that bucket.

## 7. Where artifact bodies live

By default, on disk: `DATA_DIR/blobs`, one file per artifact body and one more
per gallery widget. Nothing to configure, and this is the right answer for a
single machine.

Set `BLOB_S3_BUCKET` and they go to an S3-compatible bucket instead. That is
worth doing when the instance is not one machine — a container with no durable
volume, more than one replica, or a deploy that would otherwise be a volume
migration — and when you would rather back up one bucket than a bucket and a
directory (see the note in §6). Unset, none of this exists: no bucket, no
credential, no behaviour different from before the option was added.

```bash
BLOB_S3_BUCKET=jigsmith
BLOB_S3_ENDPOINT=http://minio:9000     # omit for AWS S3; no scheme means https
BLOB_S3_ACCESS_KEY_ID=...
BLOB_S3_SECRET_ACCESS_KEY=...
```

The Compose file's `replication-local` profile runs MinIO, which is the easiest
way to try this locally. Start MinIO and create the bucket *before* the app —
the app verifies the bucket at startup and exits if it cannot reach it, so
bringing both up together races MinIO's boot:

```bash
docker compose --profile replication-local up -d minio
# create the bucket, in MinIO's console at http://localhost:9001 or with mc
docker compose up -d app
```

Any S3-compatible provider works; nothing AWS-specific is used.

Notes:

- **The bucket must already exist.** The service checks it at startup and
  refuses to start if it cannot reach it, rather than discovering the problem
  when someone's first upload fails. The check is a `HEAD` on the bucket, so the
  credential needs to be allowed that as well as get/put/delete on objects.
- **Leave both key variables unset** to use the ambient AWS credential chain
  (`AWS_*` environment variables, `~/.aws/credentials`, an instance role) —
  which is how a deployment with a role attached should be configured.
- **Set the bucket, or set none of these.** Any other `BLOB_S3_*` variable
  without `BLOB_S3_BUCKET` is refused at startup rather than quietly read as
  "filesystem, then" — otherwise a typo in the bucket name would put your
  artifact bodies on local disk while you believed they were in the bucket.
- **`BLOB_S3_ENDPOINT` is a host, not a URL with a path.** A scheme is allowed
  and selects TLS; a path is refused, because the SDK addresses buckets from the
  host and would silently ignore it.
- **`BLOB_S3_PREFIX`** namespaces the keys if the bucket holds anything else,
  such as your Litestream backups.
- **There is no migration between the two.** Switching an existing instance to a
  bucket means copying `DATA_DIR/blobs` into it first (`mc mirror`, `aws s3
  sync`, or `rclone`); the filenames are the keys, so a straight copy is all it
  takes. Artifacts whose bodies did not come along will render as "artifact body
  not found".

---

More detail: [architecture.md](./architecture.md) (why two origins),
[security.md](./security.md) (CSP/sandbox policy), [agent.md](./agent.md) (the
AI agent sidecar).

## 8. What is using the disk

Jigsmith records how many bytes each stored blob is when it writes it, so
"what is actually using my disk" has an answer that does not involve
`du` and does not involve guessing whose library a file belongs to:

```
docker compose exec app /server storage usage
```

```
owner 1        41.3 MiB  128 blobs
owner 2         2.1 MiB  9 blobs
on disk        43.0 MiB  135 blobs stored
```

Each person also sees their own figure on `/profile`. Nothing on the instance
refuses anything because of it — there is no quota, and uploads do not stop.

The last line is not the sum of the ones above it, and the gap is deliberate.
A file two people's artifacts share is counted in full against each of them —
that is what each would have to store on their own — while the disk holds it
once. Per-owner figures answer "what is this person holding"; `on disk`
answers "what is on this volume".

Private Modify conversation files (opt-in) use the same blob accounting: staged
and saved attachments appear in `blob_references`, count toward their owner's
storage use and entitlement checks, and are reclaimed through the deletion queue
on removal or artifact/account deletion. Migration 079 adds the attachment
inventory table and updates `blob_references` automatically at startup with no
existing-data action. The startup janitor releases expired staged uploads before
live sessions start.

**Upgrading an existing instance needs no action.** The first start after the
upgrade measures the files already stored and records their lengths, logging
`backfilled blob sizes` when it does. It reads each file once, so a large
library makes that start slower; every later start skips it entirely.

If the numbers look wrong — a crash between writing a file and recording its
length, a restore from a backup, a file replaced by hand — re-measure them:

```
docker compose exec app /server storage recompute
```

That reads every stored blob, so it is a command you run deliberately rather
than something the server does on a timer. It is safe to run on a live
instance, safe to run twice, and only ever replaces a recorded length with the
length the bytes actually have. A blob it cannot read keeps the length already
recorded for it and is reported on the line, so a backend hiccup cannot
silently shrink somebody's total.

### 8.1 Reclaiming what was deleted

Nothing to do. Deleting an artifact, a widget, or a whole account *attempts* to
remove its bytes from the configured blob storage — the data volume, or the
bucket when `BLOB_S3_BUCKET` is set — as part of the request, and the next
startup finishes whatever that attempt did not: a crash between the two steps,
or a delete the storage refused (a read-only volume, a bucket that timed out).
The ids are written to the database by the same transaction that deleted the
rows, so the intent to delete them outlives both the process and a failed
attempt, and the retry is repeated until it succeeds. There is no sweep to
schedule and no reclaim command to run. A `reclaimed queued blob deletions`
line in the startup log means the previous run left bytes behind, either by
dying mid-delete or by being refused.

## 9. What each account is allowed

Every account carries an **entitlement**: a plan label, a storage limit, and an
opaque reference for whatever outside Jigsmith keeps track of it. All three are
set by an admin on `/admin/users`, next to the password reset and the disable
switch, and by nothing else — an entitlement a person can raise on themselves
is not a limit, so `/profile` has no control for any of it.

On a self-hosted instance this is the whole feature and it needs no external
anything: a household or small-team instance can give one person a larger
allowance than another, which is otherwise unaskable.

**Limits are off unless you switch them on.** With `ENTITLEMENTS_ENABLED`
unset — the default, and what every existing instance has — every account
resolves to unlimited and nothing is ever refused. An upgrade must never put a
ceiling in front of somebody who did not ask for one.

Switching them on requires a default:

```
ENTITLEMENTS_ENABLED=true
ENTITLEMENTS_DEFAULT_STORAGE_BYTES=5368709120     # 5 GiB
ENTITLEMENTS_DEFAULT_PLAN=included                # optional label
```

**Turning the switch on without a default is a startup failure**, not a
warning. The alternative is an instance that boots looking configured, on which
every account that nobody has provisioned is unlimited — the same posture
`LOGIN_USERNAME` without `LOGIN_PASSWORD_HASH` takes, and for the same reason:
a half-configured gate should fail where you are watching rather than quietly
not be a gate.

**Writes must fit the owner's resolved allowance.** Creates, body edits,
refetches and widget saves, including writes from the agent, check the projected
storage total before writing any bytes. The number is the one in §8: version
history counts, so replacing a document with a smaller one still adds the new
document's full size. Shared assets count once within an owner's library.
Snapshots are checked after vendoring, against the assembled document and its
assets. A refusal returns `413` with the limit, current usage, assembled write
size and additional bytes; the library is unchanged.

Lowering an allowance below current usage is accepted. It never deletes data,
and the owner can still list, open, render, export and delete their artifacts.
Metadata edits and saves that do not change any bytes remain available too.
Only a write that would add stored content is gated. Deleting an artifact
releases its history's storage; removing just its widget keeps that widget's
bytes in the versions that used it.

With limits on, an entitlement or usage that cannot be resolved refuses the
write with a server error. A referenced blob whose size is missing must be
measured using the storage recompute command in §8 before further writes can
be admitted; unknown usage is never treated as free space. Quota checks and
commits are serialized per owner within the single server process. Run one
Jigsmith server per SQLite database.

### Setting them by hand

An admin uses the **Entitlement** button on each row of `/admin/users`. The
storage field is bytes exactly, and leaving it empty is a real answer: it
removes this account's own ceiling and puts them back on the instance default.
It does not make them unlimited — that is an instance-wide state, not something
one account can be given.

### Setting them from something else

Whatever decides *why* an account is on a given plan lives outside Jigsmith
entirely. There is no integration to configure, no callback URL, and nothing in
this repo that knows about any such system. What there is instead is the
ordinary API:

```
curl -X PATCH https://jigsmith.example.com/api/admin/users/7 \
  -H "Authorization: Bearer $AUTH_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"plan":"household","storage_limit_bytes":10737418240,"entitlement_ref":"acct-7"}'
```

That is the same route and the same credential the admin page uses — the single
write path, with no second door cut for a machine. `GET /api/admin/users`
returns these three fields in the same places, so reading an account, editing
the object and sending it back does what it looks like it does. Three things
about the shape are worth knowing:

- **Every field is optional**, and one you leave out is left alone. A caller
  that sends only `plan` does not reset a ceiling you raised by hand.
- **`"storage_limit_bytes": null` clears** this account's own ceiling, putting
  it back on the instance default. That is how a downgrade is expressed, and it
  is deliberately different from leaving the field out.
- **`entitlement_ref` is opaque.** Jigsmith stores it and never reads it — no
  parsing, no joins, no behaviour depends on its value. It is here rather than
  only in your own system because it is durable with the account: the account
  outlives that system being rebuilt, replaced, or dropped.

### Seeing the ones that differ

Anything maintaining these from outside can fall out of step with itself — a
downgrade it failed to deliver leaves somebody on a raised ceiling
indefinitely. Keeping them current is that system's job; seeing them is not, so
the accounts carrying an entitlement of their own are listed on `/admin/users`,
and over the API:

```
curl -H "Authorization: Bearer $AUTH_TOKEN" \
  "https://jigsmith.example.com/api/admin/users?entitlement=custom"
```

Everyone absent from that list is on the instance default.

**Deleting an account removes its entitlement with it.** These are columns on
the account's own row, so there is nothing left behind and nothing to clean up
— and someone who signs in again afterwards arrives as a new account on the
default, not on their old allowance.

### Anonymous-share attribution

The optional bar uses the existing Jigsmith mark and “made with Jigsmith”, pointing
at the public product origin. It discloses that Jigsmith serves the document,
not its owner, instance configuration, or author identity. Owners can explicitly
show the bar even on an instance whose default is off. Widgets and preview
images are unchanged. Existing artifacts migrate to `inherit`.

Enabled shares use a 36px top strip and a separate sandboxed srcdoc artifact
frame below it. The tool gets its own remaining viewport: `100vh`, fixed bottom
controls and scroll locking refer to that viewport. This costs a browsing
context, escaped HTML bytes and an extra focus boundary; it adds no network
request. The tool cannot access the bar's DOM. This is a compatibility change
only for enabled shares. The tool sees `about:srcdoc` with empty URL query and
hash, and `window.top === window` becomes false; query/hash routing, History
API URL changes, relative URLs and top-level checks can break. The outer
device-width viewport meta overrides the artifact's viewport meta. Long tools
scroll in the child, but printing/Save as PDF can truncate to the visible frame
(round-one Chromium: nine pages hidden, one page shown). sessionStorage uses an
in-memory shim and is lost on reload. HTTP(S) tool links work when the owner has
persisted `links_approved` and the server confirms no protected connection data.
A local wrapper handler uses browser activation and validates the exact child
source, opaque origin and credential-free destination; it has no app credentials
or approval API. The destination replaces the share context (only the share's
iframe in an embed), including for `target="_blank"`; it never opens a popup or
navigates the embedding page. Destination framing restrictions still apply.
Without approval, or when data eligibility cannot be confirmed, HTTP(S) clicks
are canceled and the tool remains intact. Public shares offer no first-use
approval; owners change the existing External links setting in Jigsmith.
Hidden shares retain native navigation, including links when that setting is
false; attribution does not rewrite their previous bytes or behavior.

Approval permits an artifact to request any validated HTTP(S) destination while
browser activation is live; it does not prove a particular anchor was clicked.
Activation may survive an earlier gesture/navigation. The persisted setting and
data eligibility are checked at render time; reopening reflects changes.
Credentialed/connected-data navigation keeps its existing app checks, and no
policy authority is exposed to this local handler. No sandbox token, frame-src
allowance, Gallery capability host or other permission is added. See the
[public wrapper boundary](security.md#optional-anonymous-share-attribution).

On direct shares only, frame focus on load restores initial keyboard input
without moving focus away from an already-focused bar link. Chromium also restores form autofocus; WebKit
suppresses cross-origin form autofocus, so use Tab to reach fields. Native Tab
traversal still crosses the frame. Embedded shares wait for viewer interaction
and do not transfer host-page focus on load.
Fullscreen and clipboard write have explicit delegation within the unchanged
opaque sandbox, but browser policy, permissions and embedding ancestors can
still refuse them. The updated fixture restores fullscreen in both engines;
clipboard succeeds in WebKit in both modes. Chromium without an origin grant
rejects in both modes. With clipboard read/write permission granted to the share
origin, Chromium direct (hidden) shares write and read back successfully, but
attributed shares still reject with `NotAllowedError`: the grant does not carry
to the opaque child. Real-device clipboard permission UX remains unmeasured.
The child retains local storage and fetch shims, without gallery capability bridges. Device access, origin
storage and popups still face sandbox restrictions. Downloads and modal dialogs
are explicit compatibility losses: in Chromium and WebKit a hidden top-level
share downloads a data-URL `<a download>` file; the shown share produces no
download. A hidden share shows `confirm()` and returns false when dismissed;
a shown share silently returns false without showing a dialog, which may cancel
a tool action. Neither `allow-downloads` nor `allow-modals` is added, and shares
have no host download bridge. Other omitted tokens limit pointer lock,
orientation lock and presentation; those APIs were not measured. The tab title
uses the escaped artifact record title; the tool's own HTML title remains inside
the child. Preview metadata appears once at the top of the outer head. Playwright WebKit
does not establish iOS Safari toolbar or permission behavior; a non-scrolling
outer page can keep mobile browser chrome expanded. Disable the bar per artifact
for tools needing full top-level compatibility. See
[security compatibility costs](security.md#optional-anonymous-share-attribution)
for the measured limits.

The product link navigates the current document when opened directly. Inside
any iframe it is intentionally plain text (no href, no tab stop), with a title
explaining how to visit Jigsmith. No popup or top-navigation permission is added.
