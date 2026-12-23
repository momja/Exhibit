# The artifact bar: bottom-pinned controls that shrink — implementation

Replaces the draggable picture-in-picture pill on the artifact detail page
(Exh-ghuv) with one bar pinned to the bottom centre of the window, in the
manner of iOS Safari's address bar. Epic [Exh-i8q4](../.tickets/Exh-i8q4.md); prototyped on `prototype/pip-bottom-bar`.

## 1. Decisions

1. **One placement, every width.** The bar sits at the bottom centre. There is
   no grip, no dragging, no corners, no stash tab and no "Hide controls" item.
   Dragging existed to get the pill off the artifact. §3 solves that for every
   artifact without asking the user to do anything, and keeping drag on large
   screens would mean two placement systems and two test suites for a feature
   nobody could discover without the grip.
2. **Two resting states, full and compact.** Compact is a short strip showing only the
   title. The bar compacts when the artifact scrolls down **or is used** (a
   press or a key inside it), so a tool that never scrolls is not left with
   the bar over it. It expands on scroll up, at either end of the scroller,
   when tapped, on keyboard focus, and, with a mouse, on hover.
3. **A reserved band by default.** The artifact's frame ends above the bar and
   follows it as it changes size, so Jigsmith's bar never covers the artifact.
   The model is iOS 26 Safari's *expanded* bar, which ends a page that does
   not opt in at the safe-area boundary. The promise is about Jigsmith's bar
   only, never Safari's chrome: in a Safari tab the *miniaturised* toolbar
   floats over any page, opted in or not, and can cover the bottom of the
   detail page (Background below, open question 3).
4. **Overlay is an explicit opt-in.** An artifact that declares
   `<meta name="jigsmith-bar" content="overlay">` gets a full-height frame with
   the bar floating over it, and is told the bar's current height as the CSS
   variable `--jigsmith-bar`. This mirrors Safari's `viewport-fit=cover` plus
   `env(safe-area-inset-bottom)`; neither can be reused, because
   `viewport-fit=cover` is common for notch reasons and `env()` is always 0
   inside our frame.
5. **Only edge-to-edge tools opt in.** A full-screen map, photo, canvas or game
   board. Never a tool with its own bottom bar, tabs or input: floating buys it
   nothing (its own bar sits behind ours either way) and any mistake in
   applying the variable covers its controls.
6. **Agents learn the opt-in from the shared guidance**
   (`internal/agentguidance/artifact_format.tmpl`), the one source for the Pi
   system prompt and the MCP instructions. Every other artifact gets the band,
   so an agent that ignores the paragraph breaks nothing.

The names `jigsmith-bar`, `overlay` and `--jigsmith-bar` become a contract that
stored artifacts depend on. They do not change after shipping.

### Background: how Safari does it

Researched rather than assumed. Sources at the end.

- iOS 15–18: with the floating bar expanded the viewport runs to the bottom of
  the screen and `env(safe-area-inset-bottom)` covers the bar (112px on an
  iPhone 11 Pro, Odland); collapsed, the viewport stops above it and the inset
  is 0. A fixed element clears the bar only if it uses the inset.
- iOS 26, expanded bar: without `viewport-fit=cover` the page stops at the
  safe-area boundary, i.e. a reserved band; with it, content runs under the
  glass. Fixed content is not drawn below the controls. A home-screen web app
  has no Safari toolbar at all, only the home indicator's inset.
- iOS 26, miniaturised bar: the collapsed pill is an overlay on the page, not
  a band. No site opt-in controls it, and none can be withheld:
  `viewport-fit=cover` makes no difference, and
  `env(safe-area-inset-bottom)` does not reserve space for the pill.
  Observed on an iPhone in iOS 26 Safari
  ([Exh-dkye](../.tickets/Exh-dkye.md)): collider.com, whose only viewport
  meta is `width=device-width, initial-scale=1`, has its text drawn under
  the collapsed pill and re-broken around it. The detail page declares the
  same viewport meta (`internal/api/templates/detail.tmpl`), so it is in the
  same position.
- While the bar is minimised Safari claims taps in the bottom ~44px (Frain;
  ~72px measured on an iPhone 11) to re-show it. Our compact strip has the
  same property in overlay mode, which is one reason overlay is opt-in.

**What this means for Jigsmith.** Band mode promises that *Jigsmith's* bar never
covers the artifact; it never promised anything about Safari's chrome. In a
Safari tab the miniaturised pill can sit over our bar, and in overlay mode
over the artifact's last rows too. Jigsmith cannot measure the pill or reserve
for it. `measureReserve()` (`web/gallery/pip.js`) is
`innerHeight - bar.top + gap`, re-run by a `ResizeObserver` on the bar, on
`window` `resize`, and for 400ms after a state change; nothing reads
`visualViewport`. If the pill appears without changing `innerHeight`, the
band stays as measured and our bar ends up under Safari's. No signal for the
pill has been shown. The only candidate would be `visualViewport` height or
offset moving while `innerHeight` does not, and until a device shows that,
`measureReserve()` as written would return the same number, so no code
reserves for the pill (open question 3).

The agent guidance paragraph (`internal/agentguidance/artifact_format.tmpl`:
"nothing is covered and you need do nothing") stays correct as written,
because it too is a promise about Jigsmith's bar. It must not ask artifacts to
pad for Safari: an artifact cannot see the pill, which is outside its frame,
and `env()` is always 0 inside the frame by design.

## 2. Bar geometry

| | Full | Compact |
|---|---|---|
| Height | 54px phone, 46px desktop | 30px |
| Gap to window bottom | 12px | 4px |
| Width | phone: window less 12px each side; desktop: content width, centred | phone: 22vw from each side; desktop: title width |
| Band reserved / `--jigsmith-bar` | bar height + 2 × 12px (78px phone) | 38px |

All of it sits above `env(safe-area-inset-bottom)` on the host page. During
a phone scroll the bar follows the gesture directly. Other transitions
are 0.32s on `cubic-bezier(.32,.72,0,1)`, near zero under
`prefers-reduced-motion: reduce`, and the frame's `bottom` animates with the
same curve so the band and the bar move together.

## 3. Behaviour

### State machine

```
            scroll 'down' | 'use'
   FULL  ─────────────────────────▶  COMPACT
         ◀─────────────────────────
   scroll 'up' | 'top' | 'end', tap, focusin, mouse enter, popup open
```

At phone widths (up to 767px) with motion enabled, each pixel scrolled
moves the boundary of the reserved band one pixel between these endpoints.
The bar narrows, the controls fade and the title stays visible. A stationary
finger holds the intermediate size. After release and 100ms without further
scrolling, a partial bar settles to the nearer state, favoring full controls
near either edge. A new tap inside the frame still compacts on release,
even while the previous scroll is settling. Replacing the preview clears
a partial drag before the old frame goes away. Desktop and reduced motion
use the direction changes above.

- Compaction is refused while a popup (info card, ⋮ menu) is open or focus is
  inside the bar.
- Compaction is also refused at the end of the scroller, from a scroll down and
  from a press inside the artifact alike. There is nothing below to reveal or
  to uncover, and the room a compact bar hands back *moves* the end, so the next
  push would scroll through it and compact the bar again — the bar would shrink
  and expand around the finger every time it reached the bottom (Exh-zhq4).
  Reaching the end by scrolling expands the bar, and only a real scroll up
  leaves it.
- A tap on the compact strip only expands it. It does not also open the info
  card under the finger. The bar expands on the `pointerdown` itself, because
  a tap does not always end in a click (synthetic touch in Chromium does not),
  and the click that press produces within 800ms is swallowed in the capture
  phase (`preventDefault`, `stopPropagation`).
- Mouse hover expands and remembers that hover did it; leaving re-compacts
  after 500ms unless the user pressed something in the bar meanwhile.
- Compacted controls stay in the tab order (they collapse to `max-width: 0`,
  not `display: none`), and focusing one expands the bar, so keyboard users
  never meet a control they cannot see.
- Popups open upward from fixed anchors: the info card from the bar's bottom
  left (`'bl'`, aligned to the bar), the ⋮ menu from its own trigger (`'br'`).
  Escape, arrow keys and Tab keep their current menu behaviour; outside press,
  window blur and resize close them.

### Band and overlay

- On load the bar is in band mode. When the frame announces `overlay`, the
  host drops the band and starts sending heights. A later announcement (the
  frame reloads after a network approval, for instance) re-decides.
- In band mode the host sends `0`, so an artifact that opted in somewhere else
  still lays out correctly.
- Outside the detail page — exports, `/a/:id` opened top-level, `/s/:id` —
  nobody sets the variable and `var(--jigsmith-bar, 0px)` falls back to 0. The
  guidance's wording must keep that fallback.

## 4. The frame–host protocol

One message family in each direction, added to the render preamble. It carries
no authority: the worst a forged message can do is resize Jigsmith's own bar or
the band, which is the artifact affecting only its own presentation.

**Frame → host**, posted to `API_ORIGIN` like every other preamble message:

| Message | When |
|---|---|
| `{__avBar: 'scroll', dir}` | Desktop and reduced motion send a changed direction (`down`, `up`, `top`, `end`) after 3px or within 4px of an edge. Scroll capture includes inner panels. |
| `{__avBar: 'scroll', dir, delta, top, remaining}` | When the host requests tracking, the frame reports each signed change in scroll position and bounded distances to each end. The host uses the same distance clamp as the gallery. |
| `{__avBar: 'settle'}` | The touch has ended and scroll events have stopped. |
| `{__avBar: 'use'}` | A press or key, limited to once per 300ms and withheld at the end. During phone tracking a touch reports use on pointer release, so starting a drag leaves the bar alone. |
| `{__avBar: 'mode', mode: 'overlay'\|'band'}` | Once the DOM is parsed: the first `meta[name="jigsmith-bar"]`, `overlay` only on an exact match. |

The host accepts these only when `e.source === frame.contentWindow` for
`.panels > iframe`, the same identity check the other bridges use.

**Host → frame**: `{__avBarHeight: n}` posted with target `'*'` (the frame's
origin is opaque, as for the shim's resync). The preamble accepts it only when
`e.origin === API_ORIGIN && e.source === window.parent`, and only a value of
type number, finite, in `[0, 400]` (a numeric string is refused), then sets
`--jigsmith-bar` on `document.documentElement` as an inline style.

The host includes `trackScroll: true` in its height messages only for a
phone with motion enabled. This keeps unused frame scripts and older
hosts on direction reports.

The host's first message after its controls connect carries `ask: true`, and
the frame answers it with its `mode` (once its document is parsed). The
frame's own announcement can go out before the host's module has connected:
WebKit at 1280×800 showed exactly that race, leaving an opted-in map in band
mode. Asking once on connect covers that order, and the frame's announcement
covers the other.

**Where the script is injected**: framed, host-present, non-widget renders —
the same condition as the capability bridges. Widgets, anonymous `/s/` shares
and top-level renders get none of it. Version views also receive it; their host
does not listen, so it is inert there. Gating it to the
detail frame would need a new render flag and is not worth one.

The prototype's message names (`__avScroll`, `__avBar: true`) are consolidated
into `__avBar` as above.

A scroller not seen before is treated as having started at the top, so a
single jump (`scrollTo`, an anchor link) still reports a direction.

**The band's own motion is not the person's.** The band is the frame's
viewport, so every state change resizes the page under the reader, and the
browser compensates: it re-clamps a position that no longer fits, and WebKit
also re-anchors it as the band animates. Each compensation is a scroll event,
and read as a direction it drove the bar that caused it. On a long artifact
this closed a loop at the end of the scroller — the bar flipped between full
and compact several times a second, dragging the frame and the artifact with
it (Exh-zhq4). Two rules break it:

- A `resize` inside the frame is that motion's own signal: a movement no larger
  than the band can make, within 50ms of one, updates the tracked position and
  reports nothing. An active phone drag or its momentum continues reporting
  through the resizes it causes, except at a pinned end. At that end, an
  upward step accompanied by a finger moving down is a real reversal.
  Larger jumps are always reported.
- A scroller the person has taken to its end, and that is still within a band
  of it, does not report a downward movement at all: there is nothing below the
  end to make room for, and the room the band hands back is not the person
  travelling. A real scroll up leaves the end, so the next downward scroll
  compacts the bar as usual. The same state withholds `use` (§3), for the page
  and for the panel the person scrolled last. Both are read from the scroller's
  live geometry rather than remembered, so content arriving below the end — a
  list that grows — and a page that stops scrolling free the bar again rather
  than leaving it stuck.

Neither rule consumes the last reported direction (`lastDir`), so a real scroll
that follows the same way is still reported once the band settles.

## 5. Changes by file

**Render (`internal/render/render.go`)**
- Replace `scrollReporterScript` with `barScript`, implementing §4. Splice it
  into `bridges` under `!noHost && !widget`.
- Tests (`render_test.go`): present for a framed artifact render; absent for
  widgets, `/s/:id` and top-level renders; the height receiver rejects
  non-numbers, negatives and >400; the mode reader requires the exact
  `overlay` value.

**Page script (`web/gallery/pip.js`)**: rewritten. It is a module and keeps
the `connectFloatingHeader(root)` entry point that
`floating-header-controller.js` calls.
- Keep: popups and their keyboard handling; `setCompact`; band/overlay
  switching; the message listener; hover; the disposer removing every
  listener, the timer, `.pip-compact`, `.pip-inset` and `--pip-reserve`.
- Delete: drag, throw projection, corner snapping, stash and tab, the
  `aria-live` placement announcer, and the persisted placement under
  `exhibit.pipControls`. Remove that key once on connect so stale placements
  do not linger in users' storage.
- Drop the prototype's `?bar=overlay|band` override.

**Placement (`web/gallery/pip-placement.js`)**: keep `popupPlacement` and
`POPUP_GAP_PX`/`INFO_MIN_WIDTH_PX`; delete `cornerPosition`, `stashEdgeAt`,
`pointerVelocity`, `releaseCorner`, `arrowMove`, `cornerForTab`,
`STASH_ZONE_PX`, `PROJECTION_MS` and the velocity constants. Trim
`pip-placement.test.mjs` to match. If only bottom corners remain,
`popupPlacement` can drop its top branches.

**Markup (`internal/api/templates/components.tmpl`)**: remove `#pip-grip`,
`#pip-hide` and its separator, `#pip-tab` and `#pip-announce`. Update the
partial's comments, and the "draggable" comment on `floatingHeaderView` in
`internal/api/appheader.go`.

**Styles**
- `web/gallery/components.css`: bottom-centre placement, compact state and the
  phone variant as prototyped. Delete the drag, stash and tab rules
  (`pip-dragging`, `pip-tab` and friends: about 24 lines).
- `web/gallery/detail.css`: `body.pip-inset .panels{bottom:…}` with its
  transition. The notices rule keyed on `data-pip-corner^=t` goes; notices
  always sit at the top now, and `data-pip-corner` itself can be removed.
- Overlay mode wants a more frosted bar (the full bar is 88% opaque and reads
  as solid over content). Check on a device first: headless WebKit does not
  draw `backdrop-filter` over the cross-origin frame.

**Agent guidance (`internal/agentguidance/artifact_format.tmpl`)**: add, after
the colour-scheme paragraph:

> Jigsmith shows its controls in a bar along the bottom of the window. By
> default the artifact's page ends above that bar, so nothing is covered and
> you need do nothing. Only a tool whose content is meant to run edge to edge
> with nothing to tap along the bottom — a full-screen map, photo or canvas —
> should opt in, with `<meta name="jigsmith-bar" content="overlay">`; never opt
> in when the tool has its own bottom bar, tabs or input. If you opt in, pad
> the end of scrolling content and keep any floating control clear of the bar
> with `var(--jigsmith-bar, 0px)`, which Jigsmith keeps set to the bar's current
> height.

Pin `jigsmith-bar`, `overlay` and `--jigsmith-bar` in `agentguidance_test.go`,
and assert the same strings in the render test, so prompt and implementation
cannot drift apart.

**Docs**
- `architecture.md` §3.5 "Detail page": replace the floating, draggable pill
  paragraph with a summary of this design and a link here. §3.2 "Render
  preamble": add the bar script to the list.
- `security.md` §4 preamble taxonomy: the bar messages, why they carry no
  authority, and that the band is host-owned space the artifact cannot draw
  into.
- `technical_stack.md` §4: add the bar script to the preamble list.
- `ui-components.md`: the floating-header entry loses dragging and stashing.
- `widgets.md` is unaffected: widgets get no bar script.

## 6. Accessibility

Shrinking is presentation only: every control stays in the accessibility tree
and the tab order, and any interaction with the bar brings it back. The
following must hold before this ships. Items marked *measured* were checked
against the prototype in WebKit; the rest are design requirements.

1. **Activation is never swallowed for assistive technology.** *Measured:* a
   click delivered to the compact title without focus (as some screen-reader
   and voice-control activations are) only expands the bar and the info card
   stays shut, so the user activates twice without being told why. Intercept a
   click only when a `pointerdown` on the bar (touch, mouse or pen) preceded
   it; every other click expands the bar *and* activates the control.
   Keyboard activation already works: focusing the title expands the bar and
   Enter opens the card (*measured*).
2. **Focus not obscured (WCAG 2.4.11).** The band satisfies this outright:
   the bar is never over the artifact. In overlay mode the preamble also sets
   `scroll-padding-bottom: var(--jigsmith-bar, 0px)` on the root element, so a
   control focused by keyboard is scrolled clear of the bar, and a key press
   inside the artifact compacts the bar anyway. Inner scrollers are the
   artifact's job; the guidance already tells it to pad them.
3. **Contrast (1.4.3).** In band mode the bar sits on the page ground and the
   palette contrast test covers it. In overlay mode the compact strip is 72%
   opaque over arbitrary artifact pixels, and text visibly shows through the
   title in the prototype. Overlay mode uses a background opaque enough that
   the title meets 4.5:1 over any content (in practice solid, or ≥95% with
   blur), rather than relying on `backdrop-filter`.
4. **Text size and zoom (1.4.4, 1.4.10).** Heights are fixed px today (54, 46,
   30), and the band's sizes are a constant (38px) and a measurement taken
   once on connect. Size the bar from `rem` with a `min-height`, and take the
   band and `--jigsmith-bar` from a `ResizeObserver` on the bar, so larger text
   grows the bar and the band follows it. At 400% zoom on a 1280×1024 window
   the viewport is 320×256 and the full band would take 30% of it: below a
   short-viewport threshold (around 450px tall) start compact. Device
   verification at maximum Dynamic Type belongs to the QA pass in
   [Exh-bs9j](/home/maxomdal/Jigsmith/.tickets/Exh-bs9j.md).
5. **Motion (`prefers-reduced-motion`).** Transitions are already near zero.
   The frame resize then becomes a jump on every state change; under reduced
   motion keep the band at its full height and let only the bar shrink, so the
   artifact never resizes (see open question 1).
6. **Semantics.** *Resolved: the bar is now `role="group"` with
   `aria-label="Artifact controls"`; no roving focus.* The bar was `role="toolbar"`, which promises arrow-key
   movement between its controls with a single Tab stop. Neither the shipped
   pill nor the prototype implements that; this is a pre-existing gap. Either
   implement roving focus or drop the role for a labelled group inside the
   header landmark. Do not announce compact/full changes: they change no
   content or capability.
7. **Hover (1.4.13).** Content revealed by hover stays while the pointer is
   over it and goes 500ms after it leaves, which also forgives a slightly
   unsteady pointer. Hover is never the only way in: tap and focus expand too.
8. **Target size (2.5.8).** The compact strip is 30px tall, above the 24px AA
   minimum and below Apple's 44pt guideline. On iPhone in a browser tab it
   also sits near Safari's own bottom tap zone, which is a further reason to
   keep it in the band.
9. **Screen readers on iOS.** Whether moving the VoiceOver cursor onto a
   compact control moves DOM focus (and so expands the bar) is unverified.
   Test with VoiceOver on a device; if it does not, item 1 still guarantees
   the control works when activated.

## 7. Tests

- **Node (`render_test.go`, `barHarness`)** on the frame's half: direction and
  `use`, the mode announcement, the height receiver, and Exh-zhq4 — a small
  movement right after the frame's own `resize` is not reported, while a big
  one is and the quiet window expires; a downward movement at the end of a
  scroller is not reported, and a scroll up there resumes it; a press at the
  end does not compact the bar, and one away from it does; content arriving
  below the end, a page that stops scrolling and a panel at its own end all
  behave.
- **Node (`pip.test.mjs`)**, through `testdom.mjs`'s postMessage boundary:
  phone progress, reversal and settling, including fixed-height panels,
  scroll `down` and `use` compact the bar; `up`, `top` and `end` expand it;
  messages from any other source are ignored; no compaction with a popup open
  or focus inside; a tap on the strip expands without opening the info card;
  hover expand and leave re-compact; `mode: 'overlay'` removes the band and
  heights follow state; the disposer leaves no classes or listeners behind.
- **Chromium (`appheader_browser_test.go`)**: replace drag and stash coverage
  with the bar at the bottom centre at 1280×800 and 390×844, a real scroll in
  a real render frame compacting it, the band resizing the frame, and the
  overlay variable reaching the frame.
- **Accessibility** (§6): a focus-less click on the compact title expands the
  bar and opens the card; Tab into the compact bar expands it; a pointer tap
  on the strip only expands it; in overlay mode a keyboard-focused control at
  the bottom of the artifact scrolls clear of the bar; with a 200% root font
  size the band matches the bar's measured height in both states.
- **Template (`detail_controls_test.go`)**: owner and recipient control sets
  are unchanged apart from the removed grip and hide item.
- **WebKit**: the Playwright scripts used for the prototype (scroll,
  sketchpad, Field notes, map) become an e2e check if the `e2e` suite takes
  WebKit; otherwise they are run by hand for the PR, with screenshots under
  `/tmp/jigsmith-review/`.

## 8. Open questions

1. **Frame resizing in band mode.** Each state change resizes the frame and
   fires `resize` inside the artifact, as Safari does to pages. A canvas that
   clears on resize loses its drawing. Options if this bites: snap the band
   only after scrolling stops, or keep the band at the full height and let
   only the bar shrink (no resize, 40px less room).
2. **End-of-scroll stability.** *Resolved (Exh-zhq4).* Observed on a phone: it
   did not settle. Reaching the end expands the bar, which shortens the frame,
   and the platform re-anchors the page into the new viewport; the frame
   reported that as a direction, the bar followed it, and the two oscillated
   several times a second. A second form appeared once that was fixed: pushing
   on at the bottom compacted the bar through the room it had just handed back,
   then expanded it again at the end. The frame now ignores movement its own
   resize caused, and refuses to compact at the end of a scroller (§4), so the
   end settles and the artifact stays put.
3. **Stacking with Safari's own bar.** In a browser tab on iPhone our bar sits
   above Safari's: two bars at the bottom. In a home-screen web app there is
   only ours. *Decided, with limits: leave it.* This once rested on Safari's
   toolbar likely never minimising here, because the outer page does not
   scroll (only the frame does). That is unmeasured, and the premise behind
   it was wrong: when the toolbar does minimise, a plain page with no opt-in
   is covered by the pill (§1 Background), and nothing a page declares
   prevents it. While minimised, Safari also claims taps in the bottom ~44px
   to re-show its bar (Frain), which is where our compact strip sits. The
   stacking is still accepted: home-screen use is the expected phone path,
   Jigsmith's bar never covers the artifact in band mode, and the
   alternatives (resting compact, a thinner strip, or a top bar in
   `display-mode: browser`) each cost the single behaviour across contexts.
   Not reserving for the pill is a limit rather than a choice: Jigsmith has
   no measurement of it (§1, "What this means for Jigsmith"). A device pass on
   iOS 26 Safari still has to measure:
   - in a tab and as a home-screen web app, separately, whether the pill
     appears over the detail page at all, given that its outer document
     does not scroll, and what it then covers;
   - whether it appears without an `innerHeight` change, and whether
     `visualViewport.height` or `offsetTop` moves when it does, the only
     signal that would make reserving for it possible;
   - whether a tap on our compact strip reaches it or re-shows Safari's
     bar instead.

   Revisit if any of these shows the stacking matters.
4. **Agent compliance.** Run the built-in agent with real inference (the
   dev-instance skill) on prompts that should opt in (a full-screen map) and
   ones that should not (a calculator, a chat, a tabbed app). Pass: the tag
   appears only on the first kind, with the variable applied.
5. **The pill as an agent tool palette.** Exh-ghuv imagined the pill growing
   into one. A bottom bar can still do that, but a palette taller than the
   bar would need the band to grow with it. Out of scope here.

## 8a. As built

Where the implementation settled details this doc left open:

- **Band measurement.** The band (`--pip-reserve`, on `body`) is the distance
  from the bar's top edge to the window bottom plus the bar's current gap
  (`--pip-gap`, registered with `@property` so it animates), which includes
  the safe-area inset without reading `env()` in script. It is re-measured by
  a `ResizeObserver` on the bar (text size, posture glyphs) and on every
  animation frame for 400ms after a state change, because the bar also moves
  as its gap animates, which a `ResizeObserver` does not report. The frame's
  `bottom` follows that value rather than running a CSS transition of its own.
- **First paint.** `detail.tmpl` renders `<body class="pip-inset">`, so the band
  exists before `pip.js` connects; the CSS fallback is the full phone bar.
- **Reduced motion.** The band keeps its full measured height while the bar is
  compact (open question 1, answered for this case).
- **Short windows.** Below 450px tall the bar starts compact.
- **Overlay contrast.** The bar is drawn solid (`--color-panel`) whenever the
  band is off.
- **Verification.** WebKit (Playwright) at 390×844 and 1280×800 over a long
  page, a sketchpad, an app with its own bottom tab bar, and an opted-in map:
  20 checks, screenshots kept outside the checkout. Three bugs only WebKit
  showed were fixed: the band stopping early, the mode race above, and the
  stale-scroller case.

## 9. Rollout

No migration and no server state. Saved placements in `localStorage` are
ignored and cleared. Artifacts written before the guidance change carry no tag
and get the band. The feature needs no flag: band mode is strictly safer than
today's overlay pill, which already covers artifact content.

## Sources

- [Johannes Odland, CSSWG #4329: Safari 15 viewport and safe-area measurements](https://lists.w3.org/Archives/Public/public-css-archive/2021Jul/0027.html)
- [Pavel Larionov: Safari 26 Liquid Glass, toolbar tinting and viewport bugs](https://1ar.io/updates/safari-26-liquid-glass-web/)
- [Ben Frain: The iOS Safari menu bar is hostile to web apps](https://benfrain.com/?p=3536)
- [web.dev: the large, small and dynamic viewport units](https://web.dev/blog/viewport-units)
- [Apple forums: iOS 26 Safari will not render fixed content below the controls](https://developer.apple.com/forums/thread/800798)
- [Apple forums: sticky `bottom: 0` does not follow the toolbar](https://developer.apple.com/forums/thread/801028)
