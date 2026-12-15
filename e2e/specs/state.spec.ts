import { readFileSync } from 'node:fs';
import { test, expect, login } from '../fixtures';
import { appOrigin, renderOrigin } from '../environment';

const counterHTML = readFileSync(new URL('../fixtures/counter.html', import.meta.url), 'utf8');

test('localStorage survives reload and a fresh owner browser context through server state', async ({ page, browser, api, artifacts }) => {
  const artifact = await artifacts.create(counterHTML);
  const render = page.waitForResponse(response => response.url().startsWith(`${renderOrigin}/a/${artifact.id}?`));
  await page.goto(`/artifacts/${artifact.id}`);
  expect((await render).headers()['cache-control']).toBe('no-store');
  const iframe = page.locator('iframe').first();
  await expect(iframe).toHaveAttribute('sandbox', 'allow-scripts allow-forms');
  expect(new URL(await iframe.getAttribute('src') as string).origin).toBe(renderOrigin);
  expect(appOrigin).not.toBe(renderOrigin);
  const tool = iframe.contentFrame();
  await expect(tool.getByLabel('Startup counter')).toHaveText('0');
  await tool.getByRole('button', { name: 'Increment', exact: true }).click();
  await tool.getByRole('button', { name: 'Increment', exact: true }).click();
  await expect(tool.getByLabel('Current counter')).toHaveText('2');
  await expect.poll(async () => {
    const response = await api.get(`/api/artifacts/${artifact.id}/state`);
    expect(response.ok()).toBeTruthy();
    return response.json();
  }).toEqual({ counter: '2' });

  await page.reload();
  await expect(tool.getByLabel('Startup counter')).toHaveText('2');
  // No copied storageState or context-level headers: the API is the only
  // source available to a second device's synchronous artifact startup read.
  const other = await browser.newContext();
  try {
    await login(other);
    const otherPage = await other.newPage();
    await otherPage.goto(`${appOrigin}/artifacts/${artifact.id}`);
    await expect(otherPage.locator('iframe').first().contentFrame().getByLabel('Startup counter')).toHaveText('2');
  } finally {
    await other.close();
  }
});

test.describe('Water at a skipped midnight', () => {
  test.use({ timezoneId: 'America/Santiago' });

  test('a stale button refreshes the displayed day before it can save', async ({ page, api, artifacts }) => {
    const response = await api.post('/api/home-templates', { data: { kind: 'daily', title: 'Midnight test' } });
    expect(response.status(), await response.text()).toBe(201);
    const { id } = artifacts.track((await response.json()).tool);
    const state = async () => {
      const saved = await api.get(`/api/artifacts/${id}/state`);
      expect(saved.ok()).toBeTruthy();
      return JSON.parse((await saved.json())['water.v1'] || '{}');
    };

    // Jump the clock while the old count is still visible, before the
    // background tab's delayed timer or visibility callback can fire.
    await page.clock.setFixedTime(new Date('2025-09-07T03:59:00Z'));
    await page.goto(`/artifacts/${id}`);
    const tool = page.frameLocator('#live-artifact-frame');
    const add = tool.getByRole('button', { name: '+1 glass' });
    await add.click();
    const first = { glasses: { '2025-09-06': 1 } };
    await expect.poll(state).toEqual(first);
    await tool.getByLabel('Glasses', { exact: true }).fill('9');
    await page.clock.setFixedTime(new Date('2025-09-07T04:00:03Z'));
    await expect(tool.locator('#count')).toHaveText('1 of 8');
    await add.click();
    await expect(tool.locator('#notice')).toContainText('day changed');
    await expect(tool.locator('#count')).toHaveText('0 of 8');
    await expect(tool.locator('#week strong').nth(1)).toHaveText('1');
    await expect(tool.getByLabel('Glasses', { exact: true })).toHaveValue('9');
    expect(await state()).toEqual(first);
    await add.click();
    await expect.poll(state).toEqual({ glasses: { '2025-09-06': 1, '2025-09-07': 1 } });
  });
});
