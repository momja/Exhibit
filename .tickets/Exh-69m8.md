---
id: Exh-69m8
status: in_progress
deps: []
links: []
created: 2026-12-26T04:30:00Z
type: task
priority: 2
assignee: Max Omdal
tags: [docs]
---
# Move the data-persistence warning out of the README and into the deployment guide

The README opens with a warning not to trust Jigsmith to persist your data,
before it says what Jigsmith is. The owner has self-hosted it for six months
across every migration without data loss, so the warning overstates the risk
and is the first thing a new visitor reads.

Remove the warning from the README. Replace the warning at the top of
`docs/deployment.md` with an accurate note for people running an instance:
Jigsmith is pre-1.0, releases can include breaking changes, migrations run
automatically on startup, and they should back up their data before upgrading
(pointing to the Backups section).

## Acceptance criteria

1. README.md no longer carries a data-persistence or early-development warning.
2. docs/deployment.md opens with the pre-1.0 upgrade note and links to §6 Backups.
3. No other wording in either file changes.
