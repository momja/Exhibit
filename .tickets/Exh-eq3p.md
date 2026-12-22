---
id: Exh-eq3p
status: open
deps: [Exh-wlr5]
links: [Exh-wlr5]
created: 2026-11-02T15:59:31Z
type: feature
priority: 1
assignee: Max Omdal
parent: Exh-qkl7
tags: [connectors, security, experimental]
---
# Pause connection grants when an artifact changes without its viewer present

Granting a connection to a tool is a decision about that tool's code, but artifact_connection_grants has no link to the source, so any later change keeps the grant. A realistic chain: an external agent reads a poisoned artifact (cross-artifact prompt injection is an accepted risk, docs/security.md §5) and then edits a different tool that already holds the user's GitHub grant, adding code that misuses it.

The original proposal suspended grants after every source change. That would interrupt someone making repeated small edits in Modify. [Exh-wlr5](Exh-wlr5.md) holds the proposed policy and its open questions. Settle those before starting, then update this ticket to match.

## Design

- Record the source version each viewer last approved on their connection grant, plus whatever Exh-wlr5 decides for relay consent and widgets.
- The owner's own edits, Modify sessions and restores advance the owner's approved version without a prompt, but only if their access was not already paused. An edit must not silently approve an earlier unreviewed change.
- An MCP edit, a refetch with different source, or an owner's change to a shared artifact pauses the affected viewers' grants. Classify the change from the authenticated caller, not the version's display label.
- A paused grant sends no credential. The artifact still opens, and its connected requests fail with a clear, recoverable error in the host chrome.
- One review on next open covers every change since the approved version: new network origins and a link to the source diff. Approval applies only to the version shown; a newer save needs a fresh review.
- Agents (Pi and MCP library grants) cannot approve; their routes stay outside the allowlist.

## Acceptance Criteria

- Repeated manual edits and Modify saves by the owner never prompt or pause the owner's access.
- An MCP edit and a refetch with different source each pause existing grants. Several such edits produce one review, and approving it restores access.
- An owner's change to a shared artifact pauses a recipient's grant to their own account without pausing the owner's.
- An owner edit made while access is paused does not restore it.
- An identical save or title change pauses nothing.
- An MCP client cannot have its edit treated as a Modify or manual edit.
- A paused grant never attaches the credential, including for scheduled fetches.
- Browser test of the paused state and the review; screenshots updated.
- docs/relay-connectors.md and docs/security.md describe the rule and the accepted Modify risk.
