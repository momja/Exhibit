---
id: Exh-968m
status: open
deps: []
links: []
created: 2026-12-22T03:57:13Z
type: bug
priority: 3
assignee: Max Omdal
tags: [edit, ui, save]
---
# Edit page: treat a save whose answer is lost or unreadable as unconfirmed

When the Edit page's Save gets an answer it cannot use, it still trusts what it sent. A 200 whose JSON cannot be read is treated as success: the title, allowlist and other settings become the new baseline though nothing confirmed them, and the page shows Saved. A lost answer (network error or 5xx after the server committed) leaves the baseline at the old values, so a later save may skip a field it compares against that baseline.

Found by the Codex review of Exh-uf6a (rounds 12–14). That branch fixed the cases for the Agents row (Saved data for agents) and kept the last known source revision when an answer names none, but left the general behaviour alone.

## Design

Treat an answer without the saved artifact as unconfirmed for every field: keep each touched field dirty and send it again, keep the last known source and widget revisions, and report the save as not confirmed rather than Saved. Consider reconciling each field with the server's answer the way the Agents row now does (edit counter plus the answer's value), and the per-field dirty flags the host-changeable grants already use.

## Acceptance Criteria

- A 200 whose JSON cannot be read leaves every touched field to be saved and says the save is unconfirmed.
- A lost answer followed by a later save sends every field touched since the last confirmed save.
- Source and widget revisions are never replaced by a missing value.
- Tests in web/gallery/edit.*.test.mjs cover both cases.

