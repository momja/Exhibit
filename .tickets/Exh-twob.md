---
id: Exh-twob
status: in_progress
deps: []
links: []
created: 2026-12-13T20:21:05Z
type: feature
priority: 2
assignee: Max Omdal
tags: [agent, evals]
---
# Expose the Exhibit agent to the standalone evaluation CLI

Split the evaluation harness and prompt evolution into a public Apache-2.0 repository. Keep a versioned local development adapter in Exhibit.

## Acceptance Criteria

The standalone CLI runs the mock suite and evolves prompts against an isolated real Exhibit instance without importing Exhibit internals. No production eval routes.

