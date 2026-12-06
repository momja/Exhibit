---
id: Exh-d59k
status: in_progress
deps: []
links: []
created: 2026-12-06T21:05:00Z
type: bug
priority: 1
assignee: Max Omdal
tags: [ui, layout]
---
# Keep copy field feedback from shifting the page layout

Copying from a copy field replaces its empty status line with text, which grows
the component and pushes everything below it down. Reserve the feedback line
inside the component so showing "Copied." or "Could not copy…" never moves the
layout.

## Acceptance Criteria

Showing or clearing the copy field status never changes the component's height
or the position of content below it, at desktop and phone widths. The feedback
stays one line and remains announced to assistive technology.

