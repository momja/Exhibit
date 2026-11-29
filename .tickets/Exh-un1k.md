---
id: Exh-un1k
status: in_progress
deps: []
links: []
created: 2026-11-29T08:23:36Z
type: chore
priority: 3
assignee: Max Omdal
tags: [conventions, agents]
---
# Prefix every commit message with its ticket ID

AGENTS.md does not state a commit message convention, so messages vary: "ticket: start Exh-64uv (modify mode replaces Edit with agent)", trailing-suffix forms like "Center the README brand mark (Exh-g2da)", and bare descriptions. Require every commit subject to start with the ticket ID, a colon and a space, then the description.

## Acceptance Criteria

AGENTS.md documents the rule in Version Control with an example; every commit made for this ticket uses it.

