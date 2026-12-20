---
id: Exh-7bq3
status: in_progress
deps: []
links: []
created: 2026-12-18T23:11:46Z
type: task
priority: 1
assignee: Max Omdal
parent: Exh-8ymb
tags: [mcp, api, permissions, security]
---
# Keep MCP library grants from changing artifact permissions

People reviewing requested access must be able to rely on their choices. Today the MCP tools omit approval controls, but the underlying library bearer can supply a network allowlist at creation or change it and several capability flags on PATCH. See [the documented difference](../docs/security.md#55-external-agents-the-owners-signed-in-device) and [the artifact handlers](../internal/api/artifacts.go).

## Design

Enforce the boundary in the core for owner-issued MCP library grants, including OAuth and manually issued tokens. Keep the narrow reads and setup suggestions in this epic separate from authority to grant, revoke or dismiss. Preserve existing human controls. Review compatibility for direct API clients using these grants and document the intentional restriction. Changing the built-in agent’s separate session policy is outside this story.

## Acceptance Criteria

- A library grant cannot seed, widen, clear or replace network permissions or capability approvals through create or update. Protect existing AI, unrestricted network, connection, relay and sharing decisions too. Reject a forbidden change mixed with an otherwise valid save without changing the artifact, version or requests.
- Test explicitly supplied false and empty values as well as affirmative values. Exercise the core with a library bearer, including attempts that bypass MCP tool schemas.
- Valid source writes and permitted metadata reads still work. Prove the owner can approve and revoke in Exhibit. Update [agent documentation](../docs/agent.md#external-agents-mcp), API and security guidance to match the enforced rules.
