---
id: Exh-51kr
status: open
deps: []
links: [Exh-xj41]
created: 2026-11-29T22:07:33Z
type: feature
priority: 3
assignee: Max Omdal
tags: [agent, modify]
---
# Steer the agent mid-run from Modify

Modify queues a message sent while the agent works and sends it when the turn settles; the old agent page let a message steer the running turn. Steering from Modify needs turn-scoped selection and save attribution: today Session.Prompt replaces the session-wide selection.json and provenance prompt, so a steer could take away marks the running turn still needs (docs/designs/modify-mode.md §2 'Steering'). Make selection and provenance per turn in internal/agent, then let Modify offer 'Send now' (steer) beside 'Queue'.

## Acceptance Criteria

A message sent while the agent works can steer the current turn without losing that turn's marks; the run's saves stay attributed to the right request; tests cover a steer that arrives while get_selection is pending.

