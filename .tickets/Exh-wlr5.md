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
