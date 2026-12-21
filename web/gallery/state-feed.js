// Live notice that an artifact's saved data changed (Exh-1axc).
//
// The server pushes a bare "re-read your state" over an app-origin event
// stream whenever a write commits to the rows this viewer reads: the Modify
// agent's set_state, another tab or device, another person on a shared board,
// a relay schedule, an import or a restore. This module keeps that stream open
// and calls onChange; the page answers with its existing resync, which hands
// the frame the new map and makes the shim fire standard `storage` events.
// Nothing here reaches the artifact, so an exported file needs none of it.
//
// It is a streamed fetch rather than an EventSource because fetch carries the
// page's credential in a header. EventSource cannot, and would need a ticket
// minted per connection on a static-token instance (av-rgp1).
//
// The stream is held only while the page is visible. A browser on plain
// HTTP/1.1 allows six connections per host, and a stream per background tab
// would starve the app of the rest. Coming back reconnects, and the server's
// `ready` event makes that a catch-up.

const INITIAL_BACKOFF_MS = 1000;
const MAX_BACKOFF_MS = 30000;
// The server writes a keep-alive comment every 20s. A stream that has said
// nothing for longer than two of those is half-open — no bytes, no end, no
// error — and would otherwise stay "connected" forever while the page's
// fallback poll stands down. Abort it and reconnect.
const IDLE_DEADLINE_MS = 45000;

// parseEvents splits SSE text into complete events, returning their names and
// the unconsumed tail. Data lines are ignored: every event this stream sends
// is a bare signal.
export function parseEvents(buffer) {
  const names = [];
  let rest = buffer.replace(/\r\n/g, '\n');
  let end;
  while ((end = rest.indexOf('\n\n')) !== -1) {
    const block = rest.slice(0, end);
    rest = rest.slice(end + 2);
    let name = '';
    for (const line of block.split('\n')) {
      if (line.startsWith('event:')) name = line.slice(6).trim();
    }
    if (name) names.push(name);
  }
  return { names, rest };
}

// watchStateChanges keeps the stream open and reports what it hears.
//
//   url       the artifact's /state/events route
//   request   (url, {signal}) => Promise<Response>, credentialed for this page
//   onChange  called on `ready` (catch-up) and on every `state` event
//   onSetup   called on an owner-only setup update or on reconnect
//   onGone    called once when the viewer may no longer read this state
//
// It returns { connected(), stop() }. connected() is true between `ready` and
// the stream dropping, so the page can keep its slower fallback poll for the
// times push is unavailable.
export function watchStateChanges({ url, request, onChange, onSetup = () => {}, onGone = () => {}, doc = document, timers = globalThis }) {
  let controller = null;
  let live = false;
  let stopped = false;
  let retryTimer = null;
  let backoff = INITIAL_BACKOFF_MS;

  function visible() {
    return doc.visibilityState !== 'hidden';
  }

  function disconnect() {
    live = false;
    if (controller) controller.abort();
    controller = null;
    if (retryTimer !== null) timers.clearTimeout(retryTimer);
    retryTimer = null;
  }

  function scheduleRetry() {
    if (stopped || !visible() || retryTimer !== null) return;
    retryTimer = timers.setTimeout(function () {
      retryTimer = null;
      connect();
    }, backoff);
    backoff = Math.min(backoff * 2, MAX_BACKOFF_MS);
  }

  function stop(gone) {
    stopped = true;
    disconnect();
    if (gone) onGone();
  }

  async function connect() {
    if (stopped || controller || !visible()) return;
    const mine = new AbortController();
    controller = mine;
    let idleTimer = null;
    let reader = null;
    function armIdleDeadline() {
      if (idleTimer !== null) timers.clearTimeout(idleTimer);
      idleTimer = timers.setTimeout(function () { mine.abort(); }, IDLE_DEADLINE_MS);
    }
    // However the stream is abandoned (the deadline, the tab hiding, stop),
    // its deadline goes with it, and cancelling the reader ends a read the
    // aborted fetch might otherwise leave pending.
    mine.signal.addEventListener('abort', function () {
      if (idleTimer !== null) timers.clearTimeout(idleTimer);
      idleTimer = null;
      reader?.cancel().catch(function () {});
    });
    try {
      armIdleDeadline();
      const resp = await request(url, { signal: mine.signal });
      if (resp.status === 404 || resp.status === 401 || resp.status === 403) {
        // Not this viewer's to read, or the session ended. Retrying would
        // only repeat the refusal; a reload re-establishes everything.
        stop(resp.status === 404);
        return;
      }
      if (!resp.ok || !resp.body) throw new Error('state stream unavailable');
      reader = resp.body.getReader();
      const decoder = new TextDecoder();
      let buffer = '';
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        armIdleDeadline();
        buffer += decoder.decode(value, { stream: true });
        const parsed = parseEvents(buffer);
        buffer = parsed.rest;
        for (const name of parsed.names) {
          if (name === 'ready') {
            live = true;
            backoff = INITIAL_BACKOFF_MS;
            onChange();
            onSetup();
          } else if (name === 'setup') {
            onSetup();
          } else if (name === 'state') {
            onChange();
          } else if (name === 'gone') {
            stop(true);
            return;
          }
        }
      }
    } catch {
      // A network drop, a proxy timeout or our own abort. Fall through.
    } finally {
      if (idleTimer !== null) timers.clearTimeout(idleTimer);
    }
    if (controller === mine) {
      controller = null;
      live = false;
      scheduleRetry();
    }
  }

  doc.addEventListener('visibilitychange', function () {
    if (stopped) return;
    if (visible()) {
      backoff = INITIAL_BACKOFF_MS;
      connect();
    } else {
      disconnect();
    }
  });

  connect();
  return {
    connected: function () { return live; },
    stop: function () { stop(false); }
  };
}
