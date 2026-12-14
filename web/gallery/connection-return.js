// Keep the way back through provider sign-in in this tab. This is only a
// navigation hint. The usual saved_session route verifies the conversation
// against the signed-in owner and artifact before it can be resumed.
const key = 'exhibit:connection-return';

export function rememberConnectionChat(artifact, provider, session) {
  try {
    if (!session) return sessionStorage.removeItem(key);
    sessionStorage.setItem(key, JSON.stringify({ artifact, provider, session, time: Date.now() }));
  } catch { /* A new conversation still works without browser storage. */ }
}

export function takeConnectionChat(artifact, provider) {
  try {
    const saved = JSON.parse(sessionStorage.getItem(key));
    if (!saved || saved.artifact !== artifact || saved.provider !== provider) return null;
    sessionStorage.removeItem(key);
    if (Date.now() - saved.time < 15 * 60 * 1000) return saved.session;
  } catch { /* Storage is optional. */ }
  return null;
}
