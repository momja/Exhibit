---
id: Exh-tqyn
status: in_progress
deps: []
links: []
created: 2026-12-17T06:21:13Z
type: bug
priority: 2
assignee: Max Omdal
tags: [ui, agent]
---
# Boil the Update Artifact working icon

The Update Artifact button's sparkle rotates while the agent works. Replace that rotation with the same boiling filmstrip used by Modify's working toast (Exh-s8yu), reusing the shared animation and baking a boiling sparkle from the pinned Phosphor source. Keep the ordinary glyph at rest.

## Acceptance Criteria

Update Artifact keeps its ordinary sparkle at rest and shows a boiling sparkle while aria-busy. The sparkle frames are deterministic baked build output within 2 KB gzipped and cycle through the shared boil keyframes at 375ms. The old rotating spinner is removed. Existing Modify working indicators still boil and targeted Go, Node and browser tests pass.

