---
id: Exh-f6ok
status: in_progress
deps: [Exh-j8wc]
links: [Exh-yxlw]
created: 2026-12-02T07:55:48Z
type: bug
priority: 2
assignee: Max Omdal
tags: [agent, mobile, lifecycle]
---
# Reloading mid-turn shows an empty conversation and drops the running turn

Pull-to-refresh or reload during a turn leaves an empty chat. The URL carries ?artifact=...&saved_session=<id> (set when create_artifact landed), but the reloaded page renders neither #messages nor the History pane, and the turn is killed.

Observed on a real exhibit-dev instance: after the artifact was created mid-turn, reloading showed empty #messages, empty #history, historyOpen false, and no streaming indicator. The agent's turn had been running; the page gave no sign of it.

Root cause: the transcript is stored only when the turn settles (persistTranscript from the agent_settled case, internal/agent/agent.go:1182-1201), so a saved_session that names a running turn resolves to no transcript, and agentPage treats a missing transcript for saved_session as optional and renders nothing (internal/api/agentui.go:201-219). boot() attaches only when the URL says ?live= (web/gallery/agent.js:1257-1263), so it neither shows the conversation nor the running turn. pagehide then deletes the session (see Exh-yxlw), so the work is gone too.

## Design

On boot, if saved_session names a session that is still live, attach to it through the existing live path instead of rendering an empty chat; the stored transcript stays the fallback for a settled conversation. Independently consider persisting on message_end so a reload never loses what was already said. If the turn is gone and there is no transcript, say so instead of showing a blank pane.

Attaching replays the backlog, so the dedupe/cursor work in Exh-j8wc is needed before the attach path can be the default on reload.

## Acceptance Criteria

- Reloading during a running turn shows that conversation (the running turn's replay) or an explicit status, never a blank chat.
- Reloading after the turn settles still shows the stored transcript exactly once.
- A reload does not silently discard the user's message and the agent's in-flight work.
- Test coverage for saved_session + live session + empty transcript, and for the settled case.

