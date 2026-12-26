---
id: Exh-tz9z
status: in_progress
deps: []
links: []
created: 2026-12-26T20:53:47Z
type: bug
priority: 1
assignee: Max Omdal
---
# Stop the artifact bar's library link looking like a star toggle

UI audit finding 25. The left control of the artifact bar is a link to the Starred page (/) but wears a star, so it reads as a star/unstar toggle and looks the same whether or not the artifact is starred.

## Acceptance Criteria

The link shows a house icon, keeps its destination and its accessible name and tooltip (Starred). No star toggle is added (product decision, 2026-12-26).

