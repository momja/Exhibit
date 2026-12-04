---
id: Exh-xj41
status: closed
deps: [Exh-64uv, Exh-mwgn]
links: [Exh-51kr]
created: 2026-11-29T17:03:01Z
type: feature
priority: 2
assignee: Max Omdal
tags: [agent, ui, cleanup]
---
# Remove the /agent page: Modify becomes the only agent surface

With Modify (Exh-64uv) the conversation panel on the artifact page is the agent UI, and agent setup lives in Settings (Exh-mwgn). Delete the old agent window (/agent: internal/api/templates/agent.tmpl, internal/api/agentui.go page handler, web/gallery/agent.js, agent.css, agent-resize.js and their tests) and move what only it still does into Modify or elsewhere:
- Build with agent on /new: create the artifact, then open it in Modify with the brief as the first request.
- Conversation history (PRD §8.6): list, read, and continue an earlier conversation, with the roll back / continue-without choice, from the Modify panel.
- Activity deep links (?conversation=, ?live=) open the artifact page with the panel showing that conversation, or attached to the live run.
- The agent's account-connection requests and network warnings render in the Modify panel.
- Image attachments in prompts, if kept.
Old /agent URLs redirect to the matching artifact page so bookmarks and Activity rows keep working. Update the PRD (§8.6), docs/agent.md and docs/architecture.md (§3.5, §3.7).

## Acceptance Criteria

No /agent page or agent.js remains; /agent?artifact=X redirects to /artifacts/X (with the conversation or live session carried over); Build with agent creates and opens the artifact in Modify and the agent builds from the brief; history list/view/continue with roll back works in the Modify panel; Activity links land on the right conversation; connection requests and network warnings appear in the panel; all tests pass; verified with real inference on phone and desktop.


## Notes

**2026-12-04T09:44:29Z**

Merged origin/main (d880d59f) and carried its /agent-page work into Modify: typed interactions and API connector approvals (#315, #317), stream cursors (Exh-j8wc), reload recovery via saved_session (Exh-f6ok), back-forward cache (Exh-yxlw) and the IME Enter guard (Exh-k6c2); key gating (Exh-e2ze) does not apply because Modify reads no key status before sending. main's agent-page browser tests for reload, live attachment, questions and connector approval now drive the artifact page. Undo of pen marks (Ctrl/Cmd+Z) landed in 3041b9fc. Verified with real inference (opencode-go/deepseek-v4.1-flash) on the dev instance: desktop build from /new, a change reloaded mid-turn that kept its process and accepted a follow-up, and a phone question card answered in place. Screenshots in /tmp/exhibit-review/Exh-xj41/real/. Known follow-up: a build session is bound to its placeholder, and a real model once tried create_artifact first (403 row) before write_artifact. Pre-existing, unrelated failure: TestConnectionDestinationWarningBrowser fails on origin/main too.
