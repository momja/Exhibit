---
id: Exh-3uiw
status: open
deps: []
links: []
created: 2026-12-20T23:14:13Z
type: bug
priority: 2
assignee: Max Omdal
tags: [auth, clerk]
---
# Requests outside api.js do not name the page's account

Since Exh-3qkq, a hosted page names the Clerk user the server rendered it for (<meta name="clerk-session-user">), and every request made through its API client (web/gallery/api.js: apiFetch, apiStateFetch, apiStateStream) carries that user in X-Exhibit-Session-User. The Clerk middleware refuses a request whose session is anyone else's, so a page left open after another tab signed in as someone else cannot act as them, and a lapsed cookie is renewed as the page's user.

Other request paths do not go through api.js and carry the cookie alone, so after an account switch in another tab they act as whoever the cookie names now, and a lapsed cookie is not renewed:

- viewerFetch (web/gallery/api-module.js) calls fetch directly. It serves stars, opened, inference and its consent, connections and connection data, relay grants and schedules.
- The Connections page (internal/api/templates/connections.tmpl) does not include clerkScripts, so it names no user even through api.js.
- htmx navigation (gallery-controller.js, galleryspaces.tmpl) can swap another account's gallery into a page shell rendered for the first.
- The OAuth consent form (oauth.tmpl, oauth.go) posts as plain HTML, and the grant goes to whoever is signed in at submission, which may not be the account shown. mobile_consent.go already binds consent to the account shown.

Found in the Codex review of PR #381 (Exh-3qkq, round 7). Not changed there: these paths predate that PR, which sends nothing again through them.

## Design

Route viewerFetch through api.js's transport (send/fetchRenewingSession), keeping its path allowlist and recipient rules, so it names the page user and renews like apiFetch. Include clerkScripts on the Connections page. Send X-Exhibit-Session-User on htmx requests from the page user (an htmx:configRequest hook) and answer a mismatch with HX-Refresh so the page reloads as the current account. Bind OAuth consent to the account shown, as mobile consent does.

## Acceptance Criteria

- With a page rendered for A and the cookie now B's, starring an artifact, a connection change and an inference consent are not sent (or are refused as a session change), and nothing is written for B.
- The Connections page names its user.
- An htmx navigation after an account switch reloads the page instead of swapping in B's content.
- OAuth consent approved after an account switch is refused rather than granted for the other account.
- A lapsed cookie on these paths renews as the page's user, as api.js does.

