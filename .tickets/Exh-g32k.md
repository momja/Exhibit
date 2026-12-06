---
id: Exh-g32k
status: in_progress
deps: []
links: []
created: 2026-12-06T20:37:16Z
type: bug
priority: 2
assignee: Max Omdal
---
# Start artifact AI only when an artifact requests it

Exhibit currently starts the Pi inference worker and validates its models before opening its HTTP listener. Fly logs show about seven seconds in this path. Artifact AI should be optional for app startup and ordinary page loads.

## Acceptance Criteria

Exhibit opens its HTTP listener without waiting for the artifact inference worker or its catalog. The worker starts on an artifact AI request, and inference misconfiguration or worker failure stays scoped to artifact AI. Preserve model validation, consent, and spend limits.

