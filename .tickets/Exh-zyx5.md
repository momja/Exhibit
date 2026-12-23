---
id: Exh-zyx5
status: closed
deps: []
links: []
created: 2026-12-23T03:45:20Z
type: bug
priority: 2
assignee: Max Omdal
tags: [ui, themes]
---
# Match Folio's dark artifacts to the app and preview both modes of every theme

Folio's dark artifact palette is warm brown while the app around it is navy, so an artifact on the default theme looks like it is using Kiln. The theme pickers also show only the current system appearance, so someone choosing a theme in light mode cannot see its dark mode.

## Acceptance Criteria

- Folio's dark artifact surfaces, text and borders match the app's dark palette; the gold accent stays.
- Every theme's artifact background and panel stay close to the app's in both modes, held by a test. Record the audit here.
- Library and artifact theme pickers show each theme's light and dark appearance together, whatever the system setting.
- Previews match the real page colors in both modes, held by a test. Works at 320px and on desktop.
- Artifact text pairs keep WCAG AA.


## Notes

**2026-12-23T03:45:29Z**

Audit of artifact surface/panel against app ground/panel, as OKLab distance x100. Folio dark 6.1/7.8, with the hue going from navy to brown: fix. Largest of the other 13 theme and mode pairs: Iris light 3.8, Iris dark 3.2, Kiln dark 2.9; all keep the app's hue and sit one step lighter, so they stay. Ink and accent match in every theme except small steps in Folio light ink, Studio, Tide dark and Kiln light, and Folio's deliberate gold accent. All artifact text pairs pass AA.

**2026-12-23T03:49:36Z**

Folio dark now equals the app's ground and panel. TestArtifactSurfacesMatchGallery caps surface distance at 4.5 for every theme; TestThemePreviewsMatchPalettes holds the thumbnail colors to the page palettes.
