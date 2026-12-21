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

export function refreshConnections() {
  document.body.dispatchEvent(new CustomEvent('exhibit:connections-changed', { bubbles: true }));
}

// Modify, Connections and Review access all observe the same service
// heading. A tab switch or an overlapping dialog can change its visibility
// without moving the heading, so ask the observer to sample again.
export function connectionRequests(artifact, directory, refused) {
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
    // Success is final for these exact request IDs, even if the owner
    // switched tabs in the meantime. Never act on a detached controller.
    if (response.status === 204) return options.method === 'DELETE' ? !options.signal.aborted : current === visit;
    if (current !== visit) return false;
    if (lostViewer(response)) {
      if (directory) directory.textContent = msg('accessReview.unverified');
      refused();
      return false;
    }
    throw new Error(msg('connections.saveFailed'));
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

  function suspend() {
    visit = null;
    // The artifact checks its viewer on return. A standalone directory
    // needs to refresh its own copy, including the saved account labels.
    if (directory) directory.hidden = true;
  }
  function recheck() {
    if (document.visibilityState !== 'visible') return;
    if (!visit && directory?.hidden) {
      directory.replaceChildren();
      directory.hidden = false;
      refreshConnections();
    }
    visit ??= {};
    observer.disconnect();
    for (const heading of headings) observer.observe(heading);
  }
  if (directory) {
    // On a failed refresh there may be no fragment to swap in.
    events.on(directory, 'htmx:finally:request', () => {
      if (!directory.childElementCount) directory.textContent = msg('accessReview.unverified');
    });
    if (document.visibilityState !== 'visible') suspend();
  }
  events.on(window, 'pagehide', suspend);
  events.on(window, 'pageshow', event => { if (event.persisted) recheck(); });
  events.on(document, 'visibilitychange', () => document.visibilityState === 'visible' ? recheck() : suspend());
  events.on(document, 'close', recheck, true);

  return {
    dismiss(id, signal) { return write(encodeURIComponent(id), { method: 'DELETE', signal }); },
    observe(heading) {
      if (!heading.closest('[data-unseen-request]')) return;
      headings.add(heading);
      observer.observe(heading);
    },
    unobserve(heading) { headings.delete(heading); observer.unobserve(heading); },
    disconnect() {
      visit = null;
      events.disconnect();
      observer.disconnect();
      headings.clear();
    },
  };
}
