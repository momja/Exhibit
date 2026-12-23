---
id: Exh-16yb
status: open
deps: []
links: [Exh-bwya]
created: 2026-12-23T23:12:06Z
type: task
priority: 3
assignee: Max Omdal
tags: [ui, login, ios]
---
# Verify the hosted sign-in painting on a physical iPhone with iOS 26 Safari

PR #319 fixed the gap behind the Safari toolbar. The owner accepted the iPhone 18 Pro iOS 27.2 simulator result for Exh-bwya and requested separate physical verification. On an iPhone running iOS 26 Safari, use hosted sign-in with live Clerk in portrait. Check both themes on load and after swipes. Try a multi-step sign-in, focus a field with the onscreen keyboard open, then dismiss the keyboard.

## Acceptance Criteria

Record the iPhone model, Safari and iOS versions, and light and dark results. The painting reaches the bottom edge with no solid strip or abrupt seam. The header and card stay clear of the toolbar, the focused field remains usable, and the card returns to position after dismissing the keyboard. Attach screenshots with personal details excluded. Record any failure with reproduction steps.
