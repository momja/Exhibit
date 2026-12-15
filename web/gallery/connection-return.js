import { requestID } from './request-id.js';

// A fresh marker follows just one Review link through sign-in. A directory
// visit, even for another account at the same service, has no such marker.
// The draft stays in this tab. The server still checks saved_session access.
const key = 'exhibit:connection-return';

export function rememberConnectionChat(artifact, provider, session, draft) {
  if (!session) return null;
  try {
    const handoff = requestID();
    sessionStorage.setItem(key, JSON.stringify({ handoff, artifact, provider, session, draft, time: Date.now() }));
    return handoff;
  } catch { return null; }
}

function readChat(artifact, handoff) {
  if (!handoff) return null;
  try {
    const saved = JSON.parse(sessionStorage.getItem(key));
    if (!saved) return null;
    if (!Number.isFinite(saved.time) || Date.now() - saved.time >= 15 * 60 * 1000) {
      sessionStorage.removeItem(key);
      return null;
    }
    return saved.artifact === artifact && saved.handoff === handoff ? saved : null;
  } catch { return null; }
}

export function connectionChatFor(artifact, provider, handoff) {
  const saved = readChat(artifact, handoff);
  return saved && saved.provider === provider ? saved.session : null;
}

// An expired process may open as a transcript before History continues it.
// Keep the marker across that step until the composer can accept the reply.
export function returningConnectionChat(artifact, session) {
  if (!window.location?.href) return null;
  const handoff = new URL(window.location.href).searchParams.get('handoff');
  const saved = readChat(artifact, handoff);
  return saved && saved.session === session ? saved : null;
}

export function finishConnectionReview(artifact, handoff) {
  if (!handoff) return;
  if (readChat(artifact, handoff)) {
    try { sessionStorage.removeItem(key); } catch { /* Storage is optional. */ }
  }
  const url = new URL(window.location.href);
  if (url.searchParams.get('handoff') !== handoff) return;
  url.searchParams.delete('handoff');
  window.history.replaceState(window.history.state, '', url);
}
