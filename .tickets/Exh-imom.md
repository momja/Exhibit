---
id: Exh-imom
status: in_progress
deps: [Exh-pgtb]
links: []
created: 2026-07-11T05:02:26Z
type: task
priority: 2
assignee: Max Omdal
parent: Exh-avau
---
# Render static artifacts and widgets with approved sample data

Reuse live artifact and widget document composition and asset materialization. Emit separate static artifact and widget HTML, with asset URLs resolved within the bundle. Reuse CSP generation with a static profile that denies outbound traffic, supports the required packaged scripts and assets, and applies policy before artifact content. Preserve the live isolation boundary with opaque-origin sandboxed artifact and widget frames. Keep widget navigation in the gallery host so untrusted frame content does not decide where visitors go.

Inline only fixture-approved sample state. Use an in-memory storage shim for the page lifetime, with no host state bridge or persistent write. Omit token bootstraps and APIs for relay, inference, device permissions, and live asset access. Reject fixtures that require these capabilities or external resources.

## Acceptance

An exported widget and its viewer render correctly on a plain static server. A sample artifact responds to local inputs and resets after reload. Verify in a browser that frames cannot access the gallery origin or navigate the hero, and that the output makes no external requests.
