---
id: Exh-k3kc
status: in_progress
deps: []
links: []
created: 2026-12-22T05:17:42Z
type: bug
priority: 3
assignee: Max Omdal
tags: [ui, modify]
---
# Reduce Motion: the Modify light lags half a second behind each move

The light is hidden while the artifact moves and is shown again on the stage's transitionend. Under Reduce Motion the stage has no transition, so it waits for the 500ms fallback timer on every surface change and picture move.

## Acceptance Criteria

Under Reduce Motion the light is around the artifact as soon as it has moved.

