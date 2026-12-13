---
id: Exh-n1yn
status: in_progress
deps: []
links: []
created: 2026-12-13T07:20:22Z
type: chore
priority: 2
assignee: Max Omdal
---
# Remove unreachable code and consolidate redundant unit tests

Audit production reachability and test duplication across Exhibit. Remove demonstrably obsolete internal paths and overlapping tests while preserving distinct cases.

## Acceptance Criteria

No observable behavior changes. All unique assertions and live code coverage retained. Run the full suite and independently review the diff.

