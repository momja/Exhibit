// Run against the isolated e2e/server.mjs fixture only. Compare the same
// browser, viewport, sample and number of cards across two server builds.
import { chromium, request } from '@playwright/test';
import { readFile } from 'node:fs/promises';
import assert from 'node:assert/strict';

const mode = process.argv[2] || 'static';
assert(['static', 'mixed', 'live'].includes(mode));
const gallery = process.env.GALLERY_PATH || '/search';
assert(['/', '/search'].includes(gallery));
const navigation = process.env.GALLERY_NAVIGATION || 'independent';
assert(['independent', 'repeat'].includes(navigation));
const browser = await chromium.launch();
const fixtures = [];
async function fixture(name, port) {
  const origin = 'http://127.0.0.1:' + Number(port);
  const api = await request.newContext({
    baseURL: origin, extraHTTPHeaders: { Authorization: 'Bearer jigsmith-e2e-only-token' },
  });
  const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  const ids = [];
  const subject = { name, origin, api, ids, context, times: [], paints: [] };
  fixtures.push(subject);
  const login = await context.request.post(origin + '/auth/local', {
    form: { username: 'admin', password: 'changeme', next: '/' },
  });
  assert(login.ok());
  const sample = name => readFile(new URL('../dev/samples/' + name + '/widget.html', import.meta.url), 'utf8');
  const fixed = await sample('mortgage-calculator');
  const live = await sample('run-tracker');
  for (let i = 0; i < 24; i++) {
    const title = ({ live: 'Run Log ', static: 'Mortgage Calculator ', mixed: 'Sample ' })[mode] + (i + 1);
    const created = await api.post('/api/artifacts', { data: { title, body: '<p>Sample</p>' } });
    assert.equal(created.status(), 201, await created.text());
    const result = await created.json();
    const { id } = result.artifact ?? result;
    ids.push(id);
    if (gallery === '/') {
      const starred = await api.put('/api/artifacts/' + id + '/starred', { data: { starred: true } });
      assert.equal(starred.status(), 204, await starred.text());
    }
  }
  // Second-resolution creation times can tie. Assign the mix in gallery
  // order so the same number of each type appears above the fold.
  const listed = await (await api.get('/api/artifacts')).json();
  assert.deepEqual(new Set(listed.map(a => a.id)), new Set(ids), 'expected an isolated, empty fixture');
  for (const [i, { id }] of listed.entries()) {
    const dynamic = mode === 'live' || (mode === 'mixed' && i % 2 === 1);
    const saved = await api.put('/api/artifacts/' + id + '/widget', { data: { body: dynamic ? live : fixed } });
    assert.equal(saved.status(), 200, await saved.text());
  }

  await context.addInitScript(() => {
    // Playwright also runs init scripts inside every embedded document.
    // Measure only the gallery and leave guest frame timing untouched.
    if (window !== window.top) return;
    window.galleryPaint = new Promise(resolve => {
      async function check() {
        const wells = [...document.querySelectorAll('[data-gallery-widget]')];
        const visible = wells.filter(w => w.getBoundingClientRect().top < innerHeight);
        if (wells.length === 24 && visible.length && visible.every(w => {
          const image = w.querySelector('img.card-widget-image');
          return image ? image.complete && image.naturalWidth > 0 : w.querySelector('.widget-ready');
        })) {
          const images = visible.flatMap(w => [...w.querySelectorAll('img.card-widget-image')]);
          try {
            await Promise.all(images.map(image => image.decode()));
          } catch {
            return resolve({ error: 'glance image failed to decode' });
          }
          // One more animation frame allows a paint after the last ready tile.
          requestAnimationFrame(() => resolve({
            ms: Math.round(performance.now()), visible: visible.length,
            images: images.length,
          }));
        } else if (performance.now() > 10000) resolve({ error: 'missing or failed previews' });
        else requestAnimationFrame(check);
      }
      requestAnimationFrame(check);
    });
  });
}

try {
  if (process.env.BASELINE_PORT) await fixture('baseline', process.env.BASELINE_PORT);
  await fixture('candidate', process.env.JIGSMITH_E2E_APP_PORT || 18080);
  const runs = Number(process.env.RUNS || 11);
  assert(Number.isInteger(runs) && runs > 0);
  let visibleCount;
  for (let i = 0; i <= runs; i++) {
    for (const subject of i % 2 ? fixtures : fixtures.toReversed()) {
      const { name, context, origin, times, paints } = subject;
      // Keep the authenticated session and resource cache warm in both modes.
      // Independent visits discard the old renderer. Repeat visits deliberately
      // keep it alive to expose the cost of rapid successive navigations.
      const page = subject.page ??= await context.newPage();
      await page.bringToFront();
      await page.goto(origin + gallery, { waitUntil: 'commit' });
      const result = await page.evaluate(() => window.galleryPaint);
      assert(!result.error, result.error);
      visibleCount ??= result.visible;
      assert.equal(result.visible, visibleCount, 'viewport changed across samples');
      const expected = name === 'baseline' || mode === 'live' ? 0 : mode === 'mixed' ? Math.ceil(result.visible / 2) : result.visible;
      assert.equal(result.images, expected, 'unexpected renderer or card mix');
      // Paint timing entries arrive asynchronously, sometimes after all
      // eager images have decoded. Never count a completion before FCP.
      const fcp = await page.waitForFunction(() => performance.getEntriesByName('first-contentful-paint')[0]?.startTime);
      result.fcp = await fcp.jsonValue();
      await fcp.dispose();
      result.ms = Math.max(result.ms, result.fcp);
      console.log(name, i || 'warmup', result);
      if (i) {
        times.push(result.ms);
        paints.push(result.fcp);
      } else if (process.env.SCREENSHOTS) {
        await page.screenshot({ path: process.env.SCREENSHOTS + '/' + name + '-' + mode + '.png' });
      }
      if (navigation === 'repeat') {
        await page.goto('about:blank');
      } else {
        await page.close();
        subject.page = undefined;
      }
    }
  }
  const median = values => values.sort((a, b) => a - b)[Math.floor(values.length / 2)];
  for (const { name, times, paints } of fixtures) {
    console.log(browser.version(), gallery, navigation, mode, name, 'median ms', median(times), 'shell FCP', median(paints));
  }
} finally {
  await browser.close();
  for (const { ids, api } of fixtures) {
    for (const id of ids) await api.delete('/api/artifacts/' + id);
    await api.dispose();
  }
}
