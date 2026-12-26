// Shared behavior for server-defined galleries. Endpoints and paging URLs live
// in their templates; this module owns only typing, shortcuts and request races.
import { eventScope } from './event-scope.js';

export function initializeGallery(root) {
  const events = eventScope();
  events.on(root, 'click', (event) => {
    if (event.target.closest('a, button, .card-actions, [data-capability-trigger], .capability-popover')) return;
    const card = event.target.closest('.card');
    if (card?.dataset.href) window.location.href = card.dataset.href;
  });
  const form = root.querySelector('[data-gallery-search]');
  const input = root.querySelector('[data-gallery-query]');
  const clear = root.querySelector('[data-gallery-clear]');
  const searchError = root.querySelector('[data-gallery-search-error]');
  let query = input?.value.trim() || '';
  let revision = 0;
  let timer;
  const requests = new WeakMap();

  function search() {
    clearTimeout(timer);
    form.dispatchEvent(new Event('jigsmith:gallery-search', { bubbles: true }));
  }

  function syncClear() {
    clear.hidden = input.value.length === 0;
  }

  if (form) {
    events.on(input, 'input', () => {
      syncClear();
      if (query === input.value.trim()) return;
      query = input.value.trim();
      revision++;
      clearTimeout(timer);
      timer = setTimeout(search, 220);
    });
    events.on(form, 'submit', () => clearTimeout(timer));
    events.on(clear, 'click', () => {
      input.value = '';
      input.dispatchEvent(new Event('input', { bubbles: true }));
      input.focus();
      search();
    });
    syncClear();
    events.on(root, 'jigsmith:artifacts-changed', () => {
      // Keep a dedicated Search query when artifacts change. Other galleries
      // clear their query to reveal a renamed copy.
      if (form.dataset.galleryPreserveQuery !== 'true') {
        input.value = '';
        query = '';
      }
      revision++;
      syncClear();
      search();
    });
  }

  // Capture runs before the link's htmx handler records this request's revision.
  events.on(root, 'click', (event) => {
    if (!event.target.closest('[data-gallery-filter]') || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    clearTimeout(timer);
    revision++;
  }, true);

  // hx-sync coordinates searches and pages within this gallery. Revisions
  // also cover the debounce interval and a response already reading its body:
  // neither may swap old results or update the URL after the query changes.
  events.on(root, 'htmx:before:request', (event) => {
    const { ctx } = event.detail;
    if (ctx.sourceElement.closest('[data-gallery]') !== root) return;
    if (ctx.target?.id === 'gallery-content') return;
    // Card fallback URLs carry only the artifact ID. Keep the same
    // revision guard so a new search still invalidates in-flight replies.
    if (ctx.sourceElement.closest('[data-gallery-widget]')) {
      requests.set(ctx, revision);
      return;
    }
    const requestQuery = (new URL(ctx.request.action, window.location.href).searchParams.get('q') || '').trim();
    if (requestQuery !== query) {
      event.preventDefault();
      return;
    }
    requests.set(ctx, revision);
    if (searchError) searchError.hidden = true;
    const error = ctx.sourceElement.closest('.gallery-more')?.querySelector('[data-gallery-load-error]');
    if (error) error.hidden = true;
  });
  for (const name of ['htmx:before:response', 'htmx:after:request', 'htmx:before:swap']) {
    events.on(root, name, (event) => {
      const { ctx } = event.detail;
      if (requests.has(ctx) && requests.get(ctx) !== revision) event.preventDefault();
    });
  }
  events.on(root, 'htmx:error', (event) => {
    const { ctx } = event.detail;
    if (!requests.has(ctx) || requests.get(ctx) !== revision || ctx.request.signal.aborted) return;
    if (ctx.sourceElement.closest('[data-gallery-widget]')) return;
    const more = ctx.sourceElement.closest('.gallery-more');
    const button = more?.querySelector('[data-gallery-page]');
    if (button) button.textContent = button.dataset.retryLabel;
    const notice = more?.querySelector('[data-gallery-load-error]') || searchError;
    if (notice) notice.hidden = false;
  });

  return {
    suspend() { clearTimeout(timer); revision++; },
    disconnect() { clearTimeout(timer); revision++; events.disconnect(); },
  };
}

export function initializeGalleryShortcut() {
  document.addEventListener('keydown', (event) => {
    if (event.key !== '/' || event.ctrlKey || event.metaKey || event.altKey || event.defaultPrevented) return;
    const target = event.target;
    if (target.closest('dialog[open]')) return;
    if (target.isContentEditable || ['INPUT', 'TEXTAREA', 'SELECT'].includes(target.tagName)) return;
    const gallery = target.closest('[data-gallery]') || document.querySelector('[data-gallery]');
    if (!gallery) return;
    event.preventDefault();
    const input = gallery.querySelector('[data-gallery-query]');
    if (!input || (input.getClientRects && !input.getClientRects().length)) {
      gallery.querySelector('[data-gallery-space-link][href="/search"]')?.click();
      return;
    }
    input.focus();
    input.select();
  });
}
