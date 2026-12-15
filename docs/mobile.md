# Connecting Exhibit for iOS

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
**Use another account** asks the system for a private sign-in session. Always
check the displayed account before consenting. The browser that opens a full
tool may still be signed in to a different account.
`GET /mobile/authorize` requires a real session and a query containing
`response_type=code`, `client_id=com.momja.Exhibit`,
`redirect_uri=com.momja.exhibit:/authorize`, issuer, resource, device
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

WidgetKit receives an opaque identifier derived from a random local enrollment
generation, the origin and the approved server binding. It survives ordinary
edits but changes on re-enrollment. Picker lookup, timelines, intent execution
and incoming links all resolve it through the current enrollment. Even an
identical binding UUID from another server cannot select data by accident.
An old placement needs a new selection in **Edit Widget**.

Responses use 400 for invalid fields, 401 for missing or expired credentials,
403 for wrong scope, 404 for inaccessible resources, 409 for the device
limit (32), 413 for oversized input, 429 with Retry-After on throttled
pairing and 503 on temporary unavailability. Never log tokens, response
bodies or authorization queries.

## Legacy proxy-only deployments

Normal deployments bootstrap a local account. Keep that protection unless
operating a legacy single-user instance with a trusted authenticating proxy.
With **no users or other login configured**, `EXHIBIT_LEGACY_NO_LOGIN=1`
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

## Disposable local setup

From a built checkout run `go run ./dev/iosserver -udid "$UDID"` with a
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
