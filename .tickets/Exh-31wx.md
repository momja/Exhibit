---
id: Exh-31wx
status: in_progress
deps: []
links: []
created: 2026-12-22T18:00:48Z
type: bug
priority: 2
assignee: Max Omdal
---
# Remove leftover pen strokes when a Modify selection is deleted

On a phone, draw a freehand annotation in Modify and remove its selection chip. The badge and blue highlights disappear while a faint copy of the stroke remains on the artifact. With two marks, removing the newest first can leave that stroke visible even after both chips have gone.

## Acceptance Criteria

Removing a chip clears its stroke, number and highlights immediately, including for a single mark and the most recent of several. Other marks and active gestures still render correctly. Cover the sequence with a regression test and verify in a browser.

