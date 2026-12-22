/* focusAndReveal must land focus somewhere real: a hidden textarea
 * behind CodeMirror, a control inside a hidden block, or a disabled
 * button cannot take focus, and pretending otherwise strands keyboard
 * users on <body>. The visible editor, then the section heading, are
 * the fallbacks, in that order. */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { loadPageScript } from './testdom.mjs';

async function setup() {
  const page = loadPageScript([], { CustomEvent });
  page.window.innerHeight = 640;
  page.window.scrollBy = () => {};
  const reveal = await page.loadModule(new URL('../../internal/api/assets/gallery/focus-reveal.js', import.meta.url).pathname);
  const visible = el => { el.getClientRects = () => [{}]; el.getBoundingClientRect = () => ({ top: 100, bottom: 140 }); return el; };
  return { page, reveal, visible };
}

test('a hidden textarea behind CodeMirror focuses the visible editor content', async () => {
  const { page, reveal, visible } = await setup();
  const content = visible(page.byId('cm-content'));
  const editor = { classList: { contains: name => name === 'cm-editor' }, querySelector: () => content };
  const textarea = page.byId('body');
  textarea.getClientRects = () => [];
  textarea.nextElementSibling = editor;
  assert.equal(reveal.focusAndReveal(textarea), true);
  assert.equal(page.document.activeElement, content, 'focus lands in the editor the user can see');
});

test('a disabled control falls back to its section heading', async () => {
  const { page, reveal, visible } = await setup();
  const heading = visible(page.byId('home-screen-title'));
  const button = visible(page.byId('home-save'));
  button.disabled = true;
  button.closest = sel => sel === 'section' ? { querySelector: () => heading } : null;
  assert.equal(reveal.focusAndReveal(button), true);
  assert.equal(page.document.activeElement, heading);
});

test('a control in a hidden container falls back to the visible heading, not the hidden control', async () => {
  const { page, reveal, visible } = await setup();
  const heading = visible(page.byId('widget-panel-title'));
  const trigger = page.byId('widget-generate');
  trigger.getClientRects = () => [];
  trigger.closest = sel => sel === 'section' ? { querySelector: () => heading } : null;
  assert.equal(reveal.focusAndReveal(trigger), true);
  assert.equal(page.document.activeElement, heading);
});

test('recoverFocus does not steal focus from a person typing elsewhere', async () => {
  const { page, reveal, visible } = await setup();
  const typing = visible(page.byId('title'));
  const button = visible(page.byId('home-save'));
  typing.focus();
  assert.equal(page.document.activeElement, typing);
  assert.equal(reveal.recoverFocus(button, null, button), false, 'a finishing operation leaves the typist alone');
  assert.equal(page.document.activeElement, typing);
});

test('recoverFocus returns focus when the starter lost it to the operation', async () => {
  const { page, reveal, visible } = await setup();
  const button = visible(page.byId('home-screen-title'));
  // Nothing holds focus: the disabled starter dropped it to <body>.
  assert.equal(reveal.recoverFocus(button, null, button), true);
  assert.equal(page.document.activeElement, button);
});
