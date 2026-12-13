---
id: Exh-ka6d
status: in_progress
deps: []
links: []
created: 2026-12-13T19:10:00Z
type: bug
priority: 1
assignee: Max Omdal
---
# Get the Browser regression workflow passing on main

Browser regression has failed on every code push to main since df6fd2b (#317, Nov 29). The last real pass was 4ed67ab (#321). The failing step runs `go test -json` into an artifact, so the job log never names the failing tests, and pull requests run `go test -short`, which skips every Chromium test.

## Acceptance Criteria

When the Go step fails, the job log and step summary name each failing test with its output. The Chromium-backed Go tests and the Playwright journeys pass on main.
