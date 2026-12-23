// Run only against dev/iosserver. Verify its fresh test CA before teaching
// this isolated Chromium process about the leaf's public key.
import { createHash, X509Certificate } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import { connect } from 'node:tls';
import { join } from 'node:path';
import { chromium, expect } from '@playwright/test';

const [directory, evidence, journey] = process.argv.slice(2);
if (!directory || !evidence) throw new Error('Pass the test server directory, external evidence directory and journey.');
const port = Number(process.env.JIGSMITH_IOS_PORT || 19443);
const origin = 'https://localhost:' + port;
const ca = await readFile(join(directory, 'test-root.pem'));
const pin = await new Promise((resolve, reject) => {
  const socket = connect({ host: '127.0.0.1', port, servername: 'localhost', ca }, () => {
    const leaf = new X509Certificate(socket.getPeerCertificate().raw);
    socket.end();
    resolve(createHash('sha256').update(leaf.publicKey.export({ type: 'spki', format: 'der' })).digest('base64'));
  });
  socket.on('error', reject);
});

const browser = await chromium.launch({ args: ['--ignore-certificate-errors-spki-list=' + pin] });
try {
  const page = await browser.newPage({ baseURL: origin, reducedMotion: 'reduce' });
  page.setDefaultTimeout(7000);
  await page.goto('/auth/login?next=/settings');
  await page.locator('#username').fill('iris');
  await page.locator('#password').fill('sample-iris-only');
  await page.locator('form[action="/auth/local"] button[type=submit]').click();
  await page.waitForURL(origin + '/settings');
  await page.evaluate(async () => {
    await document.fonts.ready;
    await Promise.allSettled(document.getAnimations().map((animation) => animation.finished));
  });
  const api = (path, method = 'GET', payload) => page.evaluate(async ({ path, method, payload }) => {
    const response = await fetch(path, { method, headers: { 'Content-Type': 'application/json' },
      body: payload === undefined ? undefined : JSON.stringify(payload) });
    if (!response.ok) throw new Error(method + ' ' + path + ' returned ' + response.status);
    return response.status === 204 ? null : response.json();
  }, { path, method, payload });

  if (['water-watch', 'water-revised', 'water-midnight', 'water-confirm'].includes(journey)) {
    const { watchWater } = await import('./home-water.mjs');
    await watchWater(page, api, evidence, origin, browser, journey);
  } else if (['checklist-create', 'checklist-watch', 'checklist-rename', 'checklist-recovered'].includes(journey)) {
    const { checklist } = await import('./home-checklist.mjs');
    await checklist(page, api, evidence, journey);
  } else if (['schedule-create', 'schedule-deny', 'schedule-stopped'].includes(journey)) {
    const { report } = await import('./home-schedule.mjs');
    await report(page, api, evidence, directory, journey);
  } else if (journey === 'review-change') {
    // An access sheet is already open on the phone. Change a real operation
    // limit behind it without touching today's count or the tool source.
    const tools = (await api('/api/artifacts/')).filter(tool => tool.title === 'Water');
    expect(tools).toHaveLength(1);
    const path = '/api/artifacts/' + tools[0].id;
    const state = await api(path + '/state');
    const current = await api(path + '/home-widget');
    const draft = JSON.parse(current.body);
    expect(draft.actions.add).toMatchObject({ op: 'increment', by: 1, target: 'count' });
    const limit = draft.actions.add.max;
    expect([99, 100]).toContain(limit);
    draft.actions.add.max = limit === 100 ? 99 : 100;
    const saved = await api(path + '/home-widget', 'PUT', {
      body: JSON.stringify(draft, null, 2),
      expected_home_widget_revision: current.home_widget_revision,
      expected_source_revision: current.source_revision,
    });
    expect(saved.source_revision).toBe(current.source_revision);
    expect(saved.home_widget_revision).not.toBe(current.home_widget_revision);
    expect(await api(path + '/state')).toEqual(state);
    console.log('Water limit changed from', limit, 'to', draft.actions.add.max,
      'with no data change. Try approving the old sheet, then review the new limit.');
  } else if (journey === 'savings-watch') {
    const tools = (await api('/api/artifacts/')).filter(tool => tool.title === 'Savings');
    expect(tools).toHaveLength(1);
    const { id } = tools[0];
    await page.goto('/artifacts/' + id);
    const view = page.frameLocator('#live-artifact-frame');
    for (const n of [0, 5, 25]) {
      await expect(view.locator('#saved')).toHaveText(n + ' of 500 credits', { timeout: n ? 240000 : 8000 });
      await expect(view.locator('#days li')).toHaveCount(7);
      await expect(view.locator('#days li').first()).toContainText(' · ' + n + ' credits');
      const data = JSON.parse((await api('/api/artifacts/' + id + '/state'))['savings.v1']);
      expect(data.deposits.map(row => row.credits)).toEqual(n === 25 ? [5, 20] : n ? [5] : []);
      expect(new Set(data.deposits.map(row => row.id)).size).toBe(data.deposits.length);
      await page.screenshot({ path: join(evidence, 'savings-web-' + n + '.png') });
      console.log('Fictional credits and seven-day trend match server at', n);
    }
  } else if (journey === 'editor') {
    try {
      const { editorJourney } = await import('./home-editor.mjs');
      await editorJourney(page, api, evidence);
    } catch (error) {
      await page.screenshot({ path: join(evidence, 'editor-error.png') });
      console.log('Editor status:', (await page.locator('#home-status').textContent({timeout: 500}).catch(() => 'absent')));
      throw error;
    }
  } else if (journey === 'contract' || journey === 'reading-watch') {
    const tools = await api('/api/artifacts/');
    const reading = tools.find(tool => tool.title === 'Reading List');
    expect(reading).toBeDefined();
    const path = '/api/artifacts/' + reading.id;
    if (journey === 'contract') {
      const html = await readFile(new URL('../dev/samples/reading-list/artifact.html', import.meta.url), 'utf8');
      await api(path, 'PATCH', { body: html, expected_source_revision: reading.source_revision });
      const document = await api(path + '/home-widget');
      const body = await readFile(new URL('../internal/homewidget/examples/reading.json', import.meta.url), 'utf8');
      const preview = await api(path + '/home-widget/preview', 'POST', { body });
      expect(preview.projection.layouts.small[0].number).toBe(75);
      expect(JSON.stringify(preview)).not.toContain('action_ref');
      const saved = await api(path + '/home-widget', 'PUT', { body,
        expected_home_widget_revision: document.home_widget_revision,
        expected_source_revision: document.source_revision });
      expect(saved.body).toBe(body);
      expect(saved.compatible).toBe(true);
    }
    const state = async () => JSON.parse((await api(path + '/state'))['jigsmith.reading-list.v1']);
    const before = await state();
    expect(before.books[0]).toMatchObject({ id: 'b1', read: 142, pages: 190, status: 'reading' });
    await page.goto('/artifacts/' + reading.id);
    const frame = page.frameLocator('#live-artifact-frame');
    await expect(frame.getByText('142 of 190 pages')).toBeVisible();
    await page.screenshot({ path: join(evidence, 'reading-before.png') });
    if (journey === 'reading-watch') {
      console.log('Waiting for the Home Screen page advance.');
      await expect(frame.getByText('143 of 190 pages')).toBeVisible({ timeout: 240000 });
      before.books[0].read++;
      expect(await state()).toEqual(before);
      await page.screenshot({ path: join(evidence, 'reading-after.png') });
      console.log('The open browser received 143 of 190 and only b1.read changed.');
    }
  } else if (journey === 'revoke') {
    const panel = page.locator('section[aria-labelledby=mobile-devices-heading]');
    const button = panel.getByRole('button', { name: /Revoke iPhone/ });
    await expect(button).toHaveCount(1);
    await panel.screenshot({ path: join(evidence, 'devices.png') });
    page.on('dialog', (dialog) => dialog.accept());
    const revoked = page.waitForResponse((res) => res.request().method() === 'DELETE' && res.url().includes('/api/devices/'));
    await button.focus();
    await page.keyboard.press('Enter');
    expect((await revoked).status()).toBe(200);
    await expect(panel).toContainText('No devices connected');
    await panel.screenshot({ path: join(evidence, 'revoked-web.png') });
    await page.reload();
    await expect(panel).toContainText('No devices connected');
  } else {
    throw new Error('Expected a named test journey.');
  }
} finally {
  await browser.close();
}
