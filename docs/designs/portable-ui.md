# Portable artifact UI and gallery themes

## Goal and scope

Make a library feel related while supporting a reading page, a dense interactive table and a compact widget. Pilot the same two visual directions in the gallery's library grid, search, filters and action menu. Keep viewer preferences independent from the owner's presentation of an artifact.

## UI guidelines

Use semantic HTML. Give reading pages a comfortable line length and a clear heading scale, tables aligned numbers and compact rows, and widgets one clear primary action. Let authors compose their own layout and use named surface, ink, muted text, accent, border, focus, spacing and type variables. Scope styles to opt-in markup. Preserve visible keyboard focus, native form semantics, reduced motion, text contrast and usable narrow layouts at 320–390px.

The default, Folio, uses warm paper, ink and restrained editorial typography. Studio uses cool neutrals, blue accents and a more compact sans-serif hierarchy. Both follow the OS light/dark preference. Give the agent an authoring reference with examples. Keep Phosphor icons self-hosted and use existing gallery components.

## Architecture and delivery

1. Provide a small versioned HTML/CSS vocabulary. Mark its root or section with a versioned class. Keep structural and visual tokens independent. Ship both looks locally with one contract. Provide working reading, data and widget examples.
2. Store an optional artifact look and an owner library default outside authored source. Resolve compatible choices in order of artifact override, owner default and built-in Folio. Use the artifact owner's settings for shared views. Unmarked documents keep existing rendering. Give owners accessible controls for both settings.
3. Use the same transformation for live artifact, widget and standalone export at their existing document boundaries. Leave source untouched. Embed the selected stylesheet in the downloaded document. Interactions in the examples use native controls and document-local script. Source history follows current owner styling, while a previously downloaded file keeps its selected stylesheet.
4. Pilot gallery theming using the existing gallery stylesheet variables and server-rendered controls. Persist the viewer's choice for the browser, independent of owner storage. Reuse gallery behavior for filters and menus. Keep theme identity separate from light/dark mode.
5. Verify the normal edit, view, share and export paths, existing artifact compatibility, independent preferences and both visual directions. Exercise an exported file offline, including keyboard interaction. Inspect real gallery and artifact compositions in desktop and mobile light/dark, capture review evidence, and run independent standards and spec reviews. Compare against the earlier experiment only after implementation.
