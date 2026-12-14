---
id: Exh-tyld
status: in_progress
deps: []
links: []
created: 2026-12-14T01:16:15Z
type: feature
priority: 2
assignee: Max Omdal
tags: [agent, mcp, state]
---
# Protect artifact data with approved hosted actions

Replace the browser execution experiment with an optional server-side worker. Hosted forms, Modify and authorized MCP clients must run the same portable business rules, even when the app is closed. Keep existing apps and offline HTML usable.

## Acceptance Criteria

Require owner approval for the current code and agent access. Enforce one declared effect per invocation in Core, disallow raw writes to protected apps, isolate execution and bound resources. Commit with an optimistic revision and idempotent receipt. Propagate synchronous structured errors including 409 conflicts to Pi, MCP and the UI. Verify with the run tracker, worker, transaction and browser tests.

