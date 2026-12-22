---
id: Exh-3qkq
status: closed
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

- api.js: when a request gets 401 on a hosted page, renew the token once (single flight, skipCache, starting Clerk through clerk-client.js if it has not started, and retrying a start that failed) and send the request again, only if the renewed token names the page's user. Every request through api.js names the Clerk user the server rendered the page for (clerk-session-user meta, not the cookie, which another tab may change before the script runs or while the phone sleeps) in X-Exhibit-Session-User, and the Clerk middleware refuses it if the session belongs to anyone else; a page rendered for nobody resends only as the cookie's user. A 401 is decided before the handler runs, so resending is safe for any method. A renewal that could not finish, or finished more than 30 s after the request was first sent (by the wall or the monotonic clock, whichever says more), fails like a dropped connection; a session that ended keeps its 401, and so does Clerk that stalled (four start timeouts in a row on one shared load, which cannot be started twice; a late finish ends the stall). Each request stops waiting on its own abort signal. None is sent, first or resent, once the cookie names someone other than the page's user, and a request whose cookie has gone renews it as that user. This also keeps the resync read and the change stream alive after resume.
- detail.js: a network failure, 5xx, 408, 429 or an attempt unanswered in 15 s is not a conflict. Retry the same named write, as the same user, with capped backoff, keeping the write chain ordered; hold edits only for any other refusal (4xx), or once a day has passed since the first attempt, by the wall or the monotonic clock, whichever says more (time asleep counts, and a clock set back does not shorten it). Only a write with `expected` is retried. Say "Still saving your edits…" in a status line of its own while any write has waited 3 s since it was made, and clear it once none has. The shim names its document on every write, since the frame's own load event follows the writes a document makes while starting; a write without a valid name comes from the older shim of a rolled-back server: it is not sent, and the frame is held with a page reload offered. A write is never dropped for coming from an earlier document; a refusal drops the rest of its own document's writes and holds the frame while that document is on screen. Which document is on screen comes from the host: as each document starts (the shim says so before the artifact's code runs, since a slow image can delay the load event), after each load, and once at startup, it asks the frame for its name, and only that answer or a host replacement changes it, so a document cannot lift its own hold by naming another. The frame's reply to a resync names its document too, and the host neither reads for nor posts state into a refused document, even before the check has said it is the one on screen. A refusal for any document other than the one last confirmed on screen (the frame may have navigated itself to it) asks the frame again, and a refresh of the frame waits for that answer before replacing it; a frame that has not answered within 15 s of the first such refusal is held, and the banner offers a page reload, which waits for the saves under way and is dropped if one of them is refused. The banner's own reload discards only the edits it offered to discard: it does nothing while a refusal, or a new document or load of the frame while edits are held, awaits the frame's answer, and a press that began before what it offers changed is not honored. A new offer comes with a new button, a deep copy (focus follows, its name and state already set), so the browser keeps a mouse press begun on the old button, or on its icon or label, with the old one. A touch's click goes to whatever is under the finger, but the touch stays with the button it began on, which cancels the click if it has been replaced or if that touch, or another finger still on it, began before its offer. A press made before the offer does nothing even when a busy page receives it after, since every event carries the time it was made, and a mouse's click is dated from its press rather than its release. Each finger on the button is told apart by its identifier, whichever part of the button it touched, and mouse or pen presses keep the time of their earliest unfinished press, so another input, or a click turned away, cannot make one new. The page handles the button's keys itself (Enter acts on keydown, Space on its release under the offer it was pressed under, a held key's repeats do nothing), and a click waits while a Space press under another offer is held. A Space press ends when focus cannot follow to the new button, as into a hidden banner. Edits made in the offered document after the press are discarded with it, as the banner warns. A 401 hold's reload button reloads the page, since the frame's own reload is refused the same way.
- store: each browser edit carries a random name kept across resends. Committed names are honored for a week in artifact_state_writes (an older one counts for nothing even before it is pruned), under the person who saved (not the rows' owner, whom a shared board's editors have in common), and a conditional edit whose name is there succeeds without changing anything, so a retry after a lost response is neither a conflict nor applied twice over a change made since. Two independent edits that save the same value still conflict.
- relay: derive the policy key from the server secret, as render tokens are, so a restart does not invalidate open pages.

## Acceptance Criteria

- A save made right after an expired hosted session renews the session and saves, with no banner.
- A save that fails on the network or with a server error is retried in order and saves once the server answers; later edits save too; no conflict banner.
- A retried save whose first attempt committed is accepted; a second, independent edit with the same value and predecessor is still a conflict.
- No request through api.js is sent as a different user than the one the page was rendered for, including a retried save, a resync read and the change stream.
- A real conflict holds edits whether it arrives before or after the frame's own load event.
- The banner's reload never discards the edits of a document other than the one it offered when the press began, nor edits still being saved. The one exception, a tap whose click the browser creates after the offer changed once the touch had ended, is tracked in Exh-adsx.
- Open pages keep saving across a server restart.
- A real conflict (saved data changed elsewhere, a new version, a changed access policy) still holds edits and shows the banner.
- Reproduction scenarios re-run in a real browser against the built server.

