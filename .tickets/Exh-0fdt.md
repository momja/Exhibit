---
id: Exh-0fdt
status: open
deps: []
links: []
created: 2026-12-24T19:23:51Z
type: bug
priority: 2
assignee: Max Omdal
tags: [agent, ui]
---
# Answered questions can read Questions closed

Under load, an answered or skipped question set sometimes shows "Questions closed. No answers were sent." although the agent received the reply and continued.

resolveInteraction (internal/agent/interactions.go) writes the reply to Pi and only then takes mu to record the outcome. If Pi's tool_execution_end is read in between, expireInteractions(toolCallID) marks the interaction expired first; the post-write revision check then fails and the outcome is lost.

Seen on 2026-12-24 while running three copies of TestAgentQuestionsBrowser at once, both on Exh-u3ic and on a build with the earlier question card. internal/agent was the same in both. It also makes that test fail intermittently on a busy machine.

## Acceptance Criteria

- A reply that reached Pi is recorded as answered, skipped or replied, whichever of the write and tool_execution_end is seen first.
- Stop and a tool that ends without a reply still expire the questions.
- A deterministic agent test covers tool_execution_end arriving between the write and the recorded outcome.

