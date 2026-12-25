# Experimental API relay and connections

Artifacts keep executing in the browser. An optional relay performs bounded
HTTPS requests, and reviewed connector engines inject credentials outside the
artifact. The runnable examples are in
[examples/connectors](../examples/connectors/README.md). The Connections page
shows the apps enabled by the operator. The account directory uses locally
packaged [app icons](../web/icons/connections/README.md), with a generic
icon for other services. Custom API setup is an advanced option.

## Operator setup

Every phase is off by default. The relay requires a signed-in browser session
or the instance's service token; anonymous pass-through use, public-link
visitors, top-level render pages and widgets cannot spend relay authority.
Use the existing app/render origins, database, blob store and server secret.
For a new development instance on T3 Code, create a private key once and
reuse it on every start. Keep the key directory separate from the database.

```bash
install -d -m 700 "$HOME/.config/jigsmith-dev"
key="$HOME/.config/jigsmith-dev/connector.key"
if [ ! -e "$key" ]; then (umask 077 && openssl rand 32 > "$key"); fi

DATA_DIR=/tmp/jigsmith-connectors JIGSMITH_SECRET_FILE="$key" \
ADDR=:18080 RENDER_ADDR=:18081 \
APP_ORIGIN=http://t3code:18080 RENDER_ORIGIN=http://t3code:18081 \
AUTH_TOKEN=your-dev-service-token \
RELAY_ENABLED=true CONNECTORS_ENABLED=true CONNECTORS_CUSTOM_ENABLED=true \
RELAY_SCHEDULES_ENABLED=true \
go run ./cmd/server
```

Production uses the normal two HTTPS origins and authentication configuration.
All connector modes, including Composio alone, require one external server key.
See [Upgrading saved connections](#upgrading-saved-connections) before enabling
connectors on an existing instance.

| Variable | Purpose |
| --- | --- |
| `RELAY_ENABLED` | Enable the authenticated API relay and its permission UI. |
| `CONNECTORS_ENABLED` | Enable the experimental connection framework. |
| `JIGSMITH_SECRET` | Stable secret from the deployment secret store. With connectors enabled, at least 16 bytes after trimming outer whitespace. Use a random value, such as the output of `openssl rand -hex 32`. |
| `JIGSMITH_SECRET_FILE` | Alternative to `JIGSMITH_SECRET`. Supply an existing file containing exactly 32 raw bytes on a separate mount outside `DATA_DIR`. |
| `CONNECTORS_CUSTOM_ENABLED` | Also enable advanced custom API key, Bearer and Basic setup; off by default. |
| `CONNECTORS_OAUTH_ENABLED` | Enable the reviewed native GitHub OAuth flow. |
| `CONNECTORS_VENDOR_ENABLED` | Enable operator-reviewed managed OAuth providers. |
| `CONNECTORS_STANDINS_ENABLED` | Enable short-lived placeholder credentials for clients that require a token value. |
| `RELAY_SCHEDULES_ENABLED` | Enable declarative fetch-to-state refreshes. |
| `RELAY_ALLOW_ORIGINS` | Optional operator ceiling, as comma/space-separated exact origins. |
| `RELAY_DENY_ORIGINS` | Operator origin denylist; denial wins over artifact approval. |

Connector subphases, including custom setup, require `CONNECTORS_ENABLED`;
schedules require the relay. Enabling connections alone does not expose a generic
credential form. Custom setup lives in the advanced connection settings, separate
from named account connections. Existing native connections can still serve
approved tools when custom setup is disabled; creating or repairing one requires
the custom flag.
Origins and viewer grants remain necessary after enabling any flag. No
pre-existing allow row silently becomes a relay or connection grant.

## Upgrading saved connections

1. Stop Jigsmith and keep a trusted pre-upgrade database backup. Back up the
   original server key separately. Protect both backups against modification.
2. If your existing `JIGSMITH_SECRET` is shorter than 16 bytes after trimming
   outer whitespace, follow [the short secret procedure](#replacing-a-short-server-secret)
   below in place of steps 2 and 3. Otherwise keep its exact value. If
   Jigsmith generated `DATA_DIR/secret.key`, move the original 32-byte file
   unchanged to a separate secret mount and set `JIGSMITH_SECRET_FILE` to its
   path. Restrict read access to the server. Leave no copy on the data volume.
   The file contains binary key material. Pasting its hex or base64 encoding
   into `JIGSMITH_SECRET` would produce a different key.
3. For an existing database with saved connections, run
   `server connection upgrade` once with the new binary, the original
   `DATA_DIR` and exactly one external key source. Use the stopped,
   trusted database. The old format cannot prove which destinations were
   originally approved. Inspect the saved accounts and settings first if
   there is any doubt. Never put this command in a restart script.
4. Check the reported counts. The command runs database migrations,
   clears the old response cache and binds readable credentials to their
   saved owner, account and settings. It exits without contacting providers
   or starting a listener. If interrupted, rerun it on the same trusted
   snapshot. It skips accounts already upgraded.
5. Start Jigsmith normally. Verify a known account before resuming scheduled
   work. The first requests fetch fresh responses. The server checks key
   length and file location. Operators must ensure randomness, separate
   storage and independent backups.

Fresh installations skip the upgrade command. With connectors disabled and
neither key setting, Jigsmith retains the generated-key behavior. Opening a
database with the new binary, even with connectors disabled, applies the
schema migration and clears pre-upgrade response caches. Ordinary startup
never converts an old credential. Old or unreadable accounts appear as
`needs_reconnect` with `recovery_required` set and their unverified settings
hidden. On Connections, **Get help** shows the local connection ID for an
administrator. Owners can also choose [local removal](#recovering-an-unreadable-account).

### Replacing a short server secret

Older releases allowed short values of `JIGSMITH_SECRET`. A new key alone
cannot open the data encrypted with that value. For this case only, convert
the saved connections and all personal agent provider keys together.

1. Keep Jigsmith stopped. Preserve the trusted backup and the old secret
   separately. Configure a new, stable random `JIGSMITH_SECRET` or an external
   32-byte `JIGSMITH_SECRET_FILE` as the destination. Use this new key for
   the command and every subsequent startup.
2. Supply the original, nonempty environment value through a protected pipe
   or file outside the data volume, preserving every byte. The following
   example assumes the old secret is mounted at `/run/secrets/jigsmith-previous`.
   An extra newline changes the key. Keep both secrets out of command arguments.

   ```sh
   server connection upgrade --legacy-secret-stdin < /run/secrets/jigsmith-previous
   ```

3. The command accepts the old secret only during this offline conversion.
   If any connection or agent key cannot be verified, the credential writes
   roll back together. Schema migrations and cache cleanup have already run.
   Check both keys and the trusted backup before retrying. Repeating the
   command with the same destination leaves converted records unchanged.
4. After success remove the old input from the server. Resume the main
   procedure at step 4. Check a saved agent key as well as a connection.
   OAuth clients must register again, existing grants remain valid, and
   users should reload open tabs and refresh Home widgets to renew signed
   references.

### Recovering an unreadable account

Check the original server key first. A wrong key can make healthy accounts
appear unreadable. A failed conversion leaves the encrypted bytes and
provider status intact. Restore the correct key and repeat the upgrade on
the trusted snapshot. Restoring the correct key alone suffices for accounts
already upgraded. Rollback requires the pre-upgrade database and matching
key. Earlier backups may still contain keys and cached responses.

If the saved settings cannot be verified, avoid entering replacement
credentials. To keep the account, choose **Get help** and ask the administrator
to check the server key and upgrade. To discard it, choose **Remove connection**
beside **Account unavailable** or on the help page and confirm. This permanently
removes the local connection and its links to all artifacts, even if an
upgrade could have recovered it. Saved artifact data remains. Jigsmith makes
no provider calls. Check the provider’s settings and revoke access separately.

Use **Disconnect** for verified accounts, including expired sign-ins.
An unreadable account cannot prove whether it had a remote authorization,
even when its stored type says it was local. For offline cleanup, an operator
can release the local slot after independently confirming that no remote
access remains. This command also protects accounts that can still be upgraded.

1. Confirm the account and revocation independently of the damaged row.
   For an advanced connection, confirm that the provider key was revoked
   or that there was no remote access to revoke.
   Stop Jigsmith and keep a backup. Check the configured key against a known
   working account and confirm the local owner and connection IDs.
2. With the same `DATA_DIR` and external key, run
   `server connection forget-unreadable <owner-id> <connection-id> --remote-revoked`.
   The flag records the operator's confirmation for this invocation.
   The command makes no provider calls. It removes the selected local
   connection and its grants only if it is unreadable with the supplied key.
   A wrong key can cause data loss.
3. Restart Jigsmith. The owner can now add a new connection and approve its
   destinations or complete profile deletion.

## Provider setup

For GitHub, set `CONNECTORS_GITHUB_CLIENT_ID` and
`CONNECTORS_GITHUB_CLIENT_SECRET`, then register
`APP_ORIGIN/api/connections/oauth/github/callback` with the OAuth application.
The flow binds expiring, one-shot state and PKCE to the initiating browser;
tokens and refreshes remain server-side. `CONNECTORS_GITHUB_SCOPES` selects the
operator's reviewed scopes. Endpoint overrides exist for fixture and enterprise
configuration and remain HTTPS-only.

For managed OAuth, set `CONNECTORS_VENDOR_NAMESPACE` to a stable, instance-specific
name and configure `CONNECTORS_VENDOR_PROVIDERS` as a reviewed JSON object:

```json
{
  "slack": {
    "name": "Slack",
    "engine": "nango",
    "origins": ["https://slack.com"],
    "daily_limit": 100,
    "cache_minutes": 5
  },
  "linear": {
    "name": "Linear",
    "engine": "composio",
    "auth_config_id": "ac_operator_config",
    "toolkit": "linear",
    "origins": ["https://api.linear.app"]
  }
}
```

Use the provider configuration key registered in Nango; Composio additionally
requires its auth config ID and toolkit slug. `CONNECTORS_NANGO_SECRET_KEY` and
`CONNECTORS_COMPOSIO_API_KEY` configure their respective control-plane clients.
Their base origins default to `https://api.nango.dev` and
`https://backend.composio.dev`; `CONNECTORS_NANGO_BASE_URL` and
`CONNECTORS_COMPOSIO_BASE_URL` override them with HTTPS origins. Optional
self-hosted Nango uses the same public-address boundary, with no private-network
exception. `CONNECTORS_VENDOR_IDLE_DAYS` defaults to 30.

The legacy `CONNECTORS_NANGO_PROVIDERS`, `CONNECTORS_NANGO_NAMESPACE` and
`CONNECTORS_NANGO_IDLE_DAYS` remain accepted when their canonical counterpart is
absent. A legacy provider map selects Nango; a canonical map must explicitly
select an engine. Invalid engines, origins, credential positions or delivery
modes fail startup without printing configuration values. Native GitHub OAuth,
Nango providers and Composio providers can operate together.

The vendor interface covers start, completion, status, injection or forwarding,
and revocation. Jigsmith retains grants, entitlement checks, the allowlist,
credential-origin binding, quota reservations, encrypted caching, stand-ins and logs.
Vendor errors become `needs_reconnect`, `rate_limited`, `refused` or
`upstream_error`, with safe messages shared by the relay and trusted UI.

### Delivery modes and migration

Nango uses **inject** mode: Jigsmith retrieves managed credentials and authorizes
each checked hop through its own egress gate. Provider response bodies do not
pass through Nango. Composio uses **forward** mode: Jigsmith checks the initial
exact origin, operator policy, public DNS answers, method, headers and body
before handing a sanitized request to Composio. The same deadline and decoded
response limits apply. Composio performs the provider dial and redirects, so
Jigsmith cannot pin that dial, check its redirect hops or scrub reflected
credentials it never receives. The grant preview and saved connection identify
the engine, delivery mode and this limitation. There is no silent fallback from
inject to forward mode.

Connections persist their engine, external reference and reviewed provider
settings. Changing a provider's configured engine affects new connections and
new flows only. Existing connections keep their original engine and policy;
the UI reports changed configuration. When a provider requests a new sign-in,
a verified account can reconnect under its pinned engine and reviewed policy.
If the settings themselves cannot be verified, use
[account recovery](#recovering-an-unreadable-account) instead. Reconnection
preserves the connection ID, tool grants, schedules and request quota without
using another connection slot.
Cached responses and stand-ins are invalidated when the credential is replaced.
It does not move an existing account to another vendor or expand its API origins.
Keep the original engine's operator key configured until its connections are
removed. Jigsmith retries retiring the previous authorization if the provider
is temporarily unavailable.
Migration 049 pins earlier managed connections to Nango. The credential
upgrade recovers any missing account reference from the encrypted record
and checks that an existing reference matches before sealing it.

Migration 052 records unfinished managed authorizations before authentication
starts. If consent succeeds but local completion fails (for example, because
the account limit changed), Jigsmith revokes the unused remote account. Failed
revocation stays in a durable queue and is retried by maintenance after restart.
Abandoned authorizations are also cleaned up; Nango flow ownership remains
until the provider's authentication session expires. Cleanup checks for an
already-saved account before revoking, and account deletion drains unfinished
authorizations as well as saved connections.

When you confirm a replacement, Jigsmith checks the saved connection and any
artifact review again. One database transaction saves the new authorization
and changes the pending cleanup record to point to the old authorization.
Only then does Jigsmith ask the provider to retire the old one. A failed
retirement stays queued across restarts. If the review changes before the
transaction commits, the original account stays in place and Jigsmith retires
the unused replacement instead.

Indeterminate provider outcomes need operator attention: a lost Composio setup
response can omit the remote account ID, and a Nango response can omit a usable
session expiry. Jigsmith retains these records in `pending_vendor_connections`
for operator reconciliation. Keep the original engine configured,
reconcile the pinned owner/provider/flow metadata against the vendor account,
and remove a pending record only after confirming no remote authorization
remains. These pending authorizations are separate from the saved-connection
count in Vendor usage. Live vendor reconciliation remains part of staging
validation; this epic adds no provider catalog.

Operators can inspect **Vendor usage** under **Advanced connections** or
`GET /api/admin/connector-usage`. It reports the current UTC month's management,
injected-provider and forwarded-provider attempts per engine/provider, plus
currently stored connections. Counts persist across restarts and failed
attempts, exclude cache hits, and survive deletion as anonymous aggregates.
They are cost inputs, not an invoice or a dollar estimate. The existing
entitlement system limits native, OAuth and managed connections separately.

### Composio verification (2026-10-23)

The implementation uses current v3.1 hosted Connect Links and connected-account
polling, not the retired managed-OAuth initiation flow. Browser binding and the
returned account's owner, auth config and toolkit are checked before saving.
[Connect Link reference](https://docs.composio.dev/reference/api-reference/connected-accounts/postConnectedAccountsLink),
[connected-account reference](https://docs.composio.dev/reference/api-reference/connected-accounts/getConnectedAccountsByNanoid).

Current credential APIs redact both managed and custom-app secrets and do not
provide a supported token-export path; this requires forward mode.
[Token custody](https://docs.composio.dev/docs/security/token-custody).
Proxy Execute supports HTTP endpoints beyond predefined tools, but restricts
absolute targets to the connected account's scheme and registrable domain;
Jigsmith applies a stricter exact-origin policy. The adapter uses documented
methods and header/query parameters, preserves upstream status and safe headers,
and reconstructs the parsed data response. Binary download URLs are refused;
no vendor-supplied download host is fetched. Encoded upload envelopes must also
fit the control-plane request cap, which can make their effective raw-body cap
smaller than the relay's one MiB.
[Proxy contract](https://docs.composio.dev/reference/api-reference/tools/postToolsExecuteProxy),
[proxy behavior](https://docs.composio.dev/docs/extending-sessions/proxy-execute).

Composio processes proxied request and response data. Its published standard
retention stores payload logs for up to one year. Zero Data Retention is a
separate project/plan control for covered calls, with metadata still retained;
managed OAuth apps require Enterprise for that coverage. Jigsmith neither
configures nor verifies this vendor setting. Review it before granting access.
[Privacy policy](https://composio.dev/privacy),
[ZDR scope and exclusions](https://docs.composio.dev/docs/security/zero-data-retention).
Programmatic provider revocation is best effort; local/vendor deletion can stop
further use without proving that an upstream token was revoked. Unsupported
providers may require cleanup in the provider's own settings.
[Revocation reference](https://docs.composio.dev/reference/api-reference/connected-accounts/postConnectedAccountsByNanoidRevoke).

## Using a connection

1. Open **Connections** from an artifact’s menu or choose **Manage
   connections** in Settings. Choose an app and select **Connect**. Give the account a name you’ll recognize and sign in.
   Signing in saves the account privately. No artifact has access yet.
   Use **Add another account** under a saved account to sign in again.
   Give each account a distinct name, such as Work or Personal. Jigsmith
   numbers repeated names to help you check your selection before linking.
2. For an account you’ve already connected, choose **Link to artifact**.
   Search for the artifact and select it. If you started inside an artifact,
   choose **Link** beside the account.
3. Check the account, the artifact and who shared it. Review **Where your
   data goes**. Only link an artifact you trust. Choose **Link account** if
   you agree. If you leave site access unchecked, you can allow it later
   under **Review**. A linked account can work right away on sites
   the owner has already approved, even if you leave new sites unchecked.
   Only the owner can approve sites for the artifact.
   If linking fails, the selected sites stay unchanged. When **Any site**
   is on, the artifact can send your results to any website without
   asking. The service credential remains restricted to its approved sites.
4. As the owner, choose **Build with connection**. The artifact opens with
   the app beside the message field. If you have several accounts for
   the same service, the pill also helps identify the selected account.
   Tell the agent what to build, such as
   “Show my next three meetings.” The app is attached to this message only.
   Choose **×** on its name to remove it without unlinking the account.
   You can also choose **Build** beside an account already linked to the artifact.
   The first request through Jigsmith may ask for separate permission.
   People using a shared artifact can link their own accounts and open the
   artifact without editing it.

The Jigsmith agent can suggest a connection in **Modify**. If you leave
during a build or edit, **Review access** shows any suggestions you missed
when you next open the artifact. Choose **Not now** to keep using it and
return through **More → Review access**. A suggestion you already saw
in the conversation stays available without interrupting you again.

In the review, **Connections** or **Modify**, choose **Review** to sign
in or pick a saved account, then check access as above. With several
accounts you can also choose **Add another account**. **Dismiss** removes
the suggestion everywhere and leaves access unchanged. When you start
from **Modify**, **Continue conversation** takes you back to the original
chat when available in the same tab. Linking never sends a message.
Use **Back to chat** if you cancel sign-in. This tab keeps an unsent text
reply for up to 15 minutes during review. If leaving would discard an
attachment, marks or a queued change, Jigsmith asks you first.

Expand an account to see which artifacts use it, add another account,
reconnect, or disconnect it. For **Account unavailable**, choose **Get help**
to recover it or [**Remove connection**](#recovering-an-unreadable-account)
to remove it from Jigsmith only. To remove access for one artifact, open its
connection and choose **Unlink from artifact**. Saved results remain.

### Starting from an external agent

A connected MCP agent can [discover named services and suggest
access](agent.md#building-with-connections-and-ai) while building an
artifact. It can see whether an account is saved and whether a link needs
repair. The person chooses the account in Jigsmith. Already linked custom
sites can be discovered by origin. Private paths and account details stay
out of discovery. An agent can still read the artifact’s source and saved data.

Follow **Open in Jigsmith** or open the artifact from the library. In
**Review access**, choose **Review** beside the account you want to use.
If you have no saved account, choose **Review** beside the service to sign
in. Choose **Reconnect** to repair a broken link. Check the account and
its destinations, then choose **Link account**. Cancelling returns to the
same artifact.
Sign-in alone never links an account. On this path the site choices and
**Server requests** are separate steps in the artifact review. Approve
only what you intend to allow. A server request can change data, even
when the artifact presents itself as a viewer. With **Any site** enabled,
server requests still check the explicit list of approved sites.

Use **More → Review access** to finish later. After a change, new requests
appear on the next visit. An open page offers the new version separately
so you can finish your work. Unlink accounts in **Connections**. An agent
dropping its request does not unlink them. Sign-in returns are bound to
the current viewer, artifact, request and service. If a return is stale,
reopen the latest version and review it again.

### Custom accounts

Custom credentials live under **Advanced connections** and appear only when
`CONNECTORS_CUSTOM_ENABLED=true`. Custom connections choose an exact HTTPS
origin and a reviewed credential position. API key headers cannot control
Host, cookies, browser identity or transport framing. Basic accepts either an
origin, username and password or a pasted HTTPS URL with embedded credentials.
The latter is split into origin, credentials and a private base path. Credentials
and the base path stay encrypted; artifact paths are relative to the saved base
URL. A private base ending in `/private/api` and an artifact request for
`/accounts` becomes `/private/api/accounts` at the provider. Safe metadata and
stand-in access URLs expose only the origin and a virtual `/` root. Jigsmith
does not redeem setup tokens or make a claim request. Redeem any token outside
Jigsmith and paste the resulting URL only into the trusted connect UI.

Each generic connection can set a maximum number of provider requests per UTC
day and a GET response reuse interval in minutes. Zero or blank means no daily
limit or no reuse. The relay reserves quota before contacting the provider and
stores reused responses encrypted. Both controls are shared by every artifact
and device using the connection; cache hits spend no additional quota. Redirect
hops each reserve a request. Cache keys distinguish forwarded representation
headers; partial and uncacheable responses do not replace a full response.

The generic-connection migration converts earlier experimental native records
with a Basic authorization recipe by their stored shape. It retains their IDs,
encrypted credentials, private endpoint mapping, quota/cache settings, grants
and saved-data provenance. Existing artifacts continue using their public
paths; no reconnect is required.

**There is no read-only connection** (Exh-cxzb). Jigsmith once split reads from
writes by HTTP method, and that boundary was wrong in both directions: a GET can
change data (an unsubscribe link, a one-time token, an export that starts a
job), and a POST can be a pure read (a GraphQL query, a search body). It also
did nothing for confidentiality, which is the larger risk once data reaches
artifact code. No generic rule can make it accurate, so there is none: relay
consent is one decision per artifact and viewer, and a connection attaches its
credential to GET, HEAD, POST, PUT, PATCH and DELETE alike.

What a connection can read or change is exactly what its credential can, as
decided by the provider. To limit a connection, create the credential with
narrower permissions there — a fine-grained token with read-only scopes, a
key restricted to particular resources — and connect that. OAuth and managed
connections are limited the same way, by the scopes their consent granted.

Upgrading removes `allow_writes` from saved connections and keeps relay consent
that already covered every method. Consent given for reads only was agreed to
under copy that promised GET and HEAD, so it is cleared and the viewer is asked
again. An operator provider map that still sets `allow_writes` refuses to load,
naming the provider, until the field is deleted.

**Connection grants are additive.** The artifact's approved origins remain its
network boundary. A verified connection supplies credentials only to its matching
API origin. An artifact may use two connections at different origins alongside
an approved public API, stylesheet, font or CDN. Each matching API receives only
its own credential. Approved standalone requests carry no connector credential.
Unapproved origins still require the ordinary network approval, and operator
policy remains enforced. The artifact page and its conversation use the same
origin-approval flow.

If a linked account cannot be verified, Jigsmith cannot tell which destination
it used to cover. For that viewer and artifact, the server pauses anonymous
relay requests and public cache hits until the account is recovered or unlinked.
Other verified connections still work. The saved network approvals stay intact.

Credential custody protects the secret. Once an API response reaches artifact
code, that code can process it, save it and send it to other approved origins.
Jigsmith cannot guarantee that returned data stays at the source API. Review the
artifact and its network permissions before giving it sensitive account access.

Removing a grant or revoking a connection stops future credential use without
changing other origin approvals or deleting saved responses. Disabling connectors
does not narrow approved standalone network access. Optional **Clear saved data**
removes stored state; it is never required to approve an origin or use another
connection. Legacy `permitted_egress`, `data_origins` and retained policy records
remain compatibility/provenance metadata only, with no network authority.

Connections are personal in V1. A recipient connects their own account; sharing
a tool never lets them use the owner's credential, cache authority or stand-in.
The store and service enforce the current viewer as the connection owner,
including relay requests and schedules. `share_with_recipients=true` is rejected.
Migration 051 clears the old shared-credential flags without deleting saved
results. Saved-result provenance remains with the shared-state owner and
authenticated readers after grants are removed or sharing mode changes.
Public links cannot use the relay.

Saved results are a separate decision, governed by the tool's sharing settings.
Named recipients use their own saved data in Separate Data mode; Shared Data
uses the owner's saved data and lets recipients update it. A public link shows
the owner's saved data in either mode, without letting visitors write it back.
These results can include data previously fetched from a connected account.
The share panel explains this before a link or shared-data mode is enabled.
Connecting an account grants no permission to share its credential, and sharing
saved data grants no account access. Removing a connection does not erase copies
already saved or downloaded.

Artifact code uses ordinary HTTPS `fetch` with no credentials. Safe granted
metadata is available from `await window.jigsmith.connections.list()`, including
provider, origins and any public endpoint. Models can call `list_connections`
and `request_connection` using a provider ID from the returned list; configured
managed services are named individually. Requests appear in Jigsmith and grant nothing until a
person completes them. Each request provides a setup action that keeps the
originating tool in view. The person still reviews and allows the connection
for that tool; merely asking or finishing sign-in grants no tool access.
Agents cannot acquire credentials, submit recipes, edit grants or retrieve secrets.
For advanced public APIs, `propose_api_connector` may propose a validated origin,
authentication type and header. The private typed card requires the person to
explicitly trust the exact destination and privately enter a key before creating
a connection. Approving links it to the proposing artifact; proposing alone
grants nothing. See
[agent-api-connectors.md](agent-api-connectors.md). Native duplicate prevention
also applies to manual setup: one active connection per owner/origin/header;
proposals reuse existing credentials rather than overwrite them.

Setup begun from a tool keeps that context through native credential setup,
GitHub consent and managed-provider consent. GitHub cancellation or a bound-flow
failure returns to the same context with a recoverable error. Return destinations
are generated from validated tool IDs, never accepted as arbitrary URLs.

**Reconnect** repairs a saved connection instead of creating another one. Native
repairs replace only the secret (or Basic username/password) and preserve the
name, origin, credential header, base path and limits. A replacement Basic URL
must match the stored destination and base path.

For GitHub and managed accounts, signing in may select a different account at
the provider. Jigsmith cannot reliably verify that it is the same account.
After returning from sign-in, check the saved account name and linked artifacts
in Jigsmith. Choose **Use new sign-in** only if you want those artifacts and
their scheduled requests to use the selected account, including any requests
that can make changes. If you’re unsure which account you selected, choose
**Cancel** and sign in again.

The decision is bound to the original login, browser, saved connection and
tool. GitHub’s authorization code stays on the server until confirmation.
For a managed provider, cancellation queues the unused authorization for
cleanup. Existing links and schedules keep using the saved connection.
Confirmation clears cached responses and stand-ins. It does not approve
new origins or create links to other tools.

When enabled, `window.jigsmith.connections.get(connectionId)` obtains an inert,
expiring stand-in. The relay accepts it only for its viewer, connection,
designated header and reviewed origin; misuse is refused. Stand-ins do not
grant network permission and should never be persisted in source, state,
widgets or transcripts. Native attach-by-origin remains the simpler path.

## Request boundary

The frame uses a document-bound host bridge; the host pins the artifact and
viewer. Its app-owned authority is absent from artifact source and state.
Responses return as bytes to the opaque frame, where the shim constructs a
`Response`; host code never inserts provider bytes into its DOM. Current artifact
origin approvals, viewer relay consent and matching connection grants are checked
on requests. A connector never changes the artifact's other approved origins.
The same checks apply to direct relay API calls and scheduled fetches.

External links retain their ordinary artifact approval flow. Connector grants
add no response-data destination ceiling to links, scripts, styles, fonts, image
loads or other browser requests. Source and document authority checks continue
to protect the trusted host bridge and state synchronization.

Private connected documents open only inside Jigsmith, with an opaque sandbox
and an exact parent frame policy. Code edits keep the same document path.
On refresh, the app obtains a fresh signed URL and source-specific API policy.
It closes the old document's relay port and discards its browsing context
before installing the new policy. The conversation and its event stream
remain on the host. A change to the private data boundary requires a new
page with its own frame policy. Artifact frames cannot mint credentials.

Gallery widgets show saved data inside a script-free
app-owned wrapper pinned to the widget's render path. Saved-data provenance
continues after revocation, while visibility follows the tool's existing sharing
settings. A shared saved result never authorizes use of the account that supplied
it. These privacy checks do not limit the artifact's approved network origins.
HTTPS previews require the browser's iframe Fetch Metadata
header. On plain HTTP development origins, where browsers omit it, the referrer
must instead name the exact trusted app origin. The trusted widget wrapper sends
only that origin; render documents still send no referrer.

`internal/egress` enforces all of the following for native and inject-mode
connections, ordinary relay requests, acquisition flows and refreshes. Forward
mode shares the initial request and response boundary described above, with
the disclosed exception for the vendor’s provider dial and redirects:

- HTTPS only; exact normalized origins on the initial URL and every redirect.
- Public IPs only. Legacy numeric IP spellings, loopback, private, link-local,
  metadata, shared-address, reserved and transition ranges are refused without
  an approval option. Every DNS answer is checked; dialing uses a checked
  literal and cannot resolve the hostname again during the connection.
- No environment proxy, cookie jar, browser cookies, guest Authorization,
  Origin, Referer, Host, forwarded identity or arbitrary custom request headers.
  A small allowlist covers negotiation, content type, conditional requests and
  ranges. Trusted credential injection runs afresh for each checked hop.
- One MiB request bodies, four MiB decoded responses, 64 KiB guest headers,
  five redirects and a fifteen-second request deadline. Gzip and deflate are
  decoded before the response byte limit is applied.
- Safe response headers only. Set-Cookie, hop-by-hop fields and upstream CORS
  policy are not delivered. The User-Agent identifies `Jigsmith-Relay/1` and the
  instance URL.

Relay token buckets allow bursts of 120 requests per owner, 60 per artifact and
300 per target origin, refilling at those rates per minute. A local throttle
returns `429`, `code: relay_rate_limited` and a `Retry-After` delay. The trusted
browser bridge waits and retries GET/HEAD requests for up to one minute, within
the frame's existing request deadline. Each attempt checks current consent and
policy. Abort and navigation cancel queued retries; other methods, daily quota failures,
permission failures and provider responses are never automatically replayed.
Large GET imports therefore slow down while retaining the relay limits.
Provider 429
responses impose instance-wide origin back-off using `Retry-After`, including
redirect destinations. Credential-free GET responses are cached only with
explicit public `Cache-Control` freshness, scoped to viewer, artifact and policy;
the cache caps TTL at five minutes and memory at 16 MiB. Generic connections
add their user's persistent daily limit and encrypted response reuse policy,
so repeated page opens need not spend provider quota. Empty browser GETs use
this cache too. `no-cache` and browser `reload` fetch a fresh response and
replace the reusable entry; `no-store` bypasses both reading and writing it.
Provider responses marked `no-store` or `no-cache` are not retained.

The persistent connector cache holds at most 64 entries / 32 MiB per connection
and 1,024 entries / 256 MiB across the instance, measured as encrypted bytes.
Entries cannot exceed 12 MiB each. Writes evict the soonest-expiring entries
within both budgets. Expired entries are deleted on reads and writes, and
maintenance runs at startup and every six hours even with connectors disabled.
Deleted SQLite pages can be reused; these limits bound retained cache data,
not the database file's historical high-water size.

Jigsmith scrubs known reflected credentials and private paths before sealing
a cached response. A per-entry marker lets a later hit substitute the
current viewer’s active stand-in or a neutral redaction. Operator keys
always receive a neutral redaction. The cache stores no credential snapshot.
Activity and relay logs contain
only owner/artifact, origin, method, status, bytes and latency: no bodies, access
URLs, request paths or query strings.

## Scheduled snapshots

The artifact's connection page can schedule a credential-free GET URL, a saved
state key and an interval of one hour to one year. A stable random initial
offset spreads provider traffic; workers claim due rows and recheck account access,
entitlements, origin approval, relay grants and matching connector authorization at execution.
Disabled accounts cannot start a refresh, even when entitlement limits are off.
The worker rechecks account access before saving a response, so disabling an
account during a request preserves its previous saved data. Jobs remain
scheduled and can resume when the account is enabled again.
Only a successful UTF-8 text/JSON response of at most one MiB replaces the key;
errors preserve the previous value. A worker never interprets JavaScript,
templates or provider responses as code. Widgets only read saved state.

The Connection Check example can save a scheduled HTTPbin response to its shared
app/widget state key. Use a credential-free URL at the granted public origin;
the relay adds any granted connection's credential when the schedule runs.

## Portable exports

**Download app** includes all current saved data, including connected-account
results, in a ZIP with `index.html`, `state.json`, `jigsmith.json`,
the browser bridge, `serve.mjs` and a README. Its manifest contains allowed
origins and nonsecret connection requirements, with no original connection IDs,
access paths or credentials. Review saved results before giving the ZIP to
someone else; erase unwanted saved data first if necessary. **Export JSON** also
includes saved results but no connection credentials. The single-file **Download
file** export includes source and assets, without stored localStorage data or
connection credentials. It lists origins that still require a relay. Neither form
silently carries a Jigsmith grant.

Unpack and run `node serve.mjs`, or build `go build ./cmd/jigsmith-run` and run
`jigsmith-run app.zip`. The Go runner also accepts a directory. Node is covered
by the parity tests; Bun and Deno may use their Node compatibility support.
The export records the resolved theme ID in `jigsmith.json` and embeds its palette in `serve.mjs`. The Go runner reads the ID and loads its built-in palette. Both runners’ toolbars and Connections pages follow the system light or dark preference offline.

Saved data persists locally. ZIP-based Go runs write a `.state.json` file beside
the ZIP. Use the local app's **Connections** page to re-enter API keys, bearer
tokens, Basic credentials or a pasted Basic credential URL. Local secrets live
in runner memory until it stops; `JIGSMITH_CONNECTIONS` can supply local generic
credentials as JSON instead. OAuth/managed exports reconnect as local bearer
requirements rather than exporting an existing provider token or vendor binding.
Local stand-in and OAuth acquisition flows are not exported.

Both runners use the same origin, redirect, header and private-address rules.
The Go runner reuses `internal/egress`; the zero-dependency Node runner pins
checked DNS literals and caps decompression. Both render artifact code in an
opaque frame, including direct visits to the render URL. Exact Host checks,
Origin checks and a per-session CSRF token protect local mutation and relay
endpoints. The host permits only local frame navigation, and connection changes
rotate the render authority before new data can be returned. The manifest’s
approved origins determine the frame CSP; local connections add credentials
only at matching origins. Multiple connections and approved standalone requests
work together after disconnects, credential replacement and runner restarts.
Legacy policy sidecars do not narrow network access. Response bytes never enter
the host DOM. The listener defaults to loopback. An explicitly exposed listener can configure
an additional exact authority using `JIGSMITH_PUBLIC_HOST` or `-public-host`.

## Backend decision and validation

This implementation supersedes the synchronous artifact backend POC in
[Exh-co2m](../.tickets/Exh-co2m.md) for external API and account access. No
QuickJS/WASM runtime, artifact server script or Workers-style handler is shipped
here. Browser execution remains the model. Declarative schedules cover fetch and
cache refreshes; browser automation, inbound webhooks and shared server authority
remain separate future design questions rather than reasons to execute arbitrary
artifact code now. This also records the reconciliation direction for
[Exh-h5va](../.tickets/Exh-h5va.md).

Validation includes hostile headers, redirect credential isolation, numeric and
mapped IP spellings, private/mixed DNS answers, rebinding-resistant literal
dialing, decoded-size limits, quotas, revoked grants, account deletion and
encrypted secrets. Standalone tests exercise a real Node process and Go HTTP
handler against TLS fixtures, including generic Basic URL parsing, local reconnects,
cache behavior and stale render policies. Real provider accounts were not
available; a passing fixture test is not a claim of live account access.

The integrated example was also exercised in the browser: a bearer connection
created through the app's form authenticated against HTTPbin, with its reflected
token scrubbed before delivery and state persistence. Fieldnotes returned live
arXiv results. A due scheduled HTTPbin fetch saved an authenticated, scrubbed
snapshot with no artifact page open, and the connected gallery widget rendered
that saved state. The actual downloaded Node bundle reconnected through its
local form and authenticated independently against HTTPbin. Desktop, mobile and
dark configuration views were checked.

Validation commands: `make assets`, `go test ./...`, and `go vet ./...`.
Security checks include the real Chromium bridge/widget tests and race tests
for the egress gate, connector engine and standalone runners. Review images are
in [screenshots/Exh-g2vv](screenshots/Exh-g2vv).
Shared native/Nango/Composio fixtures cover grants, credential custody, allowlists,
quota/cache and feature flags. Managed fixtures also cover bound consent,
engine changes with existing connections and pending flows, normalized errors,
reconnect state, revocation, response caps and persistent cost counters. The
full normal Go suite passes. A broader store race run reached the default
ten-minute timeout in the large account-deletion fixture; focused affected
store races pass.

Additive-permission regressions exercise two distinct connections alongside a
standalone API/CDN, both managed engines together, origin approval while
connections are attached, schedules, legacy saved policies and independent
response reuse. Go and Node runners use the same parity fixture. Chromium loads
an approved stylesheet in the viewer without an access prompt. The running ticket visualizer also loads its previously approved CDN
icons while GitHub relay requests return successfully, without clearing state
or changing the saved approvals. Updated interface evidence is in
[screenshots/Exh-s47o](screenshots/Exh-s47o).

The shared native sharing dialog keeps account access separate from saved-result
sharing. Viewer navigation checks connection-data policy before opening a link
and again after permission, discards stale preview requests, and preserves
no-referrer navigation. Requests received while link approval is pending are
dropped immediately, so delayed policy checks cannot replace that approval or
its error message.

The personal-account and advanced-setup corrections are shown in
[screenshots/Exh-k6gt](screenshots/Exh-k6gt):

- [Personal connections on desktop](screenshots/Exh-k6gt/01-personal-connections-desktop.png)
- [Personal connections on mobile in dark mode](screenshots/Exh-k6gt/02-personal-connections-mobile-dark.png)
- [Advanced custom setup](screenshots/Exh-k6gt/03-advanced-custom-setup.png)
- [Repairing an existing connection](screenshots/Exh-k6gt/04-reconnect-existing-account.png)
- [Sharing saved results](screenshots/Exh-k6gt/05-sharing-saved-results.png)
- [Relay consent](screenshots/Exh-k6gt/06-relay-consent.png)

Live generic Basic account access, registered GitHub OAuth, Nango and Composio
staging flows/costs and one live model generation require external credentials; those checks are tracked in
[Exh-3kvx](../.tickets/Exh-3kvx.md).
