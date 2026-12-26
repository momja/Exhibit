// Keep gallery previews near the viewport. Detaching an iframe destroys
// its live document. Both images and frames need fresh credentials on return.
export function initializeGalleryWidgets(root) {
  const selector = '[data-gallery-widget]';
  const widgets = new Map();
  const visibility = typeof IntersectionObserver === 'function' && new IntersectionObserver((entries) => {
    for (const entry of entries) {
      const widget = widgets.get(entry.target);
      if (!widget || !entry.target.isConnected) continue;
      if (entry.isIntersecting) mount(entry.target, widget);
      else unmount(entry.target, widget);
    }
  }, { rootMargin: '400px 0px' });

  function unmount(well, widget) {
    // An initially distant card may never have mounted. Its original
    // credential can still expire before it first approaches the viewport.
    if (widget.node.parentNode === well) {
      widget.node.dispatchEvent(new Event('jigsmith:widget-dispose'));
      widget.node.remove();
    }
    well.classList.remove('has-frame', 'widget-failed');
    widget.reload = true;
  }

  function mount(well, widget) {
    if (widget.node.parentNode === well) return;
    // Re-entry may be hours later. The app-origin redirect mints a fresh
    // render credential on demand rather than reusing the page's old token.
    if (widget.reload) {
      if (widget.node.dataset.widgetWrapper !== undefined) widget.node.removeAttribute('srcdoc');
      // Browsers can reuse the decoded image for an identical src even
      // with no-store. Force a new credential check on every re-entry.
      widget.node.src = well.dataset.widgetReload + (widget.node.tagName === 'IMG' ? '?r=' + performance.now() : '');
    }
    well.classList.add('has-frame');
    well.append(widget.node);
    widget.node.dispatchEvent(new Event('jigsmith:widget-mounted', { bubbles: true }));
  }

  function visit(node, callback) {
    if (node.matches?.(selector)) callback(node);
    node.querySelectorAll?.(selector).forEach(callback);
  }

  // A stale token, a newly scripted glance or a failed decode all go
  // through the ordinary owner/viewer refresh and frame health checks.
  function fallback(well) {
    if (!well.isConnected) return;
    // Keep the monogram visible while htmx fetches the server-selected
    // frame. Only the server knows whether it needs the trusted wrapper.
    release(well);
    // Eager images can fail before htmx processes the initial document.
    // process() initializes this well and skips already wired elements.
    window.htmx.process(well);
    well.dispatchEvent(new Event('jigsmith:widget-fallback', { bubbles: true }));
  }

  function imageError(event) {
    const image = event.target;
    const well = image.parentNode;
    if (image.tagName === 'IMG' && widgets.get(well)?.node === image) fallback(well);
  }

  function register(well) {
    if (widgets.has(well)) return;
    const template = well.querySelector('template[data-widget-preview]');
    const node = template?.content.firstElementChild || well.querySelector('.card-widget-frame, .card-widget-image');
    if (!node) return;
    template?.remove();
    const widget = { node, reload: false };
    widgets.set(well, widget);
    // An eager image can finish before the controller connects. Images
    // from an inert template have not made a request yet.
    if (node.tagName === 'IMG' && (!window.CSSScopeRule || !CSS.supports('color', 'light-dark(white,black)') ||
        (!template && node.complete && !node.naturalWidth))) {
      fallback(well);
      return;
    }
    if (visibility) visibility.observe(well);
    else mount(well, widget);
  }

  function release(well) {
    const widget = widgets.get(well);
    if (!widget) return;
    unmount(well, widget);
    if (visibility) visibility.unobserve(well);
    widgets.delete(well);
  }

  // Search removes cards; the observer and cached iframe must not retain them.
  // Watching the parent also handles replacement of this entire gallery.
  const removals = new MutationObserver((records) => {
    if (!root.isConnected) {
      widgets.forEach((_, well) => release(well));
      if (visibility) visibility.disconnect();
      removals.disconnect();
      return;
    }
    for (const record of records) {
      for (const node of record.removedNodes) {
        visit(node, (well) => { if (!well.isConnected) release(well); });
      }
    }
  });
  removals.observe(root, { childList: true, subtree: true });
  if (root.parentNode) removals.observe(root.parentNode, { childList: true });
  const process = event => visit(event.target, register);
  root.addEventListener('error', imageError, true);
  root.addEventListener('htmx:after:process', process);
  visit(root, register);
  return () => {
    root.removeEventListener('error', imageError, true);
    root.removeEventListener('htmx:after:process', process);
    removals.disconnect();
    widgets.forEach((_, well) => release(well));
    if (visibility) visibility.disconnect();
  };
}
