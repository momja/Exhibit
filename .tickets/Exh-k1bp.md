---
id: Exh-k1bp
status: in_progress
deps: []
links: []
created: 2026-12-22T05:17:42Z
type: bug
priority: 2
assignee: Max Omdal
tags: [ui, modify]
---
# Turning Reduce Motion on or off while Modify is open leaves the light unchanged

modify-shell.js reads prefers-reduced-motion once when the shell connects. Turning Reduce Motion on with Modify open keeps the light running; turning it off keeps it still until reload.

## Acceptance Criteria

The light follows the setting at once, in both directions.

