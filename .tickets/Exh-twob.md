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
# Expose the Jigsmith agent to the standalone evaluation CLI

Split the evaluation harness and prompt evolution into a public Apache-2.0 repository. Keep a versioned local development adapter in Jigsmith.

## Acceptance Criteria

The standalone CLI runs the mock suite and evolves prompts against an isolated real Jigsmith instance without importing Jigsmith internals. No production eval routes.

