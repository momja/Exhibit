import { readFileSync } from 'node:fs';
import type { APIRequestContext, Page, Route } from '@playwright/test';
import { test, expect } from '../fixtures';
import { renderOrigin } from '../environment';

const imageOrigin = 'https://assets.example.org';
const html = readFileSync(new URL('../fixtures/counter.html', import.meta.url), 'utf8')
  .replace('</html>', '<input aria-label="Draft"></html>');

function parts(page: Page) {
  const tool = page.frameLocator('#live-artifact-frame');
  return {
    tool,
    increment: tool.getByRole('button', { name: 'Increment', exact: true }),
    draft: tool.getByLabel('Draft'),
    banner: page.locator('#state-changed-banner'),
    reload: page.locator('#state-changed-reload'),
  };
}

async function counter(api: APIRequestContext, id: string) {
  const response = await api.get(`/api/artifacts/${id}/state`);
  expect(response.ok()).toBeTruthy();
  return (await response.json()).counter;
}

test('a save whose response was lost is sent again, and saves once', async ({ page, api, artifacts }) => {
  const { id } = await artifacts.create(html);
  const names: string[] = [];
  await page.route(`**/api/artifacts/${id}/state`, async route => {
    if (route.request().method() !== 'PUT') return route.continue();
    names.push(route.request().postDataJSON().write);
    if (names.length > 1) return route.continue();
    await route.fetch();
    await route.abort();
  });
  await page.goto(`/artifacts/${id}`);
  const { increment, banner } = parts(page);
  await increment.click();
  await expect.poll(() => names.length).toBe(2);
  expect(names[1]).toBe(names[0]);
  await increment.click();
  await expect.poll(() => counter(api, id)).toBe('2');
  await expect(banner).toBeHidden();
});

test('the reload offered for a conflict spares a document that started since, before it has loaded', async ({ page, api, artifacts }) => {
  const { id } = await artifacts.create(html.replace('</html>', `<img alt="" src="${imageOrigin}/slow.png"></html>`));
  const approved = await api.patch(`/api/artifacts/${id}`, { data: { network_allowlist: [imageOrigin] } });
  expect(approved.ok(), await approved.text()).toBeTruthy();
  let slow = false;
  const waiting: Route[] = [];
  await page.route(`${imageOrigin}/**`, route => slow ? void waiting.push(route) : route.abort());
  await page.route(`**/api/artifacts/${id}/state`, async route => {
    // Another device saves just before this page does.
    if (route.request().method() === 'PUT') await api.put(`/api/artifacts/${id}/state`, { data: { key: 'counter', value: '25' } });
    await route.continue();
  });
  await page.goto(`/artifacts/${id}`);
  const { tool, increment, draft, banner, reload } = parts(page);
  await increment.click();
  await expect(banner).toBeVisible();
  const box = (await reload.boundingBox())!;

  slow = true;
  await draft.evaluate(() => { location.reload(); });
  await expect.poll(() => waiting.length).toBe(1);
  await draft.fill('do not discard');
  expect(await draft.evaluate(() => document.readyState)).not.toBe('complete');
  await page.mouse.click(box.x + box.width / 2, box.y + box.height / 2);
  await expect(banner).toBeHidden();
  await waiting[0].abort();
  await expect.poll(() => draft.evaluate(() => document.readyState)).toBe('complete');
  await expect(draft).toHaveValue('do not discard');
  await expect(tool.getByLabel('Startup counter')).toHaveText('25');
});

test('an open page whose frame gets the older shim after a rollback holds the edit and offers a page reload', async ({ page, api, artifacts }) => {
  const { id } = await artifacts.create(html);
  let rolledBack = false;
  await page.route(`${renderOrigin}/a/${id}?**`, async route => {
    if (!rolledBack) return route.continue();
    const response = await route.fetch();
    const body = (await response.text()).replace('artifactId: ARTIFACT_ID, document: DOCUMENT, version:', 'artifactId: ARTIFACT_ID, version:')
      .replace('d.__avStateDocumentCheck === true', 'false').replace(/window\.parent\.postMessage\(\{ __avStateDocumentStarted.*/, '');
    expect(body).not.toContain('document: DOCUMENT, version:');
    await route.fulfill({ response, body });
  });
  await page.goto(`/artifacts/${id}`);
  const { tool, increment, draft, banner, reload } = parts(page);
  await increment.click();
  await expect.poll(() => counter(api, id)).toBe('1');

  rolledBack = true;
  await draft.evaluate(() => { location.reload(); });
  await expect(tool.getByLabel('Startup counter')).toHaveText('1');
  await increment.click();
  await expect(banner).toBeVisible();
  await expect(reload).toHaveText('Reload page');
  expect(await counter(api, id)).toBe('1');
});
