---
id: Exh-emi9
status: in_progress
deps: []
links: []
created: 2026-12-23T06:16:36Z
type: feature
priority: 2
assignee: Max Omdal
tags: [agent, permissions, ui]
---
# Let Modify inspect artifact permissions and request user approval

Provide a series of tools that cover all artifact permissions, so the Modify agent can see which permissions this artifact has and can prompt the user to approve permissions using Exhibit's reusable components.

## Acceptance Criteria

Inventory and cover the supported artifact permissions, show effective decisions and limitations, and reuse trusted owner controls for requested approvals. Only the owner decides. Preserve scope and privacy, prevent direct permission changes by agents and handle refusals gracefully. Demonstrate the end-to-end UX including refusal, and test security and performance. Stack above the preview diagnostics change.

