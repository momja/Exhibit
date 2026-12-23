# Jigsmith brand guide

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="jigsmith-logo-dark.svg">
  <img src="jigsmith-logo.svg" alt="Jigsmith logo" width="480">
</picture>

Jigsmith is an open-source, self-hosted platform for creating, running and sharing single-file HTML/JS web apps.

The mark is a composition of color blocks in the spirit of Mondrian. Two of them are joined by a dovetail: separate pieces, made to fit.

## Logo versions

| Version | Light background | Dark background | Use it for |
|---|---|---|---|
| Lockup (mark and name) | `jigsmith-logo.svg` | `jigsmith-logo-dark.svg` | Website header, README, slides. The default. |
| Mark alone | `jigsmith-mark.svg` | `jigsmith-mark-dark.svg` | Avatars and app icons, or where the name is already on screen. |
| Favicon | `jigsmith-favicon.svg` | same file | Browser tabs, at 16 and 32 px. |

The favicon is redrawn on a 16 px grid so its edges stay sharp. It switches to the dark colors by itself.

## Construction

<img src="guide-construction.svg" alt="The mark on a 64 unit grid with its measurements" width="640">

- The left column is 40 units, the right column 21, and every seam 3.
- The tail hangs from the top-left block into the bottom-left block.
- The joint always points down.

## Clear space and size

<img src="guide-clear-space.svg" alt="Clear space around the lockup" width="760">

Keep **x** clear on every side, where x is the height of the top-right block (14 of the mark's 64 units).

| Asset | Smallest size |
|---|---|
| Lockup | 120 px wide |
| Mark | 48 px. Below that, use the favicon. |
| Favicon | 16 px. Scale it in whole multiples (16, 32). |

## Color

Colors come from the Jigsmith code. The logo has its own pigments, and the interface has its own tokens.

<img src="guide-colors.svg" alt="Logo pigments and page surface colors" width="756">

### Logo pigments

Source: `internal/color/brand.go`. Use these for the logo and artifact icons.

| Name | Code name | Hex | Role in the logo |
|---|---|---|---|
| Red | `BrandRed` | `#d9432b` | Top-left block and tail |
| Yellow | `BrandYellow` | `#f2b63c` | Bottom-left block with the socket |
| Blue | `BrandBlue` | `#2f6fc4` | Bottom-right block |
| Ink | `BrandInk` | `#1f2a1c` | Top-right block and name, on light |
| Cream | `BrandWhite` | `#f6efdc` | Replaces Ink on dark |

### Interface colors

Source: `web/gallery/tokens.css`, which is the full list. Take colors from the tokens, never as literal values.

| Token | Light | Dark | Use |
|---|---|---|---|
| `--color-ground` | `#f1e9d6` | `#14182e` | Page background |
| `--color-panel` | `#fbf7ec` | `#1d2240` | Cards, header, dialogs |
| `--color-ink` | `#1f2a1c` | `#efe8d6` | Main text |
| `--color-muted` | `#5a6453` | `#a09b8d` | Secondary text |
| `--brand-blue` | `#1f2a1c` | `#efe8d6` | Accent: buttons, icons, focus |
| `--brand-blue-hover` | `#3f503a` | `#bab29b` | Accent on hover |
| `--color-link` | `#2e5482` | `#9db6d6` | Links inside text, underlined |
| `--color-border` | `#cfc4a6` | `#3d4472` | Quiet borders |

`--brand-blue` is the accent's name in the code. Its value is ink on light and cream on dark, not the logo's blue.

### Tag colors

Source: `internal/color/tag.go`. These are the presets; people can also enter their own.

| Gray (default) | Red | Amber | Green | Teal | Blue | Violet | Pink |
|---|---|---|---|---|---|---|---|
| `#6B7280` | `#B86562` | `#AB7B3E` | `#377A64` | `#42838C` | `#527CB0` | `#8470AC` | `#AC6F92` |

## Typography

| Use | Typeface |
|---|---|
| Wordmark | Schibsted Grotesk 700 |
| Page headline, one per page | Fraunces 600 (`opsz` 72, `SOFT` 100, `WONK` 0) |
| Body and interface | Schibsted Grotesk, 400 to 800 |

```css
--font-sans: "Schibsted Grotesk", system-ui, -apple-system, "Segoe UI", Roboto, sans-serif;
--font-display: Fraunces, Georgia, serif;
```

The app serves both fonts itself (`web/fonts`). Both are under the SIL Open Font License. Code keeps its own monospace stacks.

The logo files hold the name as outlines, so they need no font installed. Do not retype the wordmark. Write **Jigsmith** with a capital J.

## Artifact icons

Each artifact gets its own version of the mark, colored by its tags, on an ink frame.

<img src="guide-artifact-icons.svg" alt="Artifact icons with three, two, one and no tags" width="720">

- The first tag colors the top-left block, the second the bottom-right, the third the bottom-left.
- Only the first three tags count.
- A block with no tag stays cream.
- An artifact with no tags at all uses the logo pigments.
- The top-right block is always cream.
- The shape never changes: no mirroring or rotating.

These are the color rules in `internal/artifacticon/icon.go`, applied to the Jigsmith shape.

## Motion

<img src="jigsmith-mark-animated.svg" alt="The mark's dovetail lifting apart and tapping back together" width="240">

A six-second loop: the red piece lifts out, slides clear of the socket, returns and taps home. The right column shifts while it is out.

- Files: `jigsmith-logo-animated.svg` and `jigsmith-mark-animated.svg`. They need no JavaScript.
- Use it for a landing page, loading screen or talk slide, one per view.
- Keep it out of navigation bars, favicons and the space beside long text.
- It holds still when the viewer has reduced motion turned on.
- Both files follow the system's light or dark setting.

## Do not

- Recolor the main logo. Tag colors belong to artifact icons only.
- Use the logo pigments for text or buttons. The interface has its own tokens.
- Rotate, mirror or stretch the mark.
- Close the seams or change their width.
- Add outlines, gradients or shadows. The ink frame on artifact icons and the lift shadow in the animation are the exceptions.
- Use a light-background file on a dark background, where the Ink block disappears.

## In a README

```html
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="jigsmith-logo-dark.svg">
  <img src="jigsmith-logo.svg" alt="Jigsmith" width="360">
</picture>
```
