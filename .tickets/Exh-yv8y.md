---
id: Exh-yv8y
status: closed
deps: []
links: []
created: 2026-12-10T22:52:59Z
type: feature
priority: 2
assignee: Max Omdal
---
# Tell the agent the person's local date and time

The built-in agent has no idea what day it is. Asked to "log a 5 km run today" in the run tracker, it has to guess the date. The system prompt is deliberately static, and the server does not know the person's time zone, so the date has to come from the page: send the browser's local date, time and IANA zone with each prompt, and add it to the message as a host notice (like the selection notice) that transcripts and titles strip.


## Notes

**2026-12-11T00:09:09Z**

Built as a get_current_time tool rather than a per-message notice or a system-prompt date: the system prompt stays static and resumable, history carries no stale timestamps. Verified with the real model (deepseek-v4.1-flash): with time_zone Pacific/Pago_Pago at 00:08 UTC on 2026-12-11, 'log a 5 km run for today' saved date 2026-12-10 after calling get_current_time.
