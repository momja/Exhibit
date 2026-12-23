---
id: Exh-f50x
status: open
deps: [Exh-numw, Exh-imom, mct-7eyd]
links: []
created: 2026-07-11T05:02:43Z
type: task
priority: 2
assignee: Max Omdal
parent: Exh-avau
---
# Embed, publish and verify the static Jigsmith demo

Publish the generated files with the landing page deployment or to a dedicated static host it can frame. Put a titled responsive iframe and a standalone demo link in the hero. Configure host response headers to permit framing by the landing page, including nested artifact frames where applicable, and keep the embed isolated from signed-in Jigsmith. Document the manifest, one-command build, local preview, publish from the same Jigsmith revision, and rollback to the previous bundle. Use the existing landing page deployment pipeline where available.

## Acceptance

Exercise the deployed hero and standalone URL in a clean browser on desktop and mobile, with hover, touch and keyboard navigation. Confirm the gallery-to-viewer-to-gallery flow works from the deployment subpath, with no unexpected HTTP requests or broken links. Verify the artifact sandbox and outbound request restrictions. Check light and dark layouts, capture review screenshots, and verify the landing page works when the embed is unavailable.
