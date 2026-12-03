---
id: Exh-e2ze
status: in_progress
deps: []
links: []
created: 2026-12-02T07:55:59Z
type: bug
priority: 3
assignee: Max Omdal
tags: [agent, ui]
---
# Send before boot finishes reading key status is silently dropped

Pressing Send in the first moments after /agent loads does nothing on a platform instance: no session, no prompt, no error. In BYOK the same race opens the 'Set API key' dialog even though a key is configured.

Observed while driving the page with Playwright: a fill + click immediately after DOMContentLoaded produced a session POST but no prompt POST, and no visible feedback. The textarea is interactive at load, so a fast user on a slow instance hits the same window.

Root cause: boot() awaits refreshKeyStatus() (web/gallery/agent.js:1254-1256) before keyConfigured is set (agent.js:100-107, or the platform early return). send() reads keyConfigured before that resolves and takes the no-key branch (agent.js:710: if (!keyConfigured) { openKeyModal(); return; }). In platform mode openKeyModal is a no-op, so the message is silently dropped.

## Design

Make readiness explicit: disable the composer until boot has read the key status, or expose boot's promise and have send() await it before deciding. A send that arrives during boot should send once the status is known, not be dropped. Keep the existing 'brief awaiting key' behavior intact.

## Acceptance Criteria

- Tapping Send immediately after DOMContentLoaded either sends once the status resolves, or the control is visibly disabled until then.
- No silent drop; no key dialog when a key is configured.
- A message queued during boot is not sent twice.

