// Keep the page and the browser’s light/dark toolbar tints in step after a save.
export function applyPageTheme(look, { chromeLight, chromeDark }) {
  document.documentElement.dataset.galleryTheme = look;
  for (const [scheme, color] of [['light', chromeLight], ['dark', chromeDark]]) {
    document.querySelector(`meta[name="theme-color"][media="(prefers-color-scheme: ${scheme})"]`).content = color;
  }
}
