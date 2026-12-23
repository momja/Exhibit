---
id: Exh-q75h
status: in_progress
deps: []
links: []
created: 2026-12-23T04:20:49Z
type: chore
priority: 2
assignee: Max Omdal
---
# Remove dead code across Go, web assets and scripts

Sweep the codebase for code nothing reaches: Go declarations, browser modules and exports, CSS rules, templates, catalog messages, assets and scripts. Follows Exh-n1yn, which covered only a few Go paths.

## Acceptance Criteria

No observable behavior changes. Every removal has evidence that nothing references it, including dynamic references. Live code keeps its test coverage. Full suite passes and an independent reviewer passes the diff.

