---
id: Exh-hwnq
status: open
deps: []
links: []
created: 2026-12-24T02:57:29Z
type: bug
priority: 3
assignee: Max Omdal
---
# Approvals in artifact settings can freeze the page while a request stalls

Approving sites (edit.js approveOrigins) and approving Actions both freeze the page until the server answers, and neither request has a time limit. On a stalled connection the editor stays frozen until the request ends. Bound both requests and treat a timeout as an unconfirmed write, which the page already recovers from.

