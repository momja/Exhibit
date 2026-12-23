// A read is a one-off round trip to the current document. Nothing polls
// the frame or attaches diagnostics to the person's prompt.
const errors = new Set(['Error', 'TypeError', 'ReferenceError', 'SyntaxError', 'RangeError',
  'URIError', 'EvalError', 'AggregateError', 'DOMException', 'unknown']);
const resources = new Set(['script', 'link', 'img', 'video', 'audio', 'source', 'track', 'iframe', 'other']);
const directives = new Set(['connect-src', 'script-src', 'script-src-elem', 'script-src-attr', 'img-src',
  'font-src', 'style-src', 'style-src-elem', 'style-src-attr', 'media-src', 'worker-src', 'frame-src', 'form-action']);

// Compare monotonic times across the host and frame. A change to the system
// clock must never move private events past the start of a shared interval.
export function diagnosticsTime() {
  return Math.floor(performance.timeOrigin + performance.now());
}

function category(kind, detail) {
  switch (kind) {
    case 'error':
    case 'unhandledrejection': return errors.has(detail) ? detail : 'unknown';
    case 'resource': return resources.has(detail) ? detail : 'other';
    case 'policy': return directives.has(detail) ? detail : 'other';
    default: return null;
  }
}

function coordinate(value) {
  return Number.isInteger(value) && value > 0 && value <= 0xffffffff ? value : 0;
}

// Rebuild the wire object in the trusted host. Even an artifact answering
// the query itself cannot supply arbitrary text, extra fields or a URL.
function snapshot(frame, data, since) {
  if (!Number.isSafeInteger(data?.version) || data.version <= 0 || !Array.isArray(data.events)) return null;
  const now = diagnosticsTime();
  const events = [];
  for (const event of data.events.slice(-20)) {
    if (!Number.isSafeInteger(event?.at) || event.at <= 0) return null;
    if (event.at <= since) continue;
    if (event.at > now) return null;
    const { kind } = event;
    const detail = category(kind, event.detail);
    if (!detail) return null;
    const line = coordinate(event.line);
    const column = coordinate(event.column);
    const age = Math.min(0xffffffff, now - event.at);
    const last = events.at(-1);
    if (last && last.kind === kind && last.detail === detail && last.line === line && last.column === column) {
      last.count++;
      last.age_ms = age;
    } else {
      events.push({ kind, detail, line, column, count: 1, age_ms: age });
    }
  }
  return {
    version: data.version,
    width: Math.min(65535, frame.clientWidth), height: Math.min(65535, frame.clientHeight),
    truncated: Number.isSafeInteger(data.droppedAt) && data.droppedAt > since,
    events
  };
}

export function readPreviewDiagnostics(frame, artifactId, since) {
  const source = frame?.contentWindow;
  const channel = frame?.dataset.artifactChannel;
  if (!source || !channel || !frame.isConnected) return Promise.resolve(null);
  return new Promise(resolve => {
    const { port1, port2 } = new MessageChannel();
    const timeout = setTimeout(unavailable, 1200);
    function finish(data) {
      clearTimeout(timeout);
      frame.removeEventListener('load', unavailable);
      port1.close();
      const current = frame.isConnected && frame.contentWindow === source && frame.dataset.artifactChannel === channel;
      resolve(current ? { channel, preview: data?.channel === channel ? snapshot(frame, data, since) : null } : null);
    }
    function unavailable() { finish(null); }
    frame.addEventListener('load', unavailable);
    port1.onmessage = event => finish(event.data);
    port1.onmessageerror = unavailable;
    // The sandbox has an opaque origin. Only the reply port and public
    // artifact ID go to it, never the viewer channel or conversation ID.
    try { source.postMessage({ __avDiagnostics: true, artifactId }, '*', [port2]); }
    catch { unavailable(); }
  });
}
