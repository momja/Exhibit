---
id: Exh-u325
status: open
deps: []
links: []
created: 2026-12-24T19:07:38Z
type: bug
priority: 2
assignee: Max Omdal
tags: [store, render, sharing]
---
# Choose a page's protections from the same read as its saved data

Found while reviewing PR #397 (Exh-9q99); main has the same gap.

The renderer first asks whether an artifact has connection data policies, which decides the sandbox CSP and whether the page may open outside the app frame. It reads the saved data later. Two sequences put connected rows in a page without those protections:

- The owner makes a first connection grant and saves connected data between the two reads.
- The owner switches from shared to private and back between the renderer's reads. GetRenderState compares the mode, so it catches one switch but not two.

The viewer may see those rows at the time they are read, and the app's own iframe is sandboxed anyway. Only the extra protection is missing. The reviewer reproduced both on main and on the PR branch with hooks at the renderer's store calls.

Suggested fix: pass the protection decision into GetRenderState, and refuse in the same transaction if data policies now apply.

## Acceptance Criteria

- Neither sequence returns connected rows in an unprotected page. Each has a test that fails without the fix.
- Public share links keep working when the owner switches modes.

