import { randomUUID } from 'node:crypto';
import { test, expect } from '../fixtures';
import { appOrigin, renderOrigin } from '../environment';

test('header Share always sends the artifact link and Public view copies its own URL', async ({ page, artifacts }) => {
  const recipient = `reader-${randomUUID()}`;
  const user = await page.request.post('/api/admin/users', {
    data: { username: recipient, password: 'test-account-password' },
  });
  expect(user.ok(), await user.text()).toBeTruthy();
  const title = 'Field Notes';
  const artifact = await artifacts.create('<h1>Field Notes</h1>', title);
  const artifactURL = `${appOrigin}/artifacts/${artifact.id}`;

  await page.addInitScript(() => {
    if (window.top !== window) return;
    if (sessionStorage.getItem('disableWebShare')) {
      Object.defineProperty(navigator, 'share', { value: undefined, configurable: true });
      return;
    }
    const calls: unknown[] = [];
    Object.defineProperty(window, 'shareCalls', { value: calls });
    Object.defineProperty(navigator, 'canShare', { configurable: true, value: () => true });
    Object.defineProperty(navigator, 'share', {
      configurable: true,
      value: async (data: ShareData) => {
        calls.push({ data, userActivated: navigator.userActivation.isActive });
        if (calls.length === 2) throw new DOMException('Canceled', 'AbortError');
        if (calls.length === 3) throw new DOMException('Unavailable', 'NotAllowedError');
      },
    });
  });
  await page.setViewportSize({ width: 320, height: 700 });
  await page.goto(artifactURL);
  await page.getByRole('button', { name: 'Share', exact: true }).click();

  const panel = page.getByRole('dialog', { name: 'Share artifact' });
  const input = panel.getByRole('textbox', { name: 'Artifact link' });
  const share = panel.getByRole('button', { name: 'Share artifact link' });
  const copy = panel.getByRole('button', { name: 'Copy artifact link' });
  await expect(input).toHaveValue(artifactURL);
  await expect(share).toBeVisible();
  await panel.locator('#share-add-input').fill(recipient);
  await panel.getByRole('button', { name: 'Give access' }).click();

  await expect(panel.getByRole('button', { name: `Revoke access for ${recipient}` })).toBeVisible();
  await expect(panel.locator('#share-link-toggle')).not.toBeChecked();
  const layout = await share.evaluate(button => {
    const { width, height } = button.getBoundingClientRect();
    const row = button.closest('.modal-header')!;
    return { tapTarget: width >= 44 && height >= 44, fits: row.scrollWidth <= row.clientWidth };
  });
  expect(layout).toEqual({ tapTarget: true, fits: true });
  await share.click();
  await share.click();
  await expect(panel.locator('#share-artifact-url-status')).toBeEmpty();
  await share.click();
  await expect(panel.locator('#share-artifact-url-status')).toContainText('Use the copy button');
  await expect(copy).toBeEnabled();

  await panel.locator('#share-link-toggle').check();
  const publicInput = panel.getByRole('textbox', { name: 'Public view link', exact: true });
  await expect(publicInput).toHaveValue(new RegExp(`^${renderOrigin}/s/`));
  const publicURL = await publicInput.inputValue();
  await share.click();
  const calls = await page.evaluate(() => Reflect.get(window, 'shareCalls'));
  expect(calls).toEqual([artifactURL, artifactURL, artifactURL, artifactURL].map(url => ({
    data: { title, url }, userActivated: true,
  })));

  await page.context().grantPermissions(['clipboard-read', 'clipboard-write']);
  await panel.getByRole('button', { name: 'Copy public view link' }).click();
  await expect(panel.locator('#share-link-url-status')).toHaveText('Copied.');
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(publicURL);

  // A browser without Web Share can still copy the artifact URL.
  await page.evaluate(() => sessionStorage.setItem('disableWebShare', 'true'));
  await page.reload();
  await page.getByRole('button', { name: 'Share', exact: true }).click();
  await expect(panel.locator('#share-artifact-url-share')).toBeHidden();
  await copy.click();
  await expect(panel.locator('#share-artifact-url-status')).toHaveText('Copied.');
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(artifactURL);
});
