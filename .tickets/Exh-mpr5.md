---
id: Exh-mpr5
status: closed
deps: [Exh-nwdy]
links: []
created: 2026-12-14T22:47:47Z
type: feature
priority: 2
assignee: Max Omdal
tags: [ios, home-widgets]
---
# iOS acceptance, release checks and operating guide

Provide disposable local TLS setup, end-to-end tests, CI, evidence and deployment, user and signing instructions.

## Acceptance Criteria

Run device, server, browser, migration, compatibility and release checks. Report observed results and outstanding physical device checks.

## Verification

Signed in using the iPad’s on-screen keyboard and tested VoiceOver confirmation
on iPhone and iPad Simulators. All 51 native tests passed on four destinations.
Rehearsed upgrade and recovery with disposable data. The integration PR includes
results and captures. The [release guide](../ios/Release.md) lists outstanding
checks for signed builds on physical devices, iOS 17 and distribution.
