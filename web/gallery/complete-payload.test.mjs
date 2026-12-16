/* The host page's check of a complete() payload (Exh-v81w).
 *
 * The cases are the ones internal/inference/imagemeta_corpus_test.go runs
 * through the server's prepareComplete: each payload must be refused here
 * with exactly the server's words, or come back with exactly the image bytes
 * the server forwards. It loads the built, embedded copy the browser is
 * served, like the other page-script tests.
 */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
const { prepareCompletePayload, withinPayloadBudget, MESSAGES, UNREADABLE } =
  await import(pathToFileURL(path.join(here, '../../internal/api/assets/gallery/complete-payload.js')).href);

const corpus = path.join(here, '../../internal/inference/testdata/imagemeta');
const file = name => readFileSync(path.join(corpus, name));
const cases = JSON.parse(readFileSync(path.join(corpus, 'payloads.json'), 'utf8'));

// The placeholders, expanded as the Go test does: $b64(file) is a corpus file
// in base64, $png(n) a well-formed PNG of exactly n bytes with zero CRCs,
// $bang(n) n "!" characters, and "$nest(n)", quotes included, a schema of n
// nested array levels.
function corpusPNG(n) {
  const out = Buffer.alloc(n);
  out.write('\x89PNG\r\n\x1a\n', 0, 'latin1');
  const chunk = (at, kind, size) => { out.writeUInt32BE(size, at); out.write(kind, at + 4, 'latin1'); return at + 12 + size; };
  let at = chunk(8, 'IHDR', 13);
  out.set([0, 0, 0, 1, 0, 0, 0, 1, 8, 0, 0, 0, 0], 8 + 8);
  at = chunk(at, 'IDAT', n - 8 - 25 - 12 - 12);
  chunk(at, 'IEND', 0);
  return out;
}
const expand = text => text
  .replace(/"\$nest\((\d+)\)"/g, (_, n) => '{"type":"array","items":'.repeat(Number(n)) + '{"type":"string"}' + '}'.repeat(Number(n)))
  .replace(/\$(b64|png|bang)\(([^)]*)\)/g, (_, kind, arg) =>
    kind === 'bang' ? '!'.repeat(Number(arg))
      : (kind === 'b64' ? file(arg) : corpusPNG(Number(arg))).toString('base64'));
const expandValue = value => JSON.parse(expand(JSON.stringify(value)));

const imageParts = payload => (payload.messages ?? []).flatMap(m => (Array.isArray(m.content) ? m.content : []))
  .filter(p => p.type === 'image');

for (const c of cases) {
  test(`corpus: ${c.name}`, () => {
    const payload = expandValue(c.payload);
    const written = value => { try { return JSON.stringify(value); } catch { return null; } }; // null: too deep to write
    const before = written(payload);
    const got = prepareCompletePayload(payload);
    assert.equal(written(payload), before, 'the payload given is not changed');
    if (c.error) {
      assert.deepEqual(got, { ok: false, message: c.error });
      return;
    }
    assert.equal(got.ok, true, got.message);
    const want = expandValue(c.images ?? []);
    assert.deepEqual(imageParts(got.payload).map(p => ({ mimeType: p.mimeType, data: p.data })), want);
  });
}

test('every refusal the host gives is one the corpus holds the server to', () => {
  const held = new Set(cases.map(c => c.error).filter(Boolean));
  for (const [name, message] of Object.entries(MESSAGES)) {
    const texts = typeof message === 'function' ? ['image/png', 'image/jpeg', 'image/webp'].map(message) : [message];
    assert.ok(texts.some(t => held.has(t)), `no corpus case gives ${name}`);
  }
});

// --- what the corpus cannot say in JSON -----------------------------------------

const b64 = name => file(name).toString('base64');

test('the preflight leaves line-wrapped image data to the image decoder', () => {
  // Four valid images can carry more line breaks than the normal text
  // budget. Exercise the preflight alone to avoid writing all the padding.
  const data = '\n'.repeat(8 << 20) + b64('jpeg-all-metadata.in.jpg');
  const image = { type: 'image', mimeType: 'image/jpeg', data };
  const payload = { messages: [{ role: 'user', content: Array(4).fill(image) }] };
  assert.equal(withinPayloadBudget(payload, 'complete'), true);
  assert.equal(withinPayloadBudget(payload, 'decide'), false);
  assert.equal(withinPayloadBudget({ schema: Array(4).fill(image) }, 'complete'), false);
  assert.equal(withinPayloadBudget({ ...payload, schema: Array(4).fill(image) }, 'complete'), false);
  const boxed = { ...image, type: Object('image'), data: Object(data) };
  assert.equal(withinPayloadBudget({ messages: [{ content: Array(4).fill(boxed) }] }, 'complete'), true);
});

test('the preflight exempts four raw images across the whole request, even when shared', () => {
  // Leave 8,192 code units for the messages. One small image fits in that
  // space, but a line-wrapped copy needs the exemption.
  const schema = Array(4095).fill('x'.repeat(8192));
  const small = { type: 'image', mimeType: 'image/jpeg', data: b64('jpeg-all-metadata.in.jpg') };
  const wrapped = { ...small, data: '\n'.repeat(8192) + small.data };
  const payload = (count, image) => ({ schema, messages: Array(count).fill({ role: 'user', content: [image] }) });
  assert.equal(withinPayloadBudget(payload(4, wrapped), 'complete'), true);
  assert.equal(withinPayloadBudget(payload(5, small), 'complete'), true);
  assert.equal(withinPayloadBudget(payload(5, wrapped), 'complete'), false);
});

test('named array properties that JSON skips cannot increase the image allowance', () => {
  const text = 'x'.repeat(8192);
  const overBudget = Array(4097).fill(text);
  const image = { type: 'image', data: text + text };
  const message = { content: [image] };
  const asArray = fields => Object.assign([], fields);
  for (const payload of [
    Object.assign([...overBudget], { messages: [message] }),
    { schema: overBudget, messages: [asArray(message)] },
    { schema: overBudget, messages: [{ content: [asArray(image)] }] },
  ]) {
    assert.equal(withinPayloadBudget(payload, 'complete'), false);
  }
});

test('a cycle cannot give the same image extra room in the preflight', () => {
  const text = 'x'.repeat(8192);
  const message = { type: 'image', data: text + text, content: [] };
  message.content.push(message, message);
  const payload = { messages: [message], schema: Array(4097).fill(text) };
  assert.equal(withinPayloadBudget(payload, 'complete'), false);
});

test('everything but the images is sent as given', () => {
  const payload = {
    system: 'Read receipts.', maxTokens: 200, schema: { type: 'object' },
    messages: [
      { role: 'user', content: 'Earlier question' },
      { role: 'assistant', content: 'Earlier answer' },
      { role: 'user', content: [
        { type: 'text', text: 'What is this?' },
        { type: 'image', mimeType: 'image/jpeg', data: b64('jpeg-all-metadata.in.jpg').replace(/(.{76})/g, '$1\r\n') },
      ] },
    ],
  };
  const got = prepareCompletePayload(payload);
  assert.equal(got.ok, true);
  assert.deepEqual(got.payload, {
    ...payload,
    messages: [payload.messages[0], payload.messages[1], { role: 'user', content: [
      { type: 'text', text: 'What is this?' },
      { type: 'image', mimeType: 'image/jpeg', data: b64('jpeg-all-metadata.out.jpg') },
    ] }],
  });
});

test('the payload is read as JSON will carry it', () => {
  // undefined is dropped, Infinity becomes null, a Date its string, and a
  // lone surrogate U+FFFD, as the server will decode them.
  const got = prepareCompletePayload({
    messages: [{ role: 'user', content: [{ type: 'text', text: 'Hi \ud800' }], extra: undefined }],
    maxTokens: Infinity, system: undefined, schema: { description: new Date(0) },
  });
  assert.equal(got.ok, true);
  assert.deepEqual(got.payload, {
    messages: [{ role: 'user', content: [{ type: 'text', text: 'Hi �' }] }],
    maxTokens: null, schema: { description: '1970-01-01T00:00:00.000Z' },
  });
  // A value JSON cannot carry at all is refused before anything is sent.
  const cyclic = { messages: [] };
  cyclic.messages.push({ role: 'user', content: 'Hi', self: cyclic });
  assert.deepEqual(prepareCompletePayload(cyclic), { ok: false, message: MESSAGES.payloadShape });
  assert.deepEqual(prepareCompletePayload({ prompt: 'Hi', maxTokens: 10n }), { ok: false, message: MESSAGES.payloadShape });
  assert.deepEqual(prepareCompletePayload(undefined), { ok: false, message: MESSAGES.payloadShape });
});

test('mixed-case keys anywhere are refused rather than sent', () => {
  const image = { type: 'image', mimeType: 'image/jpeg', data: b64('jpeg-all-metadata.in.jpg') };
  for (const [payload, message] of [
    [{ Messages: [{ role: 'user', content: [image] }] }, MESSAGES.payloadShape],
    [{ messages: [{ role: 'user', Content: [image] }] }, MESSAGES.messageShape],
    [{ messages: [{ role: 'user', content: [{ ...image, data: undefined, Data: image.data }] }] }, MESSAGES.contentShape],
    [{ messages: [{ role: 'user', content: [{ type: 'image', MimeType: 'image/jpeg', data: image.data }] }] }, MESSAGES.contentShape],
    [{ messages: [{ role: 'user', content: [{ Type: 'image', mimeType: 'image/jpeg', data: image.data }] }] }, MESSAGES.contentShape],
  ]) {
    assert.deepEqual(prepareCompletePayload(payload), { ok: false, message });
  }
});

// --- payloads too deep to walk recursively (Exh-v81w) --------------------------

const nested = (depth, leaf, wrap) => { let v = leaf; for (let k = 0; k < depth; k++) v = wrap(v); return v; };

test('the preflight counts repeated keys and strings each time they are written', () => {
  const text = 'x'.repeat(4096);
  const shared = { [text]: text };
  assert.equal(withinPayloadBudget([shared, shared], 'decide'), true);
  // The keys and values each fit separately and exceed the budget together.
  assert.equal(withinPayloadBudget(Array(5000).fill(shared), 'decide'), false);
});

test('the preflight charges sparse slots and typed array entries', () => {
  assert.equal(withinPayloadBudget(new Array(1 << 19), 'decide'), false);
  assert.equal(withinPayloadBudget(new Uint8Array(1 << 19), 'decide'), false);
});

test('a schema thousands of levels deep is forwarded when it can be written, for the server to refuse', () => {
  // 4,000 nested arrays: JSON carries it, and a recursive reviver over it
  // overflowed the stack, leaving the artifact's call unanswered.
  const schema = nested(4000, [], v => [v]);
  const got = prepareCompletePayload({ prompt: 'Hi', schema });
  assert.equal(got.ok, true, got.message);
  assert.equal(JSON.stringify(got.payload.schema), JSON.stringify(schema));
});

test('a schema too deep to write is refused in the server\'s words, after the messages', () => {
  const schema = nested(20000, { type: 'string' }, v => ({ type: 'object', properties: { a: v } }));
  assert.deepEqual(prepareCompletePayload({ prompt: 'Hi', schema }), { ok: false, message: MESSAGES.schemaSize });
  assert.deepEqual(prepareCompletePayload({ messages: [{ role: 'robot', content: 'Hi' }], schema }), { ok: false, message: MESSAGES.role });
  // Arrays cost the fewest bytes a level, two, and still prove it.
  const arrays = nested(200000, [], v => [v]);
  assert.deepEqual(prepareCompletePayload({ prompt: 'Hi', schema: arrays }), { ok: false, message: MESSAGES.schemaSize });
  // A browser with less stack may fail to write a schema too shallow to prove
  // the bound. Then it is only said to be unreadable.
  const write = JSON.stringify;
  JSON.stringify = (value, ...rest) => {
    if (value && Object.hasOwn(value, 'schema')) throw new RangeError('Maximum call stack size exceeded');
    return write(value, ...rest);
  };
  try {
    assert.deepEqual(prepareCompletePayload({ prompt: 'Hi', schema: nested(100, [], v => [v]) }), { ok: false, message: UNREADABLE });
  } finally {
    JSON.stringify = write;
  }
});

test('nothing in the payload can make preparing it throw', () => {
  const deep = nested(200000, 'x', v => [v]);
  const cyclic = {}; cyclic.self = cyclic;
  const hostile = { get messages() { throw new Error('boom'); } }; // not cloneable, but say it is
  for (const payload of [
    { messages: [{ role: 'user', content: deep }] },
    { messages: deep },
    deep,
    { prompt: 'Hi', schema: cyclic },
    hostile,
    { prompt: 'Hi', schema: { toJSON() { throw new TypeError('no'); } } },
  ]) {
    const got = prepareCompletePayload(payload);
    assert.equal(got.ok, false);
    assert.equal(typeof got.message, 'string');
    assert.ok([...Object.values(MESSAGES).filter(m => typeof m === 'string'), UNREADABLE].includes(got.message), got.message);
  }
});
