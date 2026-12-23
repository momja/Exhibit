---
id: Exh-xve9
status: in_progress
deps: [Exh-7p1y, Exh-2xec]
links: []
created: 2026-12-23T06:07:03Z
type: feature
priority: 2
assignee: Max Omdal
parent: Exh-92vy
tags: [offline, state]
---
# Store offline copies and sync them

offline-store.js and offline-sync.js: IndexedDB copies, stale-view rebasing, resend, merge and conflict state. Plan: docs/offline-artifacts.md on the epic branch.

## Acceptance Criteria

Edits survive closing the page at any point. An edit made during a sync is kept. A conflict sends nothing. Tested with fault injection at each step.

