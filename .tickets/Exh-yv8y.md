---
id: Exh-yv8y
status: in_progress
deps: []
links: []
created: 2026-12-10T22:52:59Z
type: feature
priority: 2
assignee: Max Omdal
---
# Tell the agent the person's local date and time

The built-in agent has no idea what day it is. Asked to "log a 5 km run today" in the run tracker, it has to guess the date. The system prompt is deliberately static, and the server does not know the person's time zone, so the date has to come from the page: send the browser's local date, time and IANA zone with each prompt, and add it to the message as a host notice (like the selection notice) that transcripts and titles strip.

