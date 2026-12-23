---
id: Exh-pgtb
status: in_progress
deps: [Exh-un03]
links: []
created: 2026-07-11T05:02:15Z
type: task
priority: 2
assignee: Max Omdal
parent: Exh-avau
---
# Add the Jigsmith static demo build command

Wire an offline subcommand such as `jigsmith build --manifest <path>` into the existing Jigsmith binary. Load the manifest and dedicated seed library, call the shared gallery and artifact renderers, and copy the production assets needed by the generated pages. Use stable artifact paths and shared URL construction for root and subpath deployments. Stage the output so a failed or interrupted build never replaces the last usable bundle.

## Acceptance

A documented command builds the same usable file tree from a fresh checkout without a running Jigsmith service. Invalid input fails clearly and leaves the previous output intact. Serving the directory as static files is sufficient to browse the demo.
