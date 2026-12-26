import { test, expect } from '../fixtures';

for (const width of [390, 1280]) {
  test(`settings title is centered and grows to fit at ${width}px`, async ({ page, artifacts }) => {
    const artifact = await artifacts.create('<p>Title spacing</p>', 'Water');
    await page.setViewportSize({ width, height: 800 });
    await page.goto(`/artifacts/${artifact.id}/edit`);
    const title = page.locator('#title');
    const space = () => title.evaluate((field: HTMLTextAreaElement) => {
      const style = getComputedStyle(field);
      const above = parseFloat(style.paddingTop);
      return { above, below: field.clientHeight - above - parseFloat(style.lineHeight), hidden: field.scrollHeight - field.clientHeight };
    });
    const single = await space();
    expect(Math.abs(single.above - single.below)).toBeLessThanOrEqual(1);
    await title.fill('A long artifact title that has to wrap onto several lines '.repeat(3));
    expect((await space()).hidden).toBeLessThanOrEqual(0);
  });
}
