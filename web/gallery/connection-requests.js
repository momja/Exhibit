import { apiFetch, lostViewer } from './api-module.js';
import { eventScope } from './event-scope.js';
import { msg } from './messages.js';

// Use the service name as the visibility target. A long list of saved
// accounts may be taller than the scroll area on a phone.
export function visibleSuggestion(heading) {
  if (!heading?.isConnected || heading.closest('[hidden], [inert]') ||
      document.visibilityState !== 'visible' || document.prerendering) return false;
  if (!heading.closest('dialog') && document.querySelector('#live-artifact-frame[data-review-src]')) return false;
  const box = heading.getBoundingClientRect();
  return heading.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2));
}

// Modify, Connections and Review access all observe the same service
// heading. A tab switch or an overlapping dialog can change its visibility
// without moving the heading, so ask the observer to sample again.
export function connectionRequests(artifact, refused) {
  const path = '/api/artifacts/' + encodeURIComponent(artifact) + '/connection-requests/';
  const events = eventScope();
  const headings = new Set();
  const observer = new IntersectionObserver(record, { threshold: 0.5 });
  let visit = {};

  // Receipts and dismissals must both retire private details if the
  // viewer changed. A refusal from an older visit is no longer relevant.
  async function write(suffix, options) {
    const current = visit;
    if (!current) return false;
    const response = await apiFetch(path + suffix, { ...options, redirect: 'manual' });
    if (current !== visit) return false;
    if (lostViewer(response)) { refused(); return false; }
    if (response.status !== 204) throw new Error(msg('connections.saveFailed'));
    return true;
  }

  async function record(entries) {
    const current = visit;
    // The previous snapshot can cover the page during a view transition.
    await document.activeViewTransition?.finished.catch(() => {});
    if (!current || current !== visit) return;
    const rows = entries.filter(entry => entry.intersectionRatio >= 0.5 && visibleSuggestion(entry.target))
      .map(entry => entry.target.closest('[data-unseen-request]')).filter(Boolean);
    if (!rows.length) return;
    const requests = rows.map(row => row.dataset.unseenRequest);
    try {
      if (!await write('seen', { method: 'PUT', body: JSON.stringify({ requests }), keepalive: true })) return;
      for (const row of rows) delete row.dataset.unseenRequest;
    } catch { /* Keep an unconfirmed suggestion eligible on the next open. */ }
  }

  function suspend() { visit = null; }
  function recheck() {
    if (document.visibilityState !== 'visible') return;
    visit ??= {};
    observer.disconnect();
    for (const heading of headings) observer.observe(heading);
  }
  events.on(window, 'pagehide', suspend);
  events.on(window, 'pageshow', event => { if (event.persisted) recheck(); });
  events.on(document, 'visibilitychange', () => document.visibilityState === 'visible' ? recheck() : suspend());
  events.on(document, 'close', recheck, true);

  return {
    dismiss(id, signal) { return write(encodeURIComponent(id), { method: 'DELETE', signal }); },
    observe(heading) { headings.add(heading); observer.observe(heading); },
    unobserve(heading) { headings.delete(heading); observer.unobserve(heading); },
    disconnect() {
      suspend();
      events.disconnect();
      observer.disconnect();
      headings.clear();
    },
  };
}
