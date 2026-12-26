---
id: Exh-th99
status: in_progress
deps: []
links: []
created: 2026-12-26T16:37:51Z
type: bug
priority: 1
assignee: Max Omdal
tags: [ui]
---
# End account creation when the server does not answer

Admin > Add an account: if the request gets no answer (offline, dropped connection), the page stays on 'Creating the account…' because the rejection is unhandled. UI audit finding 3 (A12).

## Acceptance Criteria

An unanswered create request ends in an error that says the account may or may not exist and offers to refresh the list; the fields are kept; a second press while one is pending sends nothing.

