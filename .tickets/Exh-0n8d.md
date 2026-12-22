---
id: Exh-0n8d
status: in_progress
deps: []
links: []
created: 2026-12-22T18:05:14Z
type: bug
priority: 1
assignee: Max Omdal
tags: [design, agent]
---
# Make circling in Modify select only what was circled

Circling something with the Modify pen selects many more elements than intended. Build a repeatable benchmark of human-like rings over realistic artifacts in a real browser, record the baseline, and improve target resolution against it.

## Acceptance Criteria

A benchmark runs the shipped classifier and frame resolver in Chromium over realistic layouts and imprecise rings, and reports exact matches and over-selection. The new resolver beats the baseline on held-out cases as well as tuning cases. Deliberate multi-item rings still select those items. Regression tests cover the improved cases. Verified by drawing in Modify in a browser.

