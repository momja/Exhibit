---
id: Exh-g8mu
status: closed
deps: [Exh-64fr]
links: []
created: 2026-12-14T22:47:46Z
type: feature
priority: 2
assignee: Max Omdal
tags: [ios, home-widgets]
---
# mobile account enrollment and revocation

Pair the iOS app using first-party consent and PKCE or explicit legacy pairing. Separate mobile and extension grants. Add the library and device controls.

## Acceptance Criteria

Test a real local login, revocation, credential isolation and account transitions with MCP disabled.

## Verification

Paired with the local HTTPS server, cancelled and retried browser consent, then
revoked the phone. Tested operator codes separately with login and MCP off.
Revoked credentials and old placements could no longer access the tool.
