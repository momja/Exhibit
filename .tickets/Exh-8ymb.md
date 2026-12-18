---
id: Exh-8ymb
status: open
deps: []
links: []
created: 2026-12-18T23:11:46Z
type: epic
priority: 1
assignee: Max Omdal
tags: [mcp, agent, ux, connectors]
---
# Enhance MCP artifact experience

Someone asks an external agent to build a calendar briefing. The reply includes a private **Open in Exhibit** link and says that calendar access and AI need review. They follow the link, choose a work account, skip AI and see their meetings. Later they ask for a task list. The same link opens the updated artifact and explains only the new access it needs. They can finish either visit after the MCP session ends.

## Product decisions

- Use an optional setup manifest on create, targeted edit and full rewrite. The agent can finish immediately. The requests arrive with the saved artifact, even if the agent disconnects before its next tool call.
- Let agents discover services before creation and check an owned artifact later. People choose the account in Exhibit. The agent never handles a credential, grants access or spends AI credits directly.
- Show one skippable review in Exhibit on the first authenticated owner visit with outstanding requests. It works from chat or the library, even without the built-in agent. Separate the decisions about account access, sites, relay use and AI. Keep device and browser prompts at the point of use.
- Review the current version. Respect previous choices, explain which features still work and keep a visible way to finish later. Preserve the existing rules for recipients, public links and exports.

## Stories

1. [Return a private link and teach agents to include it in chat](Exh-sd6e.md).
2. [Discover available services and check an artifact’s access](Exh-dabu.md).
3. [Keep approval decisions out of MCP library credentials](Exh-7bq3.md).
4. [Save requests alongside new and changed source](Exh-v9rv.md).
5. [Reconcile edits, prior choices and stale requests](Exh-cvy2.md).
6. [Review access on first open](Exh-bvy5.md).
7. [Choose or connect an account and return to the artifact](Exh-a081.md).
8. [Verify the whole journey, including an edit](Exh-8nqe.md).

The first three can start independently. The link can ship first. The review and account flow can proceed in parallel once the server can report outstanding requests.

## Acceptance Criteria

Run the briefing journey above, including sign-in, partial setup, a repeat visit and a follow-up edit. No search, copied ID, live agent, manual refresh or repeated approval of still-valid access is required. An artifact with nothing to review opens normally. Declining or abandoning setup grants nothing for the skipped items.

## Related work

Build on [MCP library access](Exh-17a5.md), [Connections](Exh-8v43.md) and [artifact AI](Exh-zue3.md). [Suspending grants on source changes](Exh-eq3p.md) is a separate policy proposal. This epic reflects the effective grants the server reports. It does not decide which source changes should suspend them.
