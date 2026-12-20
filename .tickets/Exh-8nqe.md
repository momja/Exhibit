---
id: Exh-8nqe
status: in_progress
deps: [Exh-sd6e, Exh-bvy5, Exh-a081, Exh-kshj]
links: []
created: 2026-12-18T23:11:46Z
type: task
priority: 2
assignee: Max Omdal
parent: Exh-8ymb
tags: [mcp, agent, ux, testing]
---
# Verify the MCP journey from chat through setup and a follow-up edit

Prove the handoff in an actual MCP conversation as well as at the tool boundary. A URL buried in a tool trace does little for someone trying to open their new artifact.

## Acceptance Criteria

1. With a real MCP client against the core and fixture providers, discover connections and build a calendar briefing with optional AI. Leave theme support unstated in the user prompt. Verify the final chat reply contains the private clickable artifact link and explains pending setup. End the MCP session before opening the link.
2. Start signed out. Follow the link, sign in, review access, choose between accounts and skip AI. Show meetings using the selected account with zero AI calls. [Switch themes](Exh-kshj.md) and verify the briefing itself changes along with the surrounding Exhibit controls. Reopen without a duplicate prompt, then enable AI manually and verify the requested summary.
3. In a fresh session read the artifact, check connection status and add a task integration. Follow the same link. Only outstanding new access is offered automatically. Exercise targeted edit and full rewrite, cancellation and repair. Verify the old feature still works where authorized and the briefing continues to follow the selected theme after both kinds of edit.
4. Run with no requested access, AI unavailable, connections disabled, a revoked MCP grant and a different signed-in viewer. Check that chat, tool results and logs contain no credentials or account details. Include a lost save response and ensure recovery avoids a second artifact.
5. Automate the reproducible flow through the MCP transport and browser. Record a representative external client’s visible response separately from deterministic protocol assertions. Capture desktop and phone evidence outside the checkout. Document client limitations and any unverified configurations.
6. Update the [MCP guide](../docs/agent.md#external-agents-mcp), [deployment instructions](../docs/deployment.md#53-optional-remote-mcp-service), [connections guide](../docs/relay-connectors.md) and [AI guide](../docs/inference.md). Include public app URL configuration, capability discovery, create and edit examples, refusal and retry. Verify guidance teaches a disconnected state, checking access again on retry and never asking for a key in chat.
