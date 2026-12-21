import { apiFetch } from './api-module.js';

// The same row can appear in Modify, Connections and Review access. Record
// only the requests presented, never all pending requests for the artifact.
export async function markRequestsSeen(artifact, rows) {
  const requests = rows.map(row => row.dataset.unseenRequest).filter(Boolean);
  if (!requests.length || document.visibilityState !== 'visible' || document.prerendering) return;
  try {
    const response = await apiFetch('/api/artifacts/' + encodeURIComponent(artifact) + '/connection-requests/seen', {
      method: 'PUT', body: JSON.stringify({ requests }), keepalive: true, redirect: 'manual',
    });
    if (response.status === 204) {
      for (const row of rows) delete row.dataset.unseenRequest;
    }
  } catch { /* Keep an unconfirmed suggestion eligible on the next open. */ }
}
