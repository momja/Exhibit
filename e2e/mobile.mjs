// Run only against dev/iosserver. Verify its fresh test CA before teaching
// this isolated Chromium process about the leaf's public key.
import { createHash, X509Certificate } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import { connect } from 'node:tls';
import { join } from 'node:path';
import { chromium, expect } from '@playwright/test';

const [directory, evidence, journey] = process.argv.slice(2);
if (!directory || !evidence) throw new Error('Pass the test server directory, external evidence directory and journey.');
const port = Number(process.env.EXHIBIT_IOS_PORT || 19443);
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
  if (journey === 'revoke') {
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
