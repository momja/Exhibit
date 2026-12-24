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
  const dom = visible(page.byId('cm-editor'));
  dom.contains = el => el === content;
  const textarea = page.byId('body');
  textarea.getClientRects = () => [];
  textarea.artifactEditor = { dom, focus: () => content.focus() };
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

test('a focused text field is someone working, even when recorded as the starter (Safari tap)', async () => {
  const { page, reveal, visible } = await setup();
  const title = visible(page.byId('title'));
  title.tagName = 'INPUT';
  title.type = 'text';
  const button = visible(page.byId('home-save'));
  title.focus();
  // Safari: the tapped button never took focus, so the press recorded
  // the field being typed in as the starter.
  assert.equal(reveal.mayRecoverFocus(title), false);
  assert.equal(reveal.recoverFocus(button, null, title), false, 'completion does not steal from the field');
  assert.equal(page.document.activeElement, title);
  // Landing back on that same field is the one recovery allowed.
  assert.equal(reveal.recoverFocus(title, null, title), true, 'returning focus to the same field still works');
  assert.equal(page.document.activeElement, title);
});

test('textarea, select, contenteditable and CodeMirror all count as text entry', async () => {
  const cases = [
    el => { el.tagName = 'TEXTAREA'; },
    el => { el.tagName = 'SELECT'; },
    el => { el.tagName = 'INPUT'; el.type = 'search'; },
    el => { el.isContentEditable = true; },
    el => { el.closest = sel => sel === '.cm-editor' ? {} : null; },
  ];
  for (const shape of cases) {
    const { page, reveal, visible } = await setup();
    const field = visible(page.byId('field'));
    shape(field);
    const button = visible(page.byId('save'));
    field.focus();
    assert.equal(reveal.mayRecoverFocus(button), false, 'a starter button does not outrank the field holding focus');
    assert.equal(reveal.recoverFocus(button, null, button), false);
    assert.equal(page.document.activeElement, field);
  }
});

test('a focused checkbox is not text entry: its own recovery still works', async () => {
  const { page, reveal, visible } = await setup();
  const box = visible(page.byId('modify'));
  box.tagName = 'INPUT';
  box.type = 'checkbox';
  const button = visible(page.byId('actions-apply'));
  box.focus();
  assert.equal(reveal.mayRecoverFocus(box), true, 'the starter checkbox may recover focus');
  assert.equal(reveal.recoverFocus(button, null, box), true);
  assert.equal(page.document.activeElement, button);
});

test('when the operation removed the field, focus on <body> recovers as before', async () => {
  const { page, reveal, visible } = await setup();
  const field = visible(page.byId('title'));
  field.tagName = 'INPUT';
  field.type = 'text';
  const button = visible(page.byId('home-save'));
  // Nothing is focused: the field that had it was removed mid-flight.
  assert.equal(page.document.activeElement, null);
  assert.equal(reveal.recoverFocus(button, null, field), true);
  assert.equal(page.document.activeElement, button);
});

test('focus stranded on a no-longer-rendered element does not block recovery', async () => {
  const { page, reveal, visible } = await setup();
  const heading = page.byId('actions-panel-title');
  heading.getClientRects = () => [];
  const row = visible(page.byId('source-row'));
  heading.focus();
  assert.equal(page.document.activeElement, heading);
  assert.equal(reveal.mayRecoverFocus(row), true, 'a hidden heading is nobody working');
  assert.equal(reveal.recoverFocus(row, null, row), true, 'the landing the stranded focus blocked now goes through');
  assert.equal(page.document.activeElement, row);
});
