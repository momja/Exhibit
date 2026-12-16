// The harness writes only through the full tool's own buttons. The
// confirmation and midnight journeys only observe the running tool.
import { join } from 'node:path';
import { expect } from '@playwright/test';

// Use a fresh template and an actual Home Screen tap on each side of local
// midnight. Never advance the network clock or inject a storage event here.
async function crossMidnight(tab, view, state, evidence, now) {
  const boundary = new Date(now);
  boundary.setHours(24, 0, 0, 0);
  const before = now.toLocaleDateString('sv-SE');
  const after = boundary.toLocaleDateString('sv-SE');
  const remaining = boundary.getTime() - Date.now();
  expect(remaining, 'Start within ten minutes of midnight in the device zone').toBeLessThan(600000);
  expect(remaining, 'The tab must load before midnight').toBeGreaterThan(0);

  async function check(name, count, previous, glasses, timeout) {
    await expect(view.locator('#count')).toHaveText(count + ' of 8', { timeout });
    await expect(view.locator('#week strong').first()).toHaveText(String(count));
    await expect(view.locator('#week strong').nth(1)).toHaveText(String(previous));
    expect(await state()).toEqual({ glasses });
    console.log(new Date().toISOString(), name, 'matched the server', glasses);
    await tab.screenshot({ path: join(evidence, name + '.png') });
  }
  await check('before-midnight', 1, 0, { [before]: 1 }, 8000);
  expect(Date.now()).toBeLessThan(boundary.getTime());
  console.log('Keep the widget visible. Waiting for', boundary.toISOString());
  await check('after-midnight', 0, 1, { [before]: 1 }, remaining + 15000);
  expect(Date.now()).toBeGreaterThanOrEqual(boundary.getTime());
  console.log('Refresh if necessary, then tap the new day’s +1 on the Home Screen.');
  await check('new-day-tap', 1, 1, { [before]: 1, [after]: 1 }, 240000);
}

export async function watchWater(page, api, evidence, origin, browser, journey) {
  const afterRevision = journey === 'water-revised';
  const firstRun = journey === 'water-watch';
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
  if (firstRun && !(await state()).glasses) {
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
  const context = await browser.newContext({ ...options, recordVideo: firstRun ?
    { dir: evidence, size: options.viewport } : undefined });
  const tab = await context.newPage();
  if (tab.video()) console.log(new Date().toISOString(), 'Started browser recording.');
  const errors = [];
  tab.on('pageerror', error => errors.push(error.message));
  try {
    const view = await open(tab);
    if (journey === 'water-confirm') {
      // Stay on this one page while the user switches VoiceOver on and off.
      const steps = ['Before the first tap', 'Direct tap', 'Confirmed change', 'Direct tap restored'];
      for (const [count, label] of steps.entries()) {
        await expect(view.locator('#count')).toHaveText(count + ' of 8', { timeout: count ? 900000 : 8000 });
        await expect(view.locator('#week strong').first()).toHaveText(String(count));
        expect(await state()).toEqual(count ? { glasses: { [today]: count } } : {});
        await tab.screenshot({ path: join(evidence, 'water-confirm-' + count + '.png') });
        console.log(new Date().toISOString(), label, count, 'matched the server');
      }
      expect(errors).toEqual([]);
      return;
    }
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
    if (journey === 'water-midnight') {
      await crossMidnight(tab, view, state, evidence, now);
    } else if (afterRevision) {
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
