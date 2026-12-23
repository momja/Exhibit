---
id: Exh-2yq9
status: open
deps: []
links: []
created: 2026-12-23T04:51:13Z
type: chore
priority: 3
assignee: Max Omdal
---
# Remove the blank-artifact frame policy left from the agent page

relayDocumentFramePolicy still answers a blank artifact id, and relay-host-controller.js still has a framePolicy target. Only test fixtures appear to use them since the /agent page was replaced. Found while reviewing Exh-q75h (PR #400) and left alone there because it is security policy.

## Acceptance Criteria

Production callers are confirmed never to pass a blank id. The branch, target and their fixtures are removed, the comment describes only artifact pages, and the relay browser test still covers real pages.

