---
id: Exh-fsg7
status: open
deps: []
links: [av-cjkw]
created: 2026-12-22T23:17:59Z
type: feature
priority: 3
assignee: Max Omdal
tags: [ios, pwa]
---
# Open Exhibit links in the installed app instead of a browser tab

Someone who has Exhibit installed expects an Exhibit link to open there, not in a new browser tab. On iPhone and iPad this needs the native app: iOS gives sites saved to the Home Screen no way to receive links.

**Blocked until the iOS app is ready** (Max, 2026-12-22). Before this starts:

- The app has to be worth landing in. Today `ios/App/ToolView.swift` shows the widget preview, history and an "Open artifact in browser" link, but never the artifact itself. Sending links there would add a tap compared with opening the browser directly.
- There has to be a build signed by a paid Apple Developer team with the Associated Domains capability. There is no team yet, and CI archives are unsigned.

## Design

Starting points, not decisions:

- Server: serve `/.well-known/apple-app-site-association` on the app origin, public and without a redirect, only when the operator configures the app identifier (team ID + bundle ID). It must not fall under the login gate; see `publicPathPrefixes` in `internal/api/middleware.go`.
- App: add the `applinks:` entitlement. Its domains are fixed at build time, so it covers the website set by `EXHIBIT_WEBSITE_URL` and not an arbitrary self-hosted address entered under Advanced.
- Routing: `ExhibitRoute` accepts only `com.momja.exhibit:` links to widget placements. Artifact links need their own route, accepted only when the origin matches the enrolled account.
- Claim only paths the app can show. Leave sign-in (`/auth/`, `/mobile/authorize`), `/mobile/open/`, settings and connector callbacks in the browser. "Open artifact in browser" must still reach the browser.

Open questions:

- Does the app run the artifact in a web view? That reverses the documented choice in `ios/Release.md` to open full HTML in the external browser, needs a website session inside the app, and reopens App Review guidelines 2.5.2 and 4.7.
- What happens to `/s/<id>` share links, whose public view redirects to the render origin?
- Which account wins when the link belongs to a library the app is not signed in to?

Installed web apps, from documentation and not tested against Exhibit: Chrome 139+ on Windows, Mac and Linux sends in-scope links to an installed app by default, and macOS Sequoia does so for links opened outside the browser. `internal/api/manifest.go` sets no `id`, `scope` or `launch_handler`; check whether declaring them improves anything, without navigating away from unsaved work in an open window.
- https://developer.chrome.com/docs/capabilities/pwa-navigation-management
- https://webkit.org/blog/15865/webkit-features-in-safari-18-0/

## Acceptance Criteria

1. On a real device with a signed build, tapping an artifact link in another app opens that artifact in Exhibit, from both a cold launch and a running app.
2. Without the app installed, the same link opens in the browser as it does now.
3. A signed-out app, a different account, or an artifact the account cannot read gives a clear way forward, including opening the link in the browser, and reveals nothing about the artifact.
4. Sign-in, widget handoff and "Open artifact in browser" still work and do not loop back into the app.
5. A server with no app identifier configured serves no association file.
6. Link behaviour of the installed web app is checked on desktop Chrome, macOS Safari and Android Chrome, and the results are recorded here.
7. The docs cover the server setting, the build setting and the self-hosted limitation.

