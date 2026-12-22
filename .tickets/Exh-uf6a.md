---
id: Exh-uf6a
status: closed
deps: []
links: []
created: 2026-12-19T05:16:17Z
type: feature
priority: 2
assignee: Max Omdal
tags: [agent, mcp, state, privacy, ui]
---
# Let owners keep an artifact's saved data private from agents


When I ask an agent to change one of my tools, I sometimes do not want it to see what I typed into that tool: a journal, a budget, health notes. I want a private mode where no agent can read or change the artifact's saved data. I turn it on in Modify for the conversation I am having, or set it as the artifact's default in Edit.

## Current behavior

Pi sessions reach `state` and `actions` on their own artifact through [agentSubResources](../internal/api/middleware.go). Connected MCP agents read `state` and call approved actions on any artifact in the library. Background widget and theme jobs read `state`. Nothing lets the owner withhold it.

## Design

- **Artifact default.** A new `agent_state_private` artifact column, set in Edit → Permissions as "Saved data for agents: Allowed / Private" and saved with the header Save. Only the owner sets it, from Exhibit's own page; an agent credential PATCHing it is refused, like `network_unrestricted`. Duplication copies it.
- **Conversation toggle.** A Private toggle in the Modify pill starts at the artifact's default. A press changes the conversation immediately through `PUT /api/agent/sessions/{id}/privacy`, starting one first if there is none; prompts never carry it. Each prompt names what the lock meant when it was sent, and the server refuses one whose conversation is held to the other, so a failed or unseen change never starts a turn under access the person did not see. The server keeps the choice with the conversation, so continuing it later keeps it, and every page on the conversation shows what the server reports. The conversation's choice overrides the default in either direction, because the owner is the one in it.
- **One gate.** `serveAgentGrant` refuses `state` and `actions` for any agent credential whose conversation is private, or whose artifact is private when the credential carries no conversation choice: MCP grants, one-shot widget and theme jobs, and native app sessions, including a Modify conversation continued from the native app (its Modify choice is kept for Modify). The refusal is a 403 with code `agent_state_private`; Pi and MCP turn it into a model-facing instruction to work from the source alone.
- Not covered: elements the person marks in the preview are sent because they chose to send them. The artifact itself still reads its own data in the browser.

## Acceptance Criteria

- A private artifact refuses `GET/PUT/DELETE state` and `GET/POST actions` to Pi, MCP and one-shot credentials, and still serves the owner's browser.
- A conversation toggle overrides the default both ways, mid-turn and between turns, survives continuing the conversation, and an agent cannot change either the toggle or the default.
- Edit page shows and saves the setting; Modify shows the toggle at the artifact's default. Screenshots at 1280 and 320, light and dark.
- Docs in agent, security and api describe the mode.

## Notes

**2026-12-22T05:37:28Z**

After trying it, the owner found private mode unclear and the lock icon purse-like. While private, Modify is now violet (bar, edge light, conversation), the toggle is a crossed-out eye with the word Private, and the first press explains the mode in a dialog.
