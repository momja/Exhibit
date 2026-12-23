---
id: Exh-q75h
status: closed
deps: []
links: []
created: 2026-12-23T04:20:49Z
type: chore
priority: 2
assignee: Max Omdal
---
# Remove dead code across Go, web assets and scripts

Sweep the codebase for code nothing reaches: Go declarations, browser modules and exports, CSS rules, templates, catalog messages, assets and scripts. Follows Exh-n1yn, which covered only a few Go paths.

## Acceptance Criteria

No observable behavior changes. Every removal has evidence that nothing references it, including dynamic references. Live code keeps its test coverage. Full suite passes and an independent reviewer passes the diff.


## Notes

**2026-12-23T04:45:51Z**

Removed code that nothing reaches in Go, gallery scripts, stylesheets and the icon registry, using deadcode, golangci-lint unused, and a repository-wide reference scan with dynamically built names checked by hand. Kept on purpose: documented test seams around live code (NewForTests, S3OrSkip, limiter size, statefeed Subscribers, catalog checks), the portable UI vocabulary that artifacts use, Clerk's own cl-* classes, and class names assembled at runtime (modify-message-*, capability-share-*, login-layer-*).
