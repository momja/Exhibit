---
id: Exh-3epd
status: in_progress
deps: []
links: []
created: 2026-12-23T18:51:44Z
type: feature
priority: 1
assignee: Max Omdal
tags: [agent, ui]
---
# Approve and link an agent-proposed API connection in one step

In Modify, approving the agent's API connection card saves the account but leaves the artifact unlinked. The person reads 'Connection ready', then has to find the account in Connections and link it. The card should do both: one owner action saves the key (or reuses the saved account), links it to the artifact being modified and allows its site. This replaces the earlier rule that approval never grants artifact access (docs/agent-api-connectors.md).

## Acceptance Criteria

One button on the card approves and links, atomically: no saved-but-unlinked account after a failure. The card names the artifact and the destination before the click and keeps the key and trust confirmation. An already saved account is linked without asking for the key again. An artifact with unrestricted network access shows that warning; a different account already linked for the same site is reported and never replaced. The agent credential still cannot approve. The agent resumes knowing the artifact is linked and the person is offered a page reload that picks up the connection, and the page never reloads by itself. Docs, catalog copy and regression tests updated; browser demo.

