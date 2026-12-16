# Exhibit — Artifact widgets

This page covers the **gallery widget** (`av-fafu`), a read-only HTML
document rendered in a tool’s library card. A tool can also have a
[Home Screen widget](home-widgets.md). The two documents share the
tool’s saved state and have independent revisions. Editing or removing
one leaves the other in place.

![The library with widget tiles](screenshots/av-fafu/01-gallery-widgets.png)

```
┌─────────────────────────────┐
│      Last 30 days           │   ← the widget: RENDER_ORIGIN/w/:id in a
│      109.8 km               │     sandboxed iframe, pointer-events: none
│      ▁▂▁▂▃▃█                │
├─────────────────────────────┤
│ Run Log                   ● │   ← the card's one meta row: title, tag
└─────────────────────────────┘     dots, posture and sharing glyphs
       a click anywhere opens the artifact
```

## What a widget is

- **A view of the artifact's state.** The render surface inlines the artifact's
  server-persisted state into the widget exactly as it does for the artifact,
  so a plain synchronous `localStorage.getItem` at startup is correct. The
  widget reads the same keys the tool writes. Because state lives on the
  server, the tile shows the same numbers on every device — and, since state is
  keyed by viewer (av-q0ub), it shows *the viewer's* numbers: the tile and the
  tool it sits above are looking at one set of rows, selected by the same
  render-token principal.
- **Read-only.** `setItem` updates the widget's own in-memory cache and stops
  there — the write-through to the host frame is short-circuited. A tile cannot
  change the library it is displayed in.
- **Not interactive.** The frame is `pointer-events: none` and `tabindex="-1"`:
  clicks, drags and scrolls pass through to the card, whose handler opens the
  artifact. This is why "informative only" needs no event plumbing to enforce.
- **Under the artifact's security envelope, never its own.** Same opaque-origin
  sandbox, same per-artifact CSP built from the same allowlist. No download
  bridge, no clipboard bridge, no file-picker polyfill, no element picker. The
  subtraction reaches the response headers too: a widget render's
  `Permissions-Policy` denies the camera, the microphone and location whatever
  its artifact holds (av-mv3k, av-f446), because a tile draws unattended behind
  `pointer-events: none`, where there is no gesture a prompt could belong to.
- **Optional.** No widget means the card renders a **default tile** — a
  monogram on a tint derived from the artifact's id, plain server-rendered
  markup with no frame to load. The tint is one of six palette hues
  (`tile.Palette`, snapped from the id, Exh-z8i2), with a static SVG grain
  (`.grain`, `--grain-url` in `tokens.css`) over it that only default tiles
  carry; widget frames never get it. The standalone share tile has its own
  `img-src data:` CSP for the grain.

A **static widget** is just a widget with no `<script>`: the natural answer for
a stateless tool (a calculator, a converter) that has nothing to report but
still wants a face. There is no separate mechanism for it.

## Where it lives

| Surface | What it does |
|---|---|
| `GET RENDER_ORIGIN/w/:artifactID` | Serves the widget document (`internal/render`). 404 when the artifact has none. |
| `GET RENDER_ORIGIN/s/:shareID/widget` | Serves the widget through the artifact's anonymous link (av-ei5h): share row authorizes, owner's state inlined, share framing applies. An artifact with no widget serves its default tile instead (av-cp7j): a static monogram document, no script, CSP of inline style and `data:` images only. The share panel's embed snippet therefore appears whenever the link exists. |
| Gallery card | Frames the widget, or renders the default tile (`cardWidget` partial). |
| Artifact edit page | "Gallery widget" panel: source editor, live preview, Generate / Remove. The page's Save button saves both artifact and widget edits. |
| Agent chat | `set_widget` / `get_widget` tools; the preview pane shows the tile. |
| `GET/PUT/DELETE /api/artifacts/:id/widget` | The single write path, like every other mutation. |
| `POST /api/artifacts/:id/widget/generate` | Starts the one-shot agent session behind the Generate button. |

The edit page is three peer `.details-panel` sections — security, artifact
source, gallery widget — sharing one caret partial, with only the artifact
source open (that being what "Edit" means). **Both** source fields get the same
CodeMirror island: an artifact and its widget are both single-file HTML
documents, and there is no reason one should be a bare textarea. Each editor
mounts when its panel first opens rather than at page load, because CodeMirror
measures the DOM when constructed and a closed `<details>` is `display:none` —
mounting into one yields zero-width gutters and a misplaced cursor.

The **Save** button at the bottom saves the artifact first, then its nonempty
widget source. It reports success and leaves the editor only after both saves
succeed. A widget conflict or failure keeps the edits visible and reports that
the artifact saved but the widget did not. An empty default widget stays absent;
use **Remove** to delete an existing widget.

![Widget editor with one page Save button](screenshots/Exh-rwgv/01-widget-unified-save.png)

**Generate / Regenerate** is how you get a widget without writing one, and
without leaving for the chat surface. The button carries **no prompt**: it
POSTs to `/widget/generate`, which starts a one-shot agent session and returns
its id immediately. Everything that makes the result a *widget* lives
server-side — the fixed `generateWidgetPrompt` plus a `WidgetOnly` system
prompt that tells the model to read the artifact, save with `set_widget`, and
never touch `create_artifact`/`write_artifact`/`edit_artifact`/`edit_widget` (the ordinary edit-mode
instruction says the opposite, which is why the two are mutually exclusive
branches of `sessionSystemPrompt`). There is nothing here a caller can put into
the model's context.

The request does **not** wait for the agent. A turn runs for tens of seconds,
and holding it open would make every slow model indistinguishable from a hang.
The page instead subscribes to the session's **existing** SSE stream and waits
for the `exhibit_widget_saved` event `set_widget` already emits — so this added
a route, not a second streaming mechanism, and the same event drives the
preview swap here and in the chat surface. On arrival the panel pulls the saved
source into the editor, swaps the tile, and closes the session rather than
leaving a subprocess for the idle reaper. When the agent can't run (no `pi`
binary, no API key) the button renders disabled carrying the reason, rather
than vanishing.

The panel previews the tile at its real size beside its source, and swaps the
`/partials/card-widget` fragment after a save rather than reloading the page
out from under either editor:

![The edit page's widget panel](screenshots/av-fafu/04-generate-widget.png)

The artifact page's conversation refreshes the same tile through
`/partials/card-widget` after a `set_widget` save, so the change lands somewhere
the person is already looking (Exh-xj41; the agent workspace's own widget strip
went with that page).

## Why these shapes

**A column, not a second artifacts row.** A widget has no independent identity,
no allowlist of its own and no state of its own. Modelling it as
`artifacts.widget_blob_id` makes that one-to-one binding a schema fact instead
of a convention two tables have to keep agreeing on. The body itself is a blob
beside the artifact's own source, because it *is* a body.

**One preamble, narrowed — not a second shim.** `injectPreamble(…, widget)`
emits the same storage shim with `WIDGET = true`, which short-circuits
`writeThrough`, and it splices in `bridgeScript` only for artifacts. So "a
widget's authority is a strict subset of its artifact's" is a property you can
read off one file. Omitting the bridges rather than disabling them is also the
cheap choice: a gallery page renders one widget document per card, and none of
them should carry a download bridge they cannot use. (A widget doc runs ~13 KB
of preamble against the artifact's ~34 KB.)

**One CSP.** `serveDoc` builds the policy from the artifact's allowlist
whichever document it is serving. A widget can therefore never reach an origin
the artifact was not approved for, and there is no second policy to drift.
`PUT /widget` still *reports* the widget's footprint and which origins the
allowlist doesn't cover — those are already blocked, and a blocked origin
otherwise shows up as a mysteriously blank tile. Reporting never approves:
scans do not seed the allowlist (spec §6.2).

**No live-update channel.** A widget renders from state inlined at request
time, and its document is `Cache-Control: no-store`, so every gallery load
shows current data. State that changes while a card is on screen does not push
into it — the next render picks it up. For a glanceable tile that is the right
trade: no sockets, no polling, no per-card subscriptions.

**The widget vouches for itself.** A widget frame is cross-origin and opaque,
so from the host a 404 page, a widget whose script threw, and a widget that
rendered perfectly all fire the same `load` event. The failure a user would see
is a blank rectangle where a number should be — the worst possible answer from
a surface whose job is to be trustworthy at a glance. So the report comes from
inside, via the one script in the frame that is ours and runs first: the
preamble posts `__avWidget` with `ready` or `error` (uncaught error, rejected
promise, or an empty render, which the contract counts as a failure). The host
falls back to the monogram on an error, and also on **silence** past a
deadline — which is what covers everything no in-frame script can report: a
document that never loaded, a parse failure, a script that hung the thread.

Falling back costs nothing because the default tile is always in the markup
under the frame; failing is one class. It is diagnosis, not enforcement — a
widget that suppresses its report just gets the monogram, the same outcome as
failing, and nothing in the channel can grant it anything.

The deadline starts when the frame **becomes visible**, not at page load. A
tile in a closed panel, or below the fold under `loading="lazy"`, has not been
fetched at all; timing it out would mark every healthy widget the visitor
hasn't scrolled to as failed. Intersection is the same condition
`loading="lazy"` itself waits on, so the two stay in step.

**Gallery document lifetime (av-1a9m).** Paging limits one response, but after
scrolling a library every loaded iframe would otherwise keep its document and
JavaScript running. The gallery keeps documents within 400px above or below the
viewport and removes frames outside that buffer. The card and monogram remain;
returning reattaches the same server-created iframe node and reloads the widget
with current saved state. Widgets are read-only, so no persisted edits are lost.
Nearby frames are not restarted when more cards arrive. This lifecycle is local
to each gallery; the edit page's widget panel is unchanged.

Initial frame requests still use the render URL minted with the card. Once a
frame has been unloaded, its next load uses `/artifacts/:id/widget/open` on the
app origin. That owner-scoped, non-cacheable redirect mints a fresh ten-minute
render credential and sends the frame back to the render origin. It prevents an
old page's token from expiring while its widget is offscreen. The sandbox,
render-origin CSP and read-only storage rules are unchanged.

Unloading also cancels the health deadline and its intersection observer, so
neither can retain a discarded document or mark a new load as failed. A ready
report disconnects the health observer even if the widget is still in the
preload buffer: becoming visible later must not start a failure timer for a
widget that already answered. A report arriving before DOMContentLoaded or
htmx processing initializes the watcher before resolving it, so later setup
cannot restart its deadline. Search releases removed cards and their observers.
Browsers without `IntersectionObserver` retain native lazy loading.

Measured on 2026-10-19 with the stock run-tracker widget and sample state, at
1280×800, after scrolling through every card:

| Library | Before: retained frames | After: peak settled frames | After returning to top |
| --- | ---: | ---: | ---: |
| 60 artifacts | 60 | 45 | 35 |
| 250 artifacts | 250 | 50 | 35 |

The 250-card run kept every artifact reachable and reported no widget failures.
The bound follows viewport geometry and the buffer, rather than library size;
a larger screen can run more visible widgets. New page insertion can briefly
add one 24-card batch before intersection callbacks unload its distant frames.
At 375×812, traversing 250 cards peaked at 10 settled frames and retained 8 at
either end. At 3840×2160, initial paging filled all 208 visible cards (216
loaded), with no missing widget frames or health failures.
The iframe nodes are cached without a browsing context while detached, making
their documents eligible for collection. The preview browser returned a fixed
10,000,000 bytes for `performance.memory.usedJSHeapSize` at both library sizes,
so that API could not provide a meaningful JS heap comparison; no precise heap
reduction is claimed.

To reproduce the frame measurement, create 60 or 250 artifacts through the HTTP
API using `dev/samples/run-tracker/artifact.html`, `widget.html` and the expanded
`state.json`. Scroll until the final page loads, then scroll back to the top.
Count `document.querySelectorAll('.card-widget-frame').length` after intersection
callbacks settle. Run the same traversal before and after the change at a fixed
viewport; the original 60-card timing/heap baseline is retained in the ticket.

![The gallery with bounded widget documents](screenshots/av-1a9m/01-gallery.png)

[Phone screenshot](screenshots/av-1a9m/02-mobile.png)

## Writing a widget

The render preamble sets `html,body{margin:0;height:100%;background:transparent}`,
a `system-ui` font and `CanvasText` as the text color before the widget's
markup, so the tile starts from a sane floor and can override anything.

- Design for roughly **272 × 132 CSS px**, fluid from 230 to 420 wide. Use
  `width/height: 100%` and flexbox; never a fixed pixel layout width.
- Show **one** fact, large and legible, plus at most one quiet supporting line.
- Read the artifact's key **synchronously at startup**, and tolerate it being
  missing or malformed.
- Always render a calm **empty state** — never `NaN`, `undefined`, or a blank
  box.
- Never draw a button, input, link, or anything that looks tappable.
- Inline SVG for charts and glyphs. A widget may load a library only from an
  origin the artifact already has approved: it inherits the artifact's
  allowlist and nobody is asked about a widget's own origins, so anything
  else is blocked (Exh-l0wi).
- Read on both a light and a dark card: the gallery follows the system color
  scheme (av-xie4). Declare `color-scheme: light dark`, keep the background
  transparent, and put colors in custom properties with dark values under
  `@media (prefers-color-scheme: dark)`. Light: text `#1f2a1c`, muted `#5a6453`,
  accent `#1f2a1c`, hairline `#e0d6bd`. Dark: text `#efe8d6`, muted
  `#a09b8d`, accent `#efe8d6`, hairline `#2c3258`.
- A widget that declares no `color-scheme` is drawn on an opaque light canvas
  when the gallery is dark, because a frame whose scheme differs from its
  embedder's is not composited transparently. Older light-only widgets
  therefore stay readable as white tiles; they just don't match the card.

The agent's system prompt carries this same contract, so `set_widget` output
follows it without being told each time.

## Samples (`dev/samples/`)

Five samples cover every widget mode. Load them into a running dev server with:

```
make run                            # terminal 1
python3 scripts/seed-samples.py     # terminal 2
```

| Sample | Widget mode |
|---|---|
| `run-tracker` | Live state — 30-day distance total plus a weekly sparkline |
| `marathon-plan` | Live state — the next scheduled run, derived from the plan |
| `reading-list` | Live state — current book and reading progress |
| `mortgage-calculator` | **Static** — an identity card with no `<script>`; the tool is stateless |
| `unit-converter` | **None** — opts out, so the card falls back to the default tile |

Each sample directory holds `artifact.html`, an optional `widget.html`, and an
optional `state.json` of demo state. The seeder upserts by title (so re-running
refreshes in place) and expands `{{date:N}}` / `{{monday:N}}` tokens, which is
what keeps "last 30 days" demo data from ageing into an empty widget.

## Known limits (POC)

- The tile is a fixed 132 px tall. There is no small/medium/large family.
- A widget does not re-render while its card is on screen (see above).
- **No size cap on a widget body** — an 8 MB widget is accepted and served
  verbatim, and a widget renders once per card. Tracked by `av-wrbu`, which
  covers the service's oversize/degenerate-input policy as a whole rather than
  bolting a number onto this one route.
- **Live tile count is unbounded.** Measured on 60 cards: the server side is a
  non-issue (60 documents in 0.15 s, ~13 KB each), but the browser holds 60
  live pages — 626 ms to load event, 26 MB JS heap, and any widget that
  animates or observes keeps costing offscreen. Tracked by `av-1a9m`, blocked
  on gallery paging (`av-kyhl`).
- **Verified in Chromium only** — the click-through, the modern `hsl()`
  syntax, lazy iframes, and `tabindex="-1"` focus containment all want a
  Safari/Firefox pass.
- **Accessibility was defaulted, not decided.** `tabindex="-1"` is not a
  spec-guaranteed way to keep sequential focus out of nested content, and the
  frame's `title` makes a screen reader announce a frame that duplicates the
  card title with nothing actionable inside — while `aria-hidden` would be
  wrong too, since the content is focusable. Needs a real decision.
