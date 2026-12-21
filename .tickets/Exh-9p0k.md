---
id: Exh-9p0k
status: open
deps: []
links: []
created: 2026-12-21T02:11:34Z
type: bug
priority: 3
assignee: Max Omdal
tags: [ui, a11y]
---
# Banner buttons are smaller than a 44px touch target

Buttons styled as button.banner-action (web/gallery/components.css) have no padding and no min-height, so their touch target is the height of one line of text, about 20px. docs/ui-components.md asks for 44px touch targets. They appear on the artifact page (detail.tmpl: Open in new tab, the saved-data banner's Reload artifact / Reload page), the inference banner's dismiss (inference.tmpl) and the Modify notice (modify.tmpl: What changed, Load update, Undo). Found in the Exh-3qkq review; the sizing predates it.

## Design

Give button.banner-action a 44px hit area without making every banner taller, e.g. min-height:var(--control-height) with negative block margins, or an invisible ::after that extends the target. Check each banner at phone width in both color schemes, and the Modify notice's existing padding rules in modify-outcome.css.

## Acceptance Criteria

- Every banner-action button has at least a 44px touch target.
- Banner heights and layout are unchanged at phone and desktop widths, in light and dark mode.

