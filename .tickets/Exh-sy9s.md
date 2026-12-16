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

Keep the default address out of sign-in, account and consent screens.
Only users choosing self-hosting should need to see a server address.
Keep the verified issuer available on demand in the browser.

## Verification

All 53 unit tests and 4 UI tests passed on each of four iPhone and iPad
Simulators running 26.0 and 27.2, with no skips. Checked English and
large-type Spanish with accessibility audits. Submitted a custom address
with the iPad keyboard and verified that Go kept the field on one line
and Back cleared the address and error.

Tested both sign-in choices against the same disposable HTTPS site.
Only the self-hosted account showed its server in Settings. Checked
cancellation, the pairing prompt, privacy, chat and widget approval.
Installing an unset build preserved the hosted account. Revoking its
grant offered sign-in again without asking for an address. The browser
test checks keyboard access to the verified issuer and room for both
decisions above the compact sign-in toolbar.

Checked the workflow steps with synthetic inputs, the Release Simulator
packages and unsigned archives. Only the manually configured app carried
a website. No live secret was set. The
[iOS guide](../ios/README.md#default-sign-in-website)
covers configuration. Signing and physical-device verification remain
[release steps](../ios/Release.md).
