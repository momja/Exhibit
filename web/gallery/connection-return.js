// Stay in this tab through sign-in. A hint can point to an existing chat,
// never grant access to it. The normal saved_session route checks the owner
// and artifact. Never put a draft in the URL or a provider request.
const key = 'exhibit:connection-return';

export function rememberConnectionChat(artifact, provider, session, draft) {
  try {
    sessionStorage.removeItem(key);
    if (!session) return false;
    sessionStorage.setItem(key, JSON.stringify({ artifact, provider, session, draft, time: Date.now() }));
    return true;
  } catch { return false; }
}

function readChat(artifact) {
  try {
    const saved = JSON.parse(sessionStorage.getItem(key));
    if (!saved) return null;
    if (!Number.isFinite(saved.time) || Date.now() - saved.time >= 15 * 60 * 1000) {
      sessionStorage.removeItem(key);
      return null;
    }
    return saved.artifact === artifact ? saved : null;
  } catch { return null; }
}

export function connectionChatFor(artifact, provider) {
  const saved = readChat(artifact);
  return saved && saved.provider === provider ? saved.session : null;
}

export function takeConnectionDraft(artifact, session) {
  const saved = readChat(artifact);
  if (!saved || saved.session !== session) return null;
  try { sessionStorage.removeItem(key); } catch { /* Storage is optional. */ }
  return saved.draft;
}
