---
id: mct-7eyd
status: in_progress
deps: [Exh-imom, Exh-numw]
links: []
created: 2026-11-30T05:17:09Z
type: task
priority: 2
assignee: Max Omdal
parent: Exh-avau
tags: [demo, ci, static-export]
---
# Verify the static Jigsmith demo in pull request CI

Build the checked-in demo from a fresh checkout in pull request CI. Serve the generated directory as static files under a non-root base path and run a signed-out browser smoke test. Run it for changes to shared gallery, viewer, widget, rendering, and asset code as well as demo inputs.

## Design

Reuse the existing browser CI setup where practical. Serve only the generated files, with no Jigsmith process, database service, or credentials. Exercise a minimal hero iframe wrapper and collect build logs, browser trace, and screenshots on failure.

## Acceptance Criteria

CI fails if the build fails, no smoke test runs, a required widget or asset fails to load, or the browser makes an API or external network request. Verify the gallery and a real widget render, keyboard activation opens the real viewer inside the iframe, a representative local interaction resets when reopened, and the Gallery link returns to the grid. Demonstrate that a deliberately broken widget URL fails the check. The check runs before publishing the hero demo.

