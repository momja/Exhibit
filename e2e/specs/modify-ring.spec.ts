import path from 'node:path';
import { test, expect, type Page } from '@playwright/test';
import { loadSubject, openArtifact, queryFor } from '../modify-ring.mjs';

// What a ring picks depends on layout, painting and clipping, so these run the
// shipped resolver on real pages. web/gallery/modify-capture.test.mjs covers
// the choices that need only boxes.
const VIEW = { width: 400, height: 700 };
test.use({ viewport: VIEW });

type Box = { x: number, y: number, width: number, height: number };

// Rings the space around a box and returns the ids chosen.
async function ring(page: Page, html: string, { x, y, width, height }: Box) {
  const subject = await loadSubject(path.join(import.meta.dirname, '../..'));
  const frame = await openArtifact(page, subject, `<!doctype html><head><style>body{margin:0;font:16px sans-serif}</style></head><body>${html}`);
  const points = Array.from({ length: 64 }, (_, i) => {
    const angle = 2 * Math.PI * i / 64, corner = (n: number) => Math.sign(n) * Math.abs(n) ** 0.6;
    return { x: x + width / 2 + (width / 2 + 8) * corner(Math.cos(angle)), y: y + height / 2 + (height / 2 + 8) * corner(Math.sin(angle)) };
  });
  const { query } = queryFor(subject.geometry, points, VIEW)!;
  const [reply] = await page.evaluate(query => (window as any).ask([query]), query);
  const ids = await frame!.evaluate((selectors: string[]) => selectors.map(s => document.querySelector(s)!.id).sort(), reply.selectors);
  return { ids, frame: frame! };
}

const at = (left: number, top: number, width: number, height: number, more = '') =>
  `style="position:absolute;left:${left}px;top:${top}px;width:${width}px;height:${height}px;${more}"`;

test('a ring around two buttons beside loose text names both buttons', async ({ page }) => {
  const { ids } = await ring(page, `<div id="row" style="padding:100px 20px">A label that runs on
    <button id="one" ${at(200, 95, 70, 30)}>One</button><button id="two" ${at(280, 95, 70, 30)}>Two</button></div>`,
    { x: 200, y: 95, width: 150, height: 30 });
  expect(ids).toEqual(['one', 'two']);
});

test('a ring around everything in a roomy container names the things, not one of them', async ({ page }) => {
  const toolbar = await ring(page, `<div id="bar" ${at(60, 100, 220, 40, 'background:#eee;display:flex;justify-content:space-evenly')}>
    <button id="one" style="width:70px;height:40px">One</button><button id="two" style="width:70px;height:40px">Two</button></div>`,
    { x: 87, y: 100, width: 167, height: 40 });
  expect(toolbar.ids).toEqual(['one', 'two']);
  const list = await ring(page, `<div id="list" ${at(40, 100, 288, 80, 'background:#eee;padding:16px')}>
    <div id="one" style="height:40px;background:#ccc">One</div><div id="two" style="height:40px;background:#ddd">Two</div></div>`,
    { x: 56, y: 116, width: 288, height: 80 });
  expect(list.ids).toEqual(['one', 'two']);
});

test('a ring around a group and its neighbour names everything it holds', async ({ page }) => {
  const button = (id: string) => `<button id="${id}" style="width:70px;height:40px">${id}</button>`;
  for (const padding of [4, 8, 16, 24]) {
    const { ids } = await ring(page, `<div id="bar" ${at(20, 100, 370, 90, 'display:flex;align-items:center;gap:12px')}>
      <div id="group" style="display:flex;gap:8px;padding:${padding}px;background:#eee">${button('one')}${button('two')}</div>${button('three')}<button id="far" style="margin-left:auto;width:36px;height:40px">x</button></div>`,
      { x: 20 + padding, y: 125, width: 230 + padding, height: 40 });
    expect(ids, `${padding}px padding`).toContain('three');
    expect(ids.includes('group') || (ids.includes('one') && ids.includes('two')), `${padding}px padding: ${ids}`).toBe(true);
  }
});

test('a ring along the edges of a button names the button, not its label', async ({ page }) => {
  const { ids } = await ring(page, `<button id="button" ${at(100, 100, 120, 44)}><span id="inner" style="display:flex;gap:6px">
    <svg id="icon" width="16" height="16"><rect width="16" height="16"/></svg><b id="label">Save</b></span></button>`,
    { x: 108, y: 108, width: 104, height: 28 });
  expect(ids).toEqual(['button']);
});

test('a ring over the empty space beside a heading does not name it', async ({ page }) => {
  const { ids } = await ring(page, '<h1 id="title" style="margin:100px 0 0;font-size:20px;line-height:60px">Short</h1>',
    { x: 220, y: 105, width: 100, height: 50 });
  expect(ids).toEqual([]);
});

test('a ring over a dialog never names what is behind it', async ({ page }) => {
  const { ids } = await ring(page, `<p id="behind-1" ${at(100, 200, 150, 30, 'background:#ccc')}>One</p><p id="behind-2" ${at(100, 240, 150, 30, 'background:#ccc')}>Two</p>
    <div id="dialog" style="position:fixed;inset:0;background:white"><h1 id="title">Dialog</h1></div>`,
    { x: 100, y: 200, width: 150, height: 70 });
  expect(ids.filter((id: string) => id.startsWith('behind'))).toEqual([]);
});

test('a ring names no item that its container clips away', async ({ page }) => {
  const { ids } = await ring(page, `<div id="strip" ${at(50, 100, 120, 40, 'overflow:hidden')}>
    <b id="shown" ${at(10, 5, 100, 30, 'background:#ccc')}>Shown</b><b id="clipped" ${at(125, 5, 100, 30, 'background:#ccc')}>Clipped</b></div>`,
    { x: 60, y: 105, width: 215, height: 30 });
  expect(ids).not.toContain('clipped');
});

test('a ring around some bars of a chart names those bars', async ({ page }) => {
  const bars = Array.from({ length: 8 }, (_, i) => `<rect id="bar-${i}" x="${10 + 45 * i}" y="40" width="35" height="100" fill="teal"/>`).join('');
  const { ids } = await ring(page, `<svg id="chart" width="380" height="180" style="display:block;margin-top:100px">${bars}</svg>`,
    { x: 100, y: 140, width: 125, height: 100 });
  expect(ids).toEqual(['bar-2', 'bar-3', 'bar-4']);
});

test('a ring around a small picture names the picture, not its shapes', async ({ page }) => {
  const { ids } = await ring(page, `<svg id="icon" width="60" height="60" viewBox="0 0 60 60" style="position:absolute;left:100px;top:100px">
    <circle id="face" cx="30" cy="30" r="28" fill="gold"/><circle id="eye" cx="20" cy="24" r="4"/><circle id="eye-2" cx="40" cy="24" r="4"/></svg>`,
    { x: 102, y: 102, width: 56, height: 56 });
  expect(ids).toEqual(['icon']);
});

test('an element without a box of its own gives way to its children', async ({ page }) => {
  const { ids, frame } = await ring(page, `<div style="display:grid;grid-template-columns:100px 100px;gap:8px;padding:100px 50px">
    <div id="group" style="display:contents"><b id="one" style="background:#ccc">One</b><b id="two" style="background:#ccc">Two</b></div>
    <b>Three</b></div>`, { x: 50, y: 100, width: 208, height: 19 });
  expect(ids).toEqual(['one', 'two']);
  await highlight(page);
  expect(await outlines(frame)).toHaveLength(2);
});

test('children placed outside their parent are still found', async ({ page }) => {
  const { ids } = await ring(page, `<div id="parent" style="height:50px;background:#eee">
    <b id="one" ${at(60, 300, 100, 40, 'position:fixed;background:#ccc')}>One</b><b id="two" ${at(170, 300, 100, 40, 'position:fixed;background:#ccc')}>Two</b></div>`,
    { x: 60, y: 300, width: 210, height: 40 });
  expect(ids).toEqual(['one', 'two']);
});

test('the highlight hugs a heading and follows its words', async ({ page }) => {
  const { ids, frame } = await ring(page, '<h1 id="title" style="margin:100px 0 0;font-size:20px;line-height:24px"><span id="words" style="position:relative">Short</span></h1>',
    { x: 0, y: 100, width: 50, height: 24 });
  expect(ids).toEqual(['title']);
  await highlight(page);
  const [before] = await outlines(frame);
  expect(before.width).toBeLessThan(80);
  await frame.evaluate(() => {
    document.getElementById('words')!.style.left = '120px';
    dispatchEvent(new Event('resize'));
  });
  await expect.poll(async () => (await outlines(frame))[0].x - before.x).toBe(120);
});

const highlight = (page: Page) => page.evaluate(() => frames[0].postMessage({ __exSnippet: 'modify-highlight', requestIds: ['r0'] }, '*'));
async function outlines(frame: any): Promise<Box[]> {
  const read = () => frame.evaluate(() => [...document.querySelectorAll('html > div:last-child > div')]
    .map(node => (node as HTMLElement).getBoundingClientRect().toJSON()).filter(box => box.width));
  await expect.poll(async () => (await read()).length).toBeGreaterThan(0);
  return read();
}

test('dense rows do not turn a ring around two of them into the whole list', async ({ page }) => {
  const cells = '<i style="float:left;width:4px;height:4px;background:#999"></i>'.repeat(300);
  const rows = Array.from({ length: 20 }, (_, i) => `<div id="row-${i}" style="height:40px;overflow:hidden;background:#eee">${i < 2 ? cells : 'Row'}</div>`).join('');
  const { ids } = await ring(page, `<div id="list" style="padding-top:620px">${rows}</div>`, { x: 8, y: 628, width: 384, height: 64 });
  expect(ids).not.toContain('list');
  expect(ids).toContain('row-0');
});

test('a ring sees past fully transparent elements', async ({ page }) => {
  const box = { x: 100, y: 100, width: 100, height: 40 };
  const covered = await ring(page, `<b id="target" ${at(100, 100, 100, 40, 'background:#ccc')}>Target</b><div id="overlay" style="position:fixed;inset:0;opacity:0;background:red"></div>`, box);
  expect(covered.ids).toEqual(['target']);
  const stacked = `<div style="position:fixed;inset:0"></div>`.repeat(5000);
  const deep = await ring(page, `${stacked}<b id="target" ${at(100, 100, 100, 40, 'background:#ccc')}>Target</b><div style="position:fixed;inset:0;opacity:0"></div>
    <script>window.checks = 0; const check = Element.prototype.checkVisibility;
    Element.prototype.checkVisibility = function (options) { checks++; return check.call(this, options); };</script>`, box);
  expect(deep.ids).toEqual(['target']);
  expect(await deep.frame.evaluate(() => (window as any).checks)).toBeLessThan(2000);
  const hidden = await ring(page, `<div id="parent" style="opacity:0"><button id="ghost" ${at(100, 100, 100, 40)}>Ghost</button></div>`, box);
  expect(hidden.ids).toEqual([]);
});

test('an element that shows only generated content is highlighted', async ({ page }) => {
  const { ids, frame } = await ring(page, `<style>#save::before{content:"Save"}</style><div id="save" ${at(100, 100, 100, 40)}></div>`,
    { x: 100, y: 100, width: 100, height: 40 });
  expect(ids).toEqual(['save']);
  await highlight(page);
  expect(await outlines(frame)).toHaveLength(1);
});

// The host gives up on an answer after 750 ms. Time varies by machine, so this
// bounds the layout reads and hit tests, which are what grow.
test('a huge or very deep artifact costs a bounded amount of work', async ({ page }) => {
  const count = `<script>window.reads = 0; const measure = Element.prototype.getBoundingClientRect;
    Element.prototype.getBoundingClientRect = function () { reads++; return measure.call(this); };
    window.hits = 0; const hit = document.elementFromPoint; document.elementFromPoint = function (x, y) { hits++; return hit.call(this, x, y); };</script>`;
  const target = '<b id="target" style="position:fixed;left:100px;top:100px;width:80px;height:30px;background:#ccc">Target</b>';
  const box = { x: 100, y: 100, width: 80, height: 30 };
  for (const build of [
    `list.innerHTML = '${target}' + '<p>Row</p>'.repeat(25000)`,
    `list.style.paddingTop = 0; list.innerHTML = '<div style="position:fixed;left:100px;top:100px;width:80px;height:30px" id="target">' + '<i style="float:left;width:3px;height:1px;background:#999"></i>'.repeat(700) + '</div>' + '<p style="position:relative">Row</p>'.repeat(2700)`,
    `let at = list; for (let i = 0; i < 1000; i++) at = at.appendChild(document.createElement('div')); at.innerHTML = '${target}'`,
  ]) {
    const { ids, frame } = await ring(page, `${count}<div id="list" style="padding-top:200px"></div>
      <script>{ const list = document.getElementById('list'); ${build} }</script>`, box);
    expect(ids).toEqual(['target']);
    expect(await frame.evaluate(() => (window as any).reads)).toBeLessThan(5000);
    expect(await frame.evaluate(() => (window as any).hits)).toBeLessThanOrEqual(169 + 32);
  }
});
