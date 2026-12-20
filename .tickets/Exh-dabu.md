---
id: Exh-dabu
status: in_progress
deps: []
links: []
created: 2026-12-18T23:11:46Z
type: feature
priority: 2
assignee: Max Omdal
parent: Exh-8ymb
tags: [mcp, connectors, privacy]
---
# Let MCP agents list available connections and check what an artifact can use

Before building, an external agent needs to know which connections it can use. When editing, it needs to distinguish a saved account from one the artifact can actually use.

## Design

Add a read-only `list_connections([artifact_id])` tool. Use the core’s [provider directory](../internal/api/connection_directory.go) and [connection metadata](../internal/api/agent_connections.go). Give MCP a narrow response and authorization rule. Keep account management, raw connection records and the relay private.

- Without an ID, list available services with stable provider IDs, display names, reviewed API origins and whether a matching account is saved or needs sign-in. No placeholder artifact required.
- For an owned artifact, add current link and repair status, outstanding requests and missing site or relay consent. Handle several matching accounts without choosing one. Make already linked custom connections usable through safe origin metadata. Keep private paths, other saved custom destinations and account selection inside Exhibit.
- Treat display strings as data. Document what an external agent can learn in Connected agents and the authorization flow, including how existing grants are affected.
- Teach agents to discover services before choosing one, check again after setup, and build a useful disconnected state. At runtime match the service and approved origin in `window.exhibit.connections.list()`, then use ordinary credential-free `fetch`. Never hard-code an account, ask for a key in chat or assume a successful link means all permissions are in place.

## Acceptance Criteria

- Cover disabled service, no account, saved but unlinked, multiple accounts, linked with partial site access, ready and reconnect. Distinguish unavailability from an empty list. No provider calls or permission changes during discovery.
- Test anonymous, revoked, foreign and shared-with-me access. Never return credentials, stand-ins, personal account labels, account IDs, recipes, private endpoints or another artifact’s requests.
- Test the real MCP client and core together. Preserve the built-in agent’s existing tools. [Reconciliation](Exh-cvy2.md) fills in decision status for the new requests.
