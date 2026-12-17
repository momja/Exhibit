/* Exh-s8yu — the baked, boiling working indicators: Modify's brush and the edit
 * page's sparkle. The bake is a build step, so what matters is that it is one:
 * the same pinned source gives the same bytes on every run, in any process, and
 * each embedded asset is that output rather than something left over from an
 * older build.
 */
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { execFileSync } from "node:child_process";
import { gzipSync } from "node:zlib";
import { fileURLToPath } from "node:url";
import { bakeBoil, PAINT_BRUSH_SOURCE, SPARKLE_SOURCE } from "./boil.mjs";

const icons = [
  {
    name: "paint-brush-household",
    source: readFileSync(PAINT_BRUSH_SOURCE, "utf8"),
    embedded: fileURLToPath(new URL("../../internal/api/assets/phosphor/paint-brush-household-boil.svg", import.meta.url)),
    contours: 3,
  },
  {
    name: "sparkle",
    source: readFileSync(SPARKLE_SOURCE, "utf8"),
    embedded: fileURLToPath(new URL("../../internal/api/assets/phosphor/sparkle-boil.svg", import.meta.url)),
    contours: 4,
  },
];

for (const { name, source, embedded, contours } of icons) {
  test(`${name}: baking twice gives identical bytes`, () => {
    assert.equal(bakeBoil(source), bakeBoil(source));
  });

  test(`${name}: a separate process bakes the same bytes`, () => {
    // A fresh process has no state left over from an earlier bake in this one.
    const model = new URL("./boil.mjs", import.meta.url).href;
    const sourceName = name === "sparkle" ? "SPARKLE_SOURCE" : "PAINT_BRUSH_SOURCE";
    const out = execFileSync(process.execPath, ["--input-type=module", "-e", `
      import { readFileSync } from "node:fs";
      import { bakeBoil, ${sourceName} } from ${JSON.stringify(model)};
      process.stdout.write(bakeBoil(readFileSync(${sourceName}, "utf8")));
    `], { encoding: "utf8" });
    assert.equal(out, bakeBoil(source));
  });

  test(`${name}: the embedded asset is what the build bakes today`, () => {
    let built;
    try { built = readFileSync(embedded, "utf8"); } catch {
      assert.fail(`${embedded} is missing: run make assets`);
    }
    assert.equal(built, bakeBoil(source), "stale embedded asset: run make assets");
  });

  test(`${name}: the SVG is a filmstrip of three distinct frames and nothing else`, () => {
    const svg = bakeBoil(source);
    assert.match(svg, /^<svg [^>]*class="boil"[^>]*><g class="boil-strip"><path /);
    assert.match(svg, /viewBox="0 0 256 256"/);
    assert.match(svg, /fill="currentColor"/);
    assert.match(svg, /aria-hidden="true"/);
    const frames = [...svg.matchAll(/<path class="f (f\d)" d="([^"]+)"\/>/g)];
    assert.deepEqual(frames.map((m) => m[1]), ["f1", "f2", "f3"]);
    assert.equal(new Set(frames.map((m) => m[2])).size, 3, "every frame is its own drawing");
    frames.forEach(([, frameName, d], k) => {
      assert.equal(d.match(/M/g).length, contours);
      assert.match(d, /^(M-?\d+(\.\d)? -?\d+(\.\d)?l[-\d. ]+z)+$/, "relative path data at one decimal");
      // Each frame stays inside its own 256-unit cell, so the viewBox that
      // shows one cell never shows a sliver of a neighbour.
      const [minX, maxX, minY, maxY] = extent(d);
      assert.ok(minX > k * 256 && maxX < (k + 1) * 256, `${frameName} x ${minX}..${maxX} is outside cell ${k}`);
      assert.ok(minY > 0 && maxY < 256, `${frameName} y ${minY}..${maxY}`);
    });
    // Inline in the page, a <style> would apply to the whole document; which
    // frame shows is components.css's business.
    assert.doesNotMatch(svg, /<style|<script|<image/);
  });

  test(`${name}: the asset stays within its 2 KB gzipped budget`, () => {
    const gz = gzipSync(bakeBoil(source), { level: 9 }).length;
    assert.ok(gz <= 2048, `${gz} bytes gzipped`);
  });
}

// The absolute extent of relative path data: M x y, then l steps, per contour.
function extent(d) {
  const xs = [], ys = [];
  for (const [, start, steps] of d.matchAll(/M([^l]+)l([^z]+)z/g)) {
    let [x, y] = start.trim().split(" ").map(Number);
    xs.push(x); ys.push(y);
    const n = steps.trim().split(" ").map(Number);
    for (let i = 0; i < n.length; i += 2) { x += n[i]; y += n[i + 1]; xs.push(x); ys.push(y); }
  }
  return [Math.min(...xs), Math.max(...xs), Math.min(...ys), Math.max(...ys)];
}

test("a source that is not a 256-unit Phosphor drawing is refused", () => {
  assert.throws(() => bakeBoil('<svg viewBox="0 0 24 24"><path d="M0 0h24v24z"/></svg>'), /256-unit/);
  assert.throws(() => bakeBoil('<svg viewBox="0 0 256 256"></svg>'), /no path data/);
});
