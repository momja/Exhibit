---
id: Exh-vv0w
status: in_progress
deps: []
links: []
created: 2026-12-20T21:34:56Z
type: feature
priority: 2
assignee: Max Omdal
tags: [mobile, artifact-bar]
---
# Move the phone artifact toolbar at scroll speed

Port the phone gallery’s scroll-linked motion to the bottom artifact toolbar. A slow drag should shrink the controls toward the title strip at the pace of the scroll, including when the user pauses or reverses.

## Acceptance Criteria

A phone scroll moves the bar and its reserved band progressively in both directions. A held gesture keeps its intermediate position and a release settles to a usable endpoint. Preserve the full and compact designs, tap to restore, stable page ends, focus, popups, overlay, Modify, reduced motion and desktop behavior.

