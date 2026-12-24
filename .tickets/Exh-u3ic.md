---
id: Exh-u3ic
status: in_progress
deps: []
links: []
created: 2026-12-24T18:46:14Z
type: feature
priority: 2
assignee: Max Omdal
tags: [ui, agent, mobile]
---
# Show one agent question at a time

The question card in the Modify conversation lists every question at once under a heading, help text and instructions. Show one question at a time, keep only the copy a person needs, and keep long questions inside the card.

## Acceptance Criteria

- A set of questions shows one question at a time, with its position in the set, a way back, and answers kept when moving between questions.
- Nothing is sent before the last question's explicit Send answers; skip still covers the whole set.
- The card drops its heading, help text, single-choice instruction and chat hint.
- Long questions, choices and unbroken text wrap inside the card on desktop and at 320 px.
- Node and browser tests cover stepping and overflow.

