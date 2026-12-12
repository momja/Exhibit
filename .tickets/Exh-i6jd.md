---
id: Exh-i6jd
status: in_progress
deps: []
links: []
created: 2026-12-12T07:53:38Z
type: feature
priority: 2
assignee: Max Omdal
tags: [state, live-updates]
---
# Coalesce bursts of saved data refreshes

One agent action can save multiple keys. Repeated reads of the entire state should be bounded without delaying the first visible update indefinitely.

## Acceptance Criteria

Batch nearby notices over 100–200 ms, allow only one state fetch in flight and remember one follow-up when changes arrive during a read. Preserve retry, visibility, write and navigation behavior. Test bursts, sustained changes and slow reads.

