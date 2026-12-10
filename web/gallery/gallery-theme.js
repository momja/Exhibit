/* Gallery theme pilot (mct-4egj): browser preference helpers.
 *
 * The viewer's choice of Folio vs Studio is a per-browser preference,
 * independent of owner storage. The server persists it in a host-only cookie
 * (gallerytheme.go) and server-renders it onto <html>; these helpers are the
 * client half: read the cookie, write the cookie string the Settings control
 * hands the server, and flip the document attribute for an instant apply.
 * Pure functions with no DOM imports, so node tests them directly. */

export const GALLERY_THEME_COOKIE = 'exhibit_gallery_theme';

export const GALLERY_THEME_FOLIO = 'folio';

export const GALLERY_THEME_STUDIO = 'studio';

export function parseGalleryThemeCookie(cookieString) {
  const match = /(?:^|;\s*)exhibit_gallery_theme=(folio|studio)/.exec(cookieString || '');
  return match ? match[1] : GALLERY_THEME_FOLIO;
}

export function normalizeGalleryTheme(value) {
  return value === GALLERY_THEME_STUDIO ? GALLERY_THEME_STUDIO : GALLERY_THEME_FOLIO;
}

/* The Set-Cookie string the Settings control hands document.cookie on an
 * optimistic apply. Host-only (no Domain, so it never reaches the render
 * origin), one year, Lax. The server's POST /api/gallery-theme writes the
 * same value with the Secure flag the app origin needs; this is only the
 * instant local echo, reconciled on the next navigation. */
export function galleryThemeCookieString(theme) {
  return `${GALLERY_THEME_COOKIE}=${normalizeGalleryTheme(theme)}; Path=/; Max-Age=31536000; SameSite=Lax`;
}

export function applyGalleryTheme(theme, root) {
  const value = normalizeGalleryTheme(theme);
  if (root && typeof root.setAttribute === 'function') {
    root.setAttribute('data-gallery-theme', value);
  }
  return value;
}
