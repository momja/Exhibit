---
id: Exh-7ue2
status: in_progress
deps: []
links: []
created: 2026-12-16T11:55:56Z
type: bug
priority: 2
assignee: Max Omdal
parent: Exh-zue3
tags: [inference, performance]
---
# Keep whitespace checks responsive when preparing AI requests

During review of [Exh-tj7f](Exh-tj7f.md) in [PR #374](https://github.com/momja/Exhibit/pull/374), Sonnet measured a multi-second pause in the whitespace helper used for `complete()` text and MIME types. The same helper is present in `web/gallery/complete-payload.js` on `main` at `797c1949`. A long run of interior whitespace can make the host page unresponsive even when the request fits the normal text limit. No shared values are necessary. This issue is independent of the expansion budget.

## Acceptance Criteria

Keep whitespace handling linear in input length. Match the Go whitespace rules for blank messages and leading or trailing whitespace in MIME types. Preserve interior text, the existing error messages, and metadata stripping. Cover normal text, long internal whitespace and the existing Unicode edge cases with offline tests. Verify the gallery tests and the shared image corpus without calling a provider.
