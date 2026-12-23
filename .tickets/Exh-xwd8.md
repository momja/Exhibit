---
id: Exh-xwd8
status: open
deps: []
links: []
created: 2026-12-22T05:17:42Z
type: bug
priority: 1
assignee: Max Omdal
tags: [ui, modify]
---
# Modify toolbar sometimes disappears when switching between chat and artifact

Reported by Max with Reduce Motion on. Not reproduced on origin/main f2f6ef0a in headless WebKit or Chromium: clicks, touch taps, double taps, Escape, History, tucked picture, typed reply, a real agent run, widths 320-1280, rotation, switching Reduce Motion mid-session, a faked keyboard height. No iOS device was available, so iOS Safari keyboard and compositing behavior is untested. Needed from a sighting: device and browser, whether the keyboard was open, how the switch was made, and whether a reload was needed.

## Acceptance Criteria

Reproduced on a real device, cause identified, bar stays visible.

