# Agent-proposed advanced API connections

An agent can call `propose_api_connector` after saving its artifact. This is an
advanced option, gated by connectors, custom connections and relay support.
It supplies a name, exact HTTPS API origin, authentication type (`api-key` or
`bearer`), reviewed header and reason. It cannot supply a key, injection
recipe, artifact grant or executable setup instructions.

A site the operator keeps off the relay is refused when it is proposed.
Approval never lifts a site the owner has blocked for the artifact: the card
offers the site settings instead. On a shared artifact it says the approval
applies to everyone who uses it. The approve route requires the same signed-in,
same-site request as the other routes that grant an account.

A running preview is not handed the new access in place. After approval Modify
offers a page reload, warning that unsaved and unsent work is lost; the page
never reloads by itself.

The proposal is immutable and durable. The typed `api-connector` interaction
stores only its ID. The server renders its canonical destination and displays
an explicit warning about malicious agent suggestions. The person enters a
key in a password field and checks **I trust [exact origin] with my key** before
choosing **Approve and connect**. The server checks the exact trusted origin,
validates the credential and seals it using the existing credential vault.
Creation and the durable approval commit together. Only a safe terminal status (`approved`, `denied` or `disconnected`)
returns to Pi. Keys never enter Pi RPC, tool results, events, interaction state,
transcripts, browser drafts or URLs. Correctable failures clear the private field and require the key and trust
confirmation again. A saved decision awaiting agent delivery instead shows a
read-only outcome with **Continue**; it never asks for the key again. This promise applies to this private field; ordinary
chat is still chat, so the agent must never ask for credentials there.

**Approve and connect** is one decision about the proposing artifact. A single
transaction creates the account (or reuses a saved one), links it to that
artifact and allows the proposed origin, so a failure leaves nothing behind. The
card names the artifact before the click, warns when its network access is
unrestricted, and offers no approval while another account is linked for the
same origin. A saved account asks for no key. The account stays in Connections,
where it can be unlinked or linked to other artifacts. There is no network
probe during setup. The existing relay validates DNS/public IPs and pins its
connection on every outbound request; redirects and credential destinations
remain governed by that relay. Keys grant whatever permissions the API provider
assigns, including writes.

Repeated proposals for the same owner, artifact, origin, auth and header reuse
one record. A proposal is approved only while the artifact can use the account:
after an unlink, proposing it again asks the person again. A denied decision
stands until they link the account themselves. Concurrent approvals and ordinary
native creates cannot create a second active connector for the same owner,
origin and header. An existing credential is reused, never overwritten. A
failed tool reply marks delivery pending and advances the interaction revision.
**Continue** uses an explicit reconciliation action to read the current durable
result; it cannot turn a pending proposal into a decision or repeat creation.
If the connection was removed, reconciliation returns `disconnected`.

Stop and decision admission are serialized: if Stop is admitted first, the
domain callback never runs. An already admitted local transaction may finish
before Stop; Stop does not revoke that saved connection. Stop expires the
waiter, and late completion cannot revive it or open a new one until a new
prompt starts. Session reads and process shutdown do not wait on credential
storage or pipe writes.
A later session can request the same pending proposal. Stopped proposals remain pending and count toward the eight-proposal cap; re-requesting the same destination allows it to be declined. A proposal whose approved connection was removed reports disconnected and never silently recreates it. Decline returns a normal
negative outcome and instructs the agent to keep the app disconnected or offer
an alternative without asking again or changing destinations.

## integrations.sh investigation (2026-11-27)

The [registry's own README](https://github.com/UsefulSoftwareCo/integrations#for-agents-api--mcp)
documents public `GET /api/{domain}/surface`, `/openapi.json`, `/api.json` and MCP
discovery surfaces. A direct request to
`https://integrations.sh/api/stripe.com/surface` returned HTTP 200 and a v3
structured domain record with detected/discovered surfaces and documentation.
The [website](https://integrations.sh/) groups API, GraphQL, MCP and CLI entries.
This can help locate official API origins, authentication bindings and OpenAPI
request schemas rather than guessing them.

It is discovery data, not a destination trust authority: facts can be inferred,
LLM-discovered or stale, and schema URLs can contain untrusted text. Follow the
linked provider-owned documentation/OpenAPI document and verify its server URLs
and security schemes. Never send a credential to the registry, auto-approve its
origins, execute schema-provided code, or fetch a schema with a user's key.
The initial implementation teaches this workflow in tool/system guidance; it
does not add a runtime dependency or automatically fetch external schemas.
