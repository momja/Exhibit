---
id: Exh-wlr5
status: open
deps: []
links: [Exh-eq3p]
created: 2026-12-18T23:30:04Z
type: task
priority: 2
assignee: Max Omdal
parent: Exh-qkl7
tags: [connectors, permissions, ux, security]
---
# Plan how artifact changes affect existing connection grants

Decide when an updated artifact may keep using an account that a viewer already linked. [Exh-eq3p](Exh-eq3p.md) proposes suspending access after every source change. Evaluate that proposal and alternatives before choosing a policy. A change from reading to writing can use the same service, account and API origin.

This is future planning work under [connector security](Exh-qkl7.md). The [MCP experience](Exh-8ymb.md) can ship independently using the access decisions Jigsmith currently enforces.

## Acceptance Criteria

- Recommend a policy and explain the trade-off between protecting accounts and repeated prompts. Cover identical saves, title or widget changes, edits by people or agents, rewrites, refetches and restores. Include a change that adds a destination and one that changes behavior on an existing destination.
- For each case, specify what happens to each viewer’s grants, relay consent, open tabs and scheduled requests before anyone returns. Include existing grants with no recorded approval revision.
- Describe what the owner and named recipients see, how several edits are presented together, and how to defer, decline or approve the latest version. Distinguish reviewing artifact access from signing back into a provider. Explain what happens to previously saved results.
- Record the recommendation, open questions, migration and test plan. Reconcile the proposed implementation in [Exh-eq3p](Exh-eq3p.md) once a decision is made. Leave runtime changes to implementation work.

## Proposed policy (2026-12-22)

Suspending access after every source change would prompt someone making small edits in Modify all day, and teach them to approve without reading. Base the rule on who made the change and whether the viewer was there.

| Change | Viewer's connection access |
|---|---|
| Owner edits the source or uses Modify | Owner's access stays on |
| Owner restores a version | Owner's access stays on |
| Outside agent edits over MCP | Pauses until the viewer reviews it on next open |
| Refetch brings in different source | Pauses until the viewer reviews it on next open |
| Owner changes an artifact shared with the viewer | The recipient's access to their own account pauses until they review it |
| Identical save or title change | Stays on |

- One review covers everything since the version the viewer last approved, however many edits there were. The artifact still opens while access is paused.
- New sites still need the ordinary origin approval, whoever made the change.
- Decide from the authenticated caller. Version origin labels are for display only, and an MCP client must not be able to pass as Modify.
- Do not prompt based on whether a diff looks risky. Harmful code can use the same service and sites as before.

Accepted risk: a poisoned artifact could steer a Modify session into misusing an existing grant while the owner is present. [Exh-61g2](Exh-61g2.md) encourages narrower keys but does not prevent this.

### Still open

- Confirm that MCP edits pause access. People who build mainly over MCP would see a review after each round of edits. A possible later addition is an opt-in, per-agent "keep access when this agent edits" setting.
- Widget changes, relay consent, open tabs, and scheduled requests that run before the viewer returns.
- Existing grants with no recorded approved version.
- How a viewer defers or declines, and what happens to previously saved results.
