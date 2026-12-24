---
id: Exh-o54x
status: closed
deps: []
links: [Exh-ay8h]
created: 2026-12-24T06:00:00Z
type: bug
priority: 1
assignee: Max Omdal
---
# Fix TestLoginDescentSkippedWhenLayersAreLate failing on main

Exh-ay8h replaced a 2.5s sleep with a poll that returns as soon as the composite reaches opacity 1. The skip's 300ms opacity transition can still be in `document.getAnimations()` at that moment, and a CSS transition has no `animationName`, so `a.animationName.startsWith(...)` throws `TypeError: Cannot read properties of undefined (reading 'startsWith')`. Browser regression failed this way on main at fbf5148.

## Acceptance Criteria

The final check treats an animation with no name as not a descent animation, in both login descent tests, and Browser regression passes on the branch.
