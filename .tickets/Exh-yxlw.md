---
id: Exh-yxlw
status: in_progress
deps: [Exh-j8wc]
links: [Exh-f6ok]
created: 2026-12-02T07:55:39Z
type: bug
priority: 1
assignee: Max Omdal
tags: [agent, mobile, lifecycle]
---
# App switching ends the agent conversation and the next message starts from nothing

Switching apps during a turn ends the conversation. On return the page still shows the transcript, but the agent process is gone and the next message starts a new session with no memory.

Observed on a real exhibit-dev instance: pagehide fires (as it does on an iOS/Android app switch), the server log records DELETE /api/agent/sessions/:id, and the follow-up starts a second session whose first events are entry_appended + exhibit_source_prepared (the agent re-reading the artifact) instead of continuing with its context. The artifact survives; the conversation does not.

Root cause: pagehide calls resetSession({keepObservedSession: true}) (web/gallery/agent.js:335), which sends the DELETE with keepalive because leaving was set (agent.js:329). pageshow reattaches only when observedSessionId is set (agent.js:336-339), i.e. only for the Activity live link, so a page's own session is never resumed.

## Design

Separate an app switch from leaving. Keep the session id across pagehide when event.persisted is true (bfcache/app switch) and reattach on pageshow with a fresh ticket, rather than creating a new session on the next send. Only delete when the page is really going away (persisted false, or an explicit navigation), so closing a tab still frees the process; a page that never returns is already covered by the 30-minute idle reaper (internal/agent/agent.go:138-140, 659-688).

Reattachment replays the backlog, so this depends on Exh-j8wc: without the cursor boundary, returning to the app would duplicate the transcript instead of continuing it.

## Acceptance Criteria

- Switching apps mid-turn and returning keeps the same session id; the running turn's events continue and the follow-up has the conversation context.
- Reattachment after bfcache/pageshow shows one copy of the transcript (depends on Exh-j8wc).
- Closing the tab or navigating away permanently still ends the session, or leaves it to the idle reaper, as today.
- Verified at a phone viewport against a real model.

