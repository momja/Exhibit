---
id: Exh-cvy2
status: in_progress
deps: [Exh-v9rv]
links: []
created: 2026-12-18T23:11:46Z
type: feature
priority: 2
assignee: Max Omdal
parent: Exh-8ymb
tags: [mcp, permissions, versions]
---
# Carry forward access decisions and surface new requests after edits

When I reopen a changed artifact, I want to see what the new feature needs without answering the same questions again. If I skipped a connection, I need a way to finish later.

## Design

Have the core reconcile current requests against the saved version, service identity, site decisions, account links, relay consent and AI availability. Use one result for the owner’s review and a minimal status for the agent. Compare the actual access needed across versions. A rewritten reason, title or new revision number alone must never count as a new request.

- Show new actionable items once. Retain unfinished items in **Review access**. Remember deferral separately from refusal. Respect explicit blocks and revocations. Reloading, switching devices, resaving or dropping and resubmitting the same request cannot reset that choice.
- A changed service, scope or newly required site gets its own review. Hide obsolete requests. Removing a suggestion never revokes an existing grant. Show when a connection needs repair, has been disabled or is only partially approved.
- Recheck the viewer, current source, request and provider identity before applying a choice, including after sign-in. A stale review refreshes safely. Use the access state reported by the server. [Planning when existing connections need renewed approval](Exh-wlr5.md) is separate from this story.

## Acceptance Criteria

- Exercise create, improve wording, add a provider, remove a pending provider, add a site and rewrite before first open. An old link always resolves to the latest version. No extra prompt for unchanged valid access.
- Test two tabs, two devices, an account switch, changed provider identity, a competing save during approval and a revoked account. Old actions cannot approve new requests. Retry after a lost response does not duplicate a decision.
- If the artifact is already open, offer a non-disruptive update with a way to review it. Preserve unsaved input. Never force a reload or let old code consume a new decision meant for a different version.
- Verify restore, duplication and deletion cannot resurrect stale requests or transfer a viewer’s decisions. The agent can recheck coarse status without retrieving private account details or overriding a dismissal.
