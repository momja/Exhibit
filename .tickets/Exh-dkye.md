---
id: Exh-dkye
status: closed
deps: []
links: []
created: 2026-12-13T20:41:01Z
type: bug
priority: 2
assignee: Max Omdal
tags: [ui, docs, mobile]
---
# Correct artifact-bar claims about iOS Safari's miniaturised toolbar

docs/artifact-bar.md states that iOS 26 Safari reserves a band at the bottom of the window for any page that does not opt in with `viewport-fit=cover`, and open question 3 assumes Safari's toolbar "likely never minimises" because the detail page itself does not scroll. On a real iPhone both are unsupported by what the miniaturised toolbar does.

Evidence: on iOS 26 Safari, collider.com (which serves exactly `<meta name="viewport" content="width=device-width, initial-scale=1">`, no `viewport-fit=cover`) has its text drawn under the collapsed floating pill and re-broken around it. No site support is involved and none can be withheld: the pill floats over the sheet and neither `viewport-fit=cover` nor `env(safe-area-inset-*)` reserves space for it.

Exhibit is in the same position. `internal/api/templates/detail.tmpl:6` declares the same viewport meta as collider.com (the gallery adds `viewport-fit=cover` when Spaces are on). So in a Safari tab the miniaturised pill can cover the bottom of the detail page: our bar first, and in overlay mode the artifact's last rows too. Our reserve maths cannot see it: `measureReserve()` in `web/gallery/pip.js` is `innerHeight - pill.top + gap`, re-run on `window resize`, on a `ResizeObserver` of the bar and for 400ms after a state change; nothing reads `visualViewport`. When the pill appears without changing `innerHeight`, `--pip-reserve` stays as measured and the frame does not move — our bar simply ends up underneath Safari's chrome.

In scope: correct the two claims in docs/artifact-bar.md (§1 "Background: how Safari does it", §1.3 "This is iOS 26 Safari's own default for a page that does not opt in", open question 3) so they distinguish the expanded bar from the miniaturised pill, cite the observed behaviour, and record what is still unmeasured on a device. Do not add speculative code: there is no reliable signal for the pill, and the artifact guidance ("nothing is covered and you need do nothing") remains true as written, because it is a promise about Exhibit's bar only — say so where the doc discusses Safari. `docs/security.md` already concedes the same gap ("Mobile toolbar collapse and real-device ... remain unmeasured. The non-scrolling outer page may keep mobile browser chrome expanded.").

## Acceptance Criteria

docs/artifact-bar.md no longer claims a reserved band is Safari's default for non-opted-in pages in the miniaturised state, and no longer assumes the toolbar will not minimise.
The corrected text names the miniaturised pill as an overlay that no site opt-in controls and that Exhibit cannot measure or reserve for, and keeps the band-mode promise scoped to Exhibit's own bar.
Open question 3 records this as decided-with-limits rather than "likely never minimises", and states what device QA would still have to measure (tab vs home screen, whether the pill appears without an `innerHeight` change).
No change to web/gallery/pip.js unless a signal is shown to exist; if none is, the doc says so.
`git diff --check` clean; any Go/doc-embedding test that reads the doc passes; PR opened, not merged.
