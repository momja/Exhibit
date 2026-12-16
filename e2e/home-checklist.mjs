import { expect } from '@playwright/test';
import { join } from 'node:path';

export async function checklist(page, api, evidence, step) {
  const title = 'Weekend tasks';
  const first = 'Read a chapter';
  const second = 'Plan a walk';
  const key = 'checklist.v1';
  if (step === 'checklist-create') {
    await page.goto('/new');
    const templates = page.locator('.home-starters');
    await templates.locator('summary').click();
    await templates.getByRole('combobox', { name: 'Template', exact: true }).selectOption('checklist');
    await templates.getByLabel('Title').fill(title);
    await templates.getByRole('button', { name: 'Create tool and widget' }).click();
    await page.waitForURL(/\/edit#home-screen$/);
  }
  const tools = (await api('/api/artifacts/')).filter(t => t.title === title);
  expect(tools).toHaveLength(1);
  const { id } = tools[0];
  const path = '/api/artifacts/' + id + '/state';
  const get = async () => (await api(path))[key];
  const rows = async () => JSON.parse(await get() || '{"items":[]}').items;
  await page.goto('/artifacts/' + id);
  const tool = page.frameLocator('#live-artifact-frame');
  const count = tool.locator('#count');
  if (step === 'checklist-create') {
    await expect(count).toContainText('Add a task');
    for (const name of [first, second]) {
      await tool.getByLabel('New task').fill(name);
      await tool.getByRole('button', { name: 'Add task' }).click();
      await expect.poll(async () => (await rows()).at(-1)?.title).toBe(name);
    }
    await expect(count).toHaveText('0 of 2 completed');
    console.log('Approve Weekend tasks and install a large placement.');
  } else if (step === 'checklist-watch') {
    const [a, b] = await rows();
    expect([a.title, b.title]).toEqual([first, second]);
    expect(a.id).not.toBe(b.id);
    await tool.getByRole('button', { name: 'Move up ' + second }).click();
    await expect.poll(rows).toEqual([b, a]);
    await page.screenshot({ path: join(evidence, 'checklist-reordered.png') });
    console.log('Reordered in the browser. Tap Read a chapter in the original widget.');
    await expect(count).toHaveText('1 of 2 completed', { timeout: 180000 });
    await expect(tool.getByRole('checkbox', { name: first })).toBeChecked();
    await expect(tool.getByRole('checkbox', { name: second })).not.toBeChecked();
    expect(await rows()).toEqual([b, { ...a, done: true }]);
    await page.screenshot({ path: join(evidence, 'checklist-committed.png') });
    console.log('Only the original stable ID was completed.');
  } else if (step === 'checklist-recovered') {
    await expect(count).toHaveText('1 of 2 completed');
    await expect(tool.getByRole('checkbox', { name: 'Plan a hike' })).not.toBeChecked();
    console.log('The renamed row is unchanged. Tap Plan a hike in the refreshed widget.');
    await expect(count).toHaveText('2 of 2 completed', { timeout: 180000 });
    expect((await rows()).map(row => [row.title, row.done])).toEqual([['Plan a hike', true], [first, true]]);
    await page.screenshot({ path: join(evidence, 'checklist-recovered-web.png') });
    console.log('Both confirmed values arrived in this tab.');
  } else {
    // An older control must fail even if its id and previous Boolean still
    // match. Simulate a concurrent editor changing that task's meaning.
    const raw = await get();
    const doc = JSON.parse(raw);
    expect(doc.items[0]).toMatchObject({ title: second, done: false });
    doc.items[0].title = 'Plan a hike';
    await api(path, 'PUT', { key, value: JSON.stringify(doc), expected: { value: raw } });
    await expect(tool.getByRole('checkbox', { name: 'Plan a hike' })).not.toBeChecked();
    expect(await rows()).toEqual(doc.items);
    console.log('Tap the stale Plan a walk control and confirm the rejection, then refresh.');
  }
}
