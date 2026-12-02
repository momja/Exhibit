import { test, expect } from '../fixtures';

test('Home Screen HTML export prepares a file and opens sharing from a fresh tap', async ({ page, artifacts }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const artifact = await artifacts.create('<h1>Export fixture</h1>', 'Reading List');
  await page.addInitScript(() => {
    Object.defineProperties(navigator, {
      standalone: { value: true },
      canShare: { value: ({ files }: ShareData) => files?.length === 1 },
      share: {
        value: async ({ files }: ShareData) => {
          const [file] = files!;
          const active = navigator.userActivation.isActive;
          document.body.dataset.sharedExport = JSON.stringify({
            active, name: file.name, type: file.type, html: await file.text(),
          });
          throw new DOMException('Cancelled', 'AbortError');
        },
      },
    });
  });

  const path = '/artifacts/' + artifact.id;
  await page.goto(path);
  const more = page.getByRole('button', { name: 'More actions' });
  await more.click();
  await expect(page.getByRole('link', { name: 'Download HTML' })).toBeHidden();
  await page.getByRole('button', { name: 'Save or share HTML' }).click();
  const dialog = page.getByRole('dialog', { name: 'Save or share HTML' });
  const share = dialog.getByRole('button', { name: 'Open share sheet' });
  await expect(share).toBeEnabled();
  await expect(page.locator('body')).not.toHaveAttribute('data-shared-export');
  await share.click();

  await expect(dialog).toBeHidden();
  await expect(more).toBeFocused();
  expect(JSON.parse((await page.locator('body').getAttribute('data-shared-export'))!)).toMatchObject({
    active: true,
    name: 'Reading-List.html',
    type: 'text/html',
    html: expect.stringContaining('<h1>Export fixture</h1>'),
  });
  expect(new URL(page.url()).pathname).toBe(path);
});

test('Home Screen HTML export offers Safari if file sharing is rejected', async ({ page, artifacts }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const artifact = await artifacts.create('<h1>Export fixture</h1>');
  await page.addInitScript(() => {
    Object.defineProperties(navigator, {
      standalone: { value: true },
      canShare: { value: () => true },
      share: { value: async () => { throw new DOMException('Blocked', 'NotAllowedError'); } },
    });
  });

  await page.goto('/artifacts/' + artifact.id);
  const more = page.getByRole('button', { name: 'More actions' });
  await more.click();
  await page.getByRole('button', { name: 'Save or share HTML' }).click();
  const dialog = page.getByRole('dialog', { name: 'Save or share HTML' });
  await dialog.getByRole('button', { name: 'Open share sheet' }).click();
  await expect(dialog.getByText(/paste it into Safari/)).toBeVisible();
  await expect(dialog.getByRole('textbox', { name: 'Artifact address' })).toHaveValue(page.url());
  await dialog.getByRole('button', { name: 'Close' }).click();
  await expect(more).toBeFocused();
});

test('Browser tabs still download the HTML attachment', async ({ page, artifacts }) => {
  const artifact = await artifacts.create('<h1>Export fixture</h1>', 'Reading List');
  await page.goto('/artifacts/' + artifact.id);
  await page.getByRole('button', { name: 'More actions' }).click();
  await expect(page.getByRole('button', { name: 'Save or share HTML' })).toBeHidden();
  const download = page.waitForEvent('download');
  await page.getByRole('link', { name: 'Download HTML' }).click();
  expect((await download).suggestedFilename()).toBe('Reading-List.html');
});
