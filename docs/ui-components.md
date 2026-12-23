# Gallery UI

## Pages and assets

Start with [gallery.tmpl](../internal/api/templates/gallery.tmpl). Full app
pages use `pwaHead`, `fontsHead` and `{{template "appHeader" .Header}}`.
Use the `asset` helper for versioned URLs. Load `tokens.css` and
`components.css` before page styles.

- Use [design tokens](../web/gallery/tokens.css) for both color schemes,
  one `.font-headline` per page and 44px touch targets. Size fields with
  `--field-font-size` or `--field-code-font-size` to prevent iOS focus zoom.
- Use Phosphor Icons from the app origin only. Load
  `{{asset "phosphor/regular.css"}}`, register each literal class in
  [icons.txt](../web/icons/icons.txt) and give the control an accessible
  name. Hide decorative glyphs with `<i class="ph ph-plus" aria-hidden="true"></i>`.
  Use centered SVG paths for rotating icons to prevent wobble.
- Load new or substantially rewritten `web/gallery/` scripts as native ES
  modules with `<script type="module">` and relative imports. Register new
  files in [build.mjs](../web/gallery/build.mjs) for verbatim copying.
  Load classic `api.js` before using [api-module.js](../web/gallery/api-module.js)
  for authenticated requests.
- Take copy from the [message catalogs](messages.md): `{{msg}}`/`{{msgHTML}}`
  in templates, `msg` from [messages.js](../web/gallery/messages.js) in page
  scripts, and `<html lang="{{lang}}">` on every page.

## Partial updates

Reuse a named Go partial for the page and its `/partials/*` route. After a
mutation, page JS dispatches an event. Keep markup in Go templates and
let htmx swap the rendered region.
Load `{{asset "htmx/htmx.min.js"}}` from the app origin.

- For [`hx-trigger="jigsmith:tags-changed from:body"`](../internal/api/templates/edit.tmpl),
  dispatch on `document.body`.
- For gallery cards, bubble `jigsmith:artifacts-changed` from
  [inside the gallery](../web/gallery/artifact-stars-controller.js) to reuse
  the current search and filter refresh.

htmx 4 swaps errors too. Return `fragmentError` for missing artifacts (404)
and server failures (500). Expired sessions return 401 with `HX-Refresh`.
Use `htmx:after:swap` for post-swap work.

Keep drafts, live frames and persistent controller roots outside the swap.
Resolve nodes on use. Keep the header and account mount connected across
gallery navigation.

## Adding a controller

1. Pair a Go partial and shared CSS with a Stimulus controller importing
   `Controller` from `../stimulus/stimulus.js`. Register it in
   [controllers.js](../web/gallery/controllers.js).
2. Include `{{template "componentScripts"}}` once on the full page.
   Fragments carry only markup. Use scoped targets, values and actions.
3. Set up browser state in `connect()`. Release timers, observers and
   manual listeners in `disconnect()`. Ignore stale async completions
   after removal.

## Shared controls

- Render `actionMenu` with an [actionMenuView](../internal/api/actionmenu.go),
  a unique ID across paged results and a descriptive label. Use `menuLink`
  for navigation or `menuEvent` for a bubbling feature event. Listen on a
  stable ancestor. Its `event.detail` includes the payload and `trigger`
  for returning focus. The menu handles keyboard navigation.
  For other popups use
  [consumeOutsidePress](../web/gallery/outside-press.js) to dismiss without
  activating the underlying control.
- Use [copyField](../internal/api/templates/components.tmpl) for copyable
  values. Keep its compact, single-line live status. Its read-only field
  scrolls by touch and trackpad natively; the controller maps Home and End
  to its start and end, since Chromium moves no caret in a read-only field. Use `.text-action-row`
  for text followed by actions.
- Use [accessRequests](../internal/api/templates/access_requests.tmpl) for
  Review access, Connections and Modify. The same account choices, service
  icons and Review or Reconnect links also appear on the Connections steps.
  Build choices in [connection_choices.go](../internal/api/connection_choices.go).
  Keep the return destination on the enclosing page. Dismiss removes an
  agent suggestion. Decline records an owner decision. Only a foreground
  presentation should [mark a suggestion as seen](../web/gallery/connection-requests.js).
  Hidden conversation fragments can load before the owner sees them.
- Use a labelled native `<dialog class="modal-dialog" data-controller="modal">`
  with `autofocus` and `data-modal-dismiss`. Call
  [modalFor(dialog)](../web/gallery/modal.js) to get the handle.
  `show(trigger)` sets return focus. Use `run(operation)` for a promise or
  `pending` for event-driven work. Both lock buttons, fieldsets and dismissal.
  Keep cancellable prompts unlocked. Call `close()` on success.
  Removal emits `modal:disconnected` and leaves in-flight requests running.
  For [long forms](../internal/api/templates/duplicate.tmpl) put a fieldset
  inside the scrolling `.modal-body`. A fieldset itself may refuse to scroll.
- Explain an unfamiliar idea with a [help tip](#help-tips).
- Register editor sections with [editor-session.js](../web/gallery/editor-session.js)
  using `isDirty`, `save` and `discard`. Return `true` only on save success.
  Call `editorChanged()` for updates without an input event. Edits made
  during a save stay dirty.

## Help tips

A help tip is a short dialog explaining one idea a person needs before a
control makes sense: what a mode keeps private, what a gesture does, what an
approval changes for good. First try to make the control clear by itself.
Then pick the smallest thing that works:

- **One sentence about one field:** `.form-help` beside it.
- **A decision with a consequence:** a confirmation dialog. A tip decides
  nothing, so never put a warning only in a tip.
- **Several facts about how something works:** a help tip.

Every tip has an info icon button near the control it explains. Its label names
the subject (“How the pen works”) for screen readers and on hover. Don't spell
the label out on the page or give the button a row of its own. A tip opens unasked only when a person first uses a
control whose effect they can't see or could mistake, such as Private or the
pen. It opens on the press itself and never delays or depends on what the press
does. Settings a person reads before acting, such as Permissions, only get the
button.

1. Render the [helpTip partial](../internal/api/templates/helptip.tmpl) outside
   every htmx region. Write a heading, an opening sentence, two to four points
   and, if needed, a closing note. The template holds the copy:

   ```gotemplate
   {{template "helpTip" (helpTip "pen-help" "ph-pencil-simple-line"
     (msg "…Title") (msg "…Intro") (msg "…Note")
     (helpTipPoint "ph-circle" (msg "…DrawTitle") (msg "…DrawCopy")))}}
   ```

   Pass `""` for no note.
2. Render
   `{{template "helpTipButton" (helpTipButton "pen-help" (msg "…About"))}}` by the
   control. It works inside swapped regions. For a `.details-panel`, put it right
   after the `<summary>`; it then ends the header row while the panel is open.
3. To open it on first use, call `showHelpTipOnce(dialog, trigger)` from
   [help-tip.js](../web/gallery/help-tip.js). The browser remembers a tip by its
   ID, so keep the ID when editing copy. Change it only if everyone should see
   the tip again.

Listen for the bubbling `help-tip:opened` to stop anything that must not carry
on behind the dialog. Modify stops dictation this way. To give a tip its
feature's colors, set the `--help-tip-*` properties on its ID.

## Testing

Run `make assets` before tests. Register Node feature suites in
[gallery_script_test.go](../internal/api/gallery_script_test.go). Test new
controllers in Chromium with actual swaps, keyboard navigation, focus and
disconnect/reconnect. For example, run
`go test ./internal/api -run 'Test(ActionMenu|GalleryActionMenuDuplication|ModalInterface)Browser$' -count=1 -v`.
Check for skips. Omit `-short` and set `CHROMIUM_TEST_BINARY` if needed.
See [browser setup](../e2e/README.md) for full journeys.
