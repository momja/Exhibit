/* Gallery theme pilot (mct-4egj): the browser preference helpers and the
 * Settings control's contract. The helpers are pure; the controller is driven
 * over the shipped bytes like the other page scripts, with the radios and
 * status faked and apiFetch answering from a queue. */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const helpersURL = new URL('../../internal/api/assets/gallery/gallery-theme.js', import.meta.url);
const controllerURL = new URL('../../internal/api/assets/gallery/gallery-theme-controller.js', import.meta.url);

test('gallery theme helpers parse, normalize and echo the cookie', async () => {
  const helpers = await import(helpersURL);
  assert.equal(helpers.parseGalleryThemeCookie(''), 'folio');
  assert.equal(helpers.parseGalleryThemeCookie('other=1'), 'folio');
  assert.equal(helpers.parseGalleryThemeCookie('exhibit_gallery_theme=studio'), 'studio');
  assert.equal(helpers.parseGalleryThemeCookie('a=1; exhibit_gallery_theme=studio; b=2'), 'studio');
  assert.equal(helpers.parseGalleryThemeCookie('exhibit_gallery_theme=folio'), 'folio');
  assert.equal(helpers.parseGalleryThemeCookie('exhibit_gallery_theme=poster'), 'folio');
  assert.equal(helpers.normalizeGalleryTheme('studio'), 'studio');
  assert.equal(helpers.normalizeGalleryTheme('anything'), 'folio');
  const cookie = helpers.galleryThemeCookieString('studio');
  assert.match(cookie, /^exhibit_gallery_theme=studio; Path=\/; Max-Age=31536000; SameSite=Lax$/);
  assert.ok(!cookie.includes('Domain='), 'host-only: no Domain attribute');
  const root = { value: null, setAttribute(k, v) { this.value = [k, v]; } };
  assert.equal(helpers.applyGalleryTheme('studio', root), 'studio');
  assert.deepEqual(root.value, ['data-gallery-theme', 'studio']);
  assert.equal(helpers.applyGalleryTheme('bogus', root), 'folio');
  assert.deepEqual(root.value, ['data-gallery-theme', 'folio']);
});

/* A Settings appearance control: two native radios and a status region. The
 * fake document root stands in for <html>; testdom's document stub has no
 * documentElement, so the harness supplies one. */
async function setup({ apiResponses = [], rootTheme = 'folio' } = {}) {
  const calls = [];
  const queue = [...apiResponses];
  const root = {
    theme: rootTheme,
    getAttribute(name) { return name === 'data-gallery-theme' ? this.theme : null; },
    setAttribute(name, value) { if (name === 'data-gallery-theme') this.theme = value; },
  };
  const page = loadPageScript([], {
    apiFetch: async (path, options = {}) => {
      calls.push({ path, method: options.method || 'GET', body: options.body ? JSON.parse(options.body) : null });
      const queued = queue.shift();
      if (queued) return queued;
      return new Response(null, { status: 204 });
    },
  });
  page.document.documentElement = root;
  page.document.cookie = '';
  const { default: GalleryThemeController } = await page.loadModule(fileURLToPath(controllerURL));
  const controller = Object.create(GalleryThemeController.prototype);
  const folio = { value: 'folio', checked: false, attrs: {}, getAttribute(k) { return this.attrs[k] ?? null; }, setAttribute(k, v) { this.attrs[k] = v; }, removeAttribute(k) { delete this.attrs[k]; } };
  const studio = { value: 'studio', checked: false, attrs: {}, getAttribute(k) { return this.attrs[k] ?? null; }, setAttribute(k, v) { this.attrs[k] = v; }, removeAttribute(k) { delete this.attrs[k]; } };
  // Stimulus owns `element` as a getter-only binding; the harness provides
  // the connected root the way the framework would.
  Object.defineProperty(controller, 'element', { value: { isConnected: true }, configurable: true });
  Object.assign(controller, {
    optionTargets: [folio, studio],
    statusTarget: page.byId('gallery-theme-status'),
    hasStatusTarget: true,
  });
  return { calls, page, root, controller, folio, studio };
}

test('connecting syncs the radios to the document theme', async () => {
  const { controller, folio, studio } = await setup({ rootTheme: 'studio' });
  controller.connect();
  assert.equal(studio.checked, true);
  assert.equal(folio.checked, false);
});

test('changing theme posts the preference and applies it instantly', async () => {
  const { calls, controller, root, folio, studio } = await setup({ rootTheme: 'folio' });
  controller.connect();
  assert.equal(folio.checked, true);
  await controller.change({ target: { value: 'studio' } });
  assert.deepEqual(calls, [{ path: '/api/gallery-theme', method: 'POST', body: { theme: 'studio' } }]);
  assert.equal(root.theme, 'studio');
  assert.equal(studio.checked, true);
  assert.equal(folio.checked, false);
  assert.match(controller.statusTarget.textContent, /Studio applied/);
});

test('a failed save keeps the previous theme and reports the error', async () => {
  const { calls, controller, root, folio, studio } = await setup({
    rootTheme: 'folio',
    apiResponses: [new Response('nope', { status: 500 })],
  });
  controller.connect();
  await controller.change({ target: { value: 'studio' } });
  assert.equal(calls.length, 1);
  assert.equal(root.theme, 'folio');
  assert.equal(folio.checked, true);
  assert.equal(studio.checked, false);
  assert.match(controller.statusTarget.textContent, /nope/);
});
