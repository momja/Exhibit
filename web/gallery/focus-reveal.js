// The one place that decides where focus goes and makes sure it is
// visible. Operations finish by recovering focus through here, after
// their controls have their final enabled state: a control disabled or
// replaced mid-operation drops focus to <body>, and putting it back
// before the operation ends just loses it again.
//
// focusAndReveal focuses without the browser's own scrolling (which hid
// headings under the pinned header), then scrolls by hand so the control
// sits below the header and above the viewport foot. When a message
// speaks for the control (a failed Check and its explanation), pass it
// as `alsoVisible` so both land on screen together instead of scrolling
// the button to the very bottom edge and leaving its text below it.
export function focusAndReveal(el, alsoVisible) {
  if (!el || el.isConnected === false || typeof el.focus !== 'function') return false;
  el.focus({ preventScroll: true });
  if (typeof el.getBoundingClientRect !== 'function' || typeof window === 'undefined') return true;
  const topLimit = headerOffset();
  let { top, bottom } = el.getBoundingClientRect();
  if (alsoVisible && alsoVisible.isConnected !== false && typeof alsoVisible.getBoundingClientRect === 'function') {
    const other = alsoVisible.getBoundingClientRect();
    top = Math.min(top, other.top);
    bottom = Math.max(bottom, other.bottom);
  }
  if (top < topLimit) window.scrollBy(0, top - topLimit);
  else if (bottom > window.innerHeight - 16) window.scrollBy(0, bottom - (window.innerHeight - 16));
  return true;
}

// How far below the viewport top a section heading must sit to clear the
// pinned chrome. The settings navigation aligns sections with this.
export function headerOffset() {
  const header = document.querySelector('.app-header')?.getBoundingClientRect().height || 0;
  const message = document.querySelector('.editor-save-message:not([hidden])');
  return header + (message ? message.getBoundingClientRect().height : 0) + 12;
}

function usable(el) {
  return !!el && el.isConnected !== false && !el.disabled && !el.hidden &&
    (typeof el.offsetParent !== 'object' || el.offsetParent !== null || el === document.activeElement);
}

// Put focus on `el` now that an operation has settled, or on `fallback`
// when the operation hid or disabled the element that had it (a Save
// button that just saved clean, a Discard that hid itself).
export function recoverFocus(el, fallback) {
  const usableEl = usable(el) ? el : usable(fallback) ? fallback : null;
  return usableEl ? focusAndReveal(usableEl) : false;
}
