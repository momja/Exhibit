---
id: Exh-tuwz
status: closed
deps: []
links: []
created: 2026-12-22T19:12:01Z
type: feature
priority: 2
assignee: Max Omdal
---
# Let owners remove unavailable connections from Exhibit

Owners see Account unavailable and Get help with no way to remove the connection from their list. Add a discoverable Remove connection action with a warning that provider access may remain.

## Acceptance Criteria

Owners can cancel or confirm local removal on mobile and desktop. Remove the selected unavailable connection and its artifact grants locally without contacting the provider. Preserve saved results, Get help, and normal Disconnect. Reject other owners and accounts that can be verified.


## Notes

**2026-12-22T19:30:00Z**

Added Remove connection to unavailable rows and recovery help. The confirmation names the account and explains saved data and provider access. The owner-only API requires explicit confirmation and rechecks verification under lock. Verified cancellation, success, recovery during confirmation and return to the selected artifact in Chromium at 320, 390 and 1280 pixels. Inspected the 375-pixel dark phone layout with fixture accounts.
