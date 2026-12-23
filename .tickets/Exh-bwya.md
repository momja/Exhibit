---
id: Exh-bwya
status: closed
deps: []
links: [Exh-od5a, Exh-16yb]
created: 2026-11-20T16:09:54Z
type: bug
priority: 3
assignee: Max Omdal
tags: [ui, login, ios]
---
# Sign-in painting stops at the iOS Safari toolbar

On iOS Safari 26 (iPhone, dark mode) the hosted sign-in page's painting ends at the top of the floating bottom toolbar. The strip around the toolbar is filled with one flat colour (black in dark mode, because the hosted page's `contain:paint` on `<body>` stops the body background reaching the canvas). Reported during the Exh-od5a brand-refresh demo with screenshots.

Tried on feature/Exh-od5a/brand-refresh and reverted, none of which made the painting continue under the toolbar on a real device:
- dropping `contain:paint` and giving the root a `--painting-ground` colour sampled from the art's bottom edge (the strip took the colour, the painting still stopped at the bar);
- stretching the phone scene to `max(100%,100lvh)`;
- `viewport-fit=cover` on the sign-in pages with safe-area padding and a fit calculation above the bottom inset;
- fading the painting's last 56px into the ground colour.

Community reports on Safari 26 say it ends the viewport above its floating toolbar and fills the strip with a colour sampled from fixed elements near the edge, or the html/body background (https://1ar.io/updates/safari-26-liquid-glass-web/, https://jahir.dev/blog/safari-toolbar). Content that scrolls may show through the glass; that is untested here and would make the sign-in page scroll and need the Clerk card's fit-to-viewport logic (clerk-controller.js fitLoginToViewport) reworked.

## Acceptance Criteria

On a physical iPhone running iOS Safari 26, in light and dark mode, the sign-in page shows no hard edge or black band at the toolbar; the header and card stay clear of it; desktop layout and the card's fit-to-viewport behaviour are unchanged.


## Notes

**2026-11-27T16:44:32Z**

Candidate: allow the hosted phone document to scroll beyond its viewport-height body and extend the painted scene into that space, while retaining the body height used by Clerk fit. Safari 26 toolbar compositing remains unverified; physical iPhone testing in light and dark is required before acceptance.

**2026-11-27T17:08:59Z**

Round 2: gated the estimated 80px toolbar bleed to narrow iOS WebKit; clipped hosted content independently of the scene, retained 100dvh fitting, added a ground canvas color and disabled the spacer in forced colors. Updated architecture and descent documentation. Physical iPhone validation remains required; ticket stays in progress.

**2026-11-29T05:21:04Z**

Round 3: sampled day/dusk portrait bottom-row averages into painting-ground tokens, clarified the iOS-family gate and architecture, and expanded the device checklist with a fallback. Physical device verification remains pending.

**2026-12-17T06:18:56Z**

Replaced the scroll spacer with a clipped root and a scene sized to the large viewport plus 64px for the compact toolbar (58px measured). The canvas now matches the sky. Restore the form after a focus pan when the visual viewport can show it in full. On an iPhone 18 Pro simulator in iOS 27.2 Safari, the 402×714 portrait viewport had an 818px scene with no solid strip in either theme. Swiping and focusing the local 280px and 520px provider fixtures preserved the layout after settling. The descent finished at the same edge and landscape retained its original geometry. Physical iOS 26 Safari with live Clerk and the onscreen keyboard still needs acceptance.

**2026-12-23T23:12:22Z**

The owner accepted the iOS 27.2 simulator results for PR #319 on December 23, 2026. This closes the toolbar fix on that evidence. Exh-16yb remains open for verification on a physical iPhone with iOS 26 Safari, live Clerk and the onscreen keyboard.
