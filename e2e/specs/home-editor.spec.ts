import { test, expect } from '../fixtures';

test('Home Screen offers Retry only when loading fails', async ({ page, api, artifacts }) => {
  const created = await api.post('/api/home-templates', { data: { kind: 'daily', title: 'Water log', goal: 9 } });
  expect(created.status(), await created.text()).toBe(201);
  const { id } = artifacts.track((await created.json()).tool);
  await page.setViewportSize({ width: 375, height: 667 });
  await page.route(`**/api/artifacts/${id}/home-widget`, route =>
    route.fulfill({ status: 503, headers: { 'X-Exhibit-Error': 'true' }, json: { error: 'Widget temporarily unavailable.' } }), { times: 1 });
  await page.goto(`/artifacts/${id}/edit`);
  const editor = page.locator('#home-screen');
  const retry = editor.getByRole('button', { name: 'Retry', exact: true });
  const source = editor.getByLabel('Definition JSON');
  await page.locator('[data-settings-row="home-screen"]').click();
  await expect(retry).toHaveAccessibleDescription('Widget temporarily unavailable.');
  await expect(source).toBeDisabled();
  await expect(retry).toBeEnabled();
  await retry.press('Enter');
  await expect(editor.getByRole('group', { name: 'Widget preview' })).toContainText('Water log');
  await expect(source).toBeEnabled();
  await expect(retry).toBeHidden();
  await expect(editor.getByRole('button', { name: 'Check server version' })).toHaveCount(0);

  await editor.locator('[data-home-editor-target="definitionDetails"] > summary').click();
  await source.fill('{"schema":1,"schema":2}');
  await editor.getByRole('button', { name: 'Check and preview' }).click();
  await expect(editor.locator('[data-home-editor-target="checkIssue"]')).toContainText('Fix the error in Definition JSON, then save.');
  await expect(editor.locator('[data-home-editor-target="definitionIssue"]')).toContainText(/duplicate/i);
  await expect(retry).toBeHidden();
});

test('reopening Home Screen detects a newer widget without replacing the draft', async ({ page, api, artifacts }) => {
  const { id } = await artifacts.create('<h1>Water log</h1>');
  await page.goto(`/artifacts/${id}/edit#home-screen`);
  const editor = page.locator('#home-screen');
  const source = editor.getByLabel('Definition JSON');
  await editor.getByRole('button', { name: 'Start from a layout' }).click();
  await editor.getByRole('button', { name: 'Use layout' }).click();
  await expect(editor.getByRole('status')).toContainText('Preview ready.');
  const draft = await source.inputValue();
  await page.locator('[data-settings-row="source-panel"]').click();

  const url = `/api/artifacts/${id}/home-widget`;
  const base = await (await api.get(url)).json();
  const other = await api.put(url, { data: {
    body: JSON.stringify({ ...JSON.parse(draft), title: 'Other tab' }),
    expected_home_widget_revision: base.home_widget_revision,
    expected_source_revision: base.source_revision,
  } });
  expect(other.ok(), await other.text()).toBeTruthy();
  await page.locator('[data-settings-row="home-screen"]').click();
  await expect(editor.getByRole('heading', { name: 'Compare widget versions' })).toBeVisible();
  await expect(source).toHaveValue(draft);
  await expect(editor.getByRole('button', { name: 'Retry' })).toBeHidden();
  await editor.getByRole('button', { name: 'Keep editing my draft' }).click();
  await expect(source).toBeFocused();
  await expect(source).toHaveValue(draft);
});
