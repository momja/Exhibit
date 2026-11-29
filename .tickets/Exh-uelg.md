---
id: Exh-uelg
status: open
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

