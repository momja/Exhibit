import { apiFetch, apiEventSource } from './api-module.js';
import { msg } from './messages.js';

// Only the initial POST can start a turn. A reconnect spends a fresh ticket
// against the same process and resumes after the last consumed event.
export async function generateHome(id, signal) {
  // Stop works before the POST returns: the abort signal rides the
  // request itself, and a failed POST reaches the owner as the shared
  // unreachable sentence, never the browser's own fetch wording.
  let response;
  try {
    response = await apiFetch('/api/artifacts/' + encodeURIComponent(id) + '/home-widget/generate', { method: 'POST', signal });
  } catch (error) {
    if (signal?.aborted) throw new Error(msg('home.generation.stopped'));
    throw new Error(msg('editorSession.unreachable'));
  }
  const job = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(job.error || msg('home.generation.startFailed'));
  if (!job.session_id || !job.stream_id || !job.sse_ticket) throw new Error(msg('home.generation.incomplete'));
  const path = '/api/agent/sessions/' + encodeURIComponent(job.session_id);
  try {
    await watch(job, path, id, signal);
  } finally {
    // A one-shot session cannot be continued. Only close the exact process
    // from this invocation, even if its conversation ID was later reused.
    apiFetch(path + '?stream_id=' + encodeURIComponent(job.stream_id), { method: 'DELETE' }).catch(() => {});
  }
}

function watch(job, path, artifact, signal) {
  return new Promise((resolve, reject) => {
    let source, retry, cursor = 0, retries = 0, ended = false;
    const closing = new AbortController();
    const timer = setTimeout(() => finish(msg('home.generation.timedOut')), 180000);
    const stop = () => finish(msg('home.generation.stopped'));
    function finish(problem) {
      if (ended) return;
      ended = true;
      signal.removeEventListener('abort', stop);
      closing.abort();
      clearTimeout(retry);
      clearTimeout(timer);
      source?.close();
      if (problem) reject(new Error(problem));
      else resolve();
    }

    function query() {
      return '?' + new URLSearchParams({ stream_id: job.stream_id, since: String(cursor) });
    }

    function reconnect() {
      if (ended) return;
      if (++retries > 5) {
        finish(msg('home.generation.lostContact'));
        return;
      }
      retry = setTimeout(async () => {
        try {
          const response = await apiFetch(path + '/ticket' + query(), { method: 'POST', signal: closing.signal });
          if (response.status === 404) return finish(msg('home.generation.ended'));
          if (!response.ok) return reconnect();
          const state = await response.json();
          if (!state.sse_ticket || state.stream_id !== job.stream_id) return finish(msg('home.generation.unavailable'));
          connect(state.sse_ticket);
        } catch { reconnect(); }
      }, Math.min(5000, 250 * 2 ** (retries - 1)));
    }

    function connect(ticket) {
      if (ended) return;
      const events = apiEventSource(path + '/events' + query(), ticket);
      source = events;
      events.onerror = () => {
        if (source !== events || ended) return;
        events.close();
        source = null;
        reconnect();
      };
      events.onmessage = message => {
        if (source !== events || ended) return;
        let event;
        try { event = JSON.parse(message.data); } catch { return; }
        const seq = Number(message.lastEventId);
        if (Number.isSafeInteger(seq) && seq > cursor) cursor = seq;
        switch (event.type) {
          case 'jigsmith_home_widget_saved':
            if (event.artifactId === artifact) finish();
            break;
          case 'jigsmith_guard_blocked': finish(event.message || msg('home.generation.declined')); break;
          case 'jigsmith_spend_cap': finish(event.message || msg('home.generation.interrupted')); break;
          case 'agent_settled':
          case 'jigsmith_session_closed':
            finish(msg('home.generation.unconfirmed'));
        }
      };
    }

    if (signal.aborted) return stop();
    signal.addEventListener('abort', stop, { once: true });
    connect(job.sse_ticket);
  });
}
