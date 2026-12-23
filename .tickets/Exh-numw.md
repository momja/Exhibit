---
id: Exh-numw
status: in_progress
deps: [Exh-pgtb]
links: []
created: 2026-07-11T05:02:35Z
type: task
priority: 2
assignee: Max Omdal
parent: Exh-avau
---
# Render the demo with Jigsmith's gallery and viewer UI

Extract only the reusable seams needed from gallery.tmpl, gallerygrid.tmpl and detail.tmpl. Use existing card, widget and viewer styling and the applicable passive behavior. Pass resolved links, widget/document sources and UI capabilities through view models, so the shared partials work for both live routes and static paths. Current gallery card URLs and widget credential refresh are live-specific, and the recipient viewer can still write state. Give static pages explicit inputs and load only controllers that work without an API.

## Acceptance

Hover, focus, tap and keyboard activation work with real widget cards. The host-owned card link opens the real viewer inside the embed and an accessible Gallery link returns to the gallery. Unavailable controls are absent, and browser checks report no API requests, broken links or script errors on the static path. Existing live gallery and viewer journeys still pass.
