---
id: Exh-64uv
status: in_progress
deps: [Exh-mwgn]
links: []
created: 2026-11-29T07:03:10Z
type: feature
priority: 2
assignee: Max Omdal
tags: [design, agent, mobile]
---
# Modify mode replaces Edit with agent: in-place annotate, PiP conversation, completion toasts

Replace the Edit-with-agent page as the default way to change an artifact. Entering modify mode on the artifact page plays the Siri entrance glow (from the Exh-4h60 demo) around the live artifact; the user marks it up with the pen and speaks or types the change, and the built-in agent applies it in place. The agent conversation stays available but is not the default surface: on mobile, pulling up from the bottom-left corner shrinks the artifact to a picture-in-picture, revealing the full conversation. The agent can force PiP when it needs an answer (ask_user) and cedes back to full screen once answered. In full screen, task progress and completion are shown as toasts like the reload-artifact toast. Mobile first, desktop ready; quick incremental changes are the priority.

## Acceptance Criteria

Modify mode works on the artifact detail page with real inference on an exhibit-dev instance; pen marks reach the agent as selection context; PiP pull gesture on phone and an equivalent on desktop; ask_user forces PiP and returns to full screen after the answer; completion/failed toasts in full screen; screenshots outside the repo.

