---
id: Exh-vf69
status: closed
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


## Notes

**2026-12-16T06:34:59Z**

Changed ListViewerGallery to match selected tags with IN (any selected tag admits an artifact), while collection filters remain narrowing. Added store coverage for Work-only, Read-later-only and untagged artifacts plus /search API coverage showing the partial-tag artifact joins tag filters but stays excluded when it misses a selected collection. Verified go test ./internal/store and targeted /search filter tests; go vet ./... passes.
