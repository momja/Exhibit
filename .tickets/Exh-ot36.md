---
id: Exh-ot36
status: closed
deps: []
links: []
created: 2026-12-20T06:43:30Z
type: task
priority: 2
assignee: Max Omdal
tags: [ui]
---
# Remove the manual server check from the Home Screen editor

Remove the always-visible Check server version action from the Home Screen widget editor. Offer Retry when loading fails so the editor can recover without reopening the page.

## Acceptance Criteria

The normal panel has no manual server check. Retry appears only on load failure and disappears after recovery. Automatic refresh, draft preservation and conflict checks still work. Verify on a phone-sized viewport.


## Notes

**2026-12-20T06:58:05Z**

Removed the standing server check. Loading the saved widget or starting layouts can now show a keyboard-accessible Retry beside the error. Preview validation stays separate. Verified the phone and desktop layouts, recovery without another generation request, and a competing save with the local draft intact. Ten Chromium editor tests passed.
