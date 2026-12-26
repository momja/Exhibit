# Jigsmith gallery glances

A **glance** (av-fafu) is the read-only HTML preview on an artifact’s gallery card.
The API and older examples call it a `widget`. An artifact can also have a
[Home Screen widget](home-widgets.md). Both use the artifact’s saved data.
Each has its own revision. Editing or removing one leaves the other in place.

<a id="exhibit--artifact-widgets"></a>

![The library with glances](screenshots/av-fafu/01-gallery-widgets.png)

```
┌─────────────────────────────┐
│      Last 30 days           │   ← the glance at RENDER_ORIGIN/w/:id in a
│      109.8 km               │     sandboxed iframe, pointer-events: none
│      ▁▂▁▂▃▃█                │
├─────────────────────────────┤
│ Run Log                   ● │   ← the card's one meta row: title, tag
└─────────────────────────────┘     dots, posture and sharing glyphs
       a click anywhere opens the artifact
```

<a id="what-a-widget-is"></a>

## How a glance works

- **Saved data.** A glance reads the same data as its artifact for the
  current viewer (av-q0ub). Read it with `localStorage.getItem` at startup.
  Jigsmith includes the data in the document, so the read is synchronous.
- **Read-only access.** `setItem` changes only the frame’s in-memory cache.
  It cannot change the saved data.
- **Interaction.** The frame uses `pointer-events: none` and `tabindex="-1"`.
  Select the card to open the artifact.
- **Permissions.** A glance inherits the artifact’s network settings. It
  runs in an opaque-origin sandbox without download, clipboard, file picker
  or element picker bridges. Its `Permissions-Policy` denies camera,
  microphone and location access (av-mv3k, av-f446).
- **Default glance.** A card without custom HTML shows a monogram. The
  server picks one of six hues from the artifact ID (`tile.Palette`,
  Exh-z8i2). The default glance needs no frame. Its SVG texture uses
  `.grain` and `--grain-url` in `tokens.css`. A public embed allows
  `img-src data:` for that texture.

For an artifact without saved data, such as a calculator, you can use a
**static glance**. Write the HTML without a `<script>` element.

### Static gallery images

For small self-contained glances, the gallery can use a browser image instead
of creating a document for each card. The render server converts supported
HTML, inline CSS and SVG shapes to an SVG image with XHTML inside a
`foreignObject`. It uses the card's dimensions and color scheme. The app
never inserts this markup into its own document. The renderer scopes author
styles to the embedded content and maps the CSS root to the HTML element.
This keeps rules for SVG icons from styling the outer image.

Scripts, portable themes, resource references, unsupported markup, source
over 64 KiB and connection-protected glances keep the existing frame.
The renderer checks CSS for differences between a document and an image.
Glances with `:scope`, root-relative lengths such as `rem`, conditional color
schemes or rules that can change the size of the HTML or body background
keep a frame. If it cannot determine how those styles apply, it uses a frame.
WebKit also keeps frames because its SVG image rendering can put light-mode
text on a dark card. Browsers without CSS `@scope` or `light-dark()` request
the normal widget frame.

The editor, public embeds and version previews are unchanged. The gallery
learns eligibility when a glance is saved or its regular widget document
renders. The process keeps up to 4,096 immutable blob IDs. After a restart
or eviction, the first visit uses the frame again. It never reads a blob
while listing cards to determine eligibility.

The gallery keeps previews in inert templates until layout identifies the
visible cards. It starts those previews as soon as the grid has been parsed.
The controller starts loading neighbors after the first screen loads and
has a chance to paint. Scrolling or resizing starts that work immediately.
Distant cards retain their monograms.

Image requests carry their own short-lived credential. Scrolling back
requests a fresh one through the existing owner or recipient route. If an
image fails to load, the gallery retries as a sandboxed document. This also
handles a static glance that gained a script while its card was offscreen.
The usual monogram remains available on timeout or frame failure.

## Where it lives

| Surface | What it does |
|---|---|
| `GET RENDER_ORIGIN/w/:artifactID/image` | Serves a static gallery image to the app, with no state or script. |
| `GET RENDER_ORIGIN/w/:artifactID` | Serves the custom glance. Returns 404 if none is saved. |
| `GET RENDER_ORIGIN/s/:shareID/widget` | Serves a public embed with the owner’s data and the link’s framing rules (av-ei5h). If there is no custom glance, it serves the default monogram without scripts (av-cp7j). |
| Gallery card | Shows the custom glance or the default monogram (`cardWidget` partial). |
| Artifact editor | Edit the HTML, preview the glance, generate it or remove it. |
| Agent chat | The agent uses `set_widget` and `get_widget`. The preview shows the result. |
| `GET/PUT/DELETE /api/artifacts/:id/widget` | Read, save or remove the custom glance. |
| `POST /api/artifacts/:id/widget/generate` | Start a one-time generation job. |

The artifact and glance editors both use CodeMirror. Each editor starts when
its `<details>` panel first opens. CodeMirror needs a visible container to
measure the gutter and place the cursor.

When you choose **Save**, Jigsmith saves the artifact first and the glance
second. If the second save fails, the editor keeps your edits visible.
Choose **Remove** to restore the default glance.

![Glance editor with one Save button](screenshots/Exh-rwgv/01-widget-unified-save.png)

Choose **Generate glance** or **Regenerate** to ask the agent to
write the HTML. The button explains why it is disabled when `pi` or the
required API key is unavailable.

`POST …/widget/generate` takes no prompt. The server provides
`generateWidgetPrompt` and the `WidgetOnly` branch of `sessionSystemPrompt`.
The prompt tells the agent to read the artifact and save the glance with
`set_widget`. It rules out `create_artifact`, `write_artifact`,
`edit_artifact` and `edit_widget` for this job.

The request returns a session ID immediately. The editor listens for
`jigsmith_widget_saved` on the session’s event stream. It reads the saved
HTML, refreshes the preview and closes the session. If you have edited
the glance during generation, the editor keeps your local changes.

![Glance preview in the editor](screenshots/av-fafu/04-generate-widget.png)

The editor and the artifact conversation refresh the preview through
`/partials/card-widget` after a save (Exh-xj41).

<a id="why-these-shapes"></a>

## Implementation

**Storage.** The artifact’s `artifacts.widget_blob_id` column points to the
glance HTML. A glance has no independent identity, saved data or allowlist.

**Rendering.** `injectPreamble(…, widget)` sets `WIDGET = true` to skip
`writeThrough`. Only the full artifact receives `bridgeScript`. This keeps
the glance preamble at about 13 KB, compared with about 34 KB for an artifact.

**Network access.** `serveDoc` uses the artifact’s Content Security Policy for the glance.
The [gallery API](api.md#gallery-glance) reports all sites it detects and
lists blocked sites in `unapproved_origins`. With **Allow any site** on,
that list is empty. The scan never adds sites to the allowlist.

**Freshness.** A live glance receives the latest saved data on each request.
A static image reads the current glance without loading saved data. Both
responses use `Cache-Control: no-store`. A visible glance keeps its values until the
next render. Cards never poll or subscribe to updates.

**Fallback.** An iframe’s `load` event can fire even when the page returns
404 or its script fails. The preamble sends `__avWidget` with either `ready`
or `error`. An uncaught error, rejected promise or empty render counts as a
failure. The gallery shows the monogram under the frame on error or timeout.
A frame cannot grant itself permissions with these messages.

The timer starts when the frame becomes visible. This lets a closed panel
or a card below the viewport wait for `loading="lazy"`.

**Gallery document lifetime (av-1a9m).** After the first screen loads, the
gallery keeps previews within 400 px of the viewport. It removes more distant
frames and clears detached image sources. Loading more cards leaves nearby
previews in place. The editor manages its preview separately.

Initial preview requests use the render URL minted with the card. When an
unloaded preview returns, the app rechecks access at
`/artifacts/:id/widget/open` for the owner or
`/artifacts/:id/widget/viewer/open` for a recipient. An image request gets a
redirect with a new credential. For a returning frame or a failed image, htmx
requests a fresh card well. The server selects the sandbox and any required
trusted wrapper together, so a change in connection access also changes the
wrapper. The render origin still checks the credential and current policy.

Unloading cancels the timer and disconnects the observer. A `ready` report
also disconnects the observer, even if it arrives before `DOMContentLoaded`
or htmx setup. This prevents a new timer from starting after a successful
load. Search releases removed cards and their observers. Browsers without
`IntersectionObserver` retain native lazy loading.

The following measurements used the run-tracker sample at 1280×800 on
2026-10-19. Each run scrolled through every card.

| Library | Frames retained before paging | Peak settled frames after paging | After returning to top |
| --- | ---: | ---: | ---: |
| 60 artifacts | 60 | 45 | 35 |
| 250 artifacts | 250 | 50 | 35 |

The 250-card run kept every artifact reachable and reported no glance failures.
A larger viewport can show more glances at once. New page insertion can briefly
add one 24-card batch before intersection callbacks unload its distant frames.
At 375×812, traversing 250 cards peaked at 10 settled frames and retained 8 at
either end. At 3840×2160, initial paging filled all 208 visible cards (216
loaded), with no missing glance frames or health failures.
That version kept detached iframe nodes without a browsing context, making
their documents eligible for collection. The preview browser returned a fixed
10,000,000 bytes for `performance.memory.usedJSHeapSize` at both library sizes,
so those measurements cannot establish how much memory the change saved.

To reproduce the frame measurement, create 60 or 250 artifacts through the HTTP
API using `dev/samples/run-tracker/artifact.html`, `widget.html` and the expanded
`state.json`. Scroll until the final page loads, then scroll back to the top.
Count `document.querySelectorAll('.card-widget-frame').length` after intersection
callbacks settle. Run the same traversal before and after the change at a fixed
viewport. The original 60-card measurements appear below.

![The gallery with bounded glance documents](screenshots/av-1a9m/01-gallery.png)

[Phone screenshot](screenshots/av-1a9m/02-mobile.png)

<a id="writing-a-widget"></a>

## Writing a glance

The render preamble sets `html,body{margin:0;height:100%;background:transparent}`,
a `system-ui` font and the `CanvasText` color. You can override these defaults.

- Design for **272 × 132 CSS px**. Use flexbox and percentage sizes so the
  glance fits cards from 230 to 420 px wide.
- Show one fact in large type. Add at most one supporting line.
- Read the artifact’s key synchronously at startup. Show an empty state for
  missing or invalid data.
- Leave out links, inputs and buttons. The whole card opens the artifact.
- Use inline SVG for charts and icons. A glance can load libraries from sites
  the artifact can contact. It cannot request additional permissions.
- Declare `color-scheme: light dark` and keep the background transparent.
  Use `@media (prefers-color-scheme: dark)` to change the colors. Older
  light-only glances keep a white background on dark cards (av-xie4).

| Color | Light | Dark |
|---|---|---|
| Text | `#1f2a1c` | `#efe8d6` |
| Muted | `#5a6453` | `#a09b8d` |
| Accent | `#1f2a1c` | `#efe8d6` |
| Hairline | `#e0d6bd` | `#2c3258` |

The agent’s system prompt includes these rules for `set_widget`.

## Samples (`dev/samples/`)

Start the development server, then load the five samples in a second terminal.

```
make run                            # terminal 1
python3 scripts/seed-samples.py     # terminal 2
```

| Sample | Glance |
|---|---|
| `run-tracker` | Live state — 30-day distance total plus a weekly sparkline |
| `marathon-plan` | Live state — the next scheduled run, derived from the plan |
| `reading-list` | Live state — current book and reading progress |
| `mortgage-calculator` | Static HTML for an artifact without saved data |
| `unit-converter` | Default monogram |

Each sample contains `artifact.html` and may include `widget.html` and
`state.json`. The script updates existing samples by title. It expands
`{{date:N}}` and `{{monday:N}}` to keep the dates current.

<a id="known-limits-poc"></a>

## Known limits

- The card is 132 px tall. It shows the data from its last render.
- Large HTML files cost more to load on each card. The original test
  accepted an 8 MB glance (av-wrbu).
- Before the gallery limited active frames, 60 cards loaded in 626 ms and
  used 26 MB of JavaScript heap. See the current frame counts above.
- Chromium checks cover opening a card, `hsl()` colors, lazy loading and
  keyboard focus. Safari and Firefox still need checks.
- `tabindex="-1"` may leave nested content in the tab order. Screen readers
  may repeat the card title for the frame. Check focus before hiding a
  frame from assistive technology.
