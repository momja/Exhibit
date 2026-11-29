---
id: Exh-mwgn
status: closed
deps: []
links: []
created: 2026-11-29T16:53:04Z
type: feature
priority: 2
assignee: Max Omdal
tags: [agent, settings, ui]
---
# Move agent setup (API key, provider, model, thinking) from the agent window to Settings

Agent setup lives inside the agent window today: the key dialog on /agent (internal/api/templates/agent.tmpl, provider/model/thinking fields around lines 110-135, driven by web/gallery/agent.js against PUT/GET/DELETE /api/agent/key). Modify mode (Exh-64uv) makes the conversation panel on the artifact page the agent UI, so the only remaining reason to send someone to /agent from there is to add a key (the panel shows a 'Set up the agent's API key' link only when the session start answers 412). Setup is an account-level choice, not part of a conversation, so it belongs in /settings beside the other account settings.

## Design

Add an 'Agent' section to /settings (profile.tmpl / settings surface) that renders the existing key, provider, model and thinking controls as a Go partial with a Stimulus controller, calling the same /api/agent/key routes; no API change. Remove the key dialog from the agent window and point every 'set up your key' affordance (the /agent page's missing-key state and Modify's 412 link #modify-workspace in internal/api/templates/modify.tmpl) at /settings#agent. Platform-key mode (AGENT_API_KEY) keeps the section hidden, as the key route 404s today (docs/agent.md 'Platform key'). Update docs/agent.md and docs/architecture.md §3.7 / §3.8b.

## Acceptance Criteria

A BYOK owner sets, changes and removes their key, provider, model and thinking level from /settings; /agent no longer contains key setup; Modify's missing-key link and /agent's missing-key state both lead to /settings#agent; platform-key instances show no Agent section; existing key tests move with the UI and pass; phone and desktop screenshots outside the repo.


## Notes

**2026-11-29T17:22:28Z**

Settings gains a BYOK-only Agent section (agentsettings.tmpl + agent-settings controller); the agent window's key dialog is gone and every missing-key state links to /settings#agent. Node and targeted Go/browser coverage moved with it.
