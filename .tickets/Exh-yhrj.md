---
id: Exh-yhrj
status: open
deps: []
links: []
created: 2026-12-24T02:57:29Z
type: bug
priority: 2
assignee: Max Omdal
---
# Modify permission tests fail intermittently on a busy machine

TestModifyPermissionBrowser and several TestPiPermission* tests from #403 fail now and then under load, on main (cefe068f) too. The permission is saved, but the agent's request has already ended: the page says 'Permission was saved before the request stopped', or the API answers 409 interaction_closed. Find out whether only the tests are too tight or an owner can hit this as well.

