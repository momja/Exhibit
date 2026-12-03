---
id: Exh-k6c2
status: in_progress
deps: []
links: []
created: 2026-12-02T07:55:53Z
type: bug
priority: 2
assignee: Max Omdal
tags: [agent, ui, mobile, i18n]
---
# Return during an IME composition sends the half-composed message

On a phone keyboard, the Return that commits an IME or autocorrect composition sends the message.

Observed by dispatching a keydown Enter with isComposing: true on #input: a user bubble with the half-typed sentence was posted and the model answered it ('Looks like your message got cut off - what would you like to do with the Timer?'), while the rest of the sentence stayed in the composer. The user then sends a second turn, so one thought becomes two messages and two model turns.

Root cause: the composer's Enter handler (web/gallery/agent.js:777) checks only e.key === 'Enter' && !e.shiftKey, with no isComposing/keyCode 229 guard. send() clears the composer synchronously on the owner page, so the uncommitted fragment becomes a prompt of its own.

## Design

Ignore Enter while a composition is active (e.isComposing || e.keyCode === 229); a composition-ending Enter must not send. Keep Shift+Enter and the send button as they are. Check whether any other Enter-to-submit handler for agent text (agent-questions.js) needs the same guard.

## Acceptance Criteria

- A keydown Enter with isComposing true does not send and leaves the composer text intact.
- A normal Enter still sends; Shift+Enter still inserts a newline.
- Regression test with a synthetic composing keydown in the agent page test harness.

