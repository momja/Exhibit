// Rasterizes the brand artwork that internal/api/logo.go embeds into the PNGs
// the web app manifest, iOS home-screen tags and link previews need (av-emh4).
// The Go binary and this build step read the same files, so the vector artwork
// and the generated images can never drift apart.
import sharp from "sharp";
import { mkdirSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const artwork = (fileName) => path.join(here, "../../internal/api", fileName);
const outDir = path.join(here, "../../internal/api/assets/icons");

mkdirSync(outDir, { recursive: true });

const BACKGROUND = "#f1e9d6"; // paper: tokens.css --color-ground, and the manifest's background_color/theme_color

// The mark is 64 units square, and the brand guide keeps 14 of them clear on
// every side.
const MARK_WITH_CLEAR_SPACE = 64 / (64 + 2 * 14);

// Android may crop a maskable icon to a centered circle 80% of its width
// (web.dev/maskable-icon). This is the largest square inside that circle.
const MARK_IN_SAFE_ZONE = 0.8 / Math.SQRT2;

// The wordmark lockup, as a fraction of the preview card's width.
const LOCKUP_ON_CARD = 0.6;

async function renderOnPaper(fileName, svgFile, widthFraction, width, height = width) {
  const svg = artwork(svgFile);
  const contentWidth = Math.round(width * widthFraction);
  // Draw the vector at its final size instead of scaling a smaller raster up.
  const { width: naturalWidth, density } = await sharp(svg).metadata();
  const content = await sharp(svg, { density: (density * contentWidth) / naturalWidth })
    .resize({ width: contentWidth })
    .png()
    .toBuffer();
  await sharp({ create: { width, height, channels: 3, background: BACKGROUND } })
    .composite([{ input: content, gravity: "center" }])
    .png()
    .toFile(path.join(outDir, fileName));
}

await renderOnPaper("apple-touch-icon-180.png", "logo-mark.svg", MARK_WITH_CLEAR_SPACE, 180);
await renderOnPaper("icon-192.png", "logo-mark.svg", MARK_WITH_CLEAR_SPACE, 192);
await renderOnPaper("icon-512.png", "logo-mark.svg", MARK_WITH_CLEAR_SPACE, 512);
await renderOnPaper("icon-512-maskable.png", "logo-mark.svg", MARK_IN_SAFE_ZONE, 512);

// The link-preview image every share falls back to (av-rclm): when the
// instance runs no snapshot browser, when a snapshot fails, and for every link
// that does not resolve to a live share. The same size as a widget snapshot
// (ImageWidth x ImageHeight in internal/ogsnap), so a preview card keeps its
// shape whichever image it gets.
await renderOnPaper("og-default.png", "logo.svg", LOCKUP_ON_CARD, 1056, 528);

console.log("Rendered PWA icons ->", path.relative(process.cwd(), outDir));
