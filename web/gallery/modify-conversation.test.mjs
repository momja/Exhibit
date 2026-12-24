import { test } from 'node:test';
import assert from 'node:assert/strict';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
const CONVERSATION_JS = path.join(here, 'modify-conversation.js');
const ARTIFACT = 'art-1';

function descendants(node, className, out = []) {
  if (node?.classList?.contains?.(className)) out.push(node);
  for (const child of node?.children || []) descendants(child, className, out);
  return out;
}

async function transcriptPage() {
  const page = loadPageScript([], {});
  page.byId('modify-mode').dataset.artifactId = ARTIFACT;
  page.byId('modify-conversation').dataset.attachmentsEnabled = 'true';
  const mod = await page.loadModule(CONVERSATION_JS);
  return { page, mod, messages: page.byId('messages') };
}

function attachmentEcho(content, timestamp, attachments) {
  return {
    type: 'message_end',
    message: { role: 'user', content, timestamp },
    attachments,
    attachments_inherited: false
  };
}

test('live transcript forwards a server attachment removal once with live session scope', async () => {
  const { page, mod, messages } = await transcriptPage();
  const transcript = mod.createTranscript({ messages });
  // The live session id reaches the transcript through its session-changed event.
  await page.document.dispatchEvent({
    type: 'jigsmith:agent-session-changed',
    detail: { sessionId: 'sess-live', previousSessionId: null }
  });
  const removed = [];
  page.document.addEventListener('jigsmith:attachment-removed', event => removed.push(event.detail));
  const file = { id: 'att-1', name: 'notes.csv', mime_type: 'text/csv', size: 8 };
  const other = { id: 'att-2', name: 'other.png', mime_type: 'image/png', size: 9 };
  transcript.renderEvent(attachmentEcho('first', 1, [file, other]));
  transcript.renderEvent(attachmentEcho('second', 2, [file]));

  transcript.renderEvent({ type: 'jigsmith_attachment_removed', attachment_id: 'att-1' });
  transcript.renderEvent({ type: 'jigsmith_attachment_removed', attachment_id: 'att-1' });

  assert.equal(removed.length, 1, 'a repeated server line announces once');
  assert.equal(removed[0].artifactId, ARTIFACT);
  assert.equal(removed[0].sessionId, 'sess-live');
  assert.equal(removed[0].attachmentId, 'att-1');
  const items = descendants(messages, 'modify-attachment');
  assert.equal(items.length, 3);
  const affected = items.filter(item => item.dataset.attachmentId === 'att-1');
  const unaffected = items.filter(item => item.dataset.attachmentId === 'att-2');
  assert.equal(affected.length, 2);
  assert.equal(affected.every(item => item.classList.contains('is-unavailable')), true);
  assert.equal(affected.every(item => item.dataset.unavailable === 'true'), true);
  assert.equal(unaffected[0].classList.contains('is-unavailable'), false);
  transcript.dispose();
});

test('local removal and its server echo share one document removal notification', async () => {
  const { page, mod, messages } = await transcriptPage();
  page.window.confirm = () => true;
  const requests = [];
  const views = mod.createAttachmentViews({
    artifactId: ARTIFACT,
    confirm: () => true,
    fetch: async (url, options = {}) => {
      requests.push({ url, method: options.method || 'GET' });
      return { ok: true, status: 200, json: async () => ({ attachment: { id: 'att-1', unavailable: true } }) };
    }
  });
  const transcript = mod.createTranscript({ messages, attachmentViews: views });
  await page.document.dispatchEvent({ type: 'jigsmith:agent-session-changed', detail: { sessionId: 'sess-live' } });
  const removed = [];
  page.document.addEventListener('jigsmith:attachment-removed', event => removed.push(event.detail));
  const file = { id: 'att-1', name: 'notes.csv', mime_type: 'text/csv', size: 8 };
  transcript.renderEvent(attachmentEcho('first', 1, [file]));
  transcript.renderEvent(attachmentEcho('second', 2, [file]));
  const removeButton = descendants(messages, 'modify-attachment-remove')[0];
  await views.handleClick({ target: removeButton, preventDefault() {} }, { root: messages, sessionId: 'sess-live' });
  assert.equal(removed.length, 1);
  assert.equal(requests.length, 1);
  assert.equal(requests[0].method, 'DELETE');
  transcript.renderEvent({ type: 'jigsmith_attachment_removed', attachment_id: 'att-1' });
  assert.equal(removed.length, 1, 'the server echo does not announce the same removal again');
  assert.equal(descendants(messages, 'modify-attachment').every(item => item.classList.contains('is-unavailable')), true);
  transcript.dispose();
  views.dispose();
});

test('live transcript shows the unsaved History notice from its server event', async () => {
  const { page, mod, messages } = await transcriptPage();
  const transcript = mod.createTranscript({ messages });
  transcript.renderEvent({ type: 'jigsmith_transcript_unsaved' });
  const errors = descendants(messages, 'modify-message-error');
  assert.equal(errors.length, 1);
  assert.match(errors[0].textContent, /Newer work is unsaved/);
  transcript.dispose();
});
