---
id: Exh-esty
status: closed
deps: []
links: []
created: 2026-12-22T19:59:29Z
type: feature
priority: 2
assignee: Max Omdal
---
# Explain unclear controls with one reusable help tip

Private mode (Exh-uf6a, PR #388) explains itself in a dialog the first time it is turned on, and again from a link. Make that a shared component with one set of rules, and use it where the interface leaves a consequence or a gesture unexplained: the Modify pen, Edit > Permissions and Edit > Actions.

## Acceptance Criteria

One partial, script and stylesheet own a help tip's markup, first-use memory and reopening. Private mode uses it with no change in behaviour. The pen explains itself on first use and can be reopened. Permissions and Actions open theirs on request. The UI conventions say when to use a tip, when to show one unasked, and when to use form help instead.


## Notes

**2026-12-22T20:09:42Z**

Added the helpTip and helpTipLink partials, help-tip.js and its controller. Private mode now uses them. New tips: the Modify pen (first use, plus a link above the bar until something is marked), Edit > Permissions and Edit > Actions (link only). The conventions are in docs/ui-components.md. Checked in Chromium at 320, 390 and 1280 pixels.

**2026-12-23T06:01:07Z**

After review, tips reopen from an info icon instead of a text link: at the end of an open panel's header, inside Modify's empty message field while the pen is on, and at the end of the private note. The icon carries the tip's name for screen readers and on hover.
