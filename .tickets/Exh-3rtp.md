---
id: Exh-3rtp
status: in_progress
deps: []
links: []
created: 2026-12-12T07:53:39Z
type: feature
priority: 2
assignee: Max Omdal
tags: [state, live-updates]
---
# Reduce idle work on saved data streams

Idle artifact views currently perform a database access check on every 20-second heartbeat and reconnect every five minutes. Reduce unnecessary server work for personal apps.

## Acceptance Criteria

Keep prompt change delivery, proxy keepalives, timely grant revocation and mode changes, and bounded session reauthentication. Test the reduction and document timing and tradeoffs.

