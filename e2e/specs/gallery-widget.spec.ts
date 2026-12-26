import type { Route } from '@playwright/test';
import { test, expect } from '../fixtures';

test('gallery keeps the themed panel until each widget document is ready', async ({ page, api, artifacts }) => {
  const { id } = await artifacts.create('<h1>Running tracker</h1>', 'Running tracker');
  const saved = await api.put(`/api/artifacts/${id}/widget`, {
    data: { body: '<style>:root{color-scheme:light dark}</style><p>1691 min</p><script>void 0</script>' },
  });
  expect(saved.ok(), await saved.text()).toBeTruthy();
  await page.setViewportSize({ width: 375, height: 667 });
  await page.emulateMedia({ colorScheme: 'dark' });
  const well = page.locator(`[data-href="/artifacts/${id}"] .card-widget`);
  const frame = well.locator('iframe');
  for (const initial of [true, false]) {
    const url = `**/w/${id}*`;
    const pending = Promise.withResolvers<Route>();
    await page.route(url, route => pending.resolve(route), { times: 1 });
    if (initial) {
      await page.goto('/search', { waitUntil: 'domcontentloaded' });
    } else {
      // Push the card past the gallery's unloading margin, then scroll back.
      await page.evaluate(() => {
        document.body.style.minHeight = '3000px';
        window.scrollTo(0, 2000);
      });
      await expect(frame).toHaveCount(0);
      await page.evaluate(() => window.scrollTo(0, 0));
    }
    const route = await pending.promise;
    await expect(frame).toHaveCSS('opacity', '0');
    await expect(well.locator('.card-widget-default')).toBeHidden();
    await route.continue();
    await expect(frame).toHaveCSS('opacity', '1');
    await expect(frame.contentFrame().locator('p')).toHaveText('1691 min');
  }
});

test('a static glance paints as an image and a later live edit gets a fresh sandbox', async ({ page, api, artifacts }) => {
  const { id } = await artifacts.create('<p>Calculator</p>', 'Calculator');
  const save = async (body: string) => {
    const result = await api.put(`/api/artifacts/${id}/widget`, { data: { body } });
    expect(result.ok(), await result.text()).toBeTruthy();
  };
  await save('<style>body{background:#123456;color:white}</style><p>42</p>');
  const well = page.locator(`[data-href="/artifacts/${id}"] .card-widget`);
  const image = well.locator('img');
  const frame = well.locator('iframe');
  const loaded = async () => {
    await expect.poll(() => image.evaluate((img: HTMLImageElement) => img.complete && img.naturalWidth > 0)).toBe(true);
    await expect(frame).toHaveCount(0);
    await expect(image).toHaveCSS('pointer-events', 'none');
    await expect(well.locator('.card-widget-default')).toBeHidden();
  };
  await page.goto('/search');
  await loaded();
  await expect(image).toHaveAttribute('src', /\/image\?t=/);
  const leave = async () => {
    await page.evaluate(() => {
      document.body.style.minHeight = '3000px';
      window.scrollTo(0, 2000);
    });
    await expect(image).toHaveCount(0);
  };
  await leave();
  await page.evaluate(() => window.scrollTo(0, 0));
  await loaded();
  await expect(image).toHaveAttribute('src', /\/widget\/open\?r=/);
  await leave();
  await save('<p></p><script>document.querySelector("p").textContent = self.origin</script>');
  await page.evaluate(() => window.scrollTo(0, 0));
  await expect(frame).toHaveAttribute('sandbox', 'allow-scripts');
  await expect(frame).toHaveClass(/widget-ready/);
  await expect(frame.contentFrame().locator('p')).toHaveText('null');
  await expect(image).toHaveCount(0);
});

test('image glances keep the live frame canvas and text contrast in both color schemes', async ({ page, api, artifacts }) => {
  test.setTimeout(90_000);
  const frameOnly = [
    'body{height:auto;background:#222;color:white}.value{position:absolute;top:40px}',
    'body{display:none}:scope>body{display:block}',
  ];
  const pairs = [];
  for (const style of ['', 'html{color-scheme:light dark}', ':root{color-scheme:light dark}',
    'html,body{background:transparent}', ':root{color-scheme:dark}', 'svg{opacity:0}',
    'html{color-scheme:dark}html::before{content:none}',
    'html{color-scheme:dark;background:white;position:relative;z-index:0}body{color:black}', ...frameOnly]) {
    const cards = [];
    for (const script of ['', '<script>void 0</script>']) {
      const { id } = await artifacts.create('<p>Test</p>');
      const body = `<style>${style}body{font:bold 40px system-ui;padding:24px}</style><span class="value">TEST</span><svg width="8" height="8"><circle cx="4" cy="4" r="4"/></svg>${script}`;
      const result = await api.put(`/api/artifacts/${id}/widget`, { data: { body } });
      expect(result.ok()).toBeTruthy();
      cards.push(page.locator(`[data-href="/artifacts/${id}"] .card-widget`));
    }
    pairs.push({ cards, style });
  }
  for (const colorScheme of ['light', 'dark'] as const) {
    await page.emulateMedia({ colorScheme });
    await page.setViewportSize({ width: 1280, height: 1350 });
    await page.goto('/search');
    for (const { cards: [preview, live], style } of pairs) {
      await expect(live.locator('iframe.widget-ready')).toHaveCount(1);
      if (frameOnly.includes(style)) {
        await expect(preview.locator('iframe.widget-ready')).toHaveCount(1);
      } else {
        await preview.locator('img').evaluate((img: HTMLImageElement) => img.decode());
      }
      const samples = [];
      for (const card of [preview, live]) {
        // Compare the painted pixels, excluding borders and rounded corners.
        const png = await card.screenshot();
        samples.push(await page.evaluate(async data => {
          const img = new Image();
          img.src = 'data:image/png;base64,' + data;
          await img.decode();
          const canvas = document.createElement('canvas');
          canvas.width = img.width;
          canvas.height = img.height;
          const ctx = canvas.getContext('2d')!;
          ctx.drawImage(img, 0, 0);
          const pixels = ctx.getImageData(15, 15, img.width - 30, 90).data;
          let min = 255, max = 0;
          for (let i = 0; i < pixels.length; i += 4) {
            min = Math.min(min, pixels[i]);
            max = Math.max(max, pixels[i]);
          }
          return { background: pixels[0], contrast: max - min };
        }, png.toString('base64')));
      }
      const message = JSON.stringify({ colorScheme, style, samples });
      expect.soft(samples[0].contrast, message).toBeGreaterThan(150);
      expect.soft(Math.abs(samples[0].background - samples[1].background), message).toBeLessThan(5);
    }
  }
});

test('root-relative text keeps the frame font metrics and fits the card', async ({ page, api, artifacts }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  const cards = [];
  for (const script of ['', '<script>void 0</script>']) {
    const { id } = await artifacts.create('<p>Balance</p>');
    const body = '<style>html{font-size:10px}body{font-size:2rem;white-space:nowrap}</style><span>Balance $123,456</span>' + script;
    const saved = await api.put(`/api/artifacts/${id}/widget`, { data: { body } });
    expect(saved.ok()).toBeTruthy();
    cards.push(page.locator(`[data-href="/artifacts/${id}"] iframe.widget-ready`));
  }
  await page.goto('/search');
  const widths = [];
  for (const card of cards) {
    const text = card.contentFrame().locator('span');
    await expect(text).toHaveCSS('font-size', '20px');
    const rect = await text.evaluate(node => ({ width: node.getBoundingClientRect().width,
      clipped: node.getBoundingClientRect().right > window.innerWidth }));
    expect(rect.clipped).toBe(false);
    widths.push(rect.width);
  }
  expect(widths[0]).toBe(widths[1]);
});

test('initial and swapped image failures retry once during a filtered search', async ({ page, api, artifacts }) => {
  const { id } = await artifacts.create('<p>Preview</p>', 'Garden ledger');
  expect((await api.put(`/api/artifacts/${id}/widget`, { data: { body: '<p>Seedlings</p>' } })).ok()).toBeTruthy();
  await page.route(`**/w/${id}/image?*`, route => route.fulfill({ status: 404 }));
  // Give the image error time to arrive before htmx starts.
  await page.route('**/htmx/htmx.min.js', async route => {
    await new Promise(resolve => setTimeout(resolve, 500));
    await route.continue();
  });
  let retries = 0;
  page.on('request', req => { if (req.url().endsWith(`/artifacts/${id}/widget/open`)) retries++; });
  await page.goto('/search?q=Garden');
  const frame = page.locator(`[data-href="/artifacts/${id}"] iframe.widget-ready`);
  await expect(frame).toHaveCount(1);
  expect(retries).toBe(1);
  await page.locator('[data-gallery-query]').fill('Missing');
  await expect(frame).toHaveCount(0);
  await page.locator('[data-gallery-query]').fill('ledger');
  await expect(frame).toHaveCount(1);
  expect(retries).toBe(2);
});

test('the gallery waits to load distant images and live frames on a phone', async ({ page, api, artifacts }) => {
  test.setTimeout(90_000);
  await page.setViewportSize({ width: 375, height: 667 });
  for (let i = 0; i < 18; i++) await artifacts.create('<p>Sample</p>', 'Preview ' + i);
  const listed = await (await api.get('/api/artifacts')).json();
  const [near, distantImage, distantFrame] = [listed[0].id, listed[16].id, listed[17].id];
  const widget = (id: string) => page.locator(`[data-href="/artifacts/${id}"] .card-widget`);
  for (const id of [near, distantImage, distantFrame]) {
    const body = id === distantFrame
      ? '<p></p><script>document.querySelector("p").textContent = self.origin</script>' : '<p>Ready</p>';
    expect((await api.put(`/api/artifacts/${id}/widget`, { data: { body } })).ok()).toBeTruthy();
  }
  const requests: string[] = [];
  page.on('request', req => {
    const path = new URL(req.url()).pathname;
    if (path.startsWith('/w/')) requests.push(path);
  });
  await page.goto('/search');
  await widget(near).locator('img').evaluate((img: HTMLImageElement) => img.decode());
  await expect(widget(distantFrame).locator('template')).toHaveCount(0);
  await expect(widget(distantImage).locator('img')).toHaveCount(0);
  await expect(widget(distantFrame).locator('iframe')).toHaveCount(0);
  expect(requests).toEqual([`/w/${near}/image`]);

  await widget(distantFrame).scrollIntoViewIfNeeded();
  await widget(distantImage).locator('img').evaluate((img: HTMLImageElement) => img.decode());
  const frame = widget(distantFrame).locator('iframe.widget-ready');
  await expect(frame).toHaveAttribute('sandbox', 'allow-scripts');
  await expect(frame.contentFrame().locator('p')).toHaveText('null');
  expect(requests.sort()).toEqual([`/w/${near}/image`, `/w/${distantImage}/image`, `/w/${distantFrame}`].sort());

  // Older engines can only display the document. They must not request
  // frame credentials for every distant image during initialization.
  await page.addInitScript(() => {
    if (window === window.top) Object.defineProperty(window, 'CSSScopeRule', { value: undefined });
  });
  const refreshes: string[] = [];
  page.on('request', req => {
    const path = new URL(req.url()).pathname;
    if (path.endsWith('/widget/open')) refreshes.push(path);
  });
  requests.length = 0;
  await page.goto('/search?q=Preview');
  await expect(widget(near).locator('iframe.widget-ready')).toHaveAttribute('sandbox', 'allow-scripts');
  expect(refreshes).toEqual([`/artifacts/${near}/widget/open`]);
  expect(requests).toEqual([`/w/${near}`]);
  await widget(distantImage).scrollIntoViewIfNeeded();
  await expect(widget(distantImage).locator('iframe.widget-ready')).toHaveAttribute('sandbox', 'allow-scripts');
  expect(requests).toContain(`/w/${distantImage}`);
  expect(requests.every(path => !path.endsWith('/image'))).toBe(true);
});
