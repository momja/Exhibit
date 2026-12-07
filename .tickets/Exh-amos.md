---
id: Exh-amos
status: closed
deps: []
links: []
created: 2026-12-06T19:32:26Z
type: bug
priority: 2
assignee: Max Omdal
tags: [ui, accessibility, mobile]
---
# Make copy fields reveal the whole value on touch

Long copy-field values are clipped. The shared field (public share link, MCP endpoint and command, issued token, widget embed) was a read-only single-line input. Chromium already scrolled it by touch, trackpad and keyboard, but an unfocused input on iOS Safari does not swipe-scroll, which is the reported mobile failure. Render the value as a one-row, non-wrapping textarea so the platform's native horizontal scrollport is used, and keep the copy action in its own column so text never scrolls under the icon.

## Acceptance Criteria

Every copyField instance is a single-line native horizontal scrollport: touch swipes, trackpad scrolling and keyboard navigation reveal the full value. The copy action keeps its own column and never covers the value. Copy, labels, manual-copy fallback, htmx replacement, responsive layout and page-width containment are unchanged. Chromium coverage verifies the scrollport, a real touch swipe, keyboard End, copy after scrolling and action-column geometry at desktop and phone widths. Chromium cannot reproduce the original iOS failure, so a physical iPhone swipe remains the final check.


## Notes

**2026-12-06T20:28:53Z**

The shared copyField now renders a one-row, non-wrapping textarea, so touch, trackpad and keyboard reveal the full value natively on every instance. The controller maps a vertical mouse wheel to the field's horizontal scroll only while it overflows and releases the page at either edge, and edge fades mark text that is still off-screen. Copy, labels, manual fallback, htmx reconnection, token cleanup and responsive containment are unchanged. Browser coverage drives real wheel events, real touch swipes, keyboard End, edge fades, edge release and copy at 1280/390/320.

**2026-12-06T21:42:47Z**

Claude Opus review confirmed Chromium already scrolled the old input at desktop and phone widths; the original report is the iOS Safari unfocused-input case. Scope narrowed to the minimal fix: the shared field is a one-row non-wrapping textarea, and the copy action keeps its own column so text never scrolls under the icon. Removed the custom wheel mapping, edge fades and the 260-line scroll test. Existing browser coverage now checks the textarea scrollport, a touch swipe, keyboard End, copy after scrolling, and action-column geometry. No new JavaScript.
