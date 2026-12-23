---
id: Exh-7p1y
status: in_progress
deps: []
links: []
created: 2026-12-23T06:07:03Z
type: feature
priority: 2
assignee: Max Omdal
parent: Exh-92vy
tags: [offline, state]
---
# Merge saved data edited in two places

Pure three-way merge in state-merge.js. Plan: docs/offline-artifacts.md on the epic branch.

## Acceptance Criteria

Every merge rule in the plan has tests, including hostile keys, unfaithful JSON, id collisions, positional lists and limits. A property test shows no one-sided edit is dropped.

