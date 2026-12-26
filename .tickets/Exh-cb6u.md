---
id: Exh-cb6u
status: in_progress
deps: []
links: []
created: 2026-12-26T16:25:58Z
type: bug
priority: 1
assignee: Max Omdal
tags: [ui, auth]
---
# Set a new password in a dialog with a masked field, not a browser prompt

UI audit finding 2. On /admin/users, Reset password opens window.prompt: the new password shows as typed, there is no confirm field, and a length refusal appears only on the page after the prompt has closed. Replace it with a dialog like the entitlement dialog.

## Acceptance Criteria

1. Reset password opens an app dialog with masked new-password and confirm fields.
2. Mismatched passwords and the server's refusals (too short, too long) show inside the dialog, which stays open with the input intact.
3. A matching valid password is saved and the account can sign in with it.
4. Closing the dialog clears both fields.

