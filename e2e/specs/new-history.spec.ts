import { test, expect } from '../fixtures';

test('Back from a completed import restores a usable creation page', async ({ page, artifacts }) => {
  await page.goto('/new');
  await page.locator('[data-mode=paste]').click();
  await page.getByRole('textbox', { name: 'HTML source', exact: true }).fill('<h1>History import</h1>');
  await page.getByRole('button', { name: 'Add artifact', exact: true }).click();
  await expect(page).toHaveURL(/\/artifacts\/[^/]+$/);
  artifacts.track({ id: new URL(page.url()).pathname.split('/').at(-1)!, title: 'History import' });
  await page.goBack();
  await expect(page).toHaveURL(/\/new$/);
  await expect(page.locator('[data-mode=paste]')).toBeEnabled();
  await page.locator('[data-mode=paste]').click();
  await expect(page.getByRole('button', { name: 'Add artifact', exact: true })).toBeEnabled();
});

test('persisted-page recovery resets a completed import and preserves unfinished approval', async ({ page, artifacts }) => {
  const artifact = await artifacts.create('<h1>Restoration fixture</h1>');
  for (const complete of [false, true]) {
    // Supply deterministic server outcomes without external network access.
    await page.route('**/api/artifacts', route => route.fulfill({ json: {
      artifact,
      network_footprint: complete ? [] : ['https://example.test'],
      snapshot: complete ? { applied: false, error: 'A snapshot needs review.' } : undefined,
    } }));
    await page.goto('/new');
    await page.locator('[data-mode=paste]').click();
    await page.getByRole('textbox', { name: 'HTML source', exact: true }).fill('<h1>Restoration fixture</h1>');
    await page.getByRole('button', { name: 'Add artifact', exact: true }).click();
    await expect(page.locator('#status')).toContainText(complete ? 'Saved —' : 'Decide which sites to allow');
    await expect(page.locator('[data-mode=paste]')).toBeDisabled();
    if (complete) {
      const reload = page.waitForRequest(request => request.isNavigationRequest() && new URL(request.url()).pathname === '/new');
      await page.evaluate(() => dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })));
      await reload;
      await expect(page.locator('[data-mode=paste]')).toBeEnabled();
    } else {
      // Exercise the persisted event explicitly; headless Chromium may decline BFCache.
      await page.evaluate(async () => {
        dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true }));
        await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
      });
      await expect(page.locator('#status')).toContainText('Decide which sites to allow');
      await expect(page.locator('[data-mode=paste]')).toBeDisabled();
    }
    await page.unroute('**/api/artifacts');
  }
});

// The retired agent workspace's addresses now land on the artifact page's
// conversation addresses (Exh-xj41): Activity links, bookmarks and links pasted
// into conversations all arrive through the same redirect, and reading one
// starts nothing.
test('an agent workspace link opens its conversation on the artifact page', async ({ page, artifacts }) => {
  const artifact = await artifacts.create('<h1>Entry fixture</h1>', 'Entry fixture');

  await page.goto(`/agent?artifact=${artifact.id}&conversation=saved-session`);
  await expect(page).toHaveURL(new RegExp(`/artifacts/${artifact.id}\\?conversation=saved-session$`));
  await expect(page.locator('#modify-mode')).toHaveAttribute('data-intent', 'modify');
  await expect(page.locator('#modify-conversation')).toBeAttached();

  // Reading is not an entry to repeat: a reload stays on the conversation.
  await page.reload();
  await expect(page).toHaveURL(new RegExp(`/artifacts/${artifact.id}\\?conversation=saved-session$`));

  // A live link the server cannot confirm is read as the transcript of the same
  // name rather than watched: this instance runs no agent, so nothing is running
  // to attach to.
  await page.goto(`/agent?artifact=${artifact.id}&live=saved-session`);
  await expect(page).toHaveURL(new RegExp(`/artifacts/${artifact.id}\\?live=saved-session$`));
  await expect(page.locator('#modify-mode')).not.toHaveAttribute('data-modify-live-session', /.*/);
  await expect(page.locator('#modify-conversation')).toBeAttached();

  // Bare /agent was the build form; it returns to where a build starts.
  await page.goto('/agent');
  await expect(page).toHaveURL(/\/new$/);
});
