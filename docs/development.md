# Development

Use precise, consistent names. Prefer longer names as the distance between
declaration and use grows.

## UI changes

Follow the [UI conventions](ui-components.md) for icons, scripts, partial updates,
controllers and browser tests. Verify changes with screenshots and attach useful
images to the PR. Keep review images outside the checkout (e.g. `/tmp/jigsmith-review/`).
Never commit them. Existing screenshots are historical evidence and need no refresh.

## Product copy

Every word a person reads comes from a [message catalog](messages.md), with a
description for its translator. Write whole sentences with named
`{placeholders}`, never text joined from pieces, and pass a locale:
`requestLocale(r)` in handlers, `messages.EnglishUS` elsewhere. Model-facing
text (agent prompts, tool descriptions, MCP results) stays uncatalogued.

## Reference by task

Read only the sections relevant to the change. Follow section links for details.

- Check [product requirements](product_requirement_doc.md) for user outcomes and scope.
- Trace ownership, trust boundaries and data flow in [architecture](architecture.md).
- Check the [technical stack](technical_stack.md) for tooling and runtime constraints.
  Before adding a [migration](technical_stack.md#3-data-layer), check reserved versions.
- Follow the [brand guide](brand/BRANDING.md) for the logo, its colors and artifact icons.
