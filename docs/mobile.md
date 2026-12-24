# Connecting Jigsmith for iOS

Use an HTTPS app origin. Serve the render origin on a different host so the
browser never sends an app cookie there. The server address must match the
configured `APP_ORIGIN`, including a non-default port. An old server, the
render host and servers with a different issuer cannot accept the connection.
Keep TLS termination at the proxy. Do not disable App Transport Security.

## Device authorization

Migration 066 adds device grants and token digests. The endpoints are
independent of the MCP switch. Discovery is
`GET /api/mobile/v1/capabilities` and returns `protocol` (1), `issuer`,
`resource` (issuer plus `/api/mobile/v1`), `mode` (browser, pairing, or
disabled), `home_schema` (1) and `writes`. Stop new enrollments with
`MOBILE_DISABLE_ENROLLMENT=1`. This leaves established grants usable.
`MOBILE_DISABLE_WRITES=1` disables widget mutations. Restart after changing
configuration.

The iOS app opens the existing login through ASWebAuthenticationSession.
The [configured website](../ios/README.md#default-sign-in-website) is used
automatically. **Advanced** offers private sign-in with **Use another
account** and separate self-hosted setup. The system can show the domain.
The confirmation page shows the account, device and permissions. Expand
**Connection details** to check the verified issuer. Always check the
account before consenting. The browser that opens a full tool may still
be signed in to a different account.
`GET /mobile/authorize` requires a real session and a query containing
`response_type=code`, `client_id=com.momja.Jigsmith`,
`redirect_uri=com.momja.jigsmith:/authorize`, issuer, resource, device
(iPhone or iPad), state, code_challenge and code_challenge_method=S256.
State and challenge are base64url encodings of 32 bytes. The same-origin
POST binds the exact displayed request to the account with a five-minute
signed form. The callback contains state, iss and either code or error.
The code is single-use for five minutes. A server restart cancels the flow.
See [RFC 8252](https://www.rfc-editor.org/rfc/rfc8252) and
[RFC 9700](https://www.rfc-editor.org/rfc/rfc9700).

Send JSON to `POST /api/mobile/v1/token`. Always include client_id, issuer,
resource and grant_type. For authorization_code include redirect_uri, code
and code_verifier. For pairing_code include code and device. The response
has device metadata (id, label, created, last_used and expires), app and
widget. Each credential contains access_token, refresh_token, access_until
and refresh_until. Times are Unix seconds. For refresh_token include only
the common fields and refresh_token. The response is one new credential
for the same audience. Access lasts 15 minutes, refresh lasts 30 days and
a device expires after 180 days. Reuse revokes the entire device. If the
rotation response is lost, reconnect. Never restore credentials from backup.

Only the app can call `GET /api/mobile/v1/library?after=...`. It returns
account, tools (id, title, role, has_home_widget), and next. Continue with
next as the opaque after cursor until empty, 50 items per page. Access is
checked on every request. `POST /api/mobile/v1/logout` removes this grant.
Web Settings uses the session-only `GET /api/devices` (devices array)
and same-origin `DELETE /api/devices/{id}` (204, or refreshed HTML for
htmx). A revoked phone clears on next contact. iOS can retain the last
displayed widget until it reloads. Sign out before switching servers.
The app clears local access before attempting remote logout. If the server
rejects an expired bearer the app rotates the captured refresh token once
in memory to finish revocation. If the connection fails, revoke the device
from web Settings. Reinstalling does not authorize a surviving Keychain item.
A delayed failure from a previous sign-in cannot end the current session.
The app checks the original enrollment when handling a credential failure,
including requests from a dismissed editor or template sheet.

WidgetKit receives an opaque identifier derived from a random local enrollment
generation, the origin and the approved server binding. It survives ordinary
edits but changes on re-enrollment. Picker lookup, timelines, intent execution
and incoming links all resolve it through the current enrollment. Even an
identical binding UUID from another server cannot select data by accident.
An old placement needs a new selection in **Edit Widget**. iOS can retain
the selection label across account transitions. The saved label uses only
a short prefix of this local identifier. The live picker shows approved
titles as section headings, outside the saved entity. **Hide widget details**
removes these headings and title matches from search. The code identifies
a placement choice for the user. Only the full identifier resolves to a
binding. Server authorization is still required.

The local `com.momja.jigsmith` links accept only `setup`, `tool/<placement>`
and `widget/<placement>`. The placement is a canonical local UUID. No
query, fragment, credentials, server or action is allowed. The app reloads
the library and bindings, then opens the native tool. For an active, healthy
browser handoff, `/mobile/open/{bindingID}` rechecks the web viewer, live
device, current approval and tool access before redirecting to the exact
artifact page. A single-user server uses the same owner as its other pages.
An invalid or mismatched link returns 404 without naming the target.

Responses use 400 for invalid fields, 401 for missing or expired credentials,
403 for wrong scope, 404 for inaccessible resources, 409 for the device
limit (32), 413 for oversized input, 429 with Retry-After on throttled
pairing and 503 on temporary unavailability. Never log tokens, response
bodies or authorization queries.

## Legacy proxy-only deployments

Normal deployments bootstrap a local account. Keep that protection unless
operating a legacy single-user instance with a trusted authenticating proxy.
With **no users or other login configured**, `JIGSMITH_LEGACY_NO_LOGIN=1`
skips default administrator creation. This gives every visitor to the app
origin owner access. Configure a private `AUTH_TOKEN` and secure the origin
before enabling this mode. Do not expose it directly. Native API clients
must be able to reach the mobile routes without proxy redirects.

Enrollment in this mode is separately off by default. With
`MOBILE_LEGACY_PAIRING=1`, run `bin/server mobile code` on the host with the
same DATA_DIR and APP_ORIGIN. Enter the 16-character code on the phone
within five minutes. It can be redeemed once. A new code replaces the old
one. Use `bin/server mobile cancel`, `bin/server mobile list` and
`bin/server mobile revoke DEVICE_ID` for operator control. Creating the
first user invalidates legacy codes and devices.

## Rollout and rollback

Upgrade the server and bundled web assets together before inviting anyone to
pair a phone. The [iOS setup and release checks](../ios/Testing.md) cover a
local rehearsal. The website, gallery tiles and browser authentication work
without installing the app.

1. Check the migration numbers against the target branch. The previous
   schema here is 058. Drain all writers, including agent sessions, import
   jobs, schedulers and administrative commands. Stop the old server. Make
   a consistent snapshot of `DATA_DIR`, including SQLite and its WAL, the
   [matching blobs](deployment.md#6-backups-optional) and the server
   configuration. For S3, retain a restorable copy or version of every
   referenced object. Try opening the snapshot in isolation.
2. Protect and keep the same `JIGSMITH_SECRET` or generated
   `DATA_DIR/secret.key`. The server derives the key for review tokens and
   action references from it. Losing the secret also makes saved provider
   keys unreadable. An embedded test router with no secret box uses a
   process-local key and invalidates references at restart.
3. Deploy one complete build. Startup applies 066 (device grants), 067
   (versioned definitions, bindings, receipts and state generations) and 068
   (last successful scheduled saves). The server recognizes preview databases
   that already contain these changes under 059–061 by their schema and
   migration records. Leave the migration records intact.
   Avoid mixed writers. Older binaries
   can omit a new version field or mishandle quota and blob deletion. For a
   staged launch set `MOBILE_DISABLE_ENROLLMENT=1` and
   `MOBILE_DISABLE_WRITES=1` first.
4. Check a pre-upgrade tool, its old versions, a named share, saved state,
   standalone export and an HTML tile. Check discovery with
   `curl -fsS "$APP_ORIGIN/api/mobile/v1/capabilities"`. Verify the issuer,
   resource, `protocol: 1`, `home_schema: 1`, `mode: "disabled"` and
   `writes: false`. Never cache this route or redirect mobile API requests
   to a browser login. Forward the Authorization header. Remove queries
   and sensitive route parameters from proxy access logs as well.
5. Enable enrollment, restart, review a test widget and check read-only
   behavior. Enable writes, restart and refresh before trying a control.
   Confirm one change in the existing browser, then revoke the test device
   in web Settings. Only then roll out the app. Redeploy a separate MCP
   service from the same release if it should offer the new authoring tools.

Older web clients can keep using the gallery widget and state routes.
Omitting a state precondition retains last-writer-wins behavior. Reload
old tabs to pick up conflict handling. A prior server lacking discovery,
a different origin, an unknown sign-in mode, or missing or incompatible
protocol or schema information prevents new sign-in. The app checks
the projection schema again on each fetch. Never substitute fixture data
or reinterpret an unsupported definition. Keep v1 available while v1
devices remain enrolled.

**Incident response.** Disable new enrollment and/or writes and restart.
Stopping enrollment leaves refresh, reads and existing grants intact.
Stopping writes rejects new actions, omits usable action references and
allows previously committed receipts to be checked. These switches leave
ordinary web writes, schedules, chat and reads available. To deny access,
revoke the device or disable the user. To stop all access during recovery,
isolate the service. A device can still display its last snapshot until
WidgetKit reloads.

**Rollback.** Prefer a forward fix with writes paused. For a binary
rollback, isolate the service, stop every writer and preserve a separate
copy of the failed deployment. Restore the entire pre-upgrade snapshot,
matching object versions and original secret in a clean location. Verify
the database integrity, migration level and several body, tile, version
and state reads before bringing back the matching binary. Do not run an
older writer against the upgraded database or drop columns in place.
The pre-upgrade copy lacks later edits and revocations. Reconcile those
changes with the operator before reopening. A restored post-enrollment
backup can revive device grants, old refresh credentials and pairing
codes. Invalidate them on the isolated copy, with foreign-key cascades
enabled, before serving traffic and require fresh enrollment. Discard
outstanding authorization flows. Never replay a queued action into a
restored server.

Run `go test -count=1 ./internal/store -run TestMobileUpgradeAndColdRestore`
for a disposable 058 → current → cold 058 recovery exercise. It checks
the prior body, gallery tile, state and version data without handing a
new-format database to an old writer.

## Disposable local setup

For a [new Mac](../ios/Testing.md) install the dependencies first. From a built checkout run `go run ./dev/iosserver -udid "$UDID"` with a
dedicated booted Simulator. This creates a temporary local CA for that
Simulator and launches the real server with a new database, separate blob
directory, deterministic mock endpoint, and three test users, iris, sam
and lee. Each password is sample- followed by the username and -only.
Only iris has the five sample tools. The app origin is
`https://localhost:19443`, render is `https://127.0.0.1:19444`.
The launcher binds to loopback. It never installs trust on the host.
Use Ctrl-C to remove the temporary data. The CA expires in a day and
its key is never saved. Delete only the dedicated simulator after testing.

After pairing an iPhone with iris, run `node e2e/mobile.mjs "$RUN_DIR" "$EVIDENCE" revoke`
with Node 24 and the dependencies from [browser setup](../e2e/README.md).
It verifies the disposable CA, limits the browser exception to that run's
public key, revokes through Settings with the keyboard and checks persistence.
