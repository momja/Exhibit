---
id: Exh-6fvl
status: closed
deps: []
links: []
created: 2026-11-28T23:41:48Z
type: bug
priority: 2
assignee: Max Omdal
---
# Fix phone gallery navigation browser regression

## Diagnosis

Main's browser CI timed out in the phone navigation journey after typing a no-match query. The visit helper checked only the URL/current tab, so revisiting Search could return against the old DOM. A delayed same-space response reproduced the exact empty-query timeout.

## Changes

Track the clicked link's htmx request context through finally, including htmx's source-element replacement. Keep a delayed same-space response in the journey as regression coverage. Split editor Save and Share opening viewport/theme matrices into individual Playwright cases so each scenario gets its own fixture and timeout without reducing assertions.

The JavaScript-disabled navigation journey also needed to wait for the destination's parsed/current-tab DOM after the frame URL changed. Share's 640x360 cases must reveal the compact artifact bar using hover/tap before clicking Share.

## Verification

A 1.5-second delayed Search response reproduced the original empty-query timeout. All gallery navigation, race, and no-JavaScript cases now pass three repetitions against rebuilt current-main assets.
