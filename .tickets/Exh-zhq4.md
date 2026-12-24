---
id: Exh-zhq4
status: in_progress
deps: []
links: []
created: 2026-12-10T02:09:16Z
type: bug
priority: 2
assignee: Max Omdal
tags: [ui, artifact-bar, phone]
---
# Artifact bar flickers between full and compact at the end of a scrolled artifact

On a phone-width artifact whose page is scrolled to the very bottom, the bottom artifact bar (pip) flickers between its full and compact states many times a second instead of settling. Seen on a groceries-list artifact with a fixed bottom composer and 30vh of bottom padding; the artifact frame and its fixed composer jump up and down with each switch.

Reproduction source: a 750x1334 screen recording (/home/maxomdal/.t3/userdata/attachments/66987f39-039e-45e7-a77d-e49151216e46-5e8e6b00-e570-4645-8e2a-17e1f3392699-mp4) and the artifact HTML (/home/maxomdal/.t3/userdata/attachments/66987f39-039e-45e7-a77d-e49151216e46-8945479a-1fff-444e-8e2f-b790168505e7-txt.txt).

Suspected cause: the frame reports 'end' whenever it is at the bottom; the band resize that follows shrinks/grows the frame, which clamps the frame's scroll position and reports a direction again, so 'end' and 'down' keep alternating.

## Acceptance Criteria

The bottom of a long artifact scrolls without the bar flickering; the bar compacts while scrolling down and stays put at the end; a browser test covers the loop.


## Notes

**2026-12-10T02:34:19Z**

Root cause: the bar's band is the frame's viewport, so every compact/full change resizes the artifact frame and the browser moves the page to match (clamp, plus WebKit re-anchoring). The frame's scroll reporter sent that movement back to the host as a scroll direction, which toggled the bar that caused it. Reproduced in the dev instance with the reported artifact (390x844): 51 bar state changes / 55 direction messages in 2s while dragging at the end of the page; with the fix, 0. Fix: barScript ignores a movement of <=120px within 50ms of the frame's own resize, without consuming the last reported direction.

**2026-12-10T02:38:47Z**

PR: https://github.com/momja/Jigsmith/pull/341 — node regression test (TestBarScriptIgnoresReclampAfterFrameResize) fails on the old reporter and passes on the new; render goldens for the artifact and version documents re-measured; pip.test.mjs (23) and TestFloatingAppHeaderBrowser pass.

**2026-12-10T04:51:29Z**

Follow-up found by the reporter after the first fix: at the bottom, pushing down still compacted the bar and it expanded again a moment later. Cause: the compact bar hands 40px of band back, which moves the scroller's end, so the continued push scrolls through that room and reports 'down'; reaching the end again reports 'end'. Fix: the frame refuses to report 'down' from a scroller it has taken to its end, until a real scroll up. Measured with the same artifact at 390x844, pushing for 2.5s at the bottom: before, 2 state changes ('down' then 'end'); after, 0.

**2026-12-10T05:28:02Z**

Third form, reported on the phone: at the bottom, the touch itself compacted the bar ('use' on pointerdown), and the next scroll event at the end expanded it again — a shrink then grow with no scrolling at all. Fix: the frame does not post 'use' while the page's own scroller is at its end. Measured at 390x844, settled at the bottom, press then a scroll event at the end: before, full -> compact (10ms) -> full (406ms); after, no change, no messages. Away from the end a press still compacts (checked live: full -> compact on tap mid-page).

**2026-12-10T06:00:43Z**

Independent review (Claude Opus 5.5): the three guards are the simplest shape for the three mechanisms, but the remembered end flag went stale. Three confirmed holes, all now fixed by reading the end from live geometry (pinnedAtEnd) plus the last scroller that moved: (A) content appended below the end left the bar refusing to compact; (B) a page that stopped scrolling (under 40px of overflow) could never clear the flag, so presses were refused until reload; (C) a press inside a panel at its own end still bounced. New test TestBarScriptFreesTheEndWhenTheGeometryChanges covers A/B/C and fails on the previous code. Re-verified live at 390x844: drag to the bottom 0 changes, press at the end 0, push at the bottom 0, press mid-page still compacts.
