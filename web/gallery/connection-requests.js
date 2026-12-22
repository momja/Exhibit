import { apiFetch, lostViewer, viewerFetch } from './api-module.js';
import { eventScope } from './event-scope.js';
import { msg } from './messages.js';

function onVisibility(events, suspend, resume) {
  events.on(window, 'pagehide', suspend);
  events.on(window, 'pageshow', event => { if (event.persisted) resume(); });
  events.on(document, 'visibilitychange', () => document.visibilityState === 'visible' ? resume() : suspend());
  if (document.visibilityState !== 'visible') suspend();
}

// A directory action and a form submission can both reveal a session
// change. Only a refusal from the current foreground visit applies.
function verifiedViewerFetch(visit, refused) {
  return async (path, options) => {
    const current = visit();
    const response = await viewerFetch(path, { ...options, redirect: 'manual' });
    // The vendor can refuse sign-in for an authenticated owner.
    // Keep that provider error and retry action on the form.
    if (response.status === 403 && (await response.clone().json().catch(() => null))?.code === 'refused') return response;
    if (current && current === visit() && lostViewer(response)) refused(current);
    return response;
  };
}

// Sign-in and confirmation can contain a draft, a selected account or a
// provider popup. Keep that exact handoff while its owner and request still
// match. Never restore the private form on the strength of a cached page.
export function requestFormFetch(form, artifact, id, lifetime) {
  const events = eventScope();
  let visit = {};
  lifetime.signal.addEventListener('abort', () => { visit = null; events.disconnect(); });

  function retire(current) {
    if (!current || current !== visit) return;
    lifetime.abort();
    form.textContent = msg('accessReview.unverified');
    form.hidden = false;
  }

  function suspend() { visit = null; form.hidden = true; }
  async function resume() {
    if (visit || document.visibilityState !== 'visible') return;
    const current = visit = {};
    try {
      const response = await viewerFetch('/api/artifacts/' + encodeURIComponent(artifact) + '/agent-connections', {
        signal: AbortSignal.timeout(5000), redirect: 'manual',
      });
      if (!response.ok || lostViewer(response)) { retire(current); return; }
      const data = await response.json();
      if (current !== visit) return;
      if (id && !data.pending_requests?.some(request => request.id === id)) {
        // Let the server show its expired-request state at this same URL.
        window.location.reload();
        return;
      }
      form.hidden = false;
    } catch { retire(current); }
  }
  onVisibility(events, suspend, resume);

  return verifiedViewerFetch(() => visit, retire);
}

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
export function connectionRequests(artifact, panel, refused) {
  const path = '/api/artifacts/' + encodeURIComponent(artifact) + '/connection-requests/';
  const events = eventScope();
  const headings = new Set();
  const observer = new IntersectionObserver(record, { threshold: 0.5 });
  let visit = {};
  let loading;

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
    loading = null;
    // The modal checks its own viewer. Modify and Connections each
    // need a fresh, owner-verified partial before revealing saved labels.
    if (panel) panel.hidden = true;
  }
  function recheck() {
    if (document.visibilityState !== 'visible') return;
    const refresh = !visit && panel?.hidden;
    visit ??= {};
    if (refresh) {
      panel.replaceChildren();
      panel.hidden = false;
      panel.dispatchEvent(new Event('connections:resume'));
    }
    observer.disconnect();
    for (const heading of headings) observer.observe(heading);
  }
  if (panel) {
    // htmx can start the first load before Stimulus connects. After a
    // tab switch only a request from the new visit may populate the panel,
    // even if a previous response was buffered before cancellation.
    const current = ctx => visit && !ctx.request.signal.aborted && (loading === undefined || loading === ctx);
    events.on(panel, 'htmx:before:request', event => { loading = event.detail.ctx; });
    for (const name of ['htmx:before:response', 'htmx:after:request', 'htmx:before:swap']) {
      events.on(panel, name, event => { if (!current(event.detail.ctx)) event.preventDefault(); });
    }
    events.on(panel, 'htmx:finally:request', event => {
      if (!current(event.detail.ctx)) return;
      loading = null;
      const { response } = event.detail.ctx;
      if (response && lostViewer(response.raw)) {
        refused();
      } else if (!response?.raw.ok && !panel.childElementCount) {
        panel.textContent = msg('accessReview.unverified');
      }
    });
  }
  onVisibility(events, suspend, recheck);
  events.on(document, 'close', recheck, true);

  return {
    fetch: verifiedViewerFetch(() => visit, refused),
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
