---
id: Exh-56m0
status: closed
deps: []
links: []
created: 2026-12-12T17:40:29Z
type: feature
priority: 2
assignee: Max Omdal
tags: [agent, evals, tooling]
---
# Agent eval harness for comparing artifact-building prompts, models and tools

Build a repeatable evaluation harness for the built-in artifact agent. A suite file names cases (user prompts plus case-specific requirements and expectations) and variants (provider, model, thinking level, system prompt override, excluded tools, extra tool extensions). The runner boots an isolated in-process Exhibit per variant (temp SQLite + blobs, real Pi sidecar, the production exhibit tools extension and API), drives each case through a real agent session, and records the artifact, widget, tool calls, questions, usage and timing.

Each result is scored by deterministic checks (prompt-independent guidance: dark mode via color-scheme and custom properties, artifact-bar overlay advice, storage redraw contract, CDN pinning, widget presence; UI consistency metrics such as distinct colours, font sizes, radii and inline styles), an optional headless-Chromium render (console/page errors, phone overflow, screenshots in light/dark and phone/desktop), and an optional model-as-judge rubric (prompt adherence, per-case requirements, UI consistency, visual quality). Results are written as JSON plus a markdown summary and a self-contained HTML comparison report.

## Acceptance Criteria

- exhibit-eval run executes a suite over variants x cases x repetitions and writes results.json, summary.md and report.html
- variants can change system prompt, provider/model, thinking level and tool set without code changes
- deterministic checks cover the artifact-bar advice, dark-mode guidance, UI consistency and storage contract
- optional browser render and model judge; each degrades to skipped when unavailable
- a mock-LLM integration test covers the end-to-end pipeline
- docs/agent-evals.md explains how to write cases and variants and read the report


## Notes

**2026-12-13T20:39:08Z**

Published the harness and suites in [exhibit-eval](https://github.com/momja/exhibit-eval). The [local adapter](../cmd/exhibit-eval-adapter/README.md) runs the Exhibit instance in a separate process.
