---
id: Exh-8gcz
status: in_progress
deps: []
links: []
created: 2026-12-23T06:07:02Z
type: feature
priority: 2
assignee: Max Omdal
parent: Exh-92vy
tags: [offline, render]
---
# Serve an offline package of an artifact

GET /api/artifacts/{id}/offline: document with packed dependencies, meta policy and state placeholder. Plan: docs/offline-artifacts.md on the epic branch.

## Acceptance Criteria

Matches the contract in the plan. Unapproved origins are never fetched. Protected connections are refused. Recipients can fetch shared artifacts; agents and strangers cannot.

