---
id: Exh-d59k
status: closed
deps: []
links: []
created: 2026-12-06T21:05:00Z
type: bug
priority: 1
assignee: Max Omdal
tags: [ui, layout]
---
# Keep copy field feedback from shifting the page layout

Copying from a copy field replaces its empty status line with text, which grows
the component and pushes everything below it down. Reserve the feedback line
inside the component so showing "Copied." or "Could not copy…" never moves the
layout.

## Acceptance Criteria

Showing or clearing the copy field status never changes the component's height
or the position of content below it, at desktop and phone widths. The feedback
stays one line and remains announced to assistive technology.

## Notes

**2026-12-06T21:10:54Z**

The copy field now reserves its feedback line. `.copy-field-status` keeps a one-line height while empty, so showing or clearing a failure never moves the content below the field; the message is clipped to that line rather than wrapping. Success shows no text at all: the check icon already confirms it, and the status stays a live region, so screen readers still hear "Copied." The failure copy is now "Could not copy. Select and copy." so it fits a phone-width field without clipping. Browser coverage asserts the component height and the position of the row below it at 1280/390/320 in both color schemes.
