---
id: Exh-7at3
status: in_progress
deps: []
links: []
created: 2026-12-26T20:53:16Z
type: bug
priority: 2
assignee: Max Omdal
tags: [ui, auth]
---
# Confirm Make admin and Demote before changing a role

UI audit finding 4. On /admin/users, Make admin grants full admin rights on one click and Demote removes them the same way. Product decision (2026-12-26): confirm both, every time, in an in-page dialog.

## Acceptance Criteria

1. Make admin and Demote each open an app dialog naming the account and saying what changes; no role changes until confirmed.
2. Cancel, Escape or the backdrop leaves the role unchanged.
3. Demoting your own account says you cannot restore it yourself.
4. A server refusal, such as demoting the last admin, shows in the dialog.

