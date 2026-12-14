---
id: Exh-j63w
status: closed
deps: []
links: []
created: 2026-12-14T07:10:43Z
type: feature
priority: 2
assignee: Max Omdal
parent: Exh-8v43
tags: [ui, connectors]
---
# Continue from a linked account into a conversation about behavior

Guide the owner from a confirmed artifact link into the existing Modify conversation with an editable starting point. Reuse the proposal context where safe.

## Acceptance Criteria

No automatic message or mutation. Respect drafts, ownership, agent availability and disconnected accounts. Verify the whole journey and document the resulting interaction.

## Notes

**2026-12-14T08:33:48Z**

Verified with a live agent and a simulated Google Calendar account. It suggested the connection, waited for approval and added a Show meetings button after the next message. The first-use network prompt was declined. Browser checks cover returning to the same chat with a draft.

**2026-12-14T16:47:15Z**

Build with connection opens the artifact with a removable app pill in the usual prompt. The pill moves with the draft into the conversation. The server checks the link at send time and keeps the app notice out of the displayed text. Verified a lost grant, a retry, an unrelated follow-up, in-flight removal and keyboard access. All 37 accessibility scans passed.
