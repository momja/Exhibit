---
id: Exh-un03
status: in_progress
deps: []
links: []
created: 2026-07-11T05:02:09Z
type: task
priority: 2
assignee: Max Omdal
parent: Exh-avau
---
# Define the static demo manifest and seed library

Keep a small versioned fixture library in the Jigsmith repository using real artifact HTML, widget definitions, local assets, and explicitly approved synthetic or public sample state. Load it into a dedicated build-time Store/Blob, using existing import or seed code where practical. The manifest names the artifact IDs in gallery order and configures the site title, public base path and output directory. Start with three complementary examples and include one artifact with useful local interaction.

## Acceptance

Reject duplicate or unknown IDs, missing widget or artifact inputs, invalid base paths, and missing assets with a useful error. Export only explicitly selected entries and their referenced assets. Build from a fresh checkout without a running instance or any production data or credentials.
