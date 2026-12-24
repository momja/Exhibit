---
id: Exh-3chj
status: in_progress
deps: []
links: []
created: 2026-12-24T23:16:49Z
type: bug
priority: 1
assignee: Max Omdal
---
# Keep sign-out and conversation history right after a rollback to Exhibit

Codex review of #404 found that a server rolled back to the release before the rename leaves an earlier password or OIDC session valid after sign-out, shows answered questions, chosen themes and diagnostics as expired or unavailable, and refuses permission approvals from open tabs. Clerk sign-in is not affected.

