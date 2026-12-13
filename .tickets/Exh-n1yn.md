---
id: Exh-n1yn
status: closed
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


## Notes

**2026-12-13T07:30:08Z**

Removed both unreachable project functions and the unused icon constant and mock field. Kept the test-only detail renderer in test code. Removed the unused scanner mode and moved its fixtures to ScanDoc with explicit expected origins. Consolidated identical URL ingest and edit page requests and retained their distinct checks. Focused API and scanner coverage retained all 480 matched, previously covered blocks. A temporary comparison against the production ScanDoc at a409912b returned identical origin sets for 4,914 documents.
