---
id: Exh-y6or
status: closed
deps: [Exh-g8mu]
links: []
created: 2026-12-14T22:47:46Z
type: feature
priority: 2
assignee: Max Omdal
tags: [ios, home-widgets]
---
# versioned Home Screen data and actions

Validate and version native definitions. Resolve approved projections, atomic idempotent mutations, browser conflicts, history, sharing and revocation.

## Acceptance Criteria

Exercise shared fixtures, migration, retries, concurrent clients, restore, access changes and data preservation.

## Verification

Go and Swift exercised the same fixtures. Concurrent clients, a lost response, a
stale browser edit, a grant change and an offline restore all preserved the
expected data. The rollback rehearsal used a pre-upgrade database and its matching
blobs.
