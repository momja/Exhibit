/* Live state notifications for the artifact detail page (mct-ioe4).
 *
 * The host page owns the subscription; the frame owns nothing. That split is
 * the whole design: an EventSource on the app origin carries the page's own
 * credential, the frame stays a sandboxed document with no network reach, and
 * any snapshot the page refetches travels to the frame over the port handshake
 * detail.js already uses. So this module never touches the DOM and never posts
 * to the frame — it answers "something changed", and the page decides what that
 * means for the document it is showing.
 *
 * EventSource cannot set headers (av-rgp1). On an instance with a login the
 * session cookie authenticates the stream on its own; on a single-user instance
 * the page holds the static token and the URL therefore carries a *ticket*:
 * single-use, seconds-lived, minted by an ordinary authenticated POST. A ticket
 * is spent by the first connect, so every reconnect mints another — which is
 * why this module owns the reconnect loop rather than leaving it to
 * EventSource's automatic retry, which would replay a spent URL as a 401 until
 * the page was reloaded.
 *
 * Revisions are opaque strings. A notification says which revision committed and
 * nothing else, so the page refetches the snapshot. That is what makes a
 * duplicate, a reorder or a missed event harmless: the answer is the same
 * either way, and the page ignores a revision it has already rendered.
 */
import { apiEventSource } from './api-module.js';

const MINT_PATH = (artifactId) => '/api/artifacts/' + encodeURIComponent(artifactId) + '/state/events/ticket';
const EVENTS_PATH = (artifactId) => '/api/artifacts/' + encodeURIComponent(artifactId) + '/state/events';
const RETRY_BASE_MS = 1000;
const RETRY_MAX_MS = 30000;
// A revoke is a decision, not a dropped connection: access changed or the
// artifact is gone. Reconnecting immediately would hammer a route that will
// keep refusing, so the retry after a revoke waits for the long backoff while
// the page's ordinary visibility refresh keeps working.
const REVOKE_RETRY_MS = RETRY_MAX_MS;

export function connectStateSync(options) {
  const {
    artifactId,
    onChange = () => {},
    onRevoked = () => {},
    fetchImpl = defaultFetch,
    sourceFactory = defaultSourceFactory,
    retryBaseMs = RETRY_BASE_MS,
    retryMaxMs = RETRY_MAX_MS,
    revokeRetryMs = REVOKE_RETRY_MS
  } = options || {};

  let closed = false;
  let source = null;
  let retryTimer = null;
  let retryMs = retryBaseMs;
  let lastRevision = null;
  let connecting = false;

  function scheduleRetry(delay) {
    if (closed || retryTimer !== null) return;
    retryTimer = setTimeout(() => {
      retryTimer = null;
      connect();
    }, delay === undefined ? retryMs : delay);
  }

  function closeSource() {
    if (!source) return;
    try {
      source.close();
    } catch {
      // A source that is already closed or never opened is the state we want.
    }
    source = null;
  }

  function apply(payload) {
    if (closed) return;
    const revision = payload && typeof payload.revision === 'string' ? payload.revision : '';
    // The revision is a cursor, not a trigger: two deliveries of the same
    // commit (an event and the refetch it caused, a replay after reconnect)
    // must render once.
    if (revision && revision === lastRevision) return;
    if (revision) lastRevision = revision;
    onChange({ reason: 'state', revision });
  }

  // mintTicket reports both the ticket and whether asking again could help. A
  // refused mint (403 on an artifact this viewer cannot read, 404 once it is
  // gone) is an answer, not a hiccup, and retrying it would spend a request a
  // second for as long as the page stayed open.
  async function mintTicket() {
    const response = await fetchImpl(MINT_PATH(artifactId), { method: 'POST' });
    if (!response) return { ticket: '', retryable: true };
    if (!response.ok) {
      const permanent = response.status >= 400 && response.status < 500 &&
        response.status !== 408 && response.status !== 429;
      return { ticket: '', retryable: !permanent };
    }
    const body = await response.json().catch(() => ({}));
    return { ticket: typeof body.ticket === 'string' ? body.ticket : '', retryable: true };
  }

  async function connect() {
    if (closed || connecting || source) return;
    connecting = true;
    let ticket = '';
    if (needsTicket()) {
      let minted = { ticket: '', retryable: true };
      try {
        minted = await mintTicket();
      } catch {
        minted = { ticket: '', retryable: true };
      }
      if (closed) return connecting = false;
      if (!minted.ticket) {
        connecting = false;
        // Minting failed. Back off when it might work next time (offline, a
        // lapsed session) and stop when the server has answered that this page
        // may not subscribe; the visibility refresh still works either way.
        if (minted.retryable) {
          retryMs = Math.min(retryMs * 2, retryMaxMs);
          scheduleRetry();
        }
        return;
      }
      ticket = minted.ticket;
    }
    connecting = false;
    if (closed) return;
    try {
      source = sourceFactory(EVENTS_PATH(artifactId), ticket);
    } catch {
      // A page that cannot open a stream (no api.js, a browser with
      // EventSource disabled) keeps working through the visibility refresh;
      // retrying forever would only spend tickets.
      source = null;
    }
    if (!source) return;
    const current = () => !closed && source !== null;
    source.onopen = () => {
      if (!current()) return;
      retryMs = retryBaseMs;
      // Catch-up is client-side by design: the snapshot this refetches is newer
      // than anything missed while the connection was down, and it also seeds
      // lastRevision so a duplicate notification for it is ignored.
      onChange({ reason: 'open' });
    };
    const receive = (event) => {
      if (!current()) return;
      let payload = null;
      try {
        payload = JSON.parse(event.data);
      } catch {
        // A version of the server that sends a bare revision, or a proxy that
        // rewrote the body. Refetching is correct for both.
        payload = {};
      }
      apply(payload);
    };
    // The server names its records (`event: state`) so a heartbeat comment and a
    // future event kind cannot be mistaken for a change.
    source.addEventListener('state', receive);
    // Also the unnamed path, so a server that sends plain records still works.
    source.onmessage = receive;
    source.addEventListener('revoke', () => {
      if (!current()) return;
      closeSource();
      onRevoked();
      scheduleRetry(revokeRetryMs);
    });
    source.onerror = () => {
      if (!current()) return;
      // The browser may have auto-retried the spent ticket before firing this.
      // Close and mint a fresh one ourselves, with backoff.
      closeSource();
      retryMs = Math.min(retryMs * 2, retryMaxMs);
      scheduleRetry();
    };
  }

  // Whether a ticket is required at all is decided by the page's credential:
  // a hosted page holds no token and its session cookie authenticates the
  // stream, so it mints nothing; a single-user page holds the static token and
  // must mint, because a URL is the only place EventSource can carry it
  // (av-rgp1).
  function needsTicket() {
    return typeof TOKEN === 'string' && TOKEN !== '';
  }

  connect();

  return {
    // lastRevision is what the page has applied. A page that refetches a
    // snapshot sets it so the notification that caused the refetch cannot make
    // it render the same revision twice.
    noteAppliedRevision(revision) {
      if (typeof revision === 'string' && revision) lastRevision = revision;
    },
    revision() {
      return lastRevision;
    },
    stop() {
      closed = true;
      if (retryTimer !== null) clearTimeout(retryTimer);
      retryTimer = null;
      closeSource();
    }
  };
}

// defaultFetch is apiStateFetch, not apiFetch: minting a subscription is state
// traffic, and a granted recipient's page is READ_ONLY for the artifact while
// remaining state-writable (av-v991). apiStateFetch is that one exception, and
// it is the same entry point the state bridge writes through.
function defaultFetch(path, options) {
  if (window.apiStateFetch) return window.apiStateFetch(path, options);
  return window.apiFetch(path, options);
}

function defaultSourceFactory(path, ticket) {
  // api.js defines this on a served page. A page loaded without it (a test
  // harness, an older asset build) has no credential client and therefore no
  // stream; the visibility refresh remains, and nothing throws at load.
  if (typeof window === 'undefined' || typeof window.apiEventSource !== 'function') return null;
  return apiEventSource(path, ticket);
}
