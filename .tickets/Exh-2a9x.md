---
id: Exh-2a9x
status: in_progress
deps: []
links: []
created: 2026-12-22T05:17:42Z
type: bug
priority: 1
assignee: Max Omdal
tags: [ui, modify]
---
# Reduce Motion: Modify's still light traces the window, not the artifact

With Reduce Motion on, the still edge is a CSS box-shadow over the whole stage area (#modify-glow.modify-glow-static::before). It runs along the window edge and under the Modify bar, not around the artifact, and stays full-screen over the conversation, including after the floating picture is moved. Reproduced in WebKit and Chromium at 390x664 and 1280x800 on origin/main f2f6ef0a.

## Acceptance Criteria

Under Reduce Motion the still light surrounds the artifact's box: set back in Modify, and around the floating picture in the conversation.

