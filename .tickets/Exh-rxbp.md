---
id: Exh-rxbp
status: in_progress
deps: []
links: []
created: 2026-12-06T04:10:38Z
type: feature
priority: 2
assignee: Max Omdal
tags: [security, ui, render]
---
# Allow turning off network origin approval for an artifact

Owner can switch an artifact's network access from 'Only allowed sites' to 'Any site'. When off, the render CSP allows every network request (http/https/ws/wss) from the artifact frame, its widget and share render; the allowlist is kept but not consulted. Turning it off requires an explicit confirmation through the shared native modal (modal.js). Owner-only, set in Exhibit's own page; agents and cross-site requests are refused, like inference_approved.

## Acceptance Criteria

- New artifacts.network_unrestricted column (default 0), owner-only PATCH field, refused for agent grants and non-app-page requests
- buildCSP emits scheme wildcards for network directives when unrestricted
- Edit → Permissions has a Network access select; choosing Any site opens a confirm dialog built on the shared modal; Cancel reverts
- Posture cluster/receipt say 'Any site'
- Runtime prompt and approval gates do not ask while unrestricted
- Docs updated (PRD §6.2, architecture §3.1/§3.2, security.md)

