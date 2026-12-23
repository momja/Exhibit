import type { Route } from '@playwright/test';
import { test, expect } from '../fixtures';

test('gallery keeps the themed panel until each widget document is ready', async ({ page, api, artifacts }) => {
  const { id } = await artifacts.create('<h1>Running tracker</h1>', 'Running tracker');
  const saved = await api.put(`/api/artifacts/${id}/widget`, {
    data: { body: '<style>:root{color-scheme:light dark}</style><p>1691 min</p>' },
  });
  expect(saved.ok(), await saved.text()).toBeTruthy();
  await page.setViewportSize({ width: 375, height: 667 });
  await page.emulateMedia({ colorScheme: 'dark' });
  const well = page.locator(`[data-href="/artifacts/${id}"] .card-widget`);
  const frame = well.locator('iframe');
  for (const initial of [true, false]) {
    const url = initial ? `**/w/${id}*` : `**/artifacts/${id}/widget/open`;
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
