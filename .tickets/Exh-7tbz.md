---
id: Exh-7tbz
status: closed
deps: []
links: [Exh-b0ad]
created: 2026-12-22T05:35:57Z
type: feature
priority: 1
assignee: Max Omdal
tags: [ui, ux, mobile]
---
# Make artifact settings clear and navigable, especially on phones

The artifact editor (/artifacts/{id}/edit) stacks up to ten equal accordions around an open code editor. On a phone there is no overview, little hierarchy, long help text and stacked full-width buttons. Rework its hierarchy, navigation, controls and copy, with small devices first, without losing any function.

## Acceptance Criteria

- A phone user can see what settings exist and their current values without opening them, open one, and get back.
- Every control, state, warning, deep link and save path that exists today still works.
- Destructive and security-relevant consequences stay stated where the person decides.
- Repeated explanations and help text are cut; remaining copy is short and in the message catalogs.
- Works at 320, 390, 768 and 1280px, light and dark, by keyboard and screen reader, with 44px touch targets on phones.
- Independent judges score every dimension consistently high.
