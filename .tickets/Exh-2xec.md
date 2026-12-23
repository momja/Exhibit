---
id: Exh-2xec
status: in_progress
deps: []
links: []
created: 2026-12-23T06:07:02Z
type: feature
priority: 2
assignee: Max Omdal
parent: Exh-92vy
tags: [offline, state, storage]
---
# Sync saved data in one transaction and keep recovery copies

Snapshot, sync and recovery routes with migration 077. Plan: docs/offline-artifacts.md on the epic branch.

## Acceptance Criteria

All changes apply or none. Resending a committed write applies nothing. Board, version and value mismatches are told apart. Replaced data is recoverable by everyone on the board.

