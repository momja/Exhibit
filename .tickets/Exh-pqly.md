---
id: Exh-pqly
status: closed
deps: []
links: [Exh-tyld]
created: 2026-12-13T22:31:00Z
type: feature
priority: 2
assignee: Max Omdal
tags: [agent, mcp, state]
---
# Run artifact actions in the owner’s browser for Modify and MCP

Let an artifact expose named, portable functions that humans and agents share. Exhibit may route requests, check authority and persist results, but must never run the artifact’s business logic on its servers.

## Acceptance Criteria

Discover actions without running JS. Execute only in a visible owner tab, fail clearly when unavailable and preserve standalone HTML. Commit changes conditionally, block raw agent writes to action apps, preserve legacy behavior and respect MCP grant scope. Exercise the UI and agent paths in a browser.


## Notes

**2026-12-14T01:57:35Z**

Superseded by the hosted design in [Exh-tyld](Exh-tyld.md). The browser-only prototype remains separate. It required a live owner tab and would have trusted a browser with the full document.
