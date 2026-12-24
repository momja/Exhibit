---
id: Exh-1vdj
status: open
deps: []
links: []
created: 2026-12-24T06:11:20Z
type: bug
priority: 1
assignee: Max Omdal
tags: [agent, modify, history]
---
# Modify pen screenshots can drop Pi events and exhaust saved History

Existing pen marks accept eight rasters of up to 1,500,000 base64 characters each. In a Pi Bolt 1.3.1 loopback probe, eight valid synthetic 600x600 PNGs of 1,441,324 characters each reached the provider. message_start, message_end and agent_end were each over 11.5 MB. internal/agent/events.go drops records above 8 MiB before sequencing. Missing user echo can prevent modify-session.js from finishing a run. This UI symptom needs reproduction. Independently, inline images accumulate in session.jsonl and crossing 64 MiB stops subsequent History saves while live work continues.

## Acceptance Criteria

Reproduce both boundaries with regression tests. Valid marks must preserve the user echo and settlement, queue and reload behavior. Prevent silent History loss on long screenshot-heavy conversations. Keep memory bounded and retain useful mark descriptors. Independent of general file upload.

