---
id: Exh-y8j6
status: in_progress
deps: []
links: []
created: 2026-12-26T18:18:02Z
type: bug
priority: 2
assignee: Max Omdal
tags: [ui]
---
# Submit the new account form with Enter

Admin > Add an account: pressing Enter in Login name or Password does nothing, because the fields are not in a form and Create account is a click-only button. UI audit finding 5 (A14).

## Acceptance Criteria

Enter in either text field creates the account, exactly like the button; while a create request is pending, Enter or a second press sends nothing.

