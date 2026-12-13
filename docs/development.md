# Development

Pull complexity down into implementations. Use precise, consistent names.
Prefer longer names as the distance between declaration and use grows.

## UI changes

- Use Phosphor Icons served from the app origin. Never load icons from a CDN.
- Load new or substantially rewritten `web/gallery/` page scripts with
  `<script type="module">`. Use relative imports. The build copies files verbatim.
- For partial page updates, dispatch an event from page JS. Let the server render the
  affected Go partial and htmx swap it in. Keep markup out of page JS.
- For reusable behavior, register Stimulus controllers in `web/gallery/controllers.js`
  and pair them with Go partials and shared CSS. See [UI components](ui-components.md)
  for lifecycle, action menus and browser tests.
- Verify changes with screenshots and attach useful images to the PR. Keep review
  images outside the checkout (e.g. `/tmp/exhibit-review/`). Never commit them.
  Existing screenshots are historical evidence and need no refresh.

## Reference by topic

- [Product requirements](product_requirement_doc.md) for intended behavior.
- [Architecture](architecture.md) for system boundaries and data flow.
- [Technical stack](technical_stack.md) for technology choices. See §9 for
  gallery scripts, htmx and icon markup.
