---
id: Exh-vf69
status: in_progress
deps: []
links: []
created: 2026-12-16T06:27:39Z
type: bug
priority: 2
assignee: Max Omdal
tags: [gallery, backend, frontend]
---
# Gallery tag filters should union instead of requiring every selected tag

On the Search gallery, selecting multiple tags filters with AND semantics, so only artifacts carrying every selected tag appear. Selecting tags should be additive: an artifact appears if it has any selected tag. Collections keep their existing behavior.

## Acceptance Criteria

On /search, selecting tag=A and tag=B returns artifacts having tag A or tag B (union), still combined with search query and any selected collection filters. Add API/store coverage for partial tag matches.

