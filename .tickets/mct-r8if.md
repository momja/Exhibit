---
id: mct-r8if
status: closed
deps: []
links: []
created: 2026-12-01T06:17:27Z
type: feature
priority: 2
assignee: Max Omdal
---
# Share artifact links with approved people and native share sheets

Expose the sign-in-protected artifact URL for people with access. Offer native link sharing on supported browsers for both recipient and public links while retaining copy controls.

The share panel hands out one link. With Public view off it is the artifact URL. With it on it is the public link, whose share ID is the only public credential. The artifact ID never becomes one, because every served page contains it and it cannot be rotated. When the instance has a login, the public link is `APP_ORIGIN/s/:id`. That route sends an owner or grantee who is signed in to their artifact page. It asks a browser whose sign-in has lapsed whether to sign in, and sends everyone else to the render-origin public view. Without a login, the panel hands out the render-origin URL.

## Acceptance Criteria

Owners can copy and share the recipient URL with public sharing off. Sign-in, grants, and revocation still control access. Public links can also use the native share sheet.

`/artifacts/:id` never falls back to a public view. Replacing or turning off the public link cuts off everyone who holds only its URL. Revoking a person while Public view is on says they can still open the public link. Instances that authenticate at a proxy, or have no login, hand out a link that works for visitors without an account.
