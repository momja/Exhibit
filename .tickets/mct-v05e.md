---
id: mct-v05e
status: closed
deps: []
links: []
created: 2026-12-01T07:16:08Z
type: bug
priority: 2
assignee: Max Omdal
---
# Use the iOS share sheet for artifact HTML exports

In the iOS Home Screen app, More actions → Download HTML opens a system file screen with no return control. The user must force-quit Exhibit. This matches https://bugs.webkit.org/show_bug.cgi?id=236943.

## Acceptance Criteria

In the iOS Home Screen app, prepare the existing HTML export and open the native file share sheet from a user tap. Preserve the server-provided filename. Cancelling returns control. If sharing is unavailable or fails, explain how to download in Safari without triggering the in-app attachment. Browser tabs retain Download HTML. Only artifact owners see the export action.


## Notes

**2026-12-01T07:22:20Z**

Chromium browser tests exercise the iOS Home Screen branch with the Web Share API stubbed. They verify the exported filename and HTML, fresh user activation, cancellation and focus restoration, Safari fallback, and regular browser downloads. Native iOS Save to Files still needs on-device verification.
