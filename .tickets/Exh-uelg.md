---
id: Exh-uelg
status: closed
deps: []
links: [av-lfqf]
created: 2026-11-29T06:11:01Z
type: chore
priority: 3
assignee: Max Omdal
tags: [architecture, store, tech-debt]
---
# Finish API store dependency separation

Follow-up to av-lfqf (PR #322), which split store.Store into per-subsystem interfaces and narrowed render, agent, inference setup, blob-size recording and the API state handlers.

Remaining: internal/api still receives the composite store through Config.Store, so every handler can reach all ~121 methods. Replace the API Config composite with named narrow subsystem dependencies populated in NewRouter (the only constructor), make handlers use them, and add an AST/grep test that fails if any non-test internal/api file references cfg.Store outside NewRouter. Keep store.RenderReader (the unscoped accessors) out of anything internal/api holds if PR #322 has not already done so. Update docs/architecture.md §3.3.

## Acceptance Criteria

internal/api depends on named narrow store interfaces; an automated test enforces no direct use of the composite outside NewRouter; RenderReader is unreachable from internal/api by type; go test ./... passes; no behaviour change.


## Notes

**2026-11-29T07:35:46Z**

Non-blocking leftovers from PR #322 review: docs/architecture.md §3.3 says agentStore is 'seven-method' (it is six); stray blank lines after 'Store: st,' where 'Render:' was removed (cmd/server/main.go, api_test.go, auth_test.go, pagecredential_test.go, pageowner_test.go); extend internal/api/store_boundary_test.go to Router field types; add a test for the RenderHandler(nil) panic; pin agentStore's method set with a reflection test; consider guarding against .(store.RenderStore) assertions in non-test api code.

**2026-12-16T08:42:41Z**

Revalidated on 797c1949. The subsystem split in #322 is present. Config.Store still composes 20 interfaces and 66 non-test API files contain 259 references to cfg.Store including router wiring. The original ticket estimate predates mobile and other additions. Keep the existing NewRouter input compatible and route handler access through named, typed subsystem interfaces. Preserve state feed setup, optional capabilities and the separate render boundary.

**2026-12-16T09:08:48Z**

Handlers now use named scoped interfaces. NewRouter still accepts the compatible Config.Store constructor input. It resolves optional capabilities individually, retains the original config for fixtures, and supplies no unscoped render dependency to handlers. The source check limits production reads to NewRouter. Passing the renderer its own store remains explicit. The same check flags 256 reads outside NewRouter on 797c1949 and zero on this branch. The state-write and boundary tests pass in three repeats. The separate six-method agent contract is pinned. Main already fails TestMobileConsentBrowser on the deny button clearance at 375 × 577. Track full verification and the independent review on this PR before human merge.
