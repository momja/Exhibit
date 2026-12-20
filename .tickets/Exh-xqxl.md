---
id: Exh-xqxl
status: closed
deps: []
links: []
created: 2026-12-20T07:22:56Z
type: chore
priority: 2
assignee: Max Omdal
tags: [agent, state]
---
# Keep browser APIs out of action handlers

Authoring agents get hosted-actions guidance that only says handlers are synchronous and self-contained. Hosted handlers run in a bare QuickJS/WASI worker with only ECMAScript and JSON inputs. Make the shared guidance and docs explicitly forbid browser and Web APIs in business logic.

## Acceptance Criteria

Update the shared actions guidance and hosted-actions docs so agents do not use DOM, Web APIs, timers, storage, crypto, encoding APIs, Intl, or async/Promises in handlers. Add a guidance test and refresh prompt goldens. Run focused Go tests.


## Notes

**2026-12-20T07:26:27Z**

Updated the shared actions guidance and hosted-actions docs to forbid browser/Web APIs, timers, storage, crypto, encoding APIs, Intl, async functions and Promises in handlers; added guidance/prompt assertions and refreshed MCP instruction goldens. Focused tests pass; the unrelated real-Pi thinking-level test still fails as on main.
