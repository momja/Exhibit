---
id: Exh-adsx
status: open
deps: []
links: []
created: 2026-12-21T07:08:15Z
type: bug
priority: 3
assignee: Max Omdal
tags: [ui, state-sync]
---
# A tap's click can reach a reload button made after the touch ended

The artifact page's saved-data banner (web/gallery/detail.js, replaceStateReload and wireStateReload) replaces its Reload button whenever what it offers changes, and binds each press to the button it began on and to the time it was made (Exh-3qkq). One case is left: a tap that ends under one offer, when the offer changes after its touchend but before the browser creates its click. Firefox and WebKit then send the click to the new button, stamped after the new offer, and it discards the newly held document's refused edits. WebKit creates that click from the current time (WebPageCocoa.mm, the synthetic click path), so the touch's own time cannot be read from it; Chromium stamps it with the tap's time and is unaffected. Found in round 15 of the Exh-3qkq review by changing the offer in the touchend handler or a microtask after it; whether Exhibit's own scheduling ever lands a refusal in that window on a phone is not established. The window is the few milliseconds between touchend and the click, and the offer changes only when a save is refused or the frame answers which document it shows.

## Design

Keep a tap's originating offer through its click: on an unprevented touchend, record the button and offer the touch ended under; a click that follows on another button (or under another offer) before any new press is ignored, and the record is dropped at the next press or click so it never holds back a later one. Check that Firefox and WebKit's compatibility mouse events (mousedown before the synthetic click) do not reset it, and that a VoiceOver or TalkBack activation still acts. Reuse the Exh-3qkq probes (offer changed in touchend, in a microtask, in a task after it) in all three engines.

## Acceptance Criteria

- A tap that ended before the reload offer changed never acts on the new offer, in Chromium, Firefox and WebKit.
- A tap, click or assistive activation made after the offer changed still acts on it, and nothing recorded for an earlier tap holds back a later press.

