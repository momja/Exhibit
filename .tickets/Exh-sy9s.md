---
id: Exh-sy9s
status: closed
deps: [Exh-mpr5]
links: []
created: 2026-12-15T16:17:54Z
type: feature
priority: 2
assignee: Max Omdal
tags: [ios, onboarding]
---
# Default iOS sign-in to the configured Exhibit website

Supply a website through build configuration. Let people sign in directly and put custom server entry under Advanced.

## Acceptance Criteria

Test a configured website, an unconfigured build, custom HTTPS servers, cancellation, and protection of existing enrollments. Use GitHub Actions Secrets only and leave the default unset for now.

## Verification

All 56 tests passed on each of four iPhone and iPad Simulators across
26.0 and 27.2. Repeated the Spanish accessibility audit and full suite
after a first-boot notification covered the screen. No checks were skipped.
Verified rapid entry, Go and restoring the default with the keyboard open.
Tested cancellation, the pairing prompt and browser sign-in with local
HTTPS servers. Updating to a build without a default preserved the account
and server until sign-out.

Checked the workflow with synthetic inputs, the Release Simulator packages
and unsigned archives. Only the manually configured app carried a website.
No live secret was set. The [iOS guide](../ios/README.md#default-sign-in-website)
covers configuration. Signing and physical-device verification remain
[release steps](../ios/Release.md).
