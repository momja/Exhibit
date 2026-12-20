---
id: Exh-brwk
status: open
deps: []
links: []
created: 2026-12-20T06:38:40Z
type: bug
priority: 2
assignee: Max Omdal
tags: [state]
---
# Saved data an artifact writes while its frame first loads is never saved

An artifact that calls localStorage.setItem while its document is still loading (a visit counter, defaults written at startup) shows the new value in the frame, but no PUT is ever sent: the host page's message listener in detail.js is not yet registered when the frame posts the write, so the message is dropped. The first resync then finds the frame's data differs from the server's and, for an artifact that does not listen to 'storage', offers "Saved data changed elsewhere. Reload to see it." — another banner nobody caused.

Found while verifying Exh-3qkq; reproduced on origin/main c1dfe0c0 in Chromium with an artifact whose inline script sets two keys at parse time: frame shows 'opened 1', server state {}, no PUT, banner shown. Independent of server latency.

## Acceptance Criteria

- Writes an artifact makes before the host is listening are delivered, in order, once it is.
- The startup reproduction saves both keys and shows no banner.
- No write is delivered twice.

