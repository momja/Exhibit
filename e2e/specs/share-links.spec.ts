import { randomUUID } from 'node:crypto';
import { test, expect } from '../fixtures';
import { appOrigin } from '../environment';

test('Share and Copy hand out the artifact URL, then the public link when Public view is on', async ({ page, artifacts }) => {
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
  const copy = panel.getByRole('button', { name: 'Copy link' });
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
  await expect(panel.locator('#share-artifact-url-status')).toContainText('Use Copy link');
  await expect(copy).toBeEnabled();

  // Public view hands out the share link, whose ID is the credential: the
  // artifact URL itself never becomes public (mct-r8if).
  await panel.locator('#share-link-toggle').check();
  await expect(panel.locator('#share-artifact-access')).toContainText('Anyone with this link can open the public view.');
  // This server has no login, so the link is the render-origin view itself.
  await expect(input).toHaveValue(/^https?:\/\/[^/]+\/s\/[^/]+$/);
  const publicURL = await input.inputValue();
  await share.click();
  const calls = await page.evaluate(() => Reflect.get(window, 'shareCalls'));
  expect(calls).toEqual([artifactURL, artifactURL, artifactURL, publicURL].map(url => ({
    data: { title, url }, userActivated: true,
  })));

  await page.context().grantPermissions(['clipboard-read', 'clipboard-write']);
  await copy.click();
  await expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(publicURL);

  // Replacing the link rotates it.
  await panel.locator('#share-link-replace').click();
  await expect(input).not.toHaveValue(publicURL);
  await expect(input).toHaveValue(/\/s\/[^/]+$/);

  // With Public view off again, the artifact URL is what is handed out.
  await panel.locator('#share-link-toggle').uncheck();
  await expect(input).toHaveValue(artifactURL);

  // A browser without Web Share can still copy the artifact URL.
  await page.evaluate(() => sessionStorage.setItem('disableWebShare', 'true'));
  await page.reload();
  await page.getByRole('button', { name: 'Share', exact: true }).click();
  await expect(panel.locator('#share-artifact-url-share')).toBeHidden();
  await copy.click();
  await expect(panel.locator('#share-artifact-url-status')).toHaveText('Copied.');
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(artifactURL);
});
