/* The one mutation-answer classification: a 5xx reason is trusted only
 * when our server both marked the response and sent a JSON error
 * sentence. A proxy's status phrase is never shown as our reason. */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const script = fileURLToPath(new URL('../../internal/api/assets/gallery/api-module.js', import.meta.url));

async function loadReader() {
  const page = loadPageScript([], {});
  const { readMutationResponse } = await page.loadModule(script);
  return readMutationResponse;
}

function response({ status, statusText = '', body = null, marked = false, badJson = false }) {
  return {
    ok: status >= 200 && status < 300,
    status,
    statusText,
    headers: { get: name => (marked && name.toLowerCase() === 'x-jigsmith-error' ? 'true' : null) },
    json: async () => { if (badJson) throw new SyntaxError('Unexpected end'); return body; },
  };
}

test('a marked 5xx with a JSON error sentence carries that reason', async () => {
  const read = await loadReader();
  const result = await read(response({ status: 503, statusText: 'Service Unavailable', body: { error: 'The store is down.' }, marked: true }));
  assert.equal(result.kind, 'unsettled');
  assert.equal(result.reason, 'The store is down.');
});

test('a server rolled back to Exhibit can still mark its own error', async () => {
  const read = await loadReader();
  const reply = response({ status: 503, body: { error: 'Try again.' } });
  reply.headers.get = name => name === 'x-exhibit-error' ? 'true' : null;
  assert.equal((await read(reply)).reason, 'Try again.');
});

test('an unmarked 5xx never carries a reason, whatever its body or status phrase', async () => {
  const read = await loadReader();
  const withBody = await read(response({ status: 504, statusText: 'Gateway Timeout', body: { error: 'The store is down.' } }));
  assert.equal(withBody.kind, 'unsettled');
  assert.equal(withBody.reason, null);
  const bare = await read(response({ status: 504, statusText: 'Gateway Timeout' }));
  assert.equal(bare.reason, null);
});

test('a marked 5xx with an unreadable body carries no reason', async () => {
  const read = await loadReader();
  const result = await read(response({ status: 503, statusText: 'Service Unavailable', marked: true, badJson: true }));
  assert.equal(result.kind, 'unsettled');
  assert.equal(result.reason, null, 'the marker alone does not make the status phrase our sentence');
});

test('a 409 and a refusal still carry the server sentence', async () => {
  const read = await loadReader();
  const conflict = await read(response({ status: 409, body: { error: 'Changed elsewhere.' } }));
  assert.equal(conflict.kind, 'unsettled');
  assert.equal(conflict.reason, 'Changed elsewhere.');
  const refused = await read(response({ status: 422, statusText: 'Unprocessable Entity', body: { error: 'Not valid.' } }));
  assert.equal(refused.kind, 'refused');
  assert.equal(refused.reason, 'Not valid.');
});

test('a successful empty answer is ok, and a failed validator is unreadable', async () => {
  const read = await loadReader();
  const empty = await read(response({ status: 204, badJson: true }));
  assert.equal(empty.kind, 'ok');
  assert.equal(JSON.stringify(empty.data), '{}');
  const unreadable = await read(response({ status: 200, body: {} }),
    data => typeof data?.widget_revision === 'string');
  assert.equal(unreadable.kind, 'unreadable');
});
