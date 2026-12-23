import { test } from 'node:test';
import { readFileSync } from 'node:fs';
import assert from 'node:assert/strict';
import { diagnosticsTime, readPreviewDiagnostics } from './modify-diagnostics.js';
import { connectModifyPrivacy } from './modify-privacy.js';

test('overlapping default updates can report shared twice across a private interval', t => {
  const root = { dataset: { previewPeriod: 'initial' }, querySelector: () => ({}) };
  const privacy = connectModifyPrivacy({ root });
  t.after(() => privacy.dispose());
  const clock = t.mock.method(performance, 'now', () => 100);
  privacy.show(false, 0, { id: 'first', period: 'initial' });
  privacy.show(false, 0);
  assert.equal(privacy.diagnosticsSince(0), 0, 'uninterrupted startup still includes early failures');
  privacy.show(false, 1);
  const first = privacy.diagnosticsSince(1);
  assert.equal(first, diagnosticsTime());
  clock.mock.mockImplementation(() => 200);
  privacy.show(false, 2);
  assert.ok(privacy.diagnosticsSince(2) > first);
  assert.equal(privacy.diagnosticsSince(1), null);
  clock.mock.mockImplementation(() => 300);
  privacy.show(false, 2);
  assert.ok(privacy.diagnosticsSince(2) < diagnosticsTime(), 'a repeated report keeps the same cutoff');
  privacy.show(false, 0, { id: 'first', period: 'initial' });
  assert.equal(privacy.diagnosticsSince(0), null, 'a duplicate start cannot roll back the same process');
  assert.ok(privacy.diagnosticsSince(2) < diagnosticsTime());
});

function preview(data, beforeReply) {
  const frame = Object.assign(new EventTarget(), {
    isConnected: true, clientWidth: 650, clientHeight: 480,
    dataset: { artifactChannel: 'viewer' },
    contentWindow: {
      postMessage(message, target, [port]) {
        frame.sent = { message, target };
        beforeReply?.(frame);
        port.postMessage({ version: 7, channel: 'viewer', ...data });
        port.close();
      }
    }
  });
  return frame;
}

test('only public routing goes to the frame and only fixed categories and numbers come back', async () => {
  const at = diagnosticsTime() - 100;
  const secret = 'secret from an exception or URL';
  const frame = preview({ title: secret, droppedAt: at - 1, events: [
    { at: at - 1, kind: 'error', detail: 'ReferenceError' },
    { at, kind: 'error', detail: 'TypeError', line: 43, column: 7, message: secret },
    { at, kind: 'error', detail: 'TypeError', line: 43, column: 7 },
    { at, kind: 'resource', detail: 'script', url: secret, line: -23, column: secret },
    { at, kind: 'unhandledrejection', detail: secret, stack: secret },
    { at, kind: 'resource', detail: secret }
  ] });
  const { channel, preview: report } = await readPreviewDiagnostics(frame, 'art', at - 1);
  assert.deepEqual(frame.sent, { message: { __avDiagnostics: true, artifactId: 'art' }, target: '*' });
  assert.equal(channel, 'viewer');
  assert.equal(JSON.stringify(report).includes(secret), false);
  assert.equal(report.truncated, false);
  assert.deepEqual(report.events.map(e => [e.kind, e.detail, e.line, e.column, e.count]), [
    ['error', 'TypeError', 43, 7, 2], ['resource', 'script', 0, 0, 1],
    ['unhandledrejection', 'unknown', 0, 0, 1],
    ['resource', 'other', 0, 0, 1]
  ]);
  assert.ok(report.events.every(e => e.age_ms >= 100));
});

test('the host preserves each category in the shared API contract', async () => {
  const contract = new URL('../../internal/agent/testdata/preview-diagnostics.json', import.meta.url);
  for (const [kind, details] of Object.entries(JSON.parse(readFileSync(contract, 'utf8')))) {
    const events = details.map(detail => ({ at: diagnosticsTime(), kind, detail }));
    const { preview: report } = await readPreviewDiagnostics(preview({ events }), 'art', 0);
    assert.deepEqual(report.events.map(e => e.detail), details);
  }
});

test('the frame cannot send more than the last 20 failures', async () => {
  const at = diagnosticsTime() - 100;
  const events = Array.from({ length: 100 }, (_, line) => ({ at, line, kind: 'error', detail: 'SyntaxError' }));
  const { preview: report } = await readPreviewDiagnostics(preview({ events, droppedAt: at }), 'art', 0);
  assert.equal(report.truncated, true);
  assert.equal(report.events.length, 20);
  assert.equal(report.events[0].line, 80);
});

test('array properties from the frame cannot interrupt a diagnostics read', { timeout: 1500 }, async () => {
  for (const key of ['slice', 'constructor']) {
    const events = [{ at: diagnosticsTime(), kind: 'error', detail: 'TypeError' }];
    events[key] = 0;
    const result = await readPreviewDiagnostics(preview({ events }), 'art', 0);
    assert.equal(result.preview.events[0].detail, 'TypeError');
  }
});

test('a replaced document, invalid report or different viewer is never reported as a clean preview', async () => {
  for (const frame of [
    null, preview({ events: [] }, f => { f.isConnected = false; }),
    preview({ events: [] }, f => { f.dataset.artifactChannel = 'another'; }),
    preview({ events: [] }, f => f.dispatchEvent(new Event('load'))),
    preview({ events: [], channel: 'other' }), preview({ events: null }), preview({ events: [], version: 0 }),
    preview({ events: [null] }), preview({ events: [{ at: 12, kind: 'unknown' }] }),
    preview({ events: [{ at: 12, kind: 'policy', detail: 'connect-src' }] }),
    preview({ events: [{ at: Number.MAX_SAFE_INTEGER, kind: 'error', detail: 'Error' }] })
  ]) {
    const result = await readPreviewDiagnostics(frame, 'art', 0);
    assert.equal(result?.preview ?? null, null);
  }
  const result = await readPreviewDiagnostics(preview({ events: [] }), 'art', 0);
  assert.deepEqual(result.preview.events, []);
});
