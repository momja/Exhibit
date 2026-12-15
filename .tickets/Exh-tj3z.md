---
id: Exh-tj3z
status: closed
deps: []
links: []
created: 2026-12-15T06:48:14Z
type: feature
priority: 1
assignee: Max Omdal
tags: [agent, ui, relay]
---
# Refresh connected artifacts without reopening the agent conversation

The Open updated artifact action opens the current URL in a new tab and reattaches the saved agent session. Refresh the preview independently of the page so the draft, conversation, scroll and live session stay in place.

## Acceptance Criteria

Verify connected and ordinary edits, automatic and user-requested refresh, and a follow-up prompt. Preserve the document and source-specific access checks, isolate old frame messages, and handle refresh failure safely.


## Notes

**2026-12-15T07:27:23Z**

The page now renews the signed render URL and host permissions and replaces only the sandboxed preview. Modify and conversation views update automatically. Use waits for Load update. A changed private permission boundary offers a separate artifact link without conversation parameters. Desktop and phone Chromium tests verified two edits, three prompts, one detail request, one session and one event stream. Browser history, draft, caret and scroll stayed in place. A slow render still accepted a text follow-up.
