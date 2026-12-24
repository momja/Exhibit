import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const flush = async () => { for (let i = 0; i < 16; i++) await Promise.resolve(); };

async function harness() {
  const calls = [], sources = [], timers = new Map();
  let serial = 0;
  const page = loadPageScript([], {
    AbortController,
    setTimeout(fn, delay) { timers.set(++serial, { fn, delay }); return serial; },
    clearTimeout(id) { timers.delete(id); },
    apiFetch: async (path, options) => {
      calls.push([path, options.method]);
      const response = path.includes('/ticket') ? { stream_id: 'stream', sse_ticket: 'new' } :
        { session_id: 'session', stream_id: 'stream', sse_ticket: 'first' };
      return { ok: true, json: async () => response };
    },
    apiEventSource(path, ticket) {
      const source = { path, ticket, closed: false, close() { this.closed = true; },
        emit(id, type, artifactId = 'tool', message) { this.onmessage({ lastEventId: String(id), data: JSON.stringify({ type, artifactId, message }) }); }
      };
      sources.push(source);
      return source;
    }
  });
  const mod = await page.loadModule(fileURLToPath(new URL('./home-generation.js', import.meta.url)));
  const controller = new AbortController();
  const done = mod.generateHome('tool', controller.signal);
  await flush();
  return { done, controller, calls, sources, timers };
}

test('one job reconnects at its cursor with a new ticket, ignoring peers and stale sources', async () => {
  const h = await harness();
  const first = h.sources[0];
  assert.equal(first.ticket, 'first');
  first.emit(8, 'jigsmith_home_widget_saved', 'other');
  first.emit(9, 'jigsmith_widget_saved');
  assert.equal(first.closed, false);
  first.onerror();
  assert.equal(first.closed, true);
  for (const [id, timer] of h.timers) {
    if (timer.delay === 250) { h.timers.delete(id); timer.fn(); }
  }
  await flush();
  const second = h.sources[1];
  assert.equal(second.ticket, 'new');
  assert.match(second.path, /events\?stream_id=stream&since=9/);
  first.emit(10, 'agent_settled');
  assert.equal(second.closed, false);
  second.emit(10, 'jigsmith_home_widget_saved');
  await h.done;
  assert.equal(second.closed, true);
  assert.equal(h.timers.size, 0);
  assert.deepEqual(h.calls, [
    ['/api/artifacts/tool/home-widget/generate', 'POST'],
    ['/api/agent/sessions/session/ticket?stream_id=stream&since=9', 'POST'],
    ['/api/agent/sessions/session?stream_id=stream', 'DELETE']
  ]);
});

test('widget generation reports the reason the server stopped the agent', async () => {
  for (const message of ['The agent timed out.', 'This server has reached its limit.', 'Couldn’t check usage.']) {
    const h = await harness();
    h.sources[0].emit(1, 'jigsmith_spend_cap', 'tool', message);
    await assert.rejects(h.done, { message });
  }
});

test('disconnect, an unexplained limit and a turn with no save close only this process', async () => {
  for (const event of ['abort', 'jigsmith_spend_cap', 'agent_settled']) {
    const h = await harness();
    if (event === 'abort') h.controller.abort();
    else h.sources[0].emit(1, event);
    await assert.rejects(h.done, event === 'jigsmith_spend_cap' ? /Widget generation stopped/ : /Stopped|didn't save a widget/);
    assert.equal(h.sources[0].closed, true);
    assert.equal(h.timers.size, 0);
    assert.equal(h.calls.filter(call => call[1] === 'DELETE').length, 1);
  }
});
