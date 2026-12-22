---
id: Exh-x50z
status: open
deps: []
links: []
created: 2026-12-22T21:11:10Z
type: bug
priority: 2
assignee: Max Omdal
tags: [agent]
---
# An answered or skipped agent question can be reported as closed with no answers sent

Found while testing PR #381; the code is the same on main. After resolveInteraction (internal/agent/interactions.go) writes the person's answer to pi, it takes the lock again to mark the question answered. If pi finishes the tool first, expireInteractions has already marked it expired. The request then gets 409 interaction_closed and the page says "Questions closed. No answers were sent.", although the agent received the answer and carries on with it.

It shows on a busy machine: TestAgentQuestionsBrowser failed this way now and then on a trial merge of PR #381. Sleeping 50 ms after the write in writePi, on plain main, made it fail in both of two runs. API connector approvals use the same function and may be affected; not checked.

## Design

Record that the answer is being delivered before writing it, so that a tool finishing after a complete write counts as answered with that outcome rather than expired. Keep the cancellation fence: a stop or close before the write must still win, and a failed write must leave the question editable.

## Acceptance Criteria

With pi finishing the tool before the server resumes after its write, the answer request succeeds and the question shows as answered or skipped. A test forces that order. A stop before delivery still closes the question.

