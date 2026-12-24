import { msg } from './messages.js';

// Bridge module callers to the shared credential client while classic pages
// still load api.js. Keep its read-only and authentication rules in one place.
export function apiFetch(path, options) {
  return window.apiFetch(path, options);
}

// A response header of ours, under either name: a server rolled back to before
// the rename sends only the old one.
export function responseHeader(response, name) {
  const current = name.toLowerCase();
  return response.headers.get(current) || response.headers.get(current.replace('jigsmith', 'exhibit'));
}

// Do not follow a login redirect as if it were an authenticated response.
// The one classification for an editor mutation's answer.
// kind: ok (a valid representation, when `validate` is given and
// required), unreadable (ok status, no usable representation — the
// write may have landed), signed-out, unsettled (409/5xx: may have
// landed), refused (a definite answer). A 5xx reason is trusted only
// when our server marked it (writeError's X-Jigsmith-Error header);
// a proxy's bare status phrase is never shown raw, and no English
// word list decides that.
export async function readMutationResponse(response, validate) {
  const data = await response.json?.().catch(() => null);
  if (response.ok) {
    return !validate || validate(data) ? { kind: 'ok', data: data ?? {} } : { kind: 'unreadable', data };
  }
  const serverError = typeof data?.error === 'string' && data.error ? data.error : null;
  const marked = typeof response.headers?.get === 'function' && responseHeader(response, 'X-Jigsmith-Error');
  const reason = response.status >= 500
    ? (marked && serverError ? serverError : null)
    : serverError || response.statusText || null;
  if (response.status === 401) return { kind: 'signed-out', data, reason };
  if (response.status === 409 || response.status >= 500) return { kind: 'unsettled', data, reason };
  return { kind: 'refused', data, reason };
}

export function lostViewer(response) {
  return response.type === 'opaqueredirect' || response.redirected ||
    [401, 403, 404].includes(response.status);
}

export function apiEventSource(path, ticket) {
  return window.apiEventSource(path, ticket);
}

// A resumed conversation keeps its session ID but gets a new stream.
// A late event from a background job must never close its replacement.
export function artifactJobURLs(job) {
  if (!job.session_id || !job.stream_id) throw new Error(msg('agentJob.startFailed'));
  const path = '/api/agent/sessions/' + encodeURIComponent(job.session_id);
  const stream = '?stream_id=' + encodeURIComponent(job.stream_id);
  return { events: path + '/events' + stream, ticket: path + '/ticket' + stream + '&since=0', close: path + stream };
}

export function apiStateFetch(path, options) {
  return window.apiStateFetch(path, options);
}

// Null when the classic client predates the stream, so callers can skip it.
export function apiStateStream() {
  return typeof window.apiStateStream === 'function' ? window.apiStateStream : null;
}

// Viewer resources belong to the signed-in person even on a received artifact.
// Keep this narrow: it does not confer permission to edit somebody else's file.
export function viewerFetch(path, options = {}) {
  if (!/^\/api\/(?:connections(?:\/|$)|artifacts\/[^/]+\/(?:starred|opened|relay(?:-grant|-schedules)?|connections|connection-data|agent-connections|connection-requests|inference)(?:\/|$))/.test(path)) {
    throw new Error('This is not a viewer resource.');
  }
  const headers = new Headers(options.headers);
  headers.set('Accept', 'application/json');
  if (options.body !== undefined) headers.set('Content-Type', 'application/json');
  if (typeof TOKEN === 'string' && TOKEN) headers.set('Authorization', 'Bearer ' + TOKEN);
  // Old names too, for a server rolled back to before the rename (see api.js).
  for (const [name, value] of [...headers]) {
    if (name.startsWith('x-jigsmith-')) headers.set(name.replace('jigsmith', 'exhibit'), value);
  }
  return fetch(path, { ...options, headers, credentials: 'same-origin' });
}
