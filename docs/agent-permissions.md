# Permissions in Modify

On an existing artifact, the browser conversation can check access with
`get_permissions` and suggest one decision with `request_permission`.
**Only the owner can grant access.** Tool calls, prompts, chat answers,
opening settings and continuing a conversation confer no permission. A
person can decline, use Stop, or leave a setting unchanged.

For example, to add a shopping list the agent can check `clipboard` and
explain what it would copy. Jigsmith shows the scope and persistence of
clipboard access separately from the agent's suggestion. **Allow** saves
just that permission. **Decline** leaves all settings unchanged. The agent
can offer a selectable list for manual copying instead.

## Inventory

Automatic behavior below means that Jigsmith checks an existing choice or
shows a prompt. It never means that a suggestion grants access. Availability
depends on the server, viewer, version and browser. An approval can persist
while the corresponding feature is unavailable.

| Decision | What Jigsmith checks automatically | What requires a person |
|---|---|---|
| Downloads | The frame asks the host to save a file. An existing approval covers later downloads. | The owner can allow `downloads` in Modify, at first use or in **Edit → Permissions**. |
| Clipboard | One approval covers reading and writing text through the host. Browser gesture and operating system rules still apply. | The owner can allow `clipboard` in Modify, at first use or in Edit. |
| External links | The host checks external links separately from allowed network sites and applies the viewer's navigation policy. | The owner can allow `links` in Modify, at first use or in Edit. A link approval does not enable fetching from that site. |
| Camera, microphone and location | Each of `camera`, `microphone` and `geolocation` controls its own top-level Permissions-Policy feature. An embedded preview cannot use the device. Retained connection data can prevent direct opening. | The owner approves each feature separately in Modify, at first use or in Edit. The viewer also chooses whether to open directly and grants browser or device access. |
| One site | The render policy uses exact approved origins. The model sees approved origins and site requests from the current saved setup, including destinations required by its configured services. An exact check respects a previous block, deferral or denial. Runtime violations stay local. | Allow one `site` in Modify, Review access, at first use or in Edit. The artifact's owner can block or forget an origin in the existing site controls. Declining a Modify suggestion leaves the site's stored decision untouched. |
| Any site | `network_unrestricted` reports the existing mode. It covers direct network requests while preserving old per-site decisions. Relay still requires an explicit allow entry. | Only the owner changes this mode in Edit. Widening it requires the existing confirmation. There is no agent request to disable site approval. |
| Server requests | `relay` is a single consent for this viewer and artifact, including requests that change or delete data. Each relayed destination also needs an explicit approved HTTPS origin and must pass operator and runtime checks. | Modify can ask for the owner's own consent. Each viewer controls their own consent in **Connections → Advanced** or at first use. Public links cannot use the relay. |
| AI | `ai` reports the owner's approval separately from cached completion, decision and image availability. Catalog discovery may be pending. Inspection starts no AI job. | The owner reviews the data and billing disclosure in Modify, Review access, at first use or in Edit. Each signed-in recipient must separately consent and pays for their own calls. Key setup stays in Settings. |
| Each account and service | `connections_linked` means at least one owner link exists. The existing `list_connections` tool checks provider-specific availability and whether a link is active. A saved account alone gives no artifact access. | Use `request_connection` for a configured provider. `connections` opens the existing picker for account selection, authorization, linking, individual destinations, limits, repair and removal. `propose_api_connector` uses its own private form, and approving it also connects the account to this artifact. |
| Scheduled refresh | `scheduled_refresh` reports whether the owner has an enabled schedule. Each run rechecks current viewer, site, server request and account access. | `schedules` opens **Connections → Advanced**. The person reviews the URL, interval and saved-data key or removes a schedule there. Those details stay out of the tool result. |
| Named recipients and public links | `named_shares` and `public_link` report whether each form of access exists. `share_attribution` reports the branding setting. | `sharing` opens **Share**. Only the owner chooses recipients, creates or revokes a public link, and controls attribution. No recipient identities or link tokens are returned. |
| Sharing saved results | `shared_data` selects the owner's data for signed-in recipients instead of separate viewer data. Public links show the owner's saved data read-only in either mode. Results may include previously connected data. | The owner chooses the data mode in **Share**. A change never shares a credential. Disconnecting an account does not erase saved results. **Clear saved data** remains a separate owner action. |
| Agent access to saved data | `agent_state_private` is the artifact default. `private_state` is the effective conversation choice. Private mode withholds state and app action access and hides action policy detail. | Only the owner changes the default in Edit or the conversation's **Private** control. No request to relax privacy is available. |
| App actions and agent writes | `action_policy` distinguishes absent, current, paused and stale approval. `modify_actions` is specific to this conversation's caller. `state_write` distinguishes legacy, actions, unavailable and private. Use `list_actions` for the current contract, approved version and operations exposed to agents. | `actions` links to **Edit → App actions**. The owner reviews the program for the current source and decides independently for Modify and each connected agent. App-only actions stay app-only. Pausing a policy keeps raw writes blocked. |
| Gallery and Home Screen widgets | A gallery widget shares the artifact's storage and site policy. Its frame omits host capabilities and the relay. The native app checks approved bindings, access generations and the current data program per device. | Only the enrolled device can review, approve or remove its own Home Screen binding. Saving a definition or editing source supplies no device approval. Modify never lists devices. |

A viewer's direct-open confirmation belongs to their browser. An account's
login, key, scopes, quotas and external provider rules stay with that viewer
and service. Legacy `permitted_egress` and retained data provenance grant no
network access. Connected credentials remain personal, including for a
shared board. A person's library-wide agent grant, personal preferences
and destructive import or clearing controls are outside these tools.

See [Connections](relay-connectors.md), [AI](inference.md),
[hosted actions](hosted-actions.md) and [Home Screen widgets](home-widgets.md)
for the remaining runtime requirements.

## Tool and owner contracts

- `get_permissions()` returns at most 32 sites. Pass the returned
  `next_page` as `page` to continue in the same conversation, even after
  an empty page. The session remembers the eight most recent positions.
  Start over if a position has expired. Pass `origin` alone to check one
  destination.
  An origin is an exact HTTPS origin or an allowed HTTP loopback origin.
  Credentials, paths, queries, fragments and wildcards are rejected. Origins
  over 320 bytes are excluded. Unsupported entries on a page set `omitted`
  without returning the rejected destinations. The list excludes historical
  blocks and runtime reports. For a service request, Jigsmith checks that
  the configured provider still matches the service the owner was asked to
  review. A disabled or replaced service contributes no destinations.
  A known destination can be checked directly without enumerating unrelated
  decisions.
- `approved` records consent. `status` can be `approved`, `ask`, `review`,
  `denied`, `deferred`, `unavailable` or `covered`. A `covered` site already
  has direct access under Any site. `relay_eligible` describes the site
  policy alone. A relay call must still pass viewer and runtime checks.
- `request_permission({permission, reason, origin?})` checks again. Only
  `site` takes an origin. Use a brief, plain reason describing the feature
  and data involved. The agent never supplies an approval, artifact ID,
  callback, account, setting value or navigation URL. A target with status
  `ask` can produce one owner decision. An item already covered by Review
  access goes back to the existing review. Under Any site, a scanned site
  already has direct access. Modify can still ask for an explicit grant for
  server requests to an eligible site. A site required by a configured
  service keeps its existing review with the service name. A status of
  `review` and all entries in `reviews` only offer navigation. **Continue** makes no changes
  and returns no claim of approval. Recheck after the person returns.
  The App actions handoff appears only if the current program declares
  actions that can be approved for agents.
- The model receives a bounded permission summary or a status. No saved
  values, state keys, account records, service credentials, payer identity,
  request activity, private review identifiers or browser channels travel
  in these results. Use a fallback after refusal or cancellation. The same
  live session suppresses duplicate suggestions for a decided target.

The server issues `JIGSMITH_MODIFY=1` only for an original browser edit of
an existing artifact. The two tools are model-only. The API checks the
exact live grant, owner and artifact independently. A create session stays
ineligible after its first save. Native sessions, document jobs, library
grants and other sessions cannot use this inspection route or answer the
owner's interaction.

The [live interaction](agent-interactions.md) carries an immutable suggestion.
The browser fetches the card in the owner's session. Jigsmith supplies the
labels, warnings and destination. Approval needs the page's artifact channel,
the live interaction revision and the review digest shown to that owner.
The digest binds the process, proposed permission, exact site, source and
version, existing setup, audience, access settings, privacy and applicable
billing disclosure. The store rereads the protected snapshot in the same
transaction as the single change. A conflict refreshes the card and requires
a fresh decision. Stop retires pending requests. If delivery failed after
commit, Continue rereads the saved result and never reapplies a revoked grant.
Stopping after a save leaves the owner's decision in place and the card
records the save. If the browser loses the reply, the session stream can
restore the saved card and update the preview without submitting the
decision again. Opening a past conversation does not replay approvals.

Each pending request shows the exact permission and what allowing it does.
The info button opens a [help tip](../internal/api/templates/permissionhelp.tmpl)
with the agent’s reason, the checked version and, for an approval, a diagram
of where data goes. Opening or dismissing help never answers the request.
For a site, the card checks both the destination policy and the owner’s
existing server permission. Adding a site is artifact-wide. Each viewer’s
consent to server requests remains independent. AI approval enables named
viewers who have opted in to use their own allowance or key. A public link
shows the owner’s saved results even with **Separate data** selected.

A permission alone never reloads the preview. Server
requests check consent live. After allowing a site, save any unfinished
edits and use **Reload artifact** to apply the updated document policy.
If Modify edits the source and asks for permission in the same turn, the
old preview keeps its existing access. The new preview starts with the
owner’s current browser permissions.

## Compatibility

Owner create and PATCH, including an explicit empty allowlist or false
approval to revoke access, keep their existing semantics. Edit sends only
the capability controls the owner touched. Saving a title in an older
tab preserves a newer Modify approval. When the save returns, the editor
refreshes untouched controls and keeps edits made while the save was
pending. Edit sends the allowlist when it changed or an earlier site
save remains unconfirmed. If a reply is lost, removing the last site
still leaves an explicit empty list to save.

Library and OAuth grants retain the [MCP source and setup contract](api.md#agent-grants-and-mcp),
including URL ingest and setup proposals. A Pi session can save source and
title. Its original create payload may still include an empty
`network_allowlist: []`. A populated list on create, any allowlist on Pi
PATCH, explicit approval flags even when false, owner settings, unknown
fields and mixed source/permission writes fail as a unit. Raw Pi clients
must use the built-in source fields. URL ingest, snapshots, tier and source
URL metadata are outside that session tool contract. Background theme jobs
retain their narrower revision-checked edit contract.
