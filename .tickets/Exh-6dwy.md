---
id: Exh-6dwy
status: closed
deps: [Exh-y6or]
links: []
created: 2026-12-14T22:47:47Z
type: feature
priority: 2
assignee: Max Omdal
tags: [ios, home-widgets]
---
# interactive Home Screen widgets

Connect WidgetKit configuration, timeline, renderer, protected cache, intents, review and deep linking to Exhibit.

## Acceptance Criteria

Use a configured widget on SpringBoard with Exhibit closed. Verify persistence and stale and failed action handling.

## Verification

With the app closed, two Home Screen taps updated two placements and the same open
browser. A lost reply reconciled once after restart. A stale checklist change and
a tap from the previous day made no write.
