/* The page's API credential, and the one place it is spent (av-5imk).
 *
 * A server-rendered page authenticates its own fetches with whatever the
 * request that rendered it was entitled to — never with the process's static
 * token by default. The server decides which of three cases applies
 * (internal/api/pagecredential.go) and states it in the page's bootstrap
 * <script> as TOKEN and READ_ONLY:
 *
 *   - TOKEN '', READ_ONLY false — a session-authenticated browser. The session
 *     cookie is a real per-user credential the browser attaches to every
 *     same-origin request on its own, so no Authorization header is needed and
 *     none is sent. Handing the page a bearer token here would give it a
 *     second, operator-strength credential that logging out cannot revoke.
 *   - TOKEN '', READ_ONLY true — an anonymous visitor on a public instance.
 *     There is no credential, and writes are refused here rather than sent to
 *     be refused by the server.
 *   - TOKEN set, READ_ONLY false — a single-user instance with no identity
 *     provider. The static token is the only credential such an instance has,
 *     and its page visitor is the operator who holds it anyway.
 *
 * A fourth value, STATE_WRITABLE, rides beside them and is not a fourth case:
 * it says whether this visitor may write the artifact's own saved data, which
 * a granted recipient may do on an artifact they may not otherwise change
 * (av-v991). apiStateFetch below is where it is spent, and it is the only
 * refusal in this file that is not READ_ONLY's.
 *
 * Page scripts therefore call apiFetch, never fetch-plus-a-hand-built header.
 * That is the point: the three cases are distinguished once, here, and a call
 * site cannot get them wrong individually. A new `'Authorization': 'Bearer ' +
 * TOKEN` anywhere else is the defect this file exists to remove.
 */
(function() {
  // TOKEN and READ_ONLY are read at call time rather than captured at load
  // time, so this file carries no ordering requirement against the inline
  // bootstrap that declares them — only the requirement that a page which
  // calls the API declares them at all. `typeof` covers a page (the 404) that
  // loads no bootstrap and makes no API call either.
  function token() {
    return typeof TOKEN === 'string' ? TOKEN : '';
  }

  function readOnly() {
    // Space switches retain this credential client. Authority for the active
    // gallery travels in its server-rendered region, never a stale bootstrap.
    var space = document.querySelector('[data-gallery-read-only]');
    if (space) return space.dataset.galleryReadOnly !== 'false';
    return typeof READ_ONLY === 'boolean' ? READ_ONLY : false;
  }

  // Whether this visitor may write the artifact's own saved state (av-v991).
  // Decided server-side alongside the two above, and false unless the page says
  // otherwise — a page that never declares it writes no state, which is the
  // fail-closed reading.
  function stateWritable() {
    return typeof STATE_WRITABLE === 'boolean' ? STATE_WRITABLE : false;
  }

  // apiHeaders builds the headers for one API call: the caller's, plus the
  // bearer token when this page was given one.
  function apiHeaders(extra) {
    var headers = Object.assign({}, extra || {});
    var t = token();
    if (t) headers['Authorization'] = 'Bearer ' + t;
    return headers;
  }

  // A refused write answers in the shape the server would have used, so the
  // `if (!r.ok)` branch every caller already has reports it in that page's own
  // words. Degrading to read-only must not look like a network failure.
  function refused(message) {
    return answer(403, 'Forbidden', message || msg('gallery.readOnly'));
  }

  function answer(status, statusText, message) {
    return new Response(
      JSON.stringify({error: message}),
      {status: status, statusText: statusText, headers: {'Content-Type': 'application/json'}}
    );
  }

  function isWrite(method) {
    return method !== 'GET' && method !== 'HEAD';
  }

  // send performs one credentialed call. It is deliberately the only place a
  // request is actually built: the two entry points below differ in what they
  // REFUSE, never in what they send, so a second refusal rule can never come
  // with a second credential rule attached.
  function send(path, opts) {
    opts = Object.assign({}, opts || {});
    opts.headers = apiHeaders(opts.headers);
    // Only the app supplies a frame's current policy. A guest state message
    // cannot choose or omit this header, including on recipient writes.
    var statePath = /^\/api\/artifacts\/([^/]+)\/state(?:\/import)?(?:\?|$)/.exec(path);
    if (statePath) {
      var root = document.querySelector('[data-relay-host-artifact-id-value]');
      var frameId = root?.dataset.relayHostArtifactIdValue;
      var policy = root?.dataset.relayHostPolicyValue;
      if (frameId && typeof policy === 'string' && statePath[1] === encodeURIComponent(frameId)) {
        for (var name of Object.keys(opts.headers)) {
          if (/^x-(jigsmith|exhibit)-relay-policy$/i.test(name)) delete opts.headers[name];
        }
        opts.headers['X-Jigsmith-Relay-Policy'] = policy;
      }
    }
    var hasContentType = Object.keys(opts.headers).some(function(k) {
      return k.toLowerCase() === 'content-type';
    });
    // FormData sets its own multipart boundary; a page upload must let the
    // browser choose that Content-Type instead of forcing JSON here.
    var isFormData = typeof FormData === 'function' && opts.body instanceof FormData;
    if (opts.body !== undefined && opts.body !== null && !hasContentType && !isFormData) {
      opts.headers['Content-Type'] = 'application/json';
    }
    return fetchRenewingSession(path, opts);
  }

  // A hosted session token lives about a minute, and ClerkJS renews it on a
  // timer. A phone that put the app away froze that timer, so the first
  // requests after it comes back carry an expired cookie and get 401
  // (Exh-3qkq). The server refuses before any handler runs, so renewing the
  // token and sending the same request once more is safe for every method.
  //
  // A request goes only as the user the server rendered this page for
  // (pageUser). Every attempt names that user, and the server refuses it if
  // the session belongs to anyone else (auth.SessionUserHeader); one the
  // cookie says is now another user's is not sent at all, and a renewed token
  // for another user is not even tried. That holds for a request its caller
  // sends again too, such as a saved-data edit retried after a dropped
  // connection. A page that names no user goes as the cookie its first
  // attempt carried, and a resend names that user.
  //
  // A session that ended, or a page with no hosted session, leaves the 401
  // standing, and so does Clerk that stalled and only a reload restarts. A
  // renewal that could not finish (no network, or Clerk still starting) says
  // nothing about the session, so the request fails the way a dropped
  // connection does, and a caller that retries those will try again. So does
  // one that finished long after the request was refused, a phone put away
  // mid-renewal say: the caller, not this, decides whether a request that old
  // may still go. Requests refused together share one renewal, and each stops
  // waiting for it when its own signal aborts.
  var RENEWAL_MS = 10000;
  var RESEND_WITHIN_MS = 30000;
  var SESSION_USER = 'X-Jigsmith-Session-User';
  var sessionRenewal = null;
  // The Clerk user the server verified when it rendered this page, or '' on a
  // page rendered for nobody or on an instance without Clerk (clerk.tmpl).
  // Not the cookie: another tab may sign out or switch accounts between the
  // page being rendered and this script running, or while a phone sleeps.
  var pageUser = document.querySelector('meta[name="clerk-session-user"]')?.content || '';

  async function fetchRenewingSession(path, opts) {
    var current = tokenUser(sessionCookie());
    if (pageUser) {
      if (current && current !== pageUser) return sessionChanged();
      opts.headers[SESSION_USER] = pageUser;
    }
    var sender = pageUser || current;
    var sent = elapsed();
    var response = await fetchUnderBothNames(path, opts);
    if (response.status !== 401 || !sender) return response;
    var token;
    try {
      token = await untilAborted(renewSession(), opts.signal);
    } catch (e) {
      if (opts.signal && opts.signal.aborted) throw e;
      if (e && e.stalled) return response;
      throw new TypeError(msg('gallery.session.notRenewed'));
    }
    if (!token || tokenUser(token) !== sender) return response;
    if (sent() >= RESEND_WITHIN_MS) throw new TypeError(msg('gallery.session.notRenewed'));
    current = tokenUser(sessionCookie());
    if (current && current !== sender) return sessionChanged();
    var headers = Object.assign({}, opts.headers);
    headers[SESSION_USER] = sender;
    return fetchUnderBothNames(path, Object.assign({}, opts, { headers: headers }));
  }

  // A server rolled back to before the Jigsmith rename reads only the old
  // header names, and skips the check a missing header asks for.
  function fetchUnderBothNames(path, opts) {
    var headers = Object.assign({}, opts.headers);
    Object.keys(opts.headers).forEach(function(name) {
      if (name.startsWith('X-Jigsmith-')) headers[name.replace('Jigsmith', 'Exhibit')] = opts.headers[name];
    });
    return fetch(path, Object.assign({}, opts, { headers: headers }));
  }

  function sessionChanged() {
    return answer(401, 'Unauthorized', msg('gallery.session.changed'));
  }

  // Time since this was called, by whichever clock says more: the wall clock
  // counts time asleep, and the monotonic one cannot be set back.
  function elapsed() {
    var wall = Date.now();
    var monotonic = performance.now();
    return function() {
      return Math.max(Date.now() - wall, performance.now() - monotonic);
    };
  }

  // The new token, or null when there is no session to renew. Hosted pages
  // start Clerk once they have settled (clerk-client.js), so a page just
  // brought back may be refused before Clerk is there; this starts it.
  function renewSession() {
    var clerk = window.JigsmithClerk;
    if (!clerk) return Promise.resolve(null);
    sessionRenewal = sessionRenewal || clerk.start()
      .then(function(started) {
        if (!started || !started.session) return null;
        return withDeadline(started.session.getToken({ skipCache: true }), RENEWAL_MS);
      })
      .finally(function() { sessionRenewal = null; });
    return sessionRenewal;
  }

  function sessionCookie() {
    var match = /(?:^|;\s*)__session=([^;]*)/.exec(document.cookie);
    return match ? match[1] : '';
  }

  // The user a Clerk session token names, or '' when it is not one.
  function tokenUser(token) {
    try {
      var payload = token.split('.')[1].replace(/-/g, '+').replace(/_/g, '/');
      return String(JSON.parse(atob(payload)).sub || '');
    } catch (e) {
      return '';
    }
  }

  function withDeadline(promise, ms) {
    var timer;
    var late = new Promise(function(_, reject) {
      timer = setTimeout(function() { reject(new Error('timed out')); }, ms);
    });
    return Promise.race([promise, late]).finally(function() { clearTimeout(timer); });
  }

  function untilAborted(promise, signal) {
    if (!signal) return promise;
    return new Promise(function(resolve, reject) {
      var abort = function() { reject(signal.reason || new DOMException('Aborted', 'AbortError')); };
      if (signal.aborted) return abort();
      signal.addEventListener('abort', abort, { once: true });
      promise.then(resolve, reject).finally(function() {
        signal.removeEventListener('abort', abort);
      });
    });
  }


  // apiFetch is fetch against this app's API, credentialed for this visitor.
  // A JSON body gets its Content-Type here so callers stop repeating it.
  window.apiFetch = function(path, opts) {
    var method = ((opts && opts.method) || 'GET').toUpperCase();
    if (readOnly() && isWrite(method)) return Promise.resolve(refused());
    return send(path, opts);
  };

  // apiStateFetch is the artifact-state write path, and the only place a
  // READ_ONLY visitor's write is allowed out (av-v991).
  //
  // The two flags answer different questions and this is where that shows.
  // READ_ONLY says "this artifact is not yours to change" — its body, its
  // allowlist, its capability approvals. The data an artifact saves while
  // somebody uses it is not the artifact; it belongs to whoever typed it, and
  // refusing it here would leave a granted tool forgetting everything on every
  // reload, which is not a shared tool at all. So a recipient's page is
  // READ_ONLY and STATE_WRITABLE at once, and an anonymous reader is neither.
  //
  // The exception is gated on a server-supplied flag rather than on a route
  // pattern this file would have to recognise, and it is spent by exactly one
  // caller: the host frame's storage bridge. The server refuses the same set
  // again — the state routes are authenticated, and the store resolves the
  // artifact through the grant predicate — so nothing here is what holds the
  // line; it stops the page sending a write that would only be refused.
  //
  // Reads do not come through here. A GET is not a write, so the resync uses
  // apiFetch like anything else.
  window.apiStateFetch = function(path, opts) {
    var method = ((opts && opts.method) || 'GET').toUpperCase();
    if (isWrite(method) && !stateWritable()) {
      return Promise.resolve(refused(msg('gallery.state.readOnly')));
    }
    return send(path, opts);
  };

  // apiStateStream opens an artifact's saved-data change stream (Exh-1axc).
  // It is a plain authenticated GET, kept as its own entry point because it
  // is long-lived: a streamed fetch carries this visitor's credential in a
  // header, which is why it needs no ticket where apiEventSource does.
  window.apiStateStream = function(path, opts) {
    return send(path, Object.assign({}, opts, { method: 'GET' }));
  };

  // This POST validates an existing viewer capability and grants nothing.
  // Recipients may use it without acquiring any owner editing authority.
  window.apiNavigationCheck = function(artifactId, destination, policy) {
    return send('/api/artifacts/' + encodeURIComponent(artifactId) + '/navigation-check', {
      method: 'POST',
      headers: { 'X-Jigsmith-Relay-Policy': policy },
      body: JSON.stringify({ url: destination })
    });
  };

  // apiEventSource is the one API call apiFetch cannot make: EventSource sets
  // no headers, so whatever credential the stream carries has to travel in the
  // query string. What travels there is a *ticket* — single-use, seconds-lived,
  // bound to one session, and minted by the caller over an ordinary
  // authenticated request — never the service token, which a URL would leak
  // into this service's debug request log, the operator's proxy log, and
  // browser history (av-rgp1).
  //
  // A page holding no token needs no ticket either: EventSource sends cookies
  // on a same-origin stream, so the session authenticates it and nothing at all
  // appears in the URL. Which of the two applies is this function's to know, so
  // callers pass a ticket and stay out of it.
  window.apiEventSource = function(path, ticket) {
    if (!token()) return new EventSource(path);
    return new EventSource(path + (path.indexOf('?') === -1 ? '?' : '&') +
      'ticket=' + encodeURIComponent(ticket || ''));
  };
})();
