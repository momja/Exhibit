---
id: Exh-x1zj
status: in_progress
deps: []
links: []
created: 2026-12-22T23:38:24Z
type: bug
priority: 1
assignee: Max Omdal
tags: [e2e, ui, edit]
---
# Permissions editor journey does not expect the Saved data row

Browser regression fails on main since #388 (Exh-uf6a), in runs 51175200171 and 51175822339. The only failure is e2e/specs/editor-tools.spec.ts, 'expanded editor tools keep descriptions with actions and consistent operable controls'. It lists the permission labels in Edit and stops at Location, but Exh-uf6a intentionally added an Agents section with a 'Saved data' row to that panel. PR checks do not run the browser suite, so the stale expectation surfaced only after merge.

## Acceptance Criteria

- The journey expects the Saved data row, last, with the same label style as the other permissions.
- No assertion is weakened or skipped, and any later stale expectation in the same journey is corrected.
- make e2e passes on a fresh build.

