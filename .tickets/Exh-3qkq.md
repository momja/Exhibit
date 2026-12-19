---
id: Exh-3qkq
status: in_progress
deps: []
links: []
created: 2026-12-19T05:17:54Z
type: bug
priority: 1
assignee: Max Omdal
tags: [state, mobile, auth]
---
# Saving after reopening the app shows a false 'Changes couldn’t be saved' conflict

On a phone, reopening Exhibit after it sat in the background often shows "Changes couldn’t be saved. Copy your edits before reloading the latest data." although nothing else changed the saved data. Once shown, every later edit in that tool is silently dropped until reload.

The page holds edits on any failed save, not only on a real conflict. Reproduced in Chromium against a local server with no other writer (counter fixture, one tap after each event):

1. Expired hosted session. Clerk's __session JWT lives about a minute and ClerkJS renews it on a timer that freezes while the app is in the background. The first save after reopening carries the expired cookie and gets 401. The resync read is refused the same way, and the change stream stops for good on that 401.
2. A dropped request. A save lost to the network (iOS "Load failed" on resume, or a save sent as the app was put away) throws, and is held as a conflict. If the first attempt committed, a plain retry would itself conflict, because the stored value is no longer the expected predecessor.
3. A server restart. The relay policy key is random per process, so after every deploy each open page's saves get 409 relay_policy_changed.

Only state_changed, version_changed and a real access change mean the frame must reload.

## Design

- api.js: when a request gets 401 and the page has a ClerkJS session, renew the token once (single flight, skipCache) and send the request again. A 401 is decided before the handler runs, so resending is safe for any method. This also keeps the resync read and the change stream alive after resume.
- detail.js: a network failure or 5xx is not a conflict. Retry the same write with capped backoff, keeping the write chain ordered; hold edits only for a refusal (4xx). Say the edit is not saved yet while retries continue, and clear that when it saves.
- store: a conditional write whose result is already in place succeeds, so a retry after a lost response is not a conflict.
- relay: derive the policy key from the server secret, as render tokens are, so a restart does not invalidate open pages.

## Acceptance Criteria

- A save made right after an expired hosted session renews the session and saves, with no banner.
- A save that fails on the network or with a server error is retried in order and saves once the server answers; later edits save too; no conflict banner.
- A retried save whose first attempt committed is accepted.
- Open pages keep saving across a server restart.
- A real conflict (saved data changed elsewhere, a new version, a changed access policy) still holds edits and shows the banner.
- Reproduction scenarios re-run in a real browser against the built server.

