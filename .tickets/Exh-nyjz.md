---
id: Exh-nyjz
status: in_progress
deps: []
links: []
created: 2026-12-23T06:13:47Z
type: feature
priority: 2
assignee: Max Omdal
tags: [agent, privacy, render]
---
# Let Modify read diagnostics from the current artifact preview

When I report a problem with an artifact, I want the Modify agent to be able to inspect what failed in my own browser session so it can debug the problem. The tool must respect saved-data privacy.

## Acceptance Criteria

Provide a read-only tool scoped to the current Modify conversation and artifact. Report recent, bounded runtime failures with useful context, distinguish a clean preview from an unavailable one, and treat all diagnostics as untrusted data. Keep private previews out of the tool, including after a privacy change. Demonstrate allowed and private behavior with the browser and the agent, and cover scope, lifecycle and privacy with automated tests.

