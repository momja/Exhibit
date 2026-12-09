import { readFile, writeFile } from 'node:fs/promises';
import { pathToFileURL } from 'node:url';
import { test, expect } from '../fixtures';

test('a downloaded tracker logs runs and reopens offline', async ({ artifacts, api, browser }, testInfo) => {
  const source = await readFile(new URL('../../dev/samples/run-tracker/artifact.html', import.meta.url), 'utf8');
  const tracker = await artifacts.create(source, 'Portable running tracker');
  const response = await api.get('/api/artifacts/' + tracker.id + '/export');
  expect(response.ok(), await response.text()).toBeTruthy();
  const path = testInfo.outputPath('run-tracker.html');
  await writeFile(path, await response.body());

  const offline = await browser.newContext({ offline: true });
  try {
    const file = pathToFileURL(path).href;
    const page = await offline.newPage();
    await page.goto(file);
    await page.getByLabel('Distance (km)').fill('8.05');
    await page.getByLabel('Date', { exact: true }).fill('2026-12-09');
    await page.getByLabel('Note').fill('Five miles before breakfast');
    await page.getByRole('button', { name: 'Add run' }).click();
    await expect(page.locator('#history')).toContainText('Five miles before breakfast');
    await page.close();
    const reopened = await offline.newPage();
    await reopened.goto(file);
    await expect(reopened.locator('#history li').filter({ hasText: 'Five miles before breakfast' })).toHaveCount(1);
  } finally {
    await offline.close();
  }
});
