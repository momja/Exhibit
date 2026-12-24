---
id: Exh-i1gy
status: in_progress
deps: []
links: []
created: 2026-12-24T21:49:26Z
type: task
priority: 2
assignee: Max Omdal
tags: [ui, home-widgets]
---
# Remove the Home Screen template panel from the Add artifact page

The /new page should not show the 'Start with a Home Screen template' panel. Remove the panel and its unused page assets and copy, while keeping the Home Screen editor and the backend template API it uses.

## Acceptance Criteria

The /new page no longer renders the Home Screen template panel. The panel's controller, styles and message entries are removed. The Home Screen editor still loads starter layouts and the backend template endpoints remain available. Verification covers removal and existing Home Screen behavior.

