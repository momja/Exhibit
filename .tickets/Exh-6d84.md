---
id: Exh-6d84
status: in_progress
deps: []
links: []
created: 2026-12-23T06:33:22Z
type: chore
priority: 2
assignee: Max Omdal
tags: [agent, docker, docs]
---
# Update Pi Bolt to 1.6.0

Pin the latest Pi Bolt release (1.6.0, containing Pi 1.10.0) in the Dockerfile with verified Linux archive hashes and the new pi-bolt-v release tag, update active version references and compatibility notes, and adapt Exhibit to Pi 1.10 event changes so real-Pi suites pass.

## Acceptance Criteria

Dockerfile pins Pi Bolt 1.6.0 with verified amd64-baseline and arm64 SHA-256 hashes and the correct release URL. Active docs and source-install instructions reflect Pi Bolt 1.6.0 / Pi 1.10.0. Platform-mode stream redaction does not expose the structured system-prompt model section. Real-Pi agent and API suites pass against Pi 1.10.0. Changes are on a feature branch with a PR opened for review.

