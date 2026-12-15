import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

async function preview() {
  const page = loadPageScript([]);
  const create = page.document.createElement;
  page.document.createElement = tag => {
    const element = create(tag);
    element.append = (...nodes) => element.children.push(...nodes);
    return element;
  };
  const target = page.byId('preview');
  const { drawPreview } = await page.loadModule(fileURLToPath(new URL('./home-preview.js', import.meta.url)));
  const fixture = name => JSON.parse(readFileSync(new URL('../../internal/homewidget/testdata/' + name + '-projection.json', import.meta.url)));
  return { draw: value => {
    drawPreview(target, value, 'small');
    return target.children;
  }, fixture };
}

test('a denied source keeps the confirmed value and time in the editor', async () => {
  const { draw, fixture } = await preview();
  const report = fixture('scheduled');
  const items = draw(report);
  assert.equal(items[1].children[0].textContent, '42');
  assert.equal(items[2].textContent, 'Refresh failed');
  const last = new Date(report.source.last_success * 1000).toLocaleString();
  assert.equal(items[3].textContent, 'Last successful refresh · ' + last);
  report.source = { multiple: true, last_success: 0, failed: false };
  assert.equal(draw(report).at(-1).textContent, 'Waiting for all sources');
  delete report.source;
  assert.equal(draw(report).at(-1).textContent, 'Data saved ' + last);
});

test('the editor never dispatches a live control even on a misrouted projection', async () => {
  const { draw, fixture } = await preview();
  const water = fixture('water');
  water.layouts.small.at(-1).control.preview = 1;
  const button = draw(water).at(-1);
  assert.equal(button.disabled, true);
  assert.equal(button.dataset.preview, undefined);
});
