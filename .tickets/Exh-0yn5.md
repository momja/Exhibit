---
id: Exh-0yn5
status: closed
deps: []
links: []
created: 2026-12-14T16:46:03Z
type: bug
priority: 1
assignee: Max Omdal
tags: [agent, ui]
---
# Keep agent replies and scrolling usable after an artifact refresh

After an artifact update refreshes the page, the full conversation says “Reconnected to your conversation.” In the Dec 14 recording, submitting hello clears Reply and shows Working, but the transcript stays on the earliest rows. Scrolling briefly exposes more activity and snaps back. Check whether the follow-up reaches the session and restore access to new and earlier messages.

## Acceptance Criteria

After a refresh with a long conversation, the latest exchange is visible, a follow-up appears once and reaches the session, and scrolling back through history works. Exercise the reconnected view in a browser.


## Notes

**2026-12-14T17:01:10Z**

Chromium reproduced both symptoms. The session accepted the prompt and rendered the answer below the visible area. The message list trapped wheel input while the surrounding transcript held the overflow. The transcript now handles both scrolling and following new replies. Verified with a real wheel event and an Enter submission after reconnecting. Desktop and phone-width captures show the latest exchange.
