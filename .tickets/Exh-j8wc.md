---
id: Exh-j8wc
status: in_progress
deps: []
links: [Exh-c5wz]
created: 2026-12-02T07:55:23Z
type: bug
priority: 1
assignee: Max Omdal
tags: [agent, ui, sse, mobile]
---
# Agent stream reconnect duplicates completed replies, tool chips and notes

A dropped SSE connection re-renders the whole conversation on top of itself.

Reproduced on a real exhibit-dev instance (platform mode, opencode-go/deepseek-v4.1-flash) driven with Playwright at a 390x844 phone viewport, using real inference. Capture the live EventSource in an init script, then fire the same event a mobile connection drop fires: window.__lastES.dispatchEvent(new Event('error')). The client reconnects a second later and appends the session backlog below the transcript already on screen.

Observed after the turn settled, and again while a tool call was running. Assistant replies, tool chips ('Creating "River Notes"', 'Editing artifact') and the server notes ('Artifact created.'/'Artifact updated.') each appear a second time; the user's own message does not, so it reads as the agent answering twice. Dropping mid-stream can instead overwrite the open bubble, which is why the symptom is timing-dependent and looks random. The stored transcript is correct: a reload draws one copy, so this is display-only.

Root cause: Session.Subscribe replays the entire retained backlog on every subscribe (internal/agent/agent.go:839-851), and each connection rebuilds Markdown from the raw deltas (internal/api/agentmarkdown.go:73). connectEvents only treats a (re)connect as a snapshot when observingSession is true (web/gallery/agent.js:385-394); on the page's own session it appends the replay to the existing list. User bubbles come from local echo (agent.js:717), which is why they do not repeat.

The same defect is reachable through History: resumeConversation draws the stored transcript, then attaches to a conversation that is live in another tab without clearing (web/gallery/agent.js:995-1030, internal/api/agent.go:267-274), so the persisted transcript and the full backlog overlap. That is the 'persisted messages overlap replayed SSE output' item already named in Exh-c5wz; this ticket covers the reconnect case too and shares the fix.

## Design

Make the stream resumable instead of replay-or-nothing: give each retained event a monotonic sequence, emit it as the SSE id:, accept a ?since=<seq> when minting a ticket, and have the client remember the last sequence it processed for the session it is watching. EventSource's own retry cannot be used because the ticket is single-use (comment above EVENTS_RETRY_MS in agent.js). An alternative is to treat every connect as a snapshot and rebuild, but that drops local-only state (snippet thumbnails, 'API key saved' notes) and still needs the resume path to stop drawing pastMarkup first; the cursor is the persisted-snapshot/event boundary Exh-c5wz asks for and keeps local echo intact.

Whichever mechanism is chosen, one rule should hold in the client: events from a subscription may never add a second copy of a message the transcript already shows, whether the connection is the first, the second, or the tenth.

## Acceptance Criteria

- Forcing a stream error mid-turn (text block open), during a tool call, and after agent_settled leaves exactly one copy of every assistant message, tool chip and server note, with turn order preserved.
- Reconnecting twice in a row does not accumulate copies.
- 'Continue this conversation' on a conversation that is live in another tab shows one copy of each message, tool chip and note.
- The observer path (Activity live link) and the owner path obey the same rule.
- Regression coverage in web/gallery for the owner page and a forced reconnect, not only the observer case at agent.preparation.test.mjs:888.
- Verified against a real model on an exhibit-dev instance, since the duplicate only appears with a real streaming turn.

