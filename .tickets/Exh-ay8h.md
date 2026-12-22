---
id: Exh-ay8h
status: in_progress
deps: []
links: []
created: 2026-12-22T23:40:46Z
type: chore
priority: 2
assignee: Max Omdal
---
# Cut test suite time by at least 25%

PR tests take about 4.5 minutes and the browser regression run about 10. Most DB-backed Go tests replay every migration, a few browser tests wait out production timeouts, and some tests repeat coverage.

## Acceptance Criteria

Go and browser suite run 25-50% faster on the same machine; no meaningful coverage lost; no complex code added for speed; deleted tests are listed with the coverage that replaces them.

