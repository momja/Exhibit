---
id: av-cjkw
status: open
deps: []
links: [Exh-fsg7]
created: 2026-08-04T04:19:11Z
type: epic
priority: 2
assignee: Max Omdal
tags: [ui, mobile, pwa, frontend, epic]
---
# Mobile PWA polish — home-screen install, standalone chrome, no pinch-zoom

Make the app-origin gallery UI installable and feel native when added to a mobile home screen (iOS Safari primarily, Android Chrome as a secondary beneficiary of the same manifest). Three concrete asks: (1) the existing compiled-in logo becomes the home-screen icon, (2) the browser chrome (Safari's URL bar/toolbar) is hidden when launched from the home screen via standalone display mode, (3) ~~pinch-to-zoom is disabled on the app's own pages so it behaves like a native app rather than a webpage~~. Scope is the app origin only — gallery, detail, edit, new, notfound. The render origin (RENDER_ORIGIN, where artifact bodies execute per docs/architecture.md §3.2) is explicitly out of scope: artifacts are visitor-authored documents, and their own viewport/zoom behavior is theirs to control, not ours to override.

**Revised (PR #89 review):** asks (1) and (2) shipped as scoped. Ask (3), pinch-to-zoom disabling, was reverted after review — `maximum-scale=1,user-scalable=no` fails WCAG 1.4.4 (Resize Text), removing pinch-zoom for low-vision users with no alternate text-scaling affordance, and iOS 10+ ignores the directive anyway so it never reliably delivered the intended behavior either. Pinch-to-zoom stays enabled on app-origin pages; see [[av-s9ti]].

**Revised again ([[av-3qmf]]):** ask (3) is closed for good, and not by doing it. Scoping the pinch-disable to a home-screen launch was attempted ([[av-8zqr]]) and withdrawn before merge, because the behaviour that actually prompted the ask was never the pinch: focusing a form field on iOS zooms the page in and leaves it there, because the fields were under 16px. av-3qmf fixes that in the type scale. Pinch-to-zoom stays enabled everywhere — there is nothing left for ask (3) to solve.

## Design

Standard web PWA primitives, no framework: a manifest.json served from the app origin, PNG icons rendered at build time from the existing compiled-in SVG logo (internal/api/logo.go), apple-* meta tags for iOS (which does not read manifest.json display mode the way Android does). ~~and a viewport meta tag change (maximum-scale=1, user-scalable=no) applied only to the html/template pages under internal/api/templates/ that serve the app shell — never to the render surface's served artifact documents.~~ (reverted, see above). Icon generation should live in the existing Node/esbuild asset-build pipeline (docs/build_assets.md) alongside the Phosphor icon vendoring, not as a new build system.

## Acceptance Criteria

1. A manifest.json is served from the app origin with name, short_name, icons (192, 512, and maskable variants), theme_color, background_color, display: standalone, and start_url. 2. iOS 'Add to Home Screen' uses the app logo as the home-screen icon (apple-touch-icon present at the sizes iOS expects). 3. Launching from the iOS home screen opens without Safari's URL bar/toolbar (apple-mobile-web-app-capable + status-bar-style set; display: standalone honored on Android). 4. ~~Pinch-to-zoom is disabled on app-origin pages (gallery, detail, edit, new, notfound) via the viewport meta tag.~~ Superseded — pinch-to-zoom is intentionally left enabled for accessibility (WCAG 1.4.4). 5. The render origin's artifact documents are unmodified — no manifest, no apple-* tags, no viewport changes there. 6. Icons are generated from the single existing logo source (internal/api/logo.go), not a separately maintained asset, so the two never drift. 7. Verified on an actual iOS Safari 'Add to Home Screen' — home screen icon and standalone launch (no chrome) confirmed on-device or via simulator screenshot.

