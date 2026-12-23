---
id: Exh-b0ad
status: open
deps: []
links: [Exh-7tbz]
created: 2026-12-23T16:55:23Z
type: bug
priority: 1
assignee: Max Omdal
tags: [security, permissions]
---
# Apply only the owner's own site decisions when saving allowed sites

Saving allowed sites replaces the whole list with the page's copy (network_allowlist in PATCH /api/artifacts/{id}). Two paths can bring back a site that was removed elsewhere:

1. Site A is allowed in two tabs. Tab one saves source that needs site B. Tab two removes A. Tab one approves B only. approveOrigins (web/gallery/edit.js) sends A and B, so A is allowed again without anyone deciding that.
2. The same happens when tab one adds or removes any other site in Permissions and presses Save.

Found by the Astra review of Exh-7tbz. The behaviour is older than that redesign, which only narrows the window by reading the current list before approving.

## Design

Send decisions (allow, remove, block, forget) per origin and let the server apply them to the current saved policy in one guarded operation, checked against the reviewed source revision for a source review. Reuse SetRuntimeOriginDecision, origin normalisation and render-origin filtering. Calling the runtime endpoint once per checkbox would add a partial-failure problem.

## Acceptance Criteria

- Approving site B never re-allows site A that was removed elsewhere.
- Saving a change to one site in Permissions leaves decisions made elsewhere about other sites alone.
- Existing blocks, queued Forget operations and explicit approval keep working.
- A lost answer is settled by a read, never reported as someone else's change.
- Two-writer browser tests check the saved list on the server.

