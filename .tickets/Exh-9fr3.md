---
id: Exh-9fr3
status: open
deps: []
links: []
created: 2026-12-16T08:35:06Z
type: feature
priority: 2
assignee: Max Omdal
tags: [ui, settings, themes]
---
# Separate light/dark mode from theme identity and expand appearance configuration

Appearance currently ties each of the seven themes (Folio, Studio, Grove, Tide, Kiln, Iris, Nightshade) to automatic OS light/dark behavior through prefers-color-scheme. Settings presents one theme strip, the light and dark palettes for a theme are not independently identifiable or configurable, and the only way to change light versus dark is the operating-system setting. Make light/dark mode an explicit, clearly presented part of appearance and allow richer user configuration of the resolved theme.

## Design

Treat appearance as separate axes:

1. Mode: System, Light, or Dark, stored with the owner library appearance and defaulting to System. Explicit Light or Dark overrides the OS preference on app-origin pages and Jigsmith-rendered themed content, switches open pages without reload, and keeps native controls, browser theme-color metadata and editor themes in step. Mode must be resolved for the viewer on gallery/account pages and for the artifact owner on shared/embedded artifact views, matching existing look-resolution rules.
2. Theme identity: keep the existing named palettes as identity, but make light and dark variants visible and independently selectable (or explicitly inherited as a paired default) so a user can choose a light theme and a dark theme without conflating either with the mode setting. Migrate existing saved single-look preferences non-destructively.
3. Configuration: add persisted appearance controls for the most impactful theme variables beyond the fixed presets, beginning with accent color and one typography/density or contrast preference, with safe defaults and reset. Any custom value must be validated and maintain WCAG AA contrast in both modes; invalid values fall back to the theme default.

Keep the mode/identity separation true through the settings UI, previews, theme-color metas, color-scheme declarations, Clerk appearance and portable artifact theme injection. Do not alter standalone downloaded exports unless the implementation deliberately resolves the saved mode there; existing OS-following export behavior must not regress. Preserve existing owner/override resolution, per-user isolation, no-login behavior, CSP and artifact source immutability.

## Acceptance Criteria

Settings clearly separates Light/Dark mode from theme and shows distinct, accurate previews for each mode. A saved System/Light/Dark choice controls app pages and compatible themed artifacts, updates open pages live, overrides OS preference only when explicit, resets cleanly to System, and does not leak between users. Light and dark theme choices can be configured independently, existing look preferences migrate without loss, and custom appearance options persist with contrast validation and safe fallback in every palette/mode. Tests cover persistence, migration, live switching, contrast in all resolved palettes, mobile layout and both explicit and system modes; no existing theme, artifact override, widget, export or public share behavior regresses.

