---
id: Exh-qfns
status: in_progress
deps: []
links: []
created: 2026-12-21T05:58:13Z
type: feature
priority: 1
assignee: Max Omdal
tags: [agent, connectors, ux]
---
# Review missed connector requests on first open after a background build or edit

When an owner leaves Exhibit during a build or edit, the built-in agent can keep working. The next time the owner opens that artifact, show any connector suggestions the live conversation could not present. Use the same Review access experience as [MCP artifacts](Exh-8ymb.md).

## Acceptance Criteria

- Cover both a new build and an edit, including closing or hiding the app before the agent requests a connection.
- Keep the existing flow when a visible conversation can show the request. Avoid duplicate prompts across opens, retries and overlapping MCP requests.
- Respect dismissal and linked accounts. Keep unresolved requests discoverable and require explicit confirmation before linking.
- Only the signed-in owner can see or acknowledge requests. Prefetches, hidden tabs, shared recipients and exports must not consume them.
- Exercise the flow in the browser and verify the existing MCP review still works.

