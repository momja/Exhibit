import { test, expect } from '../fixtures';

test('the missing page labels its search field on a phone', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 640 });
  const response = await page.goto('/missing-page');
  expect(response?.status()).toBe(404);
  await expect(page.getByText('Search artifacts', { exact: true })).toBeVisible();
  const search = page.getByRole('textbox', { name: 'Search artifacts', exact: true });
  await expect(search).toBeVisible();
  await page.locator('label[for="q"]').click();
  await expect(search).toBeFocused();
});

test('without Pi, Build explains why it is disabled and import validation still works', async ({ page }) => {
  let submissions = 0;
  page.on('request', request => {
    if (request.method() === 'POST' && new URL(request.url()).pathname === '/api/artifacts') submissions++;
  });
  await page.goto('/new');
  await expect(page.getByRole('button', { name: 'Start building', exact: true })).toBeDisabled();
  const buildStatus = page.locator('#agent-panel').getByRole('status');
  await expect(buildStatus).toBeVisible();
  await expect(buildStatus).toHaveText('Building with the agent is not available here. Use Paste HTML or From URL instead.');

  await page.locator('[data-mode=paste]').click();
  const source = page.getByRole('textbox', { name: 'HTML source', exact: true });
  await page.getByRole('button', { name: 'Add artifact', exact: true }).click();
  await expect(source).toBeFocused();
  await expect(source).toHaveAttribute('aria-invalid', 'true');
  await expect(source).toHaveAttribute('aria-describedby', 'body-error');
  await expect(page.locator('#body-error')).toBeVisible();
  await expect(page.locator('#status')).toBeEmpty();

  await page.locator('[data-mode=url]').click();
  const url = page.getByRole('textbox', { name: 'Page URL', exact: true });
  await expect(page.locator('#status')).toBeEmpty();
  await page.getByRole('button', { name: 'Add artifact', exact: true }).click();
  await expect(url).toBeFocused();
  await expect(url).toHaveAttribute('aria-invalid', 'true');
  await expect(url).toHaveAttribute('aria-describedby', 'url-input-error');
  await expect(page.locator('#url-input-error')).toHaveText('Enter a URL.');
  await expect(page.locator('#status')).toBeEmpty();
  await url.fill('not a page address');
  await page.getByRole('button', { name: 'Add artifact', exact: true }).click();
  await expect(url).toBeFocused();
  await expect(page.locator('#url-input-error')).toHaveText('Enter a URL that starts with http:// or https://.');
  await expect(page.locator('#status')).toBeEmpty();
  await expect(page.getByRole('button', { name: 'Add artifact', exact: true })).toBeEnabled();
  await expect(page.locator('[data-mode=paste]')).toBeEnabled();
  expect(submissions).toBe(0);
});

test('an import with only a warning offers review without asking for site approval', async ({ page }) => {
  await page.goto('/new');
  await page.locator('[data-mode=paste]').click();
  await page.getByRole('textbox', { name: 'HTML source', exact: true }).fill(
    '<h1>Local page</h1><script>const options = { mode: "no-cors" };</script>',
  );
  await page.getByRole('button', { name: 'Add artifact', exact: true }).click();
  await expect(page.locator('#status')).toHaveText('Saved. Review the network warnings before continuing.');
  await expect(page.locator('[data-network-warning="no_cors"]')).toBeVisible();
  await expect(page.locator('.al-origin')).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Continue to artifact' })).toBeVisible();
});

test('URL import explains file errors and keeps technical details as text', async ({ page }) => {
  const failures = [
    ['bad-ref', 'Invalid file address.'],
    ['blocked-address', 'Jigsmith blocked this address.'],
    ['too-large', 'File exceeds the size limit.'],
    ['budget-exhausted', 'The import reached its limit.'],
    ['http-status', 'The site returned an error.'],
    ['too-many-redirects', 'The site redirected too many times.'],
    ['network', 'Couldn’t reach the site.'],
    ['unrecognized', 'Couldn’t save the file.'],
  ];
  await page.route('**/api/artifacts', route => route.fulfill({
    json: {
      artifact: { id: 'sample' },
      snapshot: {
        applied: true,
        failures: failures.map(([kind], index) => ({
          kind, ref: `file-${index}.png`, detail: kind === 'http-status' ? '404 <b>missing</b>' : '',
        })),
      },
    },
  }));
  await page.goto('/new');
  await page.locator('[data-mode=url]').click();
  await page.getByRole('textbox', { name: 'Page URL' }).fill('https://example.com/');
  await page.getByRole('button', { name: 'Add artifact', exact: true }).click();
  const report = page.locator('#snapshot-report');
  await expect(report.locator('li')).toHaveCount(failures.length);
  for (const [index, [kind, reason]] of failures.entries()) {
    const item = report.locator('li').nth(index);
    await expect(item.locator('code')).toHaveText(`file-${index}.png`);
    await expect(item).toContainText(reason);
    await expect(item).not.toContainText(kind);
  }
  await expect(report.locator('details')).not.toHaveAttribute('open');
  await report.getByText('Technical details').click();
  await expect(report.locator('details')).toContainText('404 <b>missing</b>');
  await expect(report.locator('b')).toHaveCount(0);
  await expect(report.locator('.snapshot-good')).toHaveCount(0);
});

test('a failed file batch keeps the page and hides unconfirmed saved counts', async ({ page }) => {
  await page.route('**/api/artifacts', route => route.fulfill({
    json: {
      artifact: { id: 'sample' },
      snapshot: {
        applied: true,
        vendored_urls: ['https://example.com/one.js', 'https://example.com/two.js'],
        vendored_bytes: 256,
        failures: [
          { kind: 'asset_store', ref: '', detail: 'Storage error <b>sample</b>' },
          { kind: 'network', ref: 'photo.png' },
        ],
      },
    },
  }));
  await page.goto('/new');
  await page.locator('[data-mode=url]').click();
  await page.getByRole('textbox', { name: 'Page URL' }).fill('https://example.com/');
  await page.getByRole('button', { name: 'Add artifact', exact: true }).click();
  const report = page.locator('#snapshot-report');
  await expect(report).toContainText('Jigsmith saved the page but couldn’t save all its files.');
  await expect(report).not.toContainText('saved with the artifact');
  await expect(report).not.toContainText('one.js');
  await expect(report.locator('li')).toHaveCount(1);
  await expect(report.locator('li')).toHaveText('photo.png — Couldn’t reach the site.');
  await expect(report.locator('details')).not.toHaveAttribute('open');
  await report.getByText('Technical details').click();
  await expect(report.locator('details')).toContainText('Storage error <b>sample</b>');
  await expect(report.locator('b, .snapshot-good')).toHaveCount(0);
});

test('pending creation submits once, preserves input, and recovers from a refusal', async ({ page }) => {
  let submissions = 0;
  let release!: () => void;
  const responseGate = new Promise<void>(resolve => { release = resolve; });
  await page.route('**/api/artifacts', async route => {
    if (route.request().method() !== 'POST') return route.continue();
    submissions++;
    await responseGate;
    await route.fulfill({ status: 503, contentType: 'text/plain', body: 'Please try again.' });
  });
  await page.goto('/new');
  await page.locator('[data-mode=paste]').click();
  const source = page.getByRole('textbox', { name: 'HTML source', exact: true });
  await source.fill('<h1>Keep my working copy</h1>');
  await source.press('ControlOrMeta+f');
  const search = page.locator('.cm-search');
  await search.locator('input[name=search]').fill('Keep');
  await search.locator('input[name=replace]').fill('Changed');
  await page.getByRole('button', { name: 'Add artifact', exact: true }).click();
  await expect(page.locator('#ingest-panel')).toHaveAttribute('aria-busy', 'true');
  await expect(page.getByRole('button', { name: 'Add artifact', exact: true })).toBeDisabled();
  await expect(page.locator('[data-mode=url]')).toBeDisabled();
  // Search commands must respect the editor state, not just contentEditable.
  await search.getByRole('button', { name: 'Replace all', exact: true }).click();
  await expect(source).toHaveText('<h1>Keep my working copy</h1>');
  await page.locator('#ingest-panel').evaluate(form => {
    (form as HTMLFormElement).requestSubmit();
    (form as HTMLFormElement).requestSubmit();
  });
  expect(submissions).toBe(1);
  release();
  await expect(page.locator('#status')).toHaveText('Couldn’t add the artifact: Please try again.');
  await expect(page.locator('#ingest-panel')).toHaveAttribute('aria-busy', 'false');
  await expect(page.getByRole('button', { name: 'Add artifact', exact: true })).toBeEnabled();
  await expect(page.locator('[data-mode=url]')).toBeEnabled();
  await expect(source).toHaveText('<h1>Keep my working copy</h1>');
  await source.fill('<h1>Retry with an edit</h1>');
});

test('history shares desktop columns and fits a narrow phone with enlarged text', async ({ page, api, artifacts }) => {
  const artifact = await artifacts.create('<h1>Original tool</h1>', 'A long tool name for the history layout');
  for (const body of ['<h1>Second version</h1>', '<h1>Third version</h1>']) {
    const response = await api.patch(`/api/artifacts/${artifact.id}`, { data: { body } });
    expect(response.ok(), await response.text()).toBeTruthy();
  }
  await page.goto(`/artifacts/${artifact.id}/edit`);
  await page.locator('[data-settings-row="versions-panel"]').click();
  await expect(page.locator('.version-row')).toHaveCount(3);
  for (const width of [1280, 768]) {
    await page.setViewportSize({ width, height: 844 });
    for (const colorScheme of ['light', 'dark'] as const) {
      await page.emulateMedia({ colorScheme });
      const columns = await page.locator('#versions-rows').evaluate(list => {
        const rows = [...list.querySelectorAll('.version-row')];
        const positions = (selector: string) => rows.map(row => row.querySelector(selector)!.getBoundingClientRect().left);
        return {
          dates: positions('.version-when'),
          actions: positions('.version-actions'),
          actionPairsFit: rows.every(row => {
            const buttons = [...row.querySelectorAll('.version-actions button')].map(button => button.getBoundingClientRect());
            return buttons.length < 2 || Math.abs(buttons[0].top - buttons[1].top) < 1;
          }),
        };
      });
      expect(Math.max(...columns.dates) - Math.min(...columns.dates), `date alignment ${width}px ${colorScheme}`).toBeLessThan(1);
      expect(Math.max(...columns.actions) - Math.min(...columns.actions), `action alignment ${width}px ${colorScheme}`).toBeLessThan(1);
      expect(columns.actionPairsFit).toBe(true);
    }
  }
  await page.setViewportSize({ width: 320, height: 844 });
  await page.evaluate(() => { document.documentElement.style.fontSize = '24px'; });
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  await page.locator('.app-header-back').click();
  await page.locator('[data-settings-row="source-panel"]').click();
  await expect(page.getByRole('textbox', { name: 'Artifact source', exact: true })).toBeVisible();
  await page.goto(`/artifacts/${artifact.id}`);
  const more = page.getByRole('button', { name: 'More actions', exact: true });
  await more.focus();
  await more.press('ArrowDown');
  const menu = page.locator('#pip-menu');
  await expect(menu).toBeVisible();
  await page.keyboard.press('End');
  await expect(page.getByRole('link', { name: 'Download HTML', exact: false })).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(more).toBeFocused();
  await expect(menu).toBeHidden();

});
