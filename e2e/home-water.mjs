// The only writes here come from the full tool's own buttons. Start this
// journey after creating Water with the agent and installing both widgets.
import { join } from 'node:path';
import { expect } from '@playwright/test';

export async function watchWater(page, api, evidence, origin, browser, afterRevision) {
  const tools = (await api('/api/artifacts/')).filter(tool => tool.title === 'Water');
  expect(tools).toHaveLength(1);
  const id = tools[0].id;
  const state = async () => JSON.parse((await api('/api/artifacts/' + id + '/state'))['water.v1'] || '{}');
  const now = new Date();
  const previous = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1, 12);
  const today = now.toLocaleDateString('sv-SE');
  const yesterday = previous.toLocaleDateString('sv-SE');
  const options = {
    baseURL: origin, storageState: await page.context().storageState(),
    timezoneId: Intl.DateTimeFormat().resolvedOptions().timeZone, reducedMotion: 'reduce',
    viewport: { width: 760, height: 960 },
  };
  const open = async tab => {
    await tab.goto('/artifacts/' + id);
    return tab.frameLocator('#live-artifact-frame');
  };
  if (!afterRevision && !(await state()).glasses) {
    const older = await browser.newContext(options);
    try {
      const tab = await older.newPage();
      await tab.clock.setFixedTime(previous);
      const view = await open(tab);
      await expect(view.locator('#count')).toHaveText('0 of 8');
      await view.locator('#add').click();
      await expect(view.locator('#count')).toHaveText('1 of 8');
      await expect.poll(state).toEqual({ glasses: { [yesterday]: 1 } });
    } finally {
      await older.close();
    }
  }
  const context = await browser.newContext({ ...options, recordVideo: afterRevision ? undefined :
    { dir: evidence, size: options.viewport } });
  const tab = await context.newPage();
  if (tab.video()) console.log(new Date().toISOString(), 'Started browser recording.');
  const errors = [];
  tab.on('pageerror', error => errors.push(error.message));
  try {
    const view = await open(tab);
    const check = async (n, goal, name) => {
      await expect(view.locator('#count')).toHaveText(n + ' of ' + goal, { timeout: n && !afterRevision ? 240000 : 8000 });
      await expect(view.locator('#goal')).toHaveValue(String(goal));
      await expect(view.locator('#week strong').nth(1)).toHaveText('1');
      const glasses = { [yesterday]: 1 };
      if (n) glasses[today] = n;
      await expect.poll(state).toEqual(afterRevision ? { glasses, goal } : { glasses });
      console.log(new Date().toISOString(), name, 'matched the server, yesterday unchanged');
      await tab.screenshot({ path: join(evidence, name + '.png') });
    };
    if (afterRevision) {
      await check(2, 10, 'water-revised-web');
      await view.locator('#add').click();
      await check(3, 10, 'water-web-edit');
    } else {
      await check(0, 8, 'water-browser-before');
      console.log('Waiting for two separate Home Screen taps.');
      await check(1, 8, 'water-browser-one');
      await check(2, 8, 'water-browser-two');
      await expect(view.locator('#week strong').first()).toHaveText('2');
    }
    expect(errors).toEqual([]);
  } finally {
    await context.close();
    if (tab.video()) {
      await tab.video().saveAs(join(evidence, 'water-browser.webm'));
      await tab.video().delete();
    }
  }
}
