// Keep gallery previews near the viewport. Detaching an iframe destroys
// its live document. Both images and frames need fresh credentials on return.
export function initializeGalleryWidgets(root) {
  const selector = '[data-gallery-widget]';
  const widgets = new Map();
  const framesOnly = document.documentElement.dataset.widgetFramesOnly !== undefined;
  const visibility = typeof IntersectionObserver === 'function' && new IntersectionObserver((entries) => {
    for (const entry of entries) {
      const widget = widgets.get(entry.target);
      if (!widget || !entry.target.isConnected) continue;
      if (entry.isIntersecting) mount(entry.target, widget);
      else unmount(entry.target, widget);
    }
  }, { rootMargin: '400px 0px' });

  // The first screen is already mounting. Wait for it to paint before
  // preloading its neighbors. Scrolling always takes priority over waiting.
  const pending = new Set();
  let warmupFrame;
  function startNearby() {
    window.removeEventListener('load', loaded);
    window.removeEventListener('scroll', startNearby);
    window.removeEventListener('resize', startNearby);
    if (warmupFrame !== undefined) cancelAnimationFrame(warmupFrame);
    pending.forEach(well => visibility.observe(well));
    pending.clear();
  }

  function loaded() {
    warmupFrame = requestAnimationFrame(() => {
      warmupFrame = requestAnimationFrame(startNearby);
    });
  }

  function unmount(well, widget) {
    // An initially distant card may never have mounted. Its original
    // credential can still expire before it first approaches the viewport.
    if (widget.node.parentNode === well) {
      widget.node.dispatchEvent(new Event('jigsmith:widget-dispose'));
      widget.node.remove();
      if (widget.node.tagName === 'IMG') widget.node.removeAttribute('src');
    }
    well.classList.remove('has-frame', 'widget-failed');
    widget.reload = true;
  }

  function mount(well, widget) {
    const image = widget.node.tagName === 'IMG';
    if (image && framesOnly) {
      refresh(well);
      return;
    }
    if (widget.node.parentNode === well) return;
    if (widget.reload) {
      // Only the server knows whether a returning frame needs a different
      // wrapper. Images can renew through their destination-checked redirect.
      if (!image) {
        refresh(well);
        return;
      }
      widget.node.src = well.dataset.widgetReload + '?r=' + performance.now();
    }
    well.classList.add('has-frame');
    well.append(widget.node);
    widget.node.dispatchEvent(new Event('jigsmith:widget-mounted', { bubbles: true }));
  }

  function visit(node, callback) {
    if (node.matches?.(selector)) callback(node);
    node.querySelectorAll?.(selector).forEach(well => callback(well));
  }

  // Recreate a failed image or a returning frame with current permissions.
  function refresh(well) {
    if (!well.isConnected) return;
    // Keep the monogram visible while htmx fetches the server-selected
    // frame. Only the server knows whether it needs the trusted wrapper.
    release(well);
    // Eager images can fail before htmx processes the initial document.
    // process() initializes this well and skips already wired elements.
    window.htmx.process(well);
    well.dispatchEvent(new Event('jigsmith:widget-refresh', { bubbles: true }));
  }

  function imageError(event) {
    const image = event.target;
    const well = image.parentNode;
    if (image.tagName === 'IMG' && widgets.get(well)?.node === image) refresh(well);
  }

  function register(well, initial = false) {
    if (widgets.has(well)) return;
    const template = well.querySelector('template[data-widget-preview]');
    const node = template?.content.firstElementChild || well.querySelector('.card-widget-frame, .card-widget-image');
    if (!node) return;
    template?.remove();
    const widget = { node, reload: false };
    widgets.set(well, widget);
    // An eager image can finish before the controller connects. Images
    // from an inert template have not made a request yet.
    if (node.tagName === 'IMG' && !template && node.complete && !node.naturalWidth) {
      refresh(well);
    } else if (!visibility) {
      if (template) node.loading = 'lazy';
      mount(well, widget);
    } else if (initial && template && !framesOnly && document.readyState !== 'complete') {
      pending.add(well);
    } else {
      visibility.observe(well);
    }
  }

  function release(well) {
    const widget = widgets.get(well);
    if (!widget) return;
    unmount(well, widget);
    if (visibility) visibility.unobserve(well);
    pending.delete(well);
    widgets.delete(well);
  }

  // Search removes cards; the observer and cached iframe must not retain them.
  // Watching the parent also handles replacement of this entire gallery.
  const removals = new MutationObserver((records) => {
    if (!root.isConnected) {
      widgets.forEach((_, well) => release(well));
      if (visibility) visibility.disconnect();
      removals.disconnect();
      startNearby();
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
  visit(root, well => register(well, true));
  if (pending.size) {
    window.addEventListener('load', loaded);
    window.addEventListener('scroll', startNearby, { passive: true });
    window.addEventListener('resize', startNearby);
  }
  return () => {
    root.removeEventListener('error', imageError, true);
    root.removeEventListener('htmx:after:process', process);
    removals.disconnect();
    widgets.forEach((_, well) => release(well));
    startNearby();
    if (visibility) visibility.disconnect();
  };
}
